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

// Source-driven AST scan: walks a service's directory and produces an
// aclInput populated entirely from code (no manifest reads). Detects
// every call pattern that produces a NATS PUB or SUB rule:
//
//   - Typed-client method calls (`pkgapi.NewClient(svc).Method(...)`),
//     including ForHost variants. A client that is not called in the
//     expression that creates it is granted every endpoint of its api.
//   - Raw svc.Request / svc.Publish with `pub.X(...)` options (literal
//     URL, variable URL, slice composite, append-built). One whose options
//     are out of sight is granted any URL.
//   - Inbound event hooks (`pkgapi.NewHook(svc).OnX(...)`).
//   - Outbound event triggers (declared in *api/client.go as methods
//     on the MulticastTrigger receiver).
//   - Own-route subscriptions (`svc.Subscribe(...)`).
//
// The AST detection is self-contained: routes and required claims are read
// from each service's *api/definition.go (the define.* literals), never from
// a generated manifest.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/microbus-io/fabric/cmd/internal/pkgresolver"
)

// scanService walks the microservice rooted at serviceDir and returns
// an aclInput populated from source. fromDir is the working directory
// for `go list` resolution of cross-package deps; pass "" for the
// process's CWD. resolver may be nil; when non-nil it is shared across
// services in one run to memoize lookups and to short-circuit in-module
// paths past `go list`.
func scanService(serviceDir, fromDir string, resolver *pkgresolver.Resolver) (aclInput, error) {
	if fromDir == "" {
		fromDir = serviceDir
	}

	// Locate the service's own *api package (sibling directory ending in
	// "api"). Its definition.go has the Hostname constant and the define.*
	// literals.
	ownAPIDir, ownAPIName, err := findOwnAPIDir(serviceDir)
	if err != nil {
		return aclInput{}, err
	}
	ownDefs, ownHost, err := parseAPIDefinitions(filepath.Join(ownAPIDir, "definition.go"))
	if err != nil {
		return aclInput{}, fmt.Errorf("parse own *api/definition.go: %w", err)
	}
	if ownHost == "" {
		return aclInput{}, fmt.Errorf("own *api package has no Hostname constant")
	}
	in := aclInput{Self: ownHost}

	// Outbound events: Defs whose names appear as MulticastTrigger
	// methods in *api/client.go.
	outboundNames, err := outboundEventNames(filepath.Join(ownAPIDir, "client.go"))
	if err != nil {
		return aclInput{}, err
	}
	outNamesSorted := make([]string, 0, len(outboundNames))
	for n := range outboundNames {
		outNamesSorted = append(outNamesSorted, n)
	}
	sort.Strings(outNamesSorted)
	for _, n := range outNamesSorted {
		d, ok := ownDefs[n]
		if !ok {
			continue
		}
		in.OutboundEvents = append(in.OutboundEvents, aclEventDef{
			Route:  d.Route,
			Method: d.Method,
		})
	}

	// Own subscribed routes. We just need each call's (Method, Route); skip
	// the kind/signature fields the manifest cares about.
	in.OwnRoutes, in.Warnings, err = scanOwnRoutes(serviceDir, ownDefs, ownAPIName)
	if err != nil {
		return aclInput{}, err
	}

	proxyCalls, looseForHost, err := scanProxyCalls(serviceDir)
	if err != nil {
		return aclInput{}, err
	}
	proxyCalls, warnings, err := expandKeptProxies(proxyCalls, looseForHost, fromDir, resolver)
	if err != nil {
		return aclInput{}, err
	}
	in.Warnings = append(in.Warnings, warnings...)
	// Triggers are covered by the outbound events
	var clientCalls, hookCalls []proxyCall
	for _, c := range proxyCalls {
		switch c.constructor {
		case "NewClient", "NewMulticastClient":
			clientCalls = append(clientCalls, c)
		case "NewHook":
			hookCalls = append(hookCalls, c)
		}
	}

	// Inbound events: each Hook call resolves to an *api package + event
	// Def name. A hook on the service's own event resolves like any other.
	for _, h := range hookCalls {
		api, err := loadAPIPackage(h.importPath, fromDir, resolver)
		if err != nil {
			return aclInput{}, err
		}
		if api == nil {
			continue
		}
		d, ok := api.defs[h.method]
		if !ok {
			return aclInput{}, fmt.Errorf("%s: %s declares no event %s: regenerate it with genservice", h.pos, h.importPath, h.method)
		}
		hostname := api.hostname
		if h.hostnameOverride != "" {
			hostname = h.hostnameOverride
		}
		in.InboundEvents = append(in.InboundEvents, aclInboundEvent{
			Hostname: hostname,
			Route:    d.Route,
			Method:   d.Method,
		})
	}
	sort.Slice(in.InboundEvents, func(i, j int) bool {
		if in.InboundEvents[i].Hostname != in.InboundEvents[j].Hostname {
			return in.InboundEvents[i].Hostname < in.InboundEvents[j].Hostname
		}
		if in.InboundEvents[i].Route != in.InboundEvents[j].Route {
			return in.InboundEvents[i].Route < in.InboundEvents[j].Route
		}
		return in.InboundEvents[i].Method < in.InboundEvents[j].Method
	})
	in.InboundEvents = slices.Compact(in.InboundEvents)

	// Typed-client downstream calls.
	rawReqs, warnings, err := scanRawRequests(serviceDir)
	if err != nil {
		return aclInput{}, err
	}
	in.Warnings = append(in.Warnings, warnings...)
	in.Downstream, err = resolveDownstream(clientCalls, rawReqs, fromDir, resolver)
	if err != nil {
		return aclInput{}, err
	}
	return in, nil
}

// findOwnAPIDir returns the absolute path of the service's own *api
// subdirectory and its alias (the bare directory name, e.g. "kitchenapi").
// Convention: a service in dir/foo has its api package in dir/foo/fooapi/
// or any subdir whose name ends in "api". Entries are inspected in
// lexical order so the pick is deterministic when more than one
// *api-suffixed directory exists.
func findOwnAPIDir(serviceDir string) (apiDir, alias string, err error) {
	entries, err := os.ReadDir(serviceDir)
	if err != nil {
		return "", "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, "api") || name == "api" {
			continue
		}
		// Validate it has a definition.go.
		ep := filepath.Join(serviceDir, name, "definition.go")
		if _, err := os.Stat(ep); err != nil {
			continue
		}
		return filepath.Join(serviceDir, name), name, nil
	}
	return "", "", fmt.Errorf("no *api/definition.go subdirectory in %s", serviceDir)
}

// def is the kind, Method and Route extracted from a Def literal.
type def struct {
	Kind   string // such as "Function"
	Method string
	Route  string
}

// parseAPIDefinitions reads definition.go and returns name→def + Hostname.
// Each define.* var contributes its (Method, Route) keyed fields; kinds that
// carry no routing (configs, metrics, tickers, inbound events) yield an empty
// def, which is harmless since only routable names are ever looked up.
func parseAPIDefinitions(path string) (defs map[string]def, hostname string, err error) {
	f, err := parseFile(path)
	if err != nil {
		return nil, "", err
	}
	defs = map[string]def{}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if gen.Tok == token.CONST && name.Name == "Hostname" {
					bl, ok := vs.Values[i].(*ast.BasicLit)
					if !ok {
						return nil, "", fmt.Errorf("%s: write the Hostname constant as a single string literal", path)
					}
					hostname = unquote(bl.Value)
					continue
				}
				if gen.Tok != token.VAR {
					continue
				}
				cl, ok := vs.Values[i].(*ast.CompositeLit)
				if !ok {
					continue
				}
				sel, ok := cl.Type.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "define" {
					continue
				}
				d := def{Kind: sel.Sel.Name}
				for _, elt := range cl.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, _ := kv.Key.(*ast.Ident)
					val, _ := kv.Value.(*ast.BasicLit)
					if key == nil || val == nil {
						continue
					}
					switch key.Name {
					case "Method":
						d.Method = unquote(val.Value)
					case "Route":
						d.Route = unquote(val.Value)
					}
				}
				defs[name.Name] = d
			}
		}
	}
	return defs, hostname, nil
}

// outboundEventNames reads *api/client.go and returns the set of method
// names declared on the MulticastTrigger receiver. Each such name is a
// candidate outbound event whose define.* var lives in *api/definition.go.
//
// Builder helpers like ForHost / WithOptions return another
// MulticastTrigger to support method chaining. Genuine event triggers
// return a request/response sequence (typically iter.Seq[...]). The
// classification keys off that distinction rather than a hand-maintained
// allowlist of helper names, so a future framework helper added to
// MulticastTrigger does not silently become a phantom outbound event.
// The caller intersects the returned set with the define.* vars in
// definition.go, so any false positive without a matching var is harmless.
func outboundEventNames(path string) (map[string]bool, error) {
	f, err := parseFile(path)
	if err != nil {
		// client.go missing is acceptable - not all services define one.
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := map[string]bool{}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
			continue
		}
		if recvTypeName(fn.Recv.List[0].Type) != "MulticastTrigger" {
			continue
		}
		// A method that returns (only) MulticastTrigger is a builder
		// helper, not an event trigger. Single-return shape is the
		// simplest reliable signal; event triggers return iter.Seq
		// or similar non-builder types.
		if returnsTriggerOnly(fn.Type) {
			continue
		}
		out[fn.Name.Name] = true
	}
	return out, nil
}

// returnsTriggerOnly reports whether fn's results are exactly
// MulticastTrigger (or *MulticastTrigger). Used to filter out builder
// helpers from the outbound-event candidate set.
func returnsTriggerOnly(fn *ast.FuncType) bool {
	if fn.Results == nil || len(fn.Results.List) != 1 {
		return false
	}
	field := fn.Results.List[0]
	if len(field.Names) > 1 {
		return false
	}
	return recvTypeName(field.Type) == "MulticastTrigger"
}

// scanOwnRoutes walks every non-test .go file at the service root and returns the (Method, Route) of every
// svc.Subscribe(...) call: those of intermediate.go, and those written by hand. It returns a warning for each whose
// route may be on another hostname, or on the trust root port, but is out of sight. Such a route is granted nothing more
// than every microservice has, since a broad grant would let the microservice receive the requests of any other.
func scanOwnRoutes(dir string, ownDefs map[string]def, ownAPIName string) (own []aclOwnRoute, warnings []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "mock.go" {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			return nil, nil, err
		}
		subAlias := importAlias(f, "github.com/microbus-io/fabric/sub")
		ownAPIAlias := ""
		for alias, path := range importAliases(f) {
			if strings.HasSuffix(path, "/"+ownAPIName) {
				ownAPIAlias = alias
			}
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Subscribe" || len(call.Args) < 2 {
					return true
				}
				hasOption := slices.ContainsFunc(call.Args[2:], func(arg ast.Expr) bool { return optionName(arg, subAlias) != "" })
				if !hasOption && !isOwnMethod(sel.X, fn) {
					return true // A method of another type
				}
				r, ok := parseSubscribe(call, ownDefs, ownAPIAlias, subAlias)
				if ok {
					own = append(own, r)
				} else {
					warnings = append(warnings, fmt.Sprintf("%s:%d: granting nothing for this subscription beyond the microservice's own hostname, because its route is not a literal",
						name, fset.Position(call.Pos()).Line))
				}
				return true
			})
		}
	}
	return own, warnings, nil
}

// parseSubscribe extracts the (Method, Route) that the options of a svc.Subscribe(...) call set. Returns ok=false if
// the route is out of sight and may be on another hostname or on the trust root port.
func parseSubscribe(call *ast.CallExpr, ownDefs map[string]def, ownAPIAlias string, subAlias string) (r aclOwnRoute, ok bool) {
	r.Method = "ANY"
	for _, arg := range call.Args[2:] {
		name := optionName(arg, subAlias)
		if name == "" {
			return r, false // An option from elsewhere can set any route
		}
		args := arg.(*ast.CallExpr).Args
		var method, route ast.Expr
		switch {
		case name == "At" && len(args) == 2:
			method, route = args[0], args[1]
		case name == "Method" && len(args) == 1:
			method = args[0]
		case name == "Route" && len(args) == 1:
			route = args[0]
		}
		if method != nil {
			m, inSight := resolveOwnString(method, ownDefs, ownAPIAlias)
			r.Method = strings.ToUpper(m)
			if !inSight {
				r.Method = "ANY"
			}
		}
		if route != nil {
			v, inSight := resolveOwnString(route, ownDefs, ownAPIAlias)
			if !inSight && !isOwnHostPrefix(v) {
				return r, false
			}
			r.Route = v
		}
	}
	return r, true
}

// optionName returns the name of the function that an argument calls in the package of the options, such as "At" for
// sub.At(...), or "" if the argument is of another form.
func optionName(arg ast.Expr, pkgAlias string) string {
	call, ok := arg.(*ast.CallExpr)
	if !ok {
		return ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != pkgAlias {
		return ""
	}
	return sel.Sel.Name
}

// isOwnHostPrefix reports whether a route that starts with the literal prefix is on the microservice's own hostname, and
// not on the trust root port, whatever follows.
func isOwnHostPrefix(prefix string) bool {
	if strings.HasPrefix(prefix, ":") {
		port, _, ok := strings.Cut(prefix[1:], "/")
		return ok && port != "666"
	}
	return len(prefix) > 1 && prefix[0] == '/' && prefix[1] != '/'
}

// resolveOwnString resolves a string literal, or an expression like `xxxapi.MyEndpoint.Method` to the field of the
// feature's Def literal in ownDefs. If the expression is of another form, inSight is false, and the value is the literal
// that a concatenation starts with, if any.
func resolveOwnString(e ast.Expr, ownDefs map[string]def, ownAPIAlias string) (value string, inSight bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		return unquote(x.Value), true
	case *ast.BinaryExpr:
		value, _ = resolveOwnString(x.X, ownDefs, ownAPIAlias)
		return value, false
	case *ast.SelectorExpr:
		inner, ok := x.X.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		pkg, ok := inner.X.(*ast.Ident)
		if !ok || pkg.Name != ownAPIAlias {
			return "", false
		}
		d, ok := ownDefs[inner.Sel.Name]
		if !ok {
			return "", false
		}
		switch x.Sel.Name {
		case "Method":
			return d.Method, true
		case "Route":
			return d.Route, true
		}
	}
	return "", false
}

// apiPackage is what a rule takes from an *api package.
type apiPackage struct {
	dir      string
	hostname string
	defs     map[string]def
}

// loadAPIPackage reads the *api package of a microservice, or returns nil if the package is not one: its name ends in
// api, but it declares no features. A package that cannot be found or read is an error, since skipping it would leave
// out the rules of every call to it.
func loadAPIPackage(importPath, fromDir string, resolver *pkgresolver.Resolver) (*apiPackage, error) {
	dir, err := resolver.Dir(importPath, fromDir)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", importPath, err)
	}
	if dir == "" {
		return nil, fmt.Errorf("package %s is not found: check that the project builds, and that its modules are downloaded", importPath)
	}
	path := filepath.Join(dir, "definition.go")
	_, err = os.Stat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	defs, hostname, err := parseAPIDefinitions(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", importPath, err)
	}
	if hostname == "" {
		return nil, nil
	}
	return &apiPackage{dir: dir, hostname: hostname, defs: defs}, nil
}

// importAliases returns alias→importPath for every import in f, scoped to
// *api packages only (anything else can't be a typed-client / hook source).
// An import counts as an *api package when its path or its alias names one,
// so a renamed import such as `fm ".../foremanapi"` is included.
func importAliases(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, imp := range f.Imports {
		path := unquote(imp.Path.Value)
		alias := lastSegment(path)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias == "_" || alias == "." {
			continue
		}
		if !isAPIPackageName(lastSegment(path)) && !isAPIPackageName(alias) {
			continue
		}
		out[alias] = path
	}
	return out
}

// importAlias returns the name that a file imports the package of a path under, which is the last element of the path
// unless the import has an alias.
func importAlias(f *ast.File, path string) string {
	for _, imp := range f.Imports {
		if imp.Name != nil && unquote(imp.Path.Value) == path {
			return imp.Name.Name
		}
	}
	return lastSegment(path)
}

// isAPIPackageName reports whether name follows the *api package naming convention.
func isAPIPackageName(name string) bool {
	return strings.HasSuffix(name, "api") && name != "api"
}

// parseFile is a thin wrapper around go/parser that always includes
// comments.
func parseFile(path string) (*ast.File, error) {
	fset := token.NewFileSet()
	return parser.ParseFile(fset, path, nil, parser.ParseComments)
}

// unquote returns the value of a Go string literal token, as the compiler reads it.
func unquote(s string) string {
	v, err := strconv.Unquote(s)
	if err != nil {
		return s
	}
	return v
}

// lastSegment returns the final "/"-separated component of a package path.
func lastSegment(p string) string {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return p
	}
	return p[i+1:]
}

// recvTypeName returns the receiver type's identifier, stripping pointer
// indirection. `func (t *T) F()` and `func (t T) F()` both yield "T".
func recvTypeName(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return ""
	}
	return id.Name
}
