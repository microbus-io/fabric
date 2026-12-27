/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

// Per-service AST scan. Cheaper than cmd/gencreds's scan because the
// topology only needs to know:
//   - which other microservices are dependencies (any client or subgraph of an *api import)
//   - which microservices we hook events from (any NewHook call)
//   - whether the service touches SQL (database/sql, sequel, or dwarf engine imports)
//   - whether the service runs a Python venv (pyvenv import)
//   - whether the service uses HTTP egress + which external host(s)
//
// No per-call route resolution, no Def lookup, no rule construction.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/microbus-io/fabric/cmd/internal/bundle"
	"github.com/microbus-io/fabric/cmd/internal/pkgresolver"
)

// scanned is a service's source-derived facts ready for the mermaid
// renderer.
type scanned struct {
	service
	Deps   []string // hostnames of services this one depends on (via *api client)
	Events []string // hostnames of services this one hooks events from
	DB     string   // "SQL" if database/sql, sequel, or the dwarf engine is imported, else ""
	Py     string   // "Py" if pyvenv is imported, else ""
	Cloud  string   // external host (if exactly one), "various" (if >1 or none extractable), "HTTP" for the egress itself, or "" if no egress
}

// scanAll scans every service in the bundle. Bundle-internal hostnames are tracked so cloud detection can filter them
// out.
func scanAll(services []service) ([]scanned, error) {
	bundleHosts := map[string]bool{}
	for _, s := range services {
		bundleHosts[s.Hostname] = true
	}
	out := make([]scanned, 0, len(services))
	for _, s := range services {
		sc, err := scanService(s, bundleHosts)
		if err != nil {
			return nil, fmt.Errorf("scan %s: %w", s.Hostname, err)
		}
		out = append(out, sc)
	}
	return out, nil
}

// scanService walks one service's source and returns its facts.
func scanService(s service, bundleHosts map[string]bool) (scanned, error) {
	out := scanned{service: s}

	// Collect all imports across non-test .go files.
	imports, err := collectImports(s.Dir)
	if err != nil {
		return out, err
	}

	// SQL: detected by import only. The dwarf engine is a SQL-backed
	// orchestrator (it requires a DSN), so any service embedding it is
	// SQL-backed even though it imports sequel only transitively.
	for _, imp := range imports {
		if imp == "database/sql" || imp == "github.com/microbus-io/sequel" || strings.HasPrefix(imp, "github.com/microbus-io/sequel/") ||
			imp == "github.com/microbus-io/dwarf/engine" {
			out.DB = "SQL"
			break
		}
	}

	// Python: detected by pyvenv import.
	for _, imp := range imports {
		if imp == "github.com/microbus-io/pyvenv" || strings.HasPrefix(imp, "github.com/microbus-io/pyvenv/") {
			out.Py = "Py"
			break
		}
	}

	// A request or a subgraph makes a dependency edge, and a hook an event edge, which already conveys the dependency.
	// A dependency on a microservice that is not in the bundle is dead at run time, and is left out.
	depHosts := map[string]bool{}
	eventHosts := map[string]bool{}
	for _, c := range s.Calls {
		if c.Host == s.Hostname || !bundleHosts[c.Host] {
			continue
		}
		switch c.Kind {
		case bundle.Publish, bundle.Subgraph:
			depHosts[c.Host] = true
		case bundle.Hook:
			eventHosts[c.Host] = true
		}
	}
	out.Deps = sortedKeys(depHosts)
	out.Events = sortedKeys(eventHosts)

	// Cloud: scan the code and the defaults of the configs for URLs of hosts outside the bundle.
	if slices.ContainsFunc(imports, func(imp string) bool { return lastSegment(imp) == "httpegressapi" }) {
		defaults, err := configDefaults(s.Dir)
		if err != nil {
			return out, err
		}
		out.Cloud = detectCloud(s.Dir, defaults, bundleHosts)
	}
	if s.Hostname == "http.egress.core" {
		out.Cloud = "HTTP" // It reaches the hosts of all the others
	}

	return out, nil
}

// collectImports gathers every distinct import path across the non-test .go
// files of the microservice at dir.
func collectImports(dir string) ([]string, error) {
	paths, err := pkgresolver.GoFiles(dir)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, path := range paths {
		f, err := parseFile(path)
		if err != nil {
			return nil, err
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err == nil {
				seen[path] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// configDefaults returns the default values of the configs that the microservice declares in its *api package.
func configDefaults(serviceDir string) ([]string, error) {
	apiDir, err := pkgresolver.OwnAPIDir(serviceDir)
	if err != nil || apiDir == "" {
		return nil, err
	}
	f, err := parseFile(filepath.Join(apiDir, "definition.go"))
	if err != nil {
		return nil, err
	}
	var defaults []string
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := cl.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Config" {
			return true
		}
		for _, elt := range cl.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, _ := kv.Key.(*ast.Ident)
			val, _ := kv.Value.(*ast.BasicLit)
			if key == nil || val == nil || key.Name != "Default" {
				continue
			}
			value, err := strconv.Unquote(val.Value)
			if err == nil {
				defaults = append(defaults, value)
			}
		}
		return true
	})
	return defaults, nil
}

// urlLiteralRE matches the host portion of an http:// or https:// URL
// inside a Go string literal. Greedy [^/"`] up to the next path or
// quote.
var urlLiteralRE = regexp.MustCompile(`https?://([^/"\s\\` + "`" + `]+)`)

// detectCloud scans every non-test .go file in dir, and the defaults of
// the microservice's configs, for URLs (`https://...`, `http://...`),
// extracts the host, filters out
// hosts that match other services in the same bundle, and returns:
//
//   - the single external host if exactly one is found
//   - "various" if multiple distinct external hosts are found
//   - "various" if no host is statically extractable (the egress import
//     is present but URLs are dynamic)
//
// Hostnames with ports are stripped to host-only; user-info, query
// strings, and fragments are likewise stripped.
//
// Comments are stripped before the URL scan so the Apache license URL
// in the copyright header (and any other doc-style URL references in
// godoc) does not leak into the result. The regex still runs against
// raw post-stripping bytes - that's deliberate, so URLs split across
// composite-literal initializers or string concat still match.
func detectCloud(dir string, configDefaults []string, bundleHosts map[string]bool) string {
	paths, err := pkgresolver.GoFiles(dir)
	if err != nil {
		return "various"
	}
	external := map[string]bool{}
	collect := func(data []byte) {
		for _, m := range urlLiteralRE.FindAllSubmatch(data, -1) {
			host := stripHost(string(m[1]))
			if host != "" && !bundleHosts[host] {
				external[host] = true
			}
		}
	}
	for _, d := range configDefaults {
		collect([]byte(d))
	}
	for _, path := range paths {
		data, err := readGoSourceStripped(path)
		if err != nil || len(data) == 0 {
			continue
		}
		collect(data)
	}
	switch len(external) {
	case 0:
		return "various"
	case 1:
		for h := range external {
			return h
		}
	}
	return "various"
}

// readGoSourceStripped reads a Go source file and returns its bytes
// with every comment range overwritten by spaces (newlines preserved).
// Length is unchanged, so byte offsets in the returned slice still
// correspond to positions in the on-disk file. Used by detectCloud so
// URLs appearing only in comments (most commonly the Apache license
// URL in the copyright header) do not get reported as outbound
// dependencies.
func readGoSourceStripped(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, data, parser.ParseComments)
	if err != nil {
		// Fall back to the raw bytes - a parse error here would
		// otherwise mask a real outbound URL just because a sibling
		// file in the same package had a syntax issue.
		return data, nil
	}
	tf := fset.File(f.Pos())
	if tf == nil {
		return data, nil
	}
	out := append([]byte(nil), data...)
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			start := tf.Offset(c.Pos())
			end := tf.Offset(c.End())
			for i := start; i < end && i < len(out); i++ {
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
		}
	}
	return out, nil
}

// stripHost takes the authority portion of a URL and returns just the
// host (no user-info, no port). Returns "" on malformed input.
func stripHost(authority string) string {
	// Use net/url for the heavy lifting by reconstructing a parseable URL.
	u, err := url.Parse("https://" + authority)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// parseFile is a thin wrapper around go/parser.
func parseFile(path string) (*ast.File, error) {
	fset := token.NewFileSet()
	return parser.ParseFile(fset, path, nil, parser.ParseComments)
}

// lastSegment returns the final "/"-separated component of a package path.
func lastSegment(p string) string {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return p
	}
	return p[i+1:]
}

// sortedKeys returns the keys of a string-keyed bool set in lex order.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
