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
	"maps"
	"os"
	"path/filepath"
	"slices"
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
// returns each proxy it creates. looseForHost tells that the code also
// calls ForHost on something other than a proxy it creates in the same
// expression, such as a client held in a variable.
func scanProxyCalls(dir string) (calls []proxyCall, looseForHost bool, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "mock.go" {
			continue
		}
		fileCalls, fileLoose, err := scanFileProxyCalls(filepath.Join(dir, name))
		if err != nil {
			return nil, false, err
		}
		calls = append(calls, fileCalls...)
		looseForHost = looseForHost || fileLoose
	}
	return calls, looseForHost, nil
}

// scanFileProxyCalls does the work of scanProxyCalls on one .go file.
func scanFileProxyCalls(path string) (calls []proxyCall, looseForHost bool, err error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, false, err
	}
	aliasToPath := pkgresolver.APIImports(f)
	called := map[*ast.CallExpr]bool{}     // The constructor calls whose proxy a chain calls a method on
	keptHost := map[*ast.CallExpr]string{} // The ForHost of the chain that starts at a constructor call
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name == "WithOptions" {
			return true
		}
		if sel.Sel.Name == "ForHost" {
			root, hostnameOverride := proxyRoot(call, aliasToPath)
			looseForHost = looseForHost || root == nil
			if _, ok := keptHost[root]; !ok {
				keptHost[root] = hostnameOverride // The last one applies, which the walk reaches first
			}
			return true
		}
		// The walk reaches a chain before the constructor call at its root
		root, hostnameOverride := proxyRoot(sel.X, aliasToPath)
		method := sel.Sel.Name
		if root == nil {
			root, _ = proxyRoot(call, aliasToPath)
			hostnameOverride = keptHost[root]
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
	return calls, looseForHost, nil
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

// expandKeptProxies replaces each client and hook that is not called in the expression that creates it with a call of
// every feature its package declares, on any host if the code sets the host of a kept one, since what is called on it is
// out of sight. Endpoints on the trust root port are left out. It returns a warning for each.
func expandKeptProxies(calls []proxyCall, looseForHost bool, listDir string, resolver *pkgresolver.Resolver) (expanded []proxyCall, warnings []string, err error) {
	for _, c := range calls {
		if c.method != "" {
			expanded = append(expanded, c)
			continue
		}
		if c.constructor == "NewMulticastTrigger" {
			continue // The microservice's events are granted wherever they are triggered
		}
		api, err := loadAPIPackage(c.importPath, listDir, resolver)
		if err != nil {
			return nil, nil, err
		}
		if api == nil {
			continue // Another package whose name ends in api may have a constructor of the same name
		}
		if looseForHost {
			c.hostnameOverride = "*"
		}
		what := "endpoint"
		if c.constructor == "NewHook" {
			what = "event"
		}
		host := c.hostnameOverride
		switch host {
		case "":
			host = api.hostname
		case "*":
			host = "any hostname"
		}
		warning := fmt.Sprintf("%s: granting every %s of %s on %s, because its %s is not called in the expression that creates it",
			c.pos, what, c.importPath, host, strings.TrimPrefix(c.constructor, "New"))
		var excluded []string
		for _, name := range slices.Sorted(maps.Keys(api.defs)) {
			d := api.defs[name]
			isEvent := d.Kind == "OutboundEvent"
			if d.Kind != "Function" && d.Kind != "Web" && !isEvent || isEvent != (c.constructor == "NewHook") {
				continue
			}
			_, port, _, ok := resolveACLRoute(api.hostname, d.Route)
			if ok && port == "666" {
				excluded = append(excluded, name)
				continue
			}
			c.method = name
			expanded = append(expanded, c)
		}
		if len(excluded) > 0 {
			warning += ", except on the trust root port: " + strings.Join(excluded, ", ")
		}
		warnings = append(warnings, warning)
	}
	return expanded, warnings, nil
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
// returns the requests that its svc.Request / svc.Publish calls, and
// svc.GET / svc.POST, can send.
// It returns a warning for each call with options that are out of sight,
// which can send any request.
func scanRawRequests(dir string) (reqs []rawRequest, warnings []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "mock.go" {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			return nil, nil, err
		}
		pubAlias := importAlias(f, "github.com/microbus-io/fabric/pub")
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			vars := collectPubOptions(fn, pubAlias)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				opts := pubOptions{}
				// The connector's shorthands for a request, GET(ctx, url) and POST(ctx, url, body)
				isGET := sel.Sel.Name == "GET" && len(call.Args) == 2
				isPOST := sel.Sel.Name == "POST" && len(call.Args) == 3
				if (isGET || isPOST) && isOwnMethod(sel.X, fn) {
					opts.setMethod(sel.Sel.Name)
					opts.setURL(stringArg(call, 1))
					reqs = append(reqs, opts.requests()...)
					return true
				}
				if sel.Sel.Name != "Request" && sel.Sel.Name != "Publish" {
					return true
				}
				for _, arg := range call.Args[1:] {
					opts.add(arg, vars, pubAlias)
				}
				if !opts.seen && !isOwnMethod(sel.X, fn) {
					return true // A method of another type
				}
				reqs = append(reqs, opts.requests()...)
				if opts.outOfSight {
					warnings = append(warnings, fmt.Sprintf("%s:%d: granting a request to any URL, except on the trust root port, because the options of the %s are out of sight",
						name, fset.Position(call.Pos()).Line, sel.Sel.Name))
				}
				return true
			})
		}
	}
	return reqs, warnings, nil
}

// isOwnMethod reports whether a method selected on expr is of the microservice itself: the receiver of fn, a parameter
// of fn that takes the microservice, or the connector or intermediate that either embeds.
func isOwnMethod(expr ast.Expr, fn *ast.FuncDecl) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if ok && (sel.Sel.Name == "Connector" || sel.Sel.Name == "Intermediate") {
		return isOwnMethod(sel.X, fn)
	}
	id, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}
	fields := slices.Clone(fn.Type.Params.List)
	if fn.Recv != nil {
		fields = append(fields, fn.Recv.List...)
	}
	for _, field := range fields {
		named := slices.ContainsFunc(field.Names, func(n *ast.Ident) bool { return n.Name == id.Name })
		if !named {
			continue
		}
		t := field.Type
		if star, ok := t.(*ast.StarExpr); ok {
			t = star.X
		}
		switch x := t.(type) {
		case *ast.Ident:
			return x.Name == "Service" || x.Name == "Intermediate"
		case *ast.SelectorExpr: // service.Publisher, connector.Connector
			pkg, ok := x.X.(*ast.Ident)
			return ok && (pkg.Name == "service" || pkg.Name == "connector")
		}
	}
	return false
}

// pubOptions is what a list of pub options can set the URL and method of a request to.
type pubOptions struct {
	seen       bool     // it is known to be of pub options
	urls       []string // the literal URLs
	anyURL     bool     // a URL that is not a literal
	methods    []string // the literal methods
	anyMethod  bool     // a method that is not a literal
	outOfSight bool     // options that the function does not show, which can set anything
}

// add adds an argument that holds an option, or options to spread.
func (o *pubOptions) add(arg ast.Expr, vars map[string]*pubOptions, pubAlias string) {
	switch x := arg.(type) {
	case *ast.Ident:
		v := vars[x.Name]
		if v == nil {
			o.outOfSight = true
			return
		}
		o.merge(*v)
		return
	case *ast.CompositeLit:
		if isPubOptionType(x.Type, pubAlias) {
			o.seen = true
			for _, elt := range x.Elts {
				o.add(elt, vars, pubAlias)
			}
			return
		}
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "append" {
			for _, a := range x.Args {
				o.add(a, vars, pubAlias)
			}
			return
		}
		name := optionName(x, pubAlias)
		if name == "" {
			break
		}
		o.seen = true
		switch name {
		case "Method":
			o.setMethod(stringArg(x, 0))
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
			o.setMethod(name)
			o.setURL(stringArg(x, 0))
		case "URL":
			o.setURL(stringArg(x, 0))
		case "RelativeURL":
			o.anyURL = true
		case "Options":
			for _, a := range x.Args {
				o.add(a, vars, pubAlias)
			}
		}
		return
	}
	o.outOfSight = true
}

func (o *pubOptions) setURL(literal string) {
	_, _, _, ok := parseInternalURL(literal)
	if ok {
		o.urls = append(o.urls, literal)
	} else {
		o.anyURL = true
	}
}

func (o *pubOptions) setMethod(literal string) {
	if literal != "" {
		o.methods = append(o.methods, strings.ToUpper(literal))
	} else {
		o.anyMethod = true
	}
}

// requests returns the requests that the options can make: each URL with each method, or a wildcard for what is not a
// literal.
func (o *pubOptions) requests() []rawRequest {
	urls, methods := o.urls, o.methods
	if o.anyURL || o.outOfSight || len(urls) == 0 {
		urls = []string{""}
	}
	if o.anyMethod || o.outOfSight || len(methods) == 0 {
		methods = []string{"*"}
	}
	var reqs []rawRequest
	for _, u := range urls {
		host, port, path, ok := parseInternalURL(u)
		if !ok {
			host, port, path = "*", "*", "*"
		}
		for _, m := range methods {
			reqs = append(reqs, rawRequest{hostname: host, port: port, path: path, method: m})
		}
	}
	return reqs
}

// collectPubOptions returns what each variable of fn that holds pub options can hold, over all its assignments. A
// parameter holds options that are out of sight. A variable that is not in the result holds no options that fn shows.
func collectPubOptions(fn *ast.FuncDecl, pubAlias string) map[string]*pubOptions {
	vars := map[string]*pubOptions{}
	of := func(name string) *pubOptions {
		if vars[name] == nil {
			vars[name] = &pubOptions{}
		}
		return vars[name]
	}
	params := func(ft *ast.FuncType) {
		for _, field := range ft.Params.List {
			if !isPubOptionType(field.Type, pubAlias) {
				continue
			}
			for _, n := range field.Names {
				of(n.Name).merge(pubOptions{seen: true, outOfSight: true})
			}
		}
	}
	assign := func(lhs ast.Expr, rhs ast.Expr) {
		if ix, ok := lhs.(*ast.IndexExpr); ok {
			lhs = ix.X
		}
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name == "_" {
			return
		}
		rhsOpts := pubOptions{}
		if n, ok := rhs.(*ast.Ident); !ok || n.Name != "nil" {
			if call, ok := rhs.(*ast.CallExpr); ok {
				if f, ok := call.Fun.(*ast.Ident); ok && f.Name == "make" {
					return
				}
			}
			rhsOpts.add(rhs, vars, pubAlias)
		}
		of(id.Name).merge(rhsOpts)
	}
	params(fn.Type)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.FuncLit:
			params(s.Type)
		case *ast.ValueSpec:
			for i, name := range s.Names {
				if i < len(s.Values) {
					assign(name, s.Values[i])
				} else if s.Type != nil && isPubOptionType(s.Type, pubAlias) {
					of(name.Name).seen = true
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if len(s.Lhs) == len(s.Rhs) {
					assign(lhs, s.Rhs[i])
				} else if id, ok := lhs.(*ast.Ident); ok {
					of(id.Name).outOfSight = true
				}
			}
		case *ast.RangeStmt:
			if id, ok := s.Value.(*ast.Ident); ok {
				of(id.Name).outOfSight = true
			}
		}
		return true
	})
	return vars
}

// merge adds what another list of options can set.
func (o *pubOptions) merge(other pubOptions) {
	o.seen = o.seen || other.seen
	o.anyURL = o.anyURL || other.anyURL
	o.anyMethod = o.anyMethod || other.anyMethod
	o.outOfSight = o.outOfSight || other.outOfSight
	for _, u := range other.urls {
		if !slices.Contains(o.urls, u) {
			o.urls = append(o.urls, u)
		}
	}
	for _, m := range other.methods {
		if !slices.Contains(o.methods, m) {
			o.methods = append(o.methods, m)
		}
	}
}

// isPubOptionType reports whether e is pub.Option, a slice of it, or a variadic parameter of it.
func isPubOptionType(e ast.Expr, pubAlias string) bool {
	switch t := e.(type) {
	case *ast.ArrayType:
		return isPubOptionType(t.Elt, pubAlias)
	case *ast.Ellipsis:
		return isPubOptionType(t.Elt, pubAlias)
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		return ok && id.Name == pubAlias && t.Sel.Name == "Option"
	}
	return false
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
		api, err := loadAPIPackage(apiPath, listDir, resolver)
		if err != nil {
			return nil, err
		}
		if api == nil {
			continue
		}
		defs, hostname := api.defs, api.hostname
		helpers, err := buildClientHelperMap(api.dir, defs)
		if err != nil {
			return nil, err
		}
		for _, c := range pathCalls {
			if _, ok := helpers[c.method]; !ok {
				return nil, fmt.Errorf("%s: the client of %s has no method %s: regenerate it with genservice", c.pos, apiPath, c.method)
			}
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
		return nil, err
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
			return nil, err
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
				helpers[methodName] = nil // Calls no endpoint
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
