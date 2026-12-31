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

package bundle

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/grant"
)

// pubOptions is what a list of pub options can set the URL and the method of a request to.
type pubOptions struct {
	urls       []string // the literal URLs
	anyURL     bool     // a URL that is not a literal
	methods    []string // the literal methods
	anyMethod  bool     // a method that is not a literal
	outOfSight bool     // options that the function does not show, which can set anything
	grants     []string // the endpoints that pub.Grant and pub.GrantURL declare where they apply to every request
	anyGrant   bool     // a grant with an endpoint that is not a literal
	mayGrant   bool     // a grant that may not apply to every request, such as one added to the options in a branch
}

// add adds an expression that holds an option, or options to spread.
func (o *pubOptions) add(a *analyzer, info *types.Info, vars map[*types.Var]*pubOptions, e ast.Expr) {
	e = ast.Unparen(e)
	switch x := e.(type) {
	case *ast.Ident:
		if x.Name == "nil" {
			return
		}
		v, ok := info.Uses[x].(*types.Var)
		if ok && vars[v] != nil {
			o.merge(vars[v])
			return
		}
	case *ast.CompositeLit:
		if isPubOptions(info.TypeOf(x)) {
			for _, elt := range x.Elts {
				o.add(a, info, vars, elt)
			}
			return
		}
	case *ast.CallExpr:
		if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok {
			if b, ok := info.Uses[id].(*types.Builtin); ok && b.Name() == "append" {
				for _, arg := range x.Args {
					o.add(a, info, vars, arg)
				}
				return
			}
		}
		fn := callee(info, x)
		if fn == nil || pkgPath(fn) != pubPkg {
			break
		}
		arg := func(i int) (string, bool) {
			if i >= len(x.Args) {
				return "", false
			}
			return a.stringOf(info, x.Args[i])
		}
		switch fn.Name() {
		case "Method":
			s, ok := arg(0)
			o.setMethod(s, ok)
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
			o.setMethod(fn.Name(), true)
			s, ok := arg(0)
			o.setURL(s, ok)
		case "URL":
			s, ok := arg(0)
			o.setURL(s, ok)
		case "RelativeURL":
			o.anyURL = true
		case "Options":
			for _, opt := range x.Args {
				o.add(a, info, vars, opt)
			}
		case "Grant", "GrantURL":
			// Each grant must admit the request, so one whose endpoints are all literals is enough to grant them
			var endpoints []string
			isLiteral := !x.Ellipsis.IsValid()
			for i, endpoint := range x.Args {
				var s string
				var ok bool
				if fn.Name() == "Grant" {
					var api *apiPackage
					var d Def
					api, d, ok = a.defOf(info, endpoint)
					if ok {
						s = methodURL(api, d)
					}
				} else {
					s, ok = arg(i)
				}
				isLiteral = isLiteral && ok
				endpoints = append(endpoints, s)
			}
			if isLiteral {
				o.grants = append(o.grants, endpoints...)
			} else {
				o.anyGrant = true
			}
		}
		return
	}
	o.outOfSight = true
}

// setURL adds a URL, if it is a literal.
func (o *pubOptions) setURL(s string, ok bool) {
	_, _, _, isURL := parseURL(s)
	if ok && isURL {
		o.urls = append(o.urls, s)
	} else {
		o.anyURL = true
	}
}

// setMethod adds a method, if it is a literal.
func (o *pubOptions) setMethod(s string, ok bool) {
	if ok && s != "" {
		o.methods = append(o.methods, strings.ToUpper(s))
	} else {
		o.anyMethod = true
	}
}

// merge adds what another list of options can set.
func (o *pubOptions) merge(other *pubOptions) {
	o.anyURL = o.anyURL || other.anyURL
	o.anyMethod = o.anyMethod || other.anyMethod
	o.outOfSight = o.outOfSight || other.outOfSight
	o.anyGrant = o.anyGrant || other.anyGrant
	o.mayGrant = o.mayGrant || other.mayGrant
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
	for _, g := range other.grants {
		if !slices.Contains(o.grants, g) {
			o.grants = append(o.grants, g)
		}
	}
}

// calls returns the calls that a request with the options can make, and a warning if they are broader than what it
// makes. The endpoints that it grants are what it makes, since the request is refused unless it goes to one of them.
// Otherwise it makes each literal URL with each literal method, and any URL, or any method, of what is not a literal.
func (o *pubOptions) calls(pos string, name string) (calls []Call, warning string) {
	if len(o.grants) > 0 {
		var malformed []string
		for _, g := range o.grants {
			c, err := parseMethodURL(g)
			if err != nil {
				malformed = append(malformed, err.Error())
				continue
			}
			c.Pos = pos
			calls = append(calls, c)
		}
		if len(malformed) > 0 {
			// The run time refuses the request as well
			warning = at(pos, "the %s always fails, because %s", name, strings.Join(malformed, ", "))
		}
		return calls, warning
	}
	reason := ""
	isInSight := !o.outOfSight && !o.anyURL && len(o.urls) > 0
	switch {
	case isInSight:
		// A grant is not needed
	case o.anyGrant:
		reason = "a grant of the %s is not a literal method and URL"
	case o.mayGrant:
		reason = "a grant of the %s may not apply to every request that it makes, such as one added to its options in a branch"
	case o.outOfSight:
		reason = "the options of the %s are out of sight"
	case o.anyURL || len(o.urls) == 0:
		reason = "the URL of the %s is not a literal"
	}
	if reason != "" {
		methods := []string{"ANY"}
		if !o.outOfSight && !o.anyMethod && len(o.methods) > 0 && !o.anyGrant && !o.mayGrant {
			methods = o.methods
		}
		for _, m := range methods {
			calls = append(calls, Call{Kind: Publish, Host: "*", Method: m, Route: "*", Pos: pos})
		}
		warning = at(pos, "granting a request to any URL, except on the trust root port, because %s; "+adviceGrant, fmt.Sprintf(reason, name))
		return calls, warning
	}
	methods := o.methods
	switch {
	case o.anyMethod:
		methods = []string{"ANY"}
		warning = at(pos, "granting any method of the URL, because the method of the %s is not a literal; "+adviceGrant, name)
	case len(methods) == 0:
		methods = []string{"POST"} // The default
	}
	for _, u := range o.urls {
		host, port, path, _ := parseURL(u)
		for _, m := range methods {
			calls = append(calls, Call{Kind: Publish, Host: host, Method: m, Route: ":" + port + path, Pos: pos})
		}
	}
	return calls, warning
}

// optionVars returns what each variable of pub options of a function holds. Its options are in sight only in a few
// forms that no other code can change: declared with a literal of options, or with none, added to by an append that is
// assigned back to it, and spread into a request or into pub.Options, directly or through append. A grant in the literal
// applies to every request with the options, and one that an append adds may not. Any other use puts the options out of
// sight, and so do a parameter, a receiver, and a variable declared in another way, such as by a type switch.
func (a *analyzer) optionVars(info *types.Info, d *ast.FuncDecl, body ast.Node) map[*types.Var]*pubOptions {
	optionVar := func(obj types.Object) *types.Var {
		v, ok := obj.(*types.Var)
		if ok && isPubOptions(v.Type()) {
			return v
		}
		return nil
	}
	mentionsOptions := func(nodes ...ast.Expr) bool {
		found := false
		for _, n := range nodes {
			ast.Inspect(n, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				found = found || ok && optionVar(info.Uses[id]) != nil
				return !found
			})
		}
		return found
	}
	read := func(exprs ...ast.Expr) *pubOptions {
		o := &pubOptions{}
		for _, e := range exprs {
			o.add(a, info, nil, e)
		}
		return o
	}
	declared := map[*types.Var]*pubOptions{}
	appended := map[*types.Var]*pubOptions{}
	outOfSight := map[*types.Var]bool{}
	params := func(fields *ast.FieldList) {
		if fields == nil {
			return
		}
		for _, field := range fields.List {
			for _, name := range field.Names {
				if v := optionVar(info.Defs[name]); v != nil {
					outOfSight[v] = true
				}
			}
		}
	}
	if d != nil {
		params(d.Recv)
		params(d.Type.Params)
		if d.Type.Results != nil {
			for _, field := range d.Type.Results.List {
				for _, name := range field.Names {
					if v := optionVar(info.Defs[name]); v != nil {
						declared[v] = &pubOptions{} // A named result starts with no options
					}
				}
			}
		}
	}
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.FuncLit:
			params(x.Type.Params)
		case *ast.Ident:
			if v := optionVar(info.Defs[x]); v != nil {
				value, ok := declaredValue(stack)
				switch {
				case ok && value == nil:
					declared[v] = &pubOptions{}
				case ok && isPubOptions(info.TypeOf(value)) && isLiteral(value) && !mentionsOptions(value):
					declared[v] = read(value)
				default:
					outOfSight[v] = true
				}
			} else if v := optionVar(info.Uses[x]); v != nil {
				elems, isAppend := appendedTo(info, stack, v)
				switch {
				case isAppend && mentionsOptions(elems...):
					outOfSight[v] = true
				case isAppend:
					if appended[v] == nil {
						appended[v] = &pubOptions{}
					}
					appended[v].merge(read(elems...))
				case isAppendedArg(info, stack, v) || isSpreadIntoRequest(info, stack):
				default:
					outOfSight[v] = true
				}
			}
		}
		return true
	})
	vars := map[*types.Var]*pubOptions{}
	for v := range outOfSight {
		vars[v] = &pubOptions{outOfSight: true}
	}
	for v, o := range declared {
		if !outOfSight[v] {
			vars[v] = o
		}
	}
	for v, o := range appended {
		if outOfSight[v] {
			continue
		}
		if vars[v] == nil {
			vars[v] = &pubOptions{outOfSight: true}
		}
		vars[v].mayGrant = vars[v].mayGrant || len(o.grants) > 0
		o.grants = nil
		vars[v].merge(o)
	}
	return vars
}

// parentOf returns the parent of the node on top of the stack, past parentheses, and the node that is its child.
func parentOf(stack []ast.Node) (parent ast.Node, child ast.Node) {
	child = stack[len(stack)-1]
	for i := len(stack) - 2; i >= 0; i-- {
		if _, ok := stack[i].(*ast.ParenExpr); !ok {
			return stack[i], child
		}
		child = stack[i]
	}
	return nil, child
}

// declaredValue returns the value that the declaration of the identifier on top of the stack gives it, nil if none, or
// not ok if it is declared in another form, such as with several values from a call, or by a range.
func declaredValue(stack []ast.Node) (value ast.Expr, ok bool) {
	parent, child := parentOf(stack)
	switch decl := parent.(type) {
	case *ast.ValueSpec:
		i := slices.Index(decl.Names, child.(*ast.Ident))
		if len(decl.Values) == 0 {
			return nil, true
		}
		if len(decl.Values) == len(decl.Names) {
			return decl.Values[i], true
		}
	case *ast.AssignStmt:
		i := slices.Index(decl.Lhs, child.(ast.Expr))
		if decl.Tok == token.DEFINE && i >= 0 && len(decl.Lhs) == len(decl.Rhs) {
			return decl.Rhs[i], true
		}
	}
	return nil, false
}

// isLiteral reports whether an expression is a composite literal.
func isLiteral(e ast.Expr) bool {
	_, ok := ast.Unparen(e).(*ast.CompositeLit)
	return ok
}

// appendedTo returns the options that an assignment such as v = append(v, options...) adds to the variable, if the
// identifier on top of the stack is its left side.
func appendedTo(info *types.Info, stack []ast.Node, v *types.Var) (elems []ast.Expr, ok bool) {
	parent, child := parentOf(stack)
	assign, isAssign := parent.(*ast.AssignStmt)
	if !isAssign || assign.Tok != token.ASSIGN || len(assign.Lhs) != len(assign.Rhs) {
		return nil, false
	}
	i := slices.Index(assign.Lhs, child.(ast.Expr))
	if i < 0 {
		return nil, false
	}
	call, isCall := ast.Unparen(assign.Rhs[i]).(*ast.CallExpr)
	if !isCall || !isBuiltin(info, call, "append") || len(call.Args) == 0 || !isVar(info, call.Args[0], v) {
		return nil, false
	}
	return call.Args[1:], true
}

// isAppendedArg reports whether the identifier on top of the stack is the first argument of an append that is assigned
// back to it.
func isAppendedArg(info *types.Info, stack []ast.Node, v *types.Var) bool {
	parent, child := parentOf(stack)
	call, ok := parent.(*ast.CallExpr)
	if !ok || !isBuiltin(info, call, "append") || len(call.Args) == 0 || call.Args[0] != child {
		return false
	}
	grandparent, _ := parentOf(stack[:slices.Index(stack, parent)+1])
	assign, ok := grandparent.(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != len(assign.Rhs) {
		return false
	}
	i := slices.Index(assign.Rhs, ast.Expr(call))
	return i >= 0 && isVar(info, assign.Lhs[i], v)
}

// isSpreadIntoRequest reports whether the identifier on top of the stack is spread into a request, or into pub.Options,
// directly or as an argument of append calls that are.
func isSpreadIntoRequest(info *types.Info, stack []ast.Node) bool {
	for {
		parent, child := parentOf(stack)
		call, ok := parent.(*ast.CallExpr)
		if !ok || !slices.Contains(call.Args, child.(ast.Expr)) {
			return false
		}
		if isBuiltin(info, call, "append") {
			stack = stack[:slices.Index(stack, parent)+1]
			continue
		}
		if !call.Ellipsis.IsValid() || call.Args[len(call.Args)-1] != child {
			return false
		}
		fn := callee(info, call)
		return fn != nil && (requestMethod(fn) != "" || pkgPath(fn) == pubPkg && fn.Name() == "Options")
	}
}

// isBuiltin reports whether a call is of the builtin function of a name.
func isBuiltin(info *types.Info, call *ast.CallExpr, name string) bool {
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok {
		return false
	}
	b, ok := info.Uses[id].(*types.Builtin)
	return ok && b.Name() == name
}

// isPubOptions reports whether a type is pub.Option, or a slice of it.
func isPubOptions(t types.Type) bool {
	if t == nil {
		return false
	}
	if slice, ok := types.Unalias(t).Underlying().(*types.Slice); ok {
		t = slice.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == pubPkg && named.Obj().Name() == "Option"
}

// parseURL returns the hostname, the port and the path of a URL of the bus.
func parseURL(s string) (host string, port string, path string, ok bool) {
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
		return "", "", "", false
	}
	u, err := httpx.ParseURL(s)
	if err != nil {
		return "", "", "", false
	}
	path = u.Path
	if path == "" {
		path = "/"
	}
	return strings.ToLower(u.Hostname()), httpx.EffectivePort(u), path, true
}

// parseMethodURL returns the call to an endpoint that pub.GrantURL declares by its method and URL, as the run time parses
// it.
func parseMethodURL(s string) (Call, error) {
	e, err := grant.Parse(s)
	if err != nil {
		return Call{}, err
	}
	return Call{Kind: Publish, Host: e.Host, Method: e.Method, Route: ":" + e.Port + e.Path}, nil
}
