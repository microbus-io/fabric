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

// Typed-client and hook method-call detection + raw svc.Request detection +
// downstream resolution.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/microbus-io/fabric/cmd/internal/pkgresolver"
)

// proxyCall is one generated *api proxy (a client, a hook or a trigger) that the code creates, and the method it calls
// on it in the same expression: an endpoint on a client, or an event on a hook or a trigger.
type proxyCall struct {
	importPath       string // import path of the *api package, resolved in the call's own file
	constructor      string // such as "NewClient"
	method           string // method name, or "" if the expression that creates the proxy calls none
	hostnameOverride string // "" no ForHost, "*" ForHost(varExpr), literal otherwise
	pos              string // file:line
}

// isProxyConstructor reports whether name is a constructor of the proxies that take a NATS permission.
func isProxyConstructor(name string) bool {
	switch name {
	case "NewClient", "NewMulticastClient", "NewHook", "NewMulticastTrigger":
		return true
	}
	return false
}

// scanProxyCalls walks every non-test .go file at the service root and
// returns each proxy it creates.
func scanProxyCalls(dir string) ([]proxyCall, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var calls []proxyCall
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "mock.go" {
			continue
		}
		fileCalls, err := scanFileProxyCalls(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		calls = append(calls, fileCalls...)
	}
	return calls, nil
}

// scanFileProxyCalls parses one .go file and returns the proxies it creates.
func scanFileProxyCalls(path string) ([]proxyCall, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	aliasToPath := importAliases(f)
	if len(aliasToPath) == 0 {
		return nil, nil
	}
	var calls []proxyCall
	called := map[*ast.CallExpr]bool{} // The constructor calls whose proxy a chain calls a method on
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name == "ForHost" || sel.Sel.Name == "WithOptions" {
			return true
		}
		// The walk reaches a chain before the constructor call at its root
		root, hostnameOverride := proxyRoot(sel.X, aliasToPath)
		method := sel.Sel.Name
		if root == nil {
			root, _ = proxyRoot(call, aliasToPath)
			method = ""
			if root == nil || called[root] {
				return true
			}
		}
		called[root] = true
		ctor := root.Fun.(*ast.SelectorExpr)
		pos := fset.Position(root.Pos())
		calls = append(calls, proxyCall{
			importPath:       aliasToPath[ctor.X.(*ast.Ident).Name],
			constructor:      ctor.Sel.Name,
			method:           method,
			hostnameOverride: hostnameOverride,
			pos:              fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line),
		})
		return true
	})
	return calls, nil
}

// proxyRoot returns the constructor call at the root of an expression that creates a proxy, such as
// `<alias>.NewClient(svc).ForHost(host)`, and the host it sets, or nil if the expression is of another form.
func proxyRoot(expr ast.Expr, aliasToPath map[string]string) (root *ast.CallExpr, hostnameOverride string) {
	for {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return nil, ""
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return nil, ""
		}
		switch {
		case isProxyConstructor(sel.Sel.Name):
			id, ok := sel.X.(*ast.Ident)
			if !ok || aliasToPath[id.Name] == "" {
				return nil, ""
			}
			return call, hostnameOverride
		case sel.Sel.Name == "ForHost":
			if hostnameOverride == "" { // The last one applies
				hostnameOverride = forHostValue(call)
			}
		case sel.Sel.Name != "WithOptions":
			return nil, ""
		}
		expr = sel.X
	}
}

// checkProxyCalls returns an error that names each proxy that is not called in the expression that creates it.
func checkProxyCalls(calls []proxyCall, listDir string, resolver *pkgresolver.Resolver) error {
	var kept []string
	for _, c := range calls {
		if c.method != "" {
			continue
		}
		// Another package whose name ends in api may have a constructor of the same name
		dir, err := resolver.Dir(c.importPath, listDir)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", c.importPath, err)
		}
		if dir == "" {
			continue
		}
		_, hostname, err := parseAPIDefinitions(filepath.Join(dir, "definition.go"))
		if err != nil || hostname == "" {
			continue
		}
		kept = append(kept, c.pos)
	}
	if len(kept) > 0 {
		return fmt.Errorf("call each client, hook and trigger in the expression that creates it, such as otherapi.NewClient(svc).MyEndpoint(ctx), rather than keep it in a variable or a field or pass it to a function, since its permissions are derived from that expression: %s", strings.Join(kept, ", "))
	}
	return nil
}

// forHostValue returns the literal string passed to ForHost, or "*" if
// the argument is a non-literal expression.
func forHostValue(call *ast.CallExpr) string {
	if len(call.Args) != 1 {
		return "*"
	}
	if bl, ok := call.Args[0].(*ast.BasicLit); ok {
		return unquote(bl.Value)
	}
	return "*"
}

// rawRequest is one svc.Request(...) / svc.Publish(...) invocation with
// pub.* options. Fields are "*" when not statically resolvable.
type rawRequest struct {
	hostname string
	port     string
	path     string
	method   string
}

// scanRawRequests walks every non-test .go file at the service root and
// returns one entry per svc.Request / svc.Publish call carrying pub.*
// options.
func scanRawRequests(dir string) ([]rawRequest, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []rawRequest
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "mock.go" {
			continue
		}
		f, err := parseFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			optsBindings := collectPubOptionsBindings(fn.Body)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if sel.Sel.Name != "Request" && sel.Sel.Name != "Publish" {
					return true
				}
				if rc, ok := classifyRawRequest(call, optsBindings); ok {
					out = append(out, rc)
				}
				return true
			})
		}
	}
	return out, nil
}

// collectPubOptionsBindings finds slice composite-literal assignments of
// the shape `opts := []pub.Option{...}` and `opts = append(opts, ...)`
// and returns var name → list of pub.X option calls.
func collectPubOptionsBindings(body *ast.BlockStmt) map[string][]*ast.CallExpr {
	out := map[string][]*ast.CallExpr{}
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) == 0 || len(assign.Rhs) == 0 {
			return true
		}
		if len(assign.Lhs) == 1 && len(assign.Rhs) == 1 {
			id, ok := assign.Lhs[0].(*ast.Ident)
			if ok && id.Name != "_" {
				if cl, ok := assign.Rhs[0].(*ast.CompositeLit); ok {
					if isPubOptionSlice(cl.Type) {
						for _, elt := range cl.Elts {
							if ce, ok := elt.(*ast.CallExpr); ok && isPubCall(ce) {
								out[id.Name] = append(out[id.Name], ce)
							}
						}
						return true
					}
				}
				if ce, ok := assign.Rhs[0].(*ast.CallExpr); ok {
					if fnIdent, ok := ce.Fun.(*ast.Ident); ok && fnIdent.Name == "append" {
						for _, a := range ce.Args[1:] {
							if pubCe, ok := a.(*ast.CallExpr); ok && isPubCall(pubCe) {
								out[id.Name] = append(out[id.Name], pubCe)
							}
						}
					}
				}
			}
		}
		return true
	})
	return out
}

func isPubOptionSlice(e ast.Expr) bool {
	arr, ok := e.(*ast.ArrayType)
	if !ok {
		return false
	}
	sel, ok := arr.Elt.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "pub" && sel.Sel.Name == "Option"
}

func isPubCall(ce *ast.CallExpr) bool {
	sel, ok := ce.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "pub"
}

// classifyRawRequest reads the argument list of a svc.Request/.Publish
// call and resolves the (hostname, port, path, method) tuple. Inline
// pub.X(...) options are read directly; spread of a slice variable
// (`opts...`) folds in the options collected for that variable.
func classifyRawRequest(call *ast.CallExpr, optsBindings map[string][]*ast.CallExpr) (rawRequest, bool) {
	rc := rawRequest{hostname: "*", port: "*", path: "*", method: "*"}
	sawPub := false
	apply := func(ce *ast.CallExpr) {
		s, ok := ce.Fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		pkg, ok := s.X.(*ast.Ident)
		if !ok || pkg.Name != "pub" {
			return
		}
		sawPub = true
		switch s.Sel.Name {
		case "Method":
			if v := stringArg(ce, 0); v != "" {
				rc.method = strings.ToUpper(v)
			}
		case "URL":
			if v := stringArg(ce, 0); v != "" {
				if h, p, path, ok := parseInternalURL(v); ok {
					rc.hostname, rc.port, rc.path = h, p, path
				}
			}
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
			rc.method = s.Sel.Name
			if v := stringArg(ce, 0); v != "" {
				if h, p, path, ok := parseInternalURL(v); ok {
					rc.hostname, rc.port, rc.path = h, p, path
				}
			}
		}
	}
	for _, arg := range call.Args {
		if ce, ok := arg.(*ast.CallExpr); ok {
			apply(ce)
			continue
		}
		if id, ok := arg.(*ast.Ident); ok {
			for _, ce := range optsBindings[id.Name] {
				apply(ce)
			}
		}
	}
	if !sawPub {
		return rawRequest{}, false
	}
	return rc, true
}

// stringArg returns the i-th argument of a call as a Go string literal,
// or "" if not a literal.
func stringArg(call *ast.CallExpr, i int) string {
	if i >= len(call.Args) {
		return ""
	}
	bl, ok := call.Args[i].(*ast.BasicLit)
	if !ok {
		return ""
	}
	return unquote(bl.Value)
}

// parseInternalURL extracts (host, port, path) from a Microbus URL.
func parseInternalURL(s string) (host, port, path string, ok bool) {
	rest := s
	switch {
	case strings.HasPrefix(rest, "https://"):
		rest = rest[len("https://"):]
		port = "443"
	case strings.HasPrefix(rest, "http://"):
		rest = rest[len("http://"):]
		port = "80"
	default:
		return "", "", "", false
	}
	authority := rest
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		authority = rest[:end]
		path = rest[end:]
		if path[0] != '/' {
			// A query or fragment with no path
			path = "/" + path
		}
	}
	if i := strings.IndexByte(authority, ':'); i >= 0 {
		host = authority[:i]
		if authority[i+1:] != "" {
			port = authority[i+1:]
		}
	} else {
		host = authority
	}
	if host == "" {
		return "", "", "", false
	}
	if path == "" {
		path = "/"
	}
	return host, port, path, true
}

// resolveDownstream folds detected client calls and raw requests into
// aclDownstream entries. Each typed-client call resolves to an endpoint
// of its target's *api package; raw requests bucket by URL host. resolver
// may be nil; when non-nil it memoizes cross-service package lookups and
// short-circuits in-module paths past `go list`.
func resolveDownstream(calls []proxyCall, raws []rawRequest, listDir string, resolver *pkgresolver.Resolver) ([]aclDownstream, error) {
	// Group typed-client calls by the *api package each one's file imports.
	byPath := map[string][]proxyCall{}
	for _, c := range calls {
		byPath[c.importPath] = append(byPath[c.importPath], c)
	}

	// Per-host bucket: hostname → set of (route, method, hostnameOverride).
	byHost := map[string]map[string]aclEndpoint{}

	// Typed-client calls: resolve each package's calls into endpoints.
	for apiPath, pathCalls := range byPath {
		dir, err := resolver.Dir(apiPath, listDir)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", apiPath, err)
		}
		if dir == "" {
			continue
		}
		defs, hostname, err := parseAPIDefinitions(filepath.Join(dir, "definition.go"))
		if err != nil || hostname == "" {
			continue
		}
		helpers, err := buildClientHelperMap(dir, defs)
		if err != nil {
			continue
		}
		for _, c := range pathCalls {
			methods := resolveClientMethod(c.method, defs, helpers)
			for _, m := range methods {
				d := defs[m]
				ep := aclEndpoint{
					Route:            d.Route,
					Method:           d.Method,
					HostnameOverride: c.hostnameOverride,
				}
				key := ep.Route + "\x00" + ep.Method + "\x00" + ep.HostnameOverride
				if byHost[hostname] == nil {
					byHost[hostname] = map[string]aclEndpoint{}
				}
				byHost[hostname][key] = ep
			}
		}
	}

	// Raw requests: each call already carries (hostname, port, path,
	// method); convert to a synthetic endpoint with route ":<port><path>".
	for _, r := range raws {
		var route string
		switch {
		case r.port == "*" && r.path == "*":
			route = "*"
		case r.port == "*":
			route = ":*" + r.path
		case r.path == "*":
			route = ":" + r.port
		default:
			route = ":" + r.port + r.path
		}
		ep := aclEndpoint{Route: route, Method: r.method}
		key := ep.Route + "\x00" + ep.Method + "\x00"
		if byHost[r.hostname] == nil {
			byHost[r.hostname] = map[string]aclEndpoint{}
		}
		byHost[r.hostname][key] = ep
	}

	// Materialize sorted output.
	out := make([]aclDownstream, 0, len(byHost))
	hosts := make([]string, 0, len(byHost))
	for h := range byHost {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		eps := byHost[h]
		entry := aclDownstream{Hostname: h}
		keys := make([]string, 0, len(eps))
		for k := range eps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			entry.Endpoints = append(entry.Endpoints, eps[k])
		}
		sortDownstreamEndpoints(entry.Endpoints)
		out = append(out, entry)
	}
	return out, nil
}

// buildClientHelperMap walks every non-test .go file in apiDir and finds
// methods on Client/MulticastClient that aren't themselves Defs (helpers
// like AwaitAndParse). Maps each helper to the set of receiver-method
// calls in its body - those are the real Defs the helper invokes.
func buildClientHelperMap(apiDir string, defs map[string]def) (map[string][]string, error) {
	helpers := map[string][]string{}
	for name := range defs {
		helpers[name] = []string{name}
	}
	entries, err := os.ReadDir(apiDir)
	if err != nil {
		return helpers, nil
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parseFile(filepath.Join(apiDir, name))
		if err != nil {
			continue
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 || fn.Body == nil {
				continue
			}
			recv := recvTypeName(fn.Recv.List[0].Type)
			if recv != "Client" && recv != "MulticastClient" {
				continue
			}
			methodName := fn.Name.Name
			if _, isDef := defs[methodName]; isDef {
				continue
			}
			recvName := ""
			if len(fn.Recv.List[0].Names) > 0 {
				recvName = fn.Recv.List[0].Names[0].Name
			}
			if recvName == "" {
				continue
			}
			var invoked []string
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok || id.Name != recvName {
					return true
				}
				invoked = append(invoked, sel.Sel.Name)
				return true
			})
			helpers[methodName] = invoked
		}
	}
	return helpers, nil
}

// resolveClientMethod expands a method name into the set of Def names it
// resolves to. Direct Defs return themselves; helpers expand to their
// transitive Def invocations. Cycles are guarded.
func resolveClientMethod(method string, defs map[string]def, helpers map[string][]string) []string {
	visited := map[string]bool{}
	var out []string
	seen := map[string]bool{}
	var walk func(string)
	walk = func(m string) {
		if visited[m] {
			return
		}
		visited[m] = true
		if _, isDef := defs[m]; isDef {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
			return
		}
		for _, sub := range helpers[m] {
			walk(sub)
		}
	}
	walk(method)
	return out
}

// sortDownstreamEndpoints sorts endpoints deterministically.
func sortDownstreamEndpoints(eps []aclEndpoint) {
	sort.Slice(eps, func(i, j int) bool {
		if eps[i].Route != eps[j].Route {
			return eps[i].Route < eps[j].Route
		}
		if eps[i].Method != eps[j].Method {
			return eps[i].Method < eps[j].Method
		}
		return eps[i].HostnameOverride < eps[j].HostnameOverride
	})
}
