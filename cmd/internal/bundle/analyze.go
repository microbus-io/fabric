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
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/microbus-io/fabric/httpx"
)

const (
	connectorPkg = frameworkModule + "/connector"
	servicePkg   = frameworkModule + "/service"
	pubPkg       = frameworkModule + "/pub"
	subPkg       = frameworkModule + "/sub"
)

// recvHost stands for the ForHost of the client that a method of the client is called on.
const recvHost = "\x00recv"

// analyzer finds what the microservices of an application call.
type analyzer struct {
	fset       *token.FileSet
	moduleDir  string
	modulePath string
	mainPath   string // the import path of the main package
	byPath     map[string]*goPackage
	apis       map[string]*apiPackage
	roots      map[string]*Service // by the import path of the package of the microservice
	owners     map[string]*Service // the microservice whose code a package is, by import path
	pkgs       []*checkedPackage
	fileNames  map[string]string

	checked      map[string]bool // the import paths of the packages whose types are checked
	created      map[*Service]bool
	serviceUses  []serviceUse
	executors    []valueUse                    // the uses of the Executor of an *api package, which is for tests
	pending      []*action                     // what the code does with a microservice that it shows, or with none
	summaries    map[string]map[string]*action // what a function does with what it is given, by its key
	sites        []*site
	kept         []*keptClient
	looseForHost bool                  // whether the code sets the host of a client that it does not create there
	funcs        map[string]declared   // the functions that the code declares, by key
	valueUses    map[string][]valueUse // the uses of a function other than calls, by key
	inApp        map[string]bool
	reach        map[string]bool          // the functions that the application can run, by key
	grants       map[string]map[Call]bool // by hostname
	warnings     map[string]bool
}

// serviceUse is a use of the NewService of a microservice.
type serviceUse struct {
	svc    *Service
	holder string // the key of the function that uses it, or empty
}

// declared is a function that the code declares, and its package.
type declared struct {
	fn  *types.Func
	pkg *checkedPackage
}

// valueUse is a use of a function other than a call.
type valueUse struct {
	pos    string
	holder string // the key of the function that uses it, or empty
}

// sourceKind tells what a call is made with.
type sourceKind int

const (
	unknown sourceKind = iota // what the code does not show
	known                     // a microservice
	param                     // a parameter of the function
	recv                      // the microservice of the client that the method is called on
)

// source is what a call is made with.
type source struct {
	kind  sourceKind
	host  string
	param int
}

// action is a call that the code makes with a microservice. One without a kind grants nothing, and only warns.
type action struct {
	call     Call
	src      source
	viaParam bool   // made with what a function is given
	warning  string // to warn of when it is granted
	fn       string // the key of the function that makes it, or empty
}

func (x *action) key() string {
	return fmt.Sprintf("%v|%v|%v|%s|%s", x.call, x.src, x.viaParam, x.warning, x.fn)
}

// site is a call of a function, which makes the calls of the function with what it is given.
type site struct {
	fc      *funcCtx
	callee  string
	args    []ast.Expr
	pos     string
	recv    *source // for a method of a client: the microservice that the client is made with
	forHost string  // for a method of a client: the ForHost of the client
	api     string  // for a method of a client: the import path of the *api package of the client
	done    map[string]bool
}

// keptClient is a client that is not called in the expression that creates it.
type keptClient struct {
	fc      *funcCtx
	api     *apiPackage
	ctor    string
	src     source
	forHost string // the ForHost that it is created with: empty if none, or * if it is not a literal
	pos     string
}

// funcCtx is a function of the code.
type funcCtx struct {
	pkg     *checkedPackage
	key     string                     // of the declared function, or empty
	params  map[*types.Var]int         // its parameters by position, other than those that it sets
	recv    *types.Var                 // its receiver, if it is a method of a client of an *api package
	optVars map[*types.Var]*pubOptions // what its variables of pub options can hold
}

// analyze walks the code of the packages whose types are checked.
func (a *analyzer) analyze() {
	a.checked = map[string]bool{}
	for _, cp := range a.pkgs {
		a.checked[cp.path] = true
	}
	for _, cp := range a.pkgs {
		for _, f := range cp.files {
			name := filepath.Base(a.fset.File(f.Pos()).Name())
			isGenerated := cp.api != nil && name == "client.go" || cp.owner != nil && name == "mock.go"
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					fn, _ := cp.info.Defs[d.Name].(*types.Func)
					if fn != nil {
						a.funcs[funcKey(fn)] = declared{fn: fn, pkg: cp}
					}
					if d.Body != nil && !isGenerated {
						a.walk(a.funcCtx(cp, d, fn), d.Body)
					}
				case *ast.GenDecl:
					if !isGenerated {
						a.walk(&funcCtx{pkg: cp, optVars: a.optionVars(cp.info, nil, d)}, d)
					}
				}
			}
		}
	}
	a.expandKept()
}

// funcCtx returns the context of a function that the code declares.
func (a *analyzer) funcCtx(cp *checkedPackage, d *ast.FuncDecl, fn *types.Func) *funcCtx {
	fc := &funcCtx{pkg: cp, params: map[*types.Var]int{}}
	if fn != nil {
		fc.key = funcKey(fn)
	}
	i := 0
	for _, field := range d.Type.Params.List {
		if len(field.Names) == 0 {
			i++
		}
		for _, name := range field.Names {
			v, ok := cp.info.Defs[name].(*types.Var)
			if ok {
				fc.params[v] = i
			}
			i++
		}
	}
	// A parameter that the function sets is no longer what it was given
	unparam := func(e ast.Expr) {
		id, ok := ast.Unparen(e).(*ast.Ident)
		if !ok {
			return
		}
		for _, obj := range []types.Object{cp.info.Uses[id], cp.info.Defs[id]} {
			if v, ok := obj.(*types.Var); ok {
				delete(fc.params, v)
			}
		}
	}
	ast.Inspect(d.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				unparam(lhs)
			}
		case *ast.IncDecStmt:
			unparam(x.X)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				unparam(x.X)
			}
		case *ast.RangeStmt:
			if x.Key != nil {
				unparam(x.Key)
			}
			if x.Value != nil {
				unparam(x.Value)
			}
		}
		return true
	})
	if cp.api != nil && d.Recv != nil && len(d.Recv.List) == 1 && len(d.Recv.List[0].Names) == 1 {
		v, ok := cp.info.Defs[d.Recv.List[0].Names[0]].(*types.Var)
		if ok && a.clientType(v.Type()) != "" {
			fc.recv = v
		}
	}
	fc.optVars = a.optionVars(cp.info, d, d.Body)
	return fc
}

// walk finds the calls in the code of a function.
func (a *analyzer) walk(fc *funcCtx, root ast.Node) {
	var stack []ast.Node
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.CallExpr:
			a.call(fc, x, stack)
		case *ast.Ident:
			a.ident(fc, x, stack)
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				if len(x.Lhs) == len(x.Rhs) {
					a.storeUnread(fc, storedIn(fc.pkg.info, lhs), x.Rhs[i], fc.pkg.info.TypeOf(x.Rhs[i]))
				} else if results, ok := fc.pkg.info.TypeOf(x.Rhs[0]).(*types.Tuple); ok && i < results.Len() {
					a.storeUnread(fc, storedIn(fc.pkg.info, lhs), x.Rhs[0], results.At(i).Type())
				}
			}
		case *ast.SendStmt:
			a.storeUnread(fc, storedIn(fc.pkg.info, x.Chan), x.Value, fc.pkg.info.TypeOf(x.Value))
		case *ast.CompositeLit:
			a.literalUnread(fc, x)
		}
		return true
	})
}

// isUnread reports whether a package is outside the code that is read: not checked, nor the standard library or the
// framework.
func (a *analyzer) isUnread(pkg *types.Package) bool {
	if pkg == nil {
		return false
	}
	p := a.byPath[pkg.Path()]
	return !a.checked[pkg.Path()] && p != nil && !p.Standard && !strings.HasPrefix(pkg.Path(), frameworkModule+"/")
}

// storedIn returns the variable or the field that an expression on the left side of an assignment stores a value in,
// possibly as an element of it, or nil.
func storedIn(info *types.Info, e ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.IndexExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.SelectorExpr:
			v, _ := info.Uses[x.Sel].(*types.Var)
			return v
		case *ast.Ident:
			v, _ := info.Uses[x].(*types.Var)
			return v
		default:
			return nil
		}
	}
}

// storeUnread warns of a microservice, of a type, that the code stores in a variable or a field of a package that is not
// read, which can make requests with it.
func (a *analyzer) storeUnread(fc *funcCtx, v *types.Var, value ast.Expr, valueType types.Type) {
	if v == nil || !a.isUnread(v.Pkg()) {
		return
	}
	if a.carriesBus(valueType) && canRequest(v.Type()) {
		a.warn(at(a.pos(value), "the requests that %s.%s makes with the microservice that it holds get no grant, because its package is not read; "+adviceProject, v.Pkg().Name(), v.Name()))
	}
}

// literalUnread warns of a microservice that the code puts in a struct of a package that is not read.
func (a *analyzer) literalUnread(fc *funcCtx, lit *ast.CompositeLit) {
	t := fc.pkg.info.TypeOf(lit)
	if t == nil {
		return
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	for i, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			key, ok := kv.Key.(*ast.Ident)
			if ok {
				field, _ := fc.pkg.info.Uses[key].(*types.Var)
				a.storeUnread(fc, field, kv.Value, fc.pkg.info.TypeOf(kv.Value))
			}
		} else if i < st.NumFields() {
			a.storeUnread(fc, st.Field(i), elt, fc.pkg.info.TypeOf(elt))
		}
	}
}

// call handles a call of a function.
func (a *analyzer) call(fc *funcCtx, call *ast.CallExpr, stack []ast.Node) {
	if fn := methodExpr(fc.pkg.info, call); fn != nil {
		// T.M(x, args...) calls the method M of x with args
		if requestMethod(fn) != "" || isSubscribeMethod(fn) || a.clientType(fn.Type().(*types.Signature).Recv().Type()) != "" {
			a.warn(at(a.pos(call), "the requests of this %s cannot be read, because it is called as a method expression; call it on its receiver", fn.Name()))
			return
		}
		if len(call.Args) > 0 {
			a.sites = append(a.sites, &site{fc: fc, callee: funcKey(fn), args: call.Args[1:], pos: a.pos(call)})
			a.unread(fc, call, call.Args[1:], fn)
		}
		return
	}
	fn := callee(fc.pkg.info, call)
	if fn == nil {
		return
	}
	sig := fn.Type().(*types.Signature)
	path := pkgPath(fn)
	switch {
	case sig.Recv() == nil && a.apis[path] != nil && isConstructor(fn.Name()):
		a.chain(fc, call, stack, a.apis[path], fn.Name())
	case sig.Recv() == nil && a.apis[path] != nil && fn.Name() == "NewExecutor":
		a.executors = append(a.executors, valueUse{pos: a.pos(call), holder: fc.key})
	case sig.Recv() != nil && a.clientType(sig.Recv().Type()) != "":
		a.clientMethod(fc, call, fn)
	case requestMethod(fn) != "":
		a.request(fc, call, fn)
	case isSubscribeMethod(fn):
		a.subscribe(fc, call)
	case sig.Recv() != nil && fn.Name() == "SetHostname" && (path == connectorPkg || path == servicePkg):
		a.warn(at(a.pos(call), "the credentials of a microservice are signed for the hostname of its definition.go, so one whose hostname this sets gets none"))
	case sig.Recv() == nil && path == connectorPkg && fn.Name() == "New":
		if fc.pkg.owner == nil {
			a.warn(at(a.pos(call), "no credentials for this microservice, because it is made with connector.New and has no package of its own; it can connect only with a shared nats.creds"))
		}
	default:
		a.sites = append(a.sites, &site{fc: fc, callee: funcKey(fn), args: call.Args, pos: a.pos(call)})
		a.unread(fc, call, call.Args, fn)
	}
}

// unread warns of a microservice that the code gives to a function of a package that is not read, as one that can make
// requests: such as a library that takes an interface with the connector's GET, which it need not import Microbus for.
func (a *analyzer) unread(fc *funcCtx, call *ast.CallExpr, args []ast.Expr, fn *types.Func) {
	if !a.isUnread(fn.Pkg()) {
		return
	}
	sig := fn.Type().(*types.Signature)
	for i, arg := range args {
		var paramType types.Type
		params := sig.Params()
		switch {
		case sig.Variadic() && i >= params.Len()-1 && !call.Ellipsis.IsValid():
			paramType = params.At(params.Len() - 1).Type().(*types.Slice).Elem()
		case i < params.Len():
			paramType = params.At(i).Type()
		default:
			continue
		}
		if a.carriesBus(fc.pkg.info.TypeOf(arg)) && canRequest(paramType) {
			a.warn(at(a.pos(call), "the requests that %s.%s makes with the microservice that it is given get no grant, because its package is not read; "+adviceProject, fn.Pkg().Name(), fn.Name()))
			return
		}
	}
}

// heldTypes returns a type and those of the values that one of it leads to: the elements of a list, a map or a channel,
// what a pointer points to, and the results of a function.
func heldTypes(t types.Type) (held []types.Type) {
	var find func(t types.Type, depth int)
	find = func(t types.Type, depth int) {
		if t == nil || depth > 4 {
			return
		}
		held = append(held, t)
		switch x := types.Unalias(t).Underlying().(type) {
		case *types.Pointer:
			find(x.Elem(), depth+1)
		case *types.Slice:
			find(x.Elem(), depth+1)
		case *types.Array:
			find(x.Elem(), depth+1)
		case *types.Map:
			find(x.Elem(), depth+1)
		case *types.Chan:
			find(x.Elem(), depth+1)
		case *types.Signature:
			for i := range x.Results().Len() {
				find(x.Results().At(i).Type(), depth+1)
			}
		}
	}
	find(t, 0)
	return held
}

// carriesBus reports whether a value of a type is a microservice, or what makes requests of one, or holds or returns one.
func (a *analyzer) carriesBus(t types.Type) bool {
	return slices.ContainsFunc(heldTypes(t), makesRequests)
}

// makesRequests reports whether a type has a method that makes a request.
func makesRequests(t types.Type) bool {
	for _, typ := range []types.Type{t, types.NewPointer(t)} {
		methods := types.NewMethodSet(typ)
		for i := range methods.Len() {
			fn, ok := methods.At(i).Obj().(*types.Func)
			if ok && requestMethod(fn) != "" {
				return true
			}
		}
	}
	return false
}

// canRequest reports whether what is given or stored as a type can make requests: an interface or a type parameter with a
// method that makes a request, or what holds or returns one.
func canRequest(t types.Type) bool {
	return slices.ContainsFunc(heldTypes(t), isRequester)
}

// isRequester reports whether a type is an interface or a type parameter with a method that makes a request.
func isRequester(t types.Type) bool {
	t = types.Unalias(t)
	if tp, ok := t.(*types.TypeParam); ok {
		t = tp.Constraint()
	}
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for i := range iface.NumMethods() {
		if requestMethod(iface.Method(i)) != "" {
			return true
		}
	}
	return false
}

// ident handles the use of a function: as the constructor of a microservice, or as a value. In a method of a client, it
// handles a use of the receiver that the calls of the method cannot be followed through.
func (a *analyzer) ident(fc *funcCtx, id *ast.Ident, stack []ast.Node) {
	if fc.recv != nil && fc.pkg.info.Uses[id] == fc.recv && !isReceiverCall(fc.pkg.info, stack) {
		pos := a.pos(id)
		a.act(fc, &action{
			src:     source{kind: recv},
			call:    Call{Pos: pos},
			warning: at(pos, "the calls that this client makes may be refused, because it is used other than to call its methods; "+adviceReceiver),
		})
		return
	}
	fn, ok := fc.pkg.info.Uses[id].(*types.Func)
	if !ok {
		return
	}
	fn = fn.Origin()
	sig := fn.Type().(*types.Signature)
	if fn.Name() == "NewService" && sig.Recv() == nil && a.roots[pkgPath(fn)] != nil {
		a.serviceUses = append(a.serviceUses, serviceUse{svc: a.roots[pkgPath(fn)], holder: fc.key})
	}
	if isCalled(stack) {
		return
	}
	if sig.Recv() != nil && a.clientType(sig.Recv().Type()) != "" {
		sel, ok := nodeAt(stack, len(stack)-2).(*ast.SelectorExpr)
		if fn.Name() == "ForHost" && ok && !a.isChain(fc.pkg.info, sel.X) {
			a.looseForHost = true // The method value sets the host of a client that is not created here
		}
		return
	}
	if requestMethod(fn) != "" || isSubscribeMethod(fn) {
		a.warn(at(a.pos(id), "the requests of this %s cannot be read, because it is used as a value; call it", fn.Name()))
		return
	}
	if sig.Recv() == nil && a.apis[pkgPath(fn)] != nil && isConstructor(fn.Name()) {
		a.warn(at(a.pos(id), "the calls of this %s cannot be read, because it is used as a value; call it where the client is called", fn.Name()))
		return
	}
	a.valueUses[funcKey(fn)] = append(a.valueUses[funcKey(fn)], valueUse{pos: a.pos(id), holder: fc.key})
}

// chain handles the creation of a client, a trigger, a hook or a subgraph, such as xapi.NewClient(svc).ForHost(h).Load(ctx).
func (a *analyzer) chain(fc *funcCtx, call *ast.CallExpr, stack []ast.Node, api *apiPackage, ctor string) {
	var src source
	switch {
	case ctor == "NewSubgraph":
		if fc.pkg.owner == nil {
			return // Only for the topology, since the foreman calls the subgraph
		}
		src = source{kind: known, host: fc.pkg.owner.Hostname}
	case len(call.Args) == 1:
		src = a.srcOf(fc, call.Args[0])
	default:
		return
	}
	kind := Publish
	switch ctor {
	case "NewHook":
		kind = Hook
	case "NewSubgraph":
		kind = Subgraph
	}
	forHost := ""
	i := len(stack) - 1
	for {
		j := up(stack, i)
		sel, ok := nodeAt(stack, j).(*ast.SelectorExpr)
		if !ok {
			a.kept = append(a.kept, &keptClient{fc: fc, api: api, ctor: ctor, src: src, forHost: forHost, pos: a.pos(call)})
			return
		}
		k := up(stack, j)
		outer, called := nodeAt(stack, k).(*ast.CallExpr)
		called = called && ast.Unparen(outer.Fun) == sel
		switch sel.Sel.Name {
		case "ForHost", "WithOptions":
			if !called {
				if sel.Sel.Name == "ForHost" {
					forHost = "*" // Whatever the method value is called with
				}
				a.kept = append(a.kept, &keptClient{fc: fc, api: api, ctor: ctor, src: src, forHost: forHost, pos: a.pos(call)})
				return
			}
			if sel.Sel.Name == "ForHost" && len(outer.Args) == 1 {
				forHost = a.hostOf(fc, outer.Args[0])
			}
			i = k
			continue
		}
		pos := a.pos(sel.Sel)
		d, isDef := api.defs[sel.Sel.Name]
		if isDef {
			a.act(fc, &action{
				src: src,
				call: Call{
					Kind:    kind,
					Host:    api.hostname,
					ForHost: forHost,
					Method:  d.Method,
					Route:   d.Route,
					API:     api.path,
					Pos:     pos,
				},
			})
			return
		}
		// A method of the client that is written by hand
		fn, _ := fc.pkg.info.Uses[sel.Sel].(*types.Func)
		if fn == nil || kind == Subgraph {
			return
		}
		var args []ast.Expr
		if called {
			args = outer.Args
		}
		a.sites = append(a.sites, &site{fc: fc, callee: funcKey(fn.Origin()), args: args, pos: pos, recv: &src, forHost: forHost, api: api.path})
		results := fn.Type().(*types.Signature).Results()
		for i := range results.Len() {
			if a.clientType(results.At(i).Type()) != "" {
				// The client that it returns is kept, as one that is not called where it is created, and the method can
				// have set its host
				a.kept = append(a.kept, &keptClient{fc: fc, api: api, ctor: ctor, src: src, forHost: "*", pos: pos})
				break
			}
		}
		return
	}
}

// clientMethod handles a call of a method of a client in a method of the client that is written by hand, such as
// _c.Run(ctx) in _c.RunAndParse.
func (a *analyzer) clientMethod(fc *funcCtx, call *ast.CallExpr, fn *types.Func) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	info := fc.pkg.info
	forHost, onRecv := a.recvChain(fc, sel.X)
	if !onRecv {
		if a.isChain(info, sel.X) {
			return // Handled where the client is created
		}
		if fn.Name() == "ForHost" {
			a.looseForHost = true
		}
		api := a.apis[pkgPath(fn)]
		_, isDef := api.defs[fn.Name()]
		switch {
		case fn.Name() == "ForHost" || fn.Name() == "WithOptions":
		case !isDef:
			// A method written by hand, of a client whose microservice the code does not show here
			a.sites = append(a.sites, &site{fc: fc, callee: funcKey(fn.Origin()), args: call.Args, pos: a.pos(sel.Sel), recv: &source{}, forHost: "*"})
		case fc.recv != nil:
			// In a method of a client, a client that is not its receiver, such as one kept in a variable, is made with the
			// microservice of the receiver, which the code does not show here. The warning is given where the method is called.
			pos := a.pos(sel.Sel)
			a.act(fc, &action{
				src:     source{kind: recv},
				call:    Call{Pos: pos},
				warning: at(pos, "this call of %s may be refused, because the code does not show the client that it is made on; "+adviceReceiver, fn.Name()),
			})
		}
		return
	}
	api := a.apis[pkgPath(fn)]
	pos := a.pos(sel.Sel)
	recvSrc := source{kind: recv}
	if d, ok := api.defs[fn.Name()]; ok {
		kind := Publish
		if a.clientType(fn.Type().(*types.Signature).Recv().Type()) == "Hook" {
			kind = Hook
		}
		a.act(fc, &action{
			src: recvSrc,
			call: Call{
				Kind:    kind,
				Host:    api.hostname,
				ForHost: forHost,
				Method:  d.Method,
				Route:   d.Route,
				API:     api.path,
				Pos:     pos,
			},
		})
		return
	}
	if fn.Name() == "ForHost" || fn.Name() == "WithOptions" {
		return // Handled with the method that the chain calls
	}
	a.sites = append(a.sites, &site{fc: fc, callee: funcKey(fn.Origin()), args: call.Args, pos: pos, recv: &recvSrc, forHost: forHost, api: api.path})
}

// recvChain reports whether an expression is the client that a method of the client is called on, possibly with
// ForHost and WithOptions, and the ForHost that it has.
func (a *analyzer) recvChain(fc *funcCtx, e ast.Expr) (forHost string, ok bool) {
	info := fc.pkg.info
	if fc.recv == nil {
		return "", false
	}
	if isVar(info, e, fc.recv) {
		return recvHost, true
	}
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return "", false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	fn := callee(info, call)
	if !ok || fn == nil || fn.Type().(*types.Signature).Recv() == nil || a.clientType(fn.Type().(*types.Signature).Recv().Type()) == "" {
		return "", false
	}
	switch fn.Name() {
	case "WithOptions":
		return a.recvChain(fc, sel.X)
	case "ForHost":
		_, ok := a.recvChain(fc, sel.X)
		if !ok || len(call.Args) != 1 {
			return "", false
		}
		return a.hostOf(fc, call.Args[0]), true
	}
	return "", false
}

// isChain reports whether an expression creates a client, possibly with ForHost and WithOptions.
func (a *analyzer) isChain(info *types.Info, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := callee(info, call)
	if fn == nil {
		return false
	}
	if a.apis[pkgPath(fn)] != nil && isConstructor(fn.Name()) {
		return true
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && (fn.Name() == "ForHost" || fn.Name() == "WithOptions") && a.isChain(info, sel.X)
}

// expandKept grants each client that is not called in the expression that creates it every endpoint, or event, that
// its package declares, other than on the trust root port, on the host that it is created with, or on any host if the code
// sets the host of a client that it does not create there.
func (a *analyzer) expandKept() {
	for _, k := range a.kept {
		if k.ctor == "NewSubgraph" {
			continue
		}
		forHost, where := k.forHost, k.api.hostname
		if a.looseForHost {
			forHost = "*"
		}
		if forHost == "*" {
			where = "any hostname"
		} else if forHost != "" {
			where = forHost
		}
		what, kind := "endpoint", Publish
		kinds := []string{"Function", "Web"}
		switch k.ctor {
		case "NewHook":
			what, kind, kinds = "event", Hook, []string{"OutboundEvent"}
		case "NewMulticastTrigger":
			what, kinds = "event", []string{"OutboundEvent"}
		}
		var calls []Call
		var excluded []string
		for _, name := range slices.Sorted(maps.Keys(k.api.defs)) {
			d := k.api.defs[name]
			if !slices.Contains(kinds, d.Kind) {
				continue
			}
			c := Call{
				Kind:    kind,
				Host:    k.api.hostname,
				ForHost: forHost,
				Method:  d.Method,
				Route:   d.Route,
				API:     k.api.path,
				Pos:     k.pos,
			}
			if isTrustRoot(c) {
				excluded = append(excluded, name)
				continue
			}
			calls = append(calls, c)
		}
		warning := at(k.pos, "granting every %s of %s on %s, because its %s is not called in the expression that creates it", what, k.api.path, where, strings.TrimPrefix(k.ctor, "New"))
		if len(excluded) > 0 {
			warning += ", except on the trust root port: " + strings.Join(excluded, ", ")
		}
		warning += "; call it there"
		for _, c := range calls {
			a.act(k.fc, &action{src: k.src, call: c, warning: warning})
		}
		if len(calls) == 0 {
			a.act(k.fc, &action{src: k.src, call: Call{Pos: k.pos}, warning: warning})
		}
	}
}

// request handles a request that a microservice makes with svc.Request, svc.Publish, svc.GET or svc.POST.
func (a *analyzer) request(fc *funcCtx, call *ast.CallExpr, fn *types.Func) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	name := requestMethod(fn)
	opts := &pubOptions{}
	switch name {
	case "GET", "POST":
		opts.setMethod(name, true)
		if len(call.Args) > 1 {
			opts.setURL(a.stringOf(fc.pkg.info, call.Args[1]))
		}
	default:
		if call.Ellipsis != token.NoPos && len(call.Args) > 1 {
			opts.add(a, fc.pkg.info, fc.optVars, call.Args[len(call.Args)-1])
			for _, arg := range call.Args[1 : len(call.Args)-1] {
				opts.add(a, fc.pkg.info, fc.optVars, arg)
			}
		} else {
			for _, arg := range call.Args[1:] {
				opts.add(a, fc.pkg.info, fc.optVars, arg)
			}
		}
	}
	src := a.srcOf(fc, sel.X)
	pos := a.pos(call)
	calls, warning := opts.calls(pos, name)
	for _, c := range calls {
		a.act(fc, &action{src: src, call: c, warning: warning})
	}
	if len(calls) == 0 && warning != "" {
		a.act(fc, &action{src: src, call: Call{Pos: pos}, warning: warning})
	}
}

// subscribe handles a subscription that a microservice makes with svc.Subscribe.
func (a *analyzer) subscribe(fc *funcCtx, call *ast.CallExpr) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) < 2 {
		return
	}
	info := fc.pkg.info
	method, route := "ANY", ""
	inSight := call.Ellipsis == token.NoPos
	for _, arg := range call.Args[2:] {
		opt, ok := ast.Unparen(arg).(*ast.CallExpr)
		var fn *types.Func
		if ok {
			fn = callee(info, opt)
		}
		if fn == nil || pkgPath(fn) != subPkg {
			inSight = false // An option from elsewhere can set any route
			continue
		}
		var methodArg, routeArg ast.Expr
		switch {
		case fn.Name() == "At" && len(opt.Args) == 2:
			methodArg, routeArg = opt.Args[0], opt.Args[1]
		case fn.Name() == "Method" && len(opt.Args) == 1:
			methodArg = opt.Args[0]
		case fn.Name() == "Route" && len(opt.Args) == 1:
			routeArg = opt.Args[0]
		}
		if methodArg != nil {
			s, ok := a.stringOf(info, methodArg)
			method = strings.ToUpper(s)
			if !ok {
				method = "ANY"
			}
		}
		if routeArg != nil {
			s, ok := a.stringOf(info, routeArg)
			if !ok {
				s = a.stringPrefix(info, routeArg)
				inSight = inSight && isOwnHostPrefix(s)
			}
			route = s
		}
	}
	pos := a.pos(call)
	x := &action{
		src:  a.srcOf(fc, sel.X),
		call: Call{Kind: Subscribe, Method: method, Route: route, Pos: pos},
	}
	if !inSight {
		x.call = Call{Pos: pos}
		x.warning = at(pos, "granting nothing for this subscription beyond the microservice's own hostname, because its route is not a literal; write the route as a literal")
	}
	a.act(fc, x)
}

// isOwnHostPrefix reports whether a route that starts with the literal prefix is on the microservice's own hostname,
// and not on the trust root port, whatever follows.
func isOwnHostPrefix(prefix string) bool {
	if strings.HasPrefix(prefix, ":") {
		port, _, ok := strings.Cut(prefix[1:], "/")
		return ok && port != "666"
	}
	return len(prefix) > 1 && prefix[0] == '/' && prefix[1] != '/'
}

// srcOf returns the microservice that a call is made with. Its type tells it if it is that of a microservice. Otherwise
// it is a parameter of the function, or the microservice of the client of a method of the client, which its callers
// tell. Anything else is unknown, also in the code of a microservice, which another can give itself to.
func (a *analyzer) srcOf(fc *funcCtx, e ast.Expr) source {
	e = ast.Unparen(e)
	info := fc.pkg.info
	host := a.serviceOf(info.TypeOf(e))
	if host != "" {
		return source{kind: known, host: host}
	}
	switch x := e.(type) {
	case *ast.Ident:
		v, ok := info.Uses[x].(*types.Var)
		if ok {
			i, ok := fc.params[v]
			if ok {
				return source{kind: param, param: i}
			}
		}
	case *ast.SelectorExpr:
		if fc.recv != nil && x.Sel.Name == "svc" && isVar(info, x.X, fc.recv) {
			return source{kind: recv}
		}
	}
	return source{}
}

// serviceOf returns the hostname of the microservice whose type a type is, such as *orders.Service, or empty.
func (a *analyzer) serviceOf(t types.Type) string {
	if t == nil {
		return ""
	}
	t = types.Unalias(t)
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = types.Unalias(p.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	s := a.roots[named.Obj().Pkg().Path()]
	if s == nil || named.Obj().Name() != "Service" && named.Obj().Name() != "Intermediate" {
		return ""
	}
	return s.Hostname
}

// clientType returns the name of a client type of an *api package, such as Client, or empty if the type is not one.
func (a *analyzer) clientType(t types.Type) string {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil || a.apis[named.Obj().Pkg().Path()] == nil {
		return ""
	}
	switch named.Obj().Name() {
	case "Client", "MulticastClient", "MulticastTrigger", "Hook":
		return named.Obj().Name()
	}
	return ""
}

// act records a call: to grant to the microservice that the code shows, to warn of if it shows none, or to make for
// each microservice that the function is given.
func (a *analyzer) act(fc *funcCtx, x *action) {
	x.fn = fc.key
	if (x.src.kind == param || x.src.kind == recv) && fc.key != "" {
		m := a.summaries[fc.key]
		if m == nil {
			m = map[string]*action{}
			a.summaries[fc.key] = m
		}
		m[x.key()] = x
		return
	}
	if x.src.kind == param || x.src.kind == recv {
		x.src = source{}
	}
	a.pending = append(a.pending, x)
}

// resolve grants the calls to the microservices of the application that make them. The calls that a function makes with
// what it is given are made by its callers, with what they give it, and so on up to the code that shows the microservice.
func (a *analyzer) resolve(services []*Service) {
	a.inApp = map[string]bool{}
	for _, s := range services {
		a.inApp[s.Hostname] = true
	}
	a.reachability(a.inApp)
	for _, x := range a.pending {
		a.settle(x, nil)
	}
	for changed := true; changed; {
		changed = false
		for _, s := range a.sites {
			summary := a.summaries[s.callee]
			if len(summary) == 0 {
				continue
			}
			if s.done == nil {
				s.done = map[string]bool{}
			}
			for _, k := range slices.Sorted(maps.Keys(summary)) {
				if s.done[k] {
					continue
				}
				s.done[k] = true
				y := a.bind(summary[k], s)
				if (y.src.kind == param || y.src.kind == recv) && s.fc.key != "" {
					m := a.summaries[s.fc.key]
					if m == nil {
						m = map[string]*action{}
						a.summaries[s.fc.key] = m
					}
					if m[y.key()] == nil {
						m[y.key()] = y
						changed = true
					}
					continue
				}
				if y.src.kind == param || y.src.kind == recv {
					y.src = source{}
				}
				a.settle(y, s)
			}
		}
	}

	for _, use := range a.executors {
		if a.reachable(use.holder) {
			a.warn(at(use.pos, "the calls of this executor get no grant, because the Executor is for tests; run the workflow with the foreman, or as a subgraph"))
		}
	}

	// A function whose calls are made by its callers must have callers that the code shows
	interfaces, embedding := a.interfaces(), a.embedding()
	for _, key := range slices.Sorted(maps.Keys(a.summaries)) {
		if len(a.summaries[key]) == 0 {
			continue
		}
		name := key[strings.LastIndex(key, ".")+1:]
		for _, use := range a.valueUses[key] {
			if a.reachable(use.holder) {
				a.warn(at(use.pos, "the calls that %s makes with the microservice that it is given may be refused, because it is used as a value, so its callers cannot be found; call it", name))
			}
		}
		fn := a.funcs[key].fn
		if fn == nil {
			continue
		}
		recvVar := fn.Type().(*types.Signature).Recv()
		if recvVar == nil || a.clientType(recvVar.Type()) != "" {
			continue
		}
		holders := append([]types.Type{recvVar.Type()}, embedding[key]...)
		for _, iface := range interfaces {
			if slices.ContainsFunc(holders, func(t types.Type) bool { return implementsByName(t, iface.iface, fn.Name()) }) {
				a.warn(at(a.pos(fn), "the calls that %s makes with the microservice that it is given may be refused, because it can be called through %s, so its callers cannot be found; keep the microservice by its type in what has the method, rather than give it to the method", name, iface.name))
				break
			}
		}
	}
}

// embedding returns the types of the code that have a method by way of a field that they embed, by the key of the method.
func (a *analyzer) embedding() map[string][]types.Type {
	out := map[string][]types.Type{}
	add := func(t types.Type) {
		st, ok := t.Underlying().(*types.Struct)
		if !ok {
			return
		}
		embeds := false
		for i := range st.NumFields() {
			embeds = embeds || st.Field(i).Embedded()
		}
		if !embeds {
			return
		}
		methods := types.NewMethodSet(types.NewPointer(t))
		for i := range methods.Len() {
			if len(methods.At(i).Index()) > 1 {
				fn := methods.At(i).Obj().(*types.Func)
				out[funcKey(fn)] = append(out[funcKey(fn)], t)
			}
		}
	}
	for _, cp := range a.pkgs {
		for _, obj := range cp.info.Defs {
			if tn, ok := obj.(*types.TypeName); ok && !tn.IsAlias() {
				add(tn.Type())
			}
		}
		for e, tv := range cp.info.Types {
			if _, ok := e.(*ast.StructType); ok {
				add(tv.Type)
			}
		}
	}
	return out
}

// discover finds the microservices of the application: those whose NewService the code that it can run uses. The code
// of each that it finds can run too, and can use the NewService of another.
func (a *analyzer) discover() {
	a.created = map[*Service]bool{}
	for {
		hosts := map[string]bool{}
		for s := range a.created {
			hosts[s.Hostname] = true
		}
		a.reachability(hosts)
		found := false
		for _, use := range a.serviceUses {
			if !a.created[use.svc] && a.reachable(use.holder) {
				a.created[use.svc] = true
				found = true
			}
		}
		if !found {
			return
		}
	}
}

// reachability finds the functions that the application can run: the NewService of the microservices of the hosts, its
// main and init functions, the methods, since an interface can call them, and the functions that these call or use as
// values.
func (a *analyzer) reachability(hosts map[string]bool) {
	a.reach = map[string]bool{"": true}
	edges := map[string][]string{}
	for _, s := range a.sites {
		edges[s.fc.key] = append(edges[s.fc.key], s.callee)
	}
	for key, uses := range a.valueUses {
		for _, use := range uses {
			edges[use.holder] = append(edges[use.holder], key)
		}
	}
	var queue []string
	mark := func(key string) {
		if !a.reach[key] {
			a.reach[key] = true
			queue = append(queue, key)
		}
	}
	mark("")
	for key, d := range a.funcs {
		fn, cp := d.fn, d.pkg
		isNewService := fn.Name() == "NewService" && cp != nil && cp.owner != nil && cp.owner.Package == pkgPath(fn) && hosts[cp.owner.Hostname]
		isEntry := fn.Name() == "init" || fn.Name() == "main" && pkgPath(fn) == a.mainPath
		if isNewService || isEntry || fn.Type().(*types.Signature).Recv() != nil {
			mark(key)
		}
	}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		for _, next := range edges[key] {
			mark(next)
		}
	}
}

// reachable reports whether the application can run a function. One that the code does not declare can run.
func (a *analyzer) reachable(key string) bool {
	return a.reach[key] || a.funcs[key].fn == nil
}

// bind returns a call that a function makes with what it is given, as made at a call of the function.
func (a *analyzer) bind(x *action, s *site) *action {
	y := *x
	y.fn = s.fc.key
	switch x.src.kind {
	case param:
		y.viaParam = true
		y.src = source{}
		if x.src.param < len(s.args) {
			y.src = a.srcOf(s.fc, s.args[x.src.param])
		}
	case recv:
		// A call of a method of the client to another API, or a request with its microservice, is made through it as a
		// parameter: only an endpoint of the client's own microservice is called as plainly as the client is
		y.viaParam = x.viaParam || x.call.API == "" || x.call.API != s.api
		y.src = source{}
		if s.recv != nil {
			y.src = *s.recv
		}
	}
	if y.call.ForHost == recvHost {
		y.call.ForHost = "*"
		if s.recv != nil {
			y.call.ForHost = s.forHost
		}
	}
	return &y
}

// settle grants a call to the microservice that makes it, if it is in the application, or warns of a call whose
// microservice the code does not show. A call of a function that the application does not run is left out.
func (a *analyzer) settle(x *action, s *site) {
	if !a.reachable(x.fn) {
		return // Code that the application does not run gives neither a grant nor a warning
	}
	if x.src.kind == known {
		if !a.inApp[x.src.host] {
			return
		}
		if x.viaParam && isTrustRoot(x.call) {
			a.warn(at(x.call.Pos, "granting %s nothing for this call to the trust root port, because it is made with what a function is given, at %s; make it in a function that takes the microservice by its type", x.src.host, s.pos))
			return
		}
		if x.call.ForHost == "*" && isTrustRoot(x.call) {
			a.warn(at(x.call.Pos, "granting %s nothing for this call to the trust root port, because the host that ForHost sets is not a literal, and it would be granted the trust root port of any host; name the host", x.src.host))
			return
		}
		if x.call.Kind != "" {
			if a.grants[x.src.host] == nil {
				a.grants[x.src.host] = map[Call]bool{}
			}
			a.grants[x.src.host][x.call] = true
		}
		if x.warning != "" {
			a.warn(x.warning)
		}
		return
	}
	what := "call"
	switch x.call.Kind {
	case "":
		if strings.Contains(x.warning, "subscription") {
			what = "subscription"
		}
	case Hook:
		what = "hook"
	case Subscribe:
		what = "subscription"
	}
	if s == nil {
		a.warn(at(x.call.Pos, "this %s may be refused, because the code does not show the microservice that makes it; "+adviceMakeWith, what))
		return
	}
	name := s.callee[strings.LastIndex(s.callee, ".")+1:]
	a.warn(at(s.pos, "the calls that %s makes with the microservice that it is given may be refused, because the code does not show the microservice that is given here; "+adviceGive, name))
}

// ifaceInfo is an interface that a method can be called through.
type ifaceInfo struct {
	name  string
	iface *types.Interface
}

// interfaces returns the interfaces with methods that the packages of the application declare, and those that the code
// of the checked packages writes out, such as a parameter of type interface{ Run() }.
func (a *analyzer) interfaces() (out []ifaceInfo) {
	seen := map[*types.Interface]bool{}
	add := func(name string, t types.Type) {
		iface, ok := t.Underlying().(*types.Interface)
		if ok && iface.NumMethods() > 0 && !seen[iface] {
			seen[iface] = true
			out = append(out, ifaceInfo{name: name, iface: iface})
		}
	}
	visited := map[string]bool{}
	var scan func(pkg *types.Package)
	scan = func(pkg *types.Package) {
		if pkg == nil || visited[pkg.Path()] {
			return
		}
		visited[pkg.Path()] = true
		scope := pkg.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if ok {
				add(name, tn.Type())
			}
		}
		for _, imp := range pkg.Imports() {
			scan(imp)
		}
	}
	for _, cp := range a.pkgs {
		scan(cp.types)
	}
	// The interfaces that the code writes out, and the instances of generic ones
	var find func(t types.Type, depth int)
	find = func(t types.Type, depth int) {
		if t == nil || depth > 4 {
			return
		}
		switch x := types.Unalias(t).(type) {
		case *types.Interface:
			add("an interface", x)
		case *types.Named:
			if x.TypeArgs().Len() > 0 {
				add(x.Obj().Name(), x)
			}
		case *types.Pointer:
			find(x.Elem(), depth+1)
		case *types.Slice:
			find(x.Elem(), depth+1)
		case *types.Array:
			find(x.Elem(), depth+1)
		case *types.Map:
			find(x.Elem(), depth+1)
		case *types.Chan:
			find(x.Elem(), depth+1)
		}
	}
	for _, cp := range a.pkgs {
		for _, tv := range cp.info.Types {
			find(tv.Type, 0)
		}
		for _, obj := range cp.info.Defs {
			if v, ok := obj.(*types.Var); ok {
				find(v.Type(), 0)
			}
		}
	}
	return out
}

// implementsByName reports whether a type has every method of an interface, one of which is the method, by their names
// and the strings of their signatures, which agree across a package and its compiled form.
func implementsByName(t types.Type, iface *types.Interface, method string) bool {
	has := false
	for i := range iface.NumMethods() {
		has = has || iface.Method(i).Name() == method
	}
	if !has {
		return false
	}
	if _, ok := t.(*types.Pointer); !ok {
		t = types.NewPointer(t)
	}
	methods := types.NewMethodSet(t)
	for i := range iface.NumMethods() {
		want := iface.Method(i)
		found := false
		for j := range methods.Len() {
			got := methods.At(j).Obj()
			sameSignature := signatureOf(got.Type()) == signatureOf(want.Type()) || hasTypeParam(want.Type(), 0)
			found = found || got.Name() == want.Name() && sameSignature
		}
		if !found {
			return false
		}
	}
	return true
}

// hasTypeParam reports whether a type has a type parameter in it, so that a method with it may match a method of any
// type at that place.
func hasTypeParam(t types.Type, depth int) bool {
	if t == nil || depth > 6 {
		return false
	}
	switch x := types.Unalias(t).(type) {
	case *types.TypeParam:
		return true
	case *types.Signature:
		for i := range x.Params().Len() {
			if hasTypeParam(x.Params().At(i).Type(), depth+1) {
				return true
			}
		}
		for i := range x.Results().Len() {
			if hasTypeParam(x.Results().At(i).Type(), depth+1) {
				return true
			}
		}
	case *types.Pointer:
		return hasTypeParam(x.Elem(), depth+1)
	case *types.Slice:
		return hasTypeParam(x.Elem(), depth+1)
	case *types.Array:
		return hasTypeParam(x.Elem(), depth+1)
	case *types.Map:
		return hasTypeParam(x.Key(), depth+1) || hasTypeParam(x.Elem(), depth+1)
	case *types.Chan:
		return hasTypeParam(x.Elem(), depth+1)
	case *types.Named:
		for i := range x.TypeArgs().Len() {
			if hasTypeParam(x.TypeArgs().At(i), depth+1) {
				return true
			}
		}
	}
	return false
}

// signatureOf returns the types of the parameters and the results of a signature, without their names or its receiver.
func signatureOf(t types.Type) string {
	sig, ok := t.(*types.Signature)
	if !ok {
		return ""
	}
	qualifier := func(p *types.Package) string { return p.Path() }
	typeString := func(t types.Type) string {
		return strings.ReplaceAll(types.TypeString(t, qualifier), "interface{}", "any")
	}
	var b strings.Builder
	for i := range sig.Params().Len() {
		b.WriteString(typeString(sig.Params().At(i).Type()) + ",")
	}
	b.WriteString(fmt.Sprintf("%v->", sig.Variadic()))
	for i := range sig.Results().Len() {
		b.WriteString(typeString(sig.Results().At(i).Type()) + ",")
	}
	return b.String()
}

// warn records a warning.
func (a *analyzer) warn(msg string) {
	a.warnings[msg] = true
}

// at returns a warning about a position in the code, as file:line.
func at(pos string, format string, args ...any) string {
	return pos + ": " + fmt.Sprintf(format, args...)
}

// The advice of the warnings that recurs.
const (
	adviceMakeWith = "make it with a microservice by its type, or with one that the function is given"
	adviceGive     = "give it a microservice by its type, or one that the function is given"
	adviceReceiver = "make the calls on the receiver of the method, or on a chain of ForHost and WithOptions on it"
	adviceProject  = "make them in the code of the project"
	adviceGrant    = "declare what it calls with pub.Grant or pub.GrantURL, in the options of the request or in their declaration"
)

// pos returns the position of a node as file:line.
func (a *analyzer) pos(n interface{ Pos() token.Pos }) string {
	p := a.fset.Position(n.Pos())
	if a.fileNames == nil {
		a.fileNames = map[string]string{}
	}
	name, ok := a.fileNames[p.Filename]
	if !ok {
		name = a.fileName(p.Filename)
		a.fileNames[p.Filename] = name
	}
	return fmt.Sprintf("%s:%d", name, p.Line)
}

// hostOf returns the hostname that ForHost is given, or * if it is not a literal.
func (a *analyzer) hostOf(fc *funcCtx, e ast.Expr) string {
	s, ok := a.stringOf(fc.pkg.info, e)
	if !ok {
		return "*"
	}
	return s
}

// stringOf returns the value of a string constant, of a field of the definition of a feature, such as
// xapi.Feature.Route, or of the URL of a feature, such as xapi.Feature.MethodURL().
func (a *analyzer) stringOf(info *types.Info, e ast.Expr) (string, bool) {
	e = ast.Unparen(e)
	tv, ok := info.Types[e]
	if ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value), true
	}
	switch x := e.(type) {
	case *ast.SelectorExpr:
		api, d, ok := a.defOf(info, x.X)
		if ok {
			switch x.Sel.Name {
			case "Method":
				return d.Method, true
			case "Route":
				return d.Route, true
			case "Host":
				return api.hostname, true
			}
		}
	case *ast.CallExpr:
		sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
		if !ok || len(x.Args) > 0 {
			break
		}
		api, d, ok := a.defOf(info, sel.X)
		if ok {
			switch sel.Sel.Name {
			case "URL":
				return httpx.JoinHostAndPath(api.hostname, d.Route), true
			case "MethodURL":
				return methodURL(api, d), true
			}
		}
	}
	return "", false
}

// stringPrefix returns the literal that a concatenation of strings starts with.
func (a *analyzer) stringPrefix(info *types.Info, e ast.Expr) string {
	bin, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok || bin.Op != token.ADD {
		return ""
	}
	s, ok := a.stringOf(info, bin.X)
	if ok {
		return s
	}
	return a.stringPrefix(info, bin.X)
}

// defOf returns the definition of the feature that an expression names, such as xapi.Feature.
func (a *analyzer) defOf(info *types.Info, e ast.Expr) (*apiPackage, Def, bool) {
	var id *ast.Ident
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	default:
		return nil, Def{}, false
	}
	v, ok := info.Uses[id].(*types.Var)
	if !ok || v.Pkg() == nil || a.apis[v.Pkg().Path()] == nil {
		return nil, Def{}, false
	}
	api := a.apis[v.Pkg().Path()]
	d, ok := api.defs[v.Name()]
	return api, d, ok
}

// methodURL returns the method and the URL of a feature, as its MethodURL does.
func methodURL(api *apiPackage, d Def) string {
	method := d.Method
	if method == "" {
		method = "ANY"
	}
	return strings.ToUpper(method) + " " + httpx.JoinHostAndPath(api.hostname, d.Route)
}

// isTrustRoot reports whether a call is to the trust root port.
func isTrustRoot(c Call) bool {
	if c.Route == "*" || c.Kind == Subgraph {
		return false
	}
	host := c.Host
	if host == "" || host == "*" {
		host = "any.host"
	}
	u, err := httpx.ParseURL(httpx.JoinHostAndPath(host, c.Route))
	return err == nil && httpx.EffectivePort(u) == "666"
}

// callee returns the function or method that a call calls, if it is one that the code names.
func callee(info *types.Info, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch x := fun.(type) {
	case *ast.IndexExpr:
		fun = x.X
	case *ast.IndexListExpr:
		fun = x.X
	}
	var obj types.Object
	switch x := fun.(type) {
	case *ast.Ident:
		obj = info.Uses[x]
	case *ast.SelectorExpr:
		sel := info.Selections[x]
		switch {
		case sel == nil:
			obj = info.Uses[x.Sel]
		case sel.Kind() == types.MethodVal:
			obj = sel.Obj()
		}
	}
	fn, ok := obj.(*types.Func)
	if !ok {
		return nil
	}
	return fn.Origin()
}

// isReceiverCall reports whether the receiver of a method of a client on top of the stack is used to call a method of
// it, or to read a field, such as its microservice in _c.svc.
func isReceiverCall(info *types.Info, stack []ast.Node) bool {
	i := len(stack) - 2
	node := stack[len(stack)-1]
	for i >= 0 {
		if _, ok := stack[i].(*ast.ParenExpr); !ok {
			break
		}
		node = stack[i]
		i--
	}
	if i < 0 {
		return false
	}
	sel, ok := stack[i].(*ast.SelectorExpr)
	if !ok || sel.X != node {
		return false
	}
	selection := info.Selections[sel]
	if selection == nil {
		return false
	}
	if selection.Kind() == types.FieldVal {
		return true
	}
	return isCalled(stack[:i+1])
}

// methodExpr returns the method that a call of a method expression, such as (*T).M(x, args...), calls.
func methodExpr(info *types.Info, call *ast.CallExpr) *types.Func {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection := info.Selections[sel]
	if selection == nil || selection.Kind() != types.MethodExpr {
		return nil
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok {
		return nil
	}
	return fn.Origin()
}

// isCalled reports whether the identifier on top of the stack is the function of a call.
func isCalled(stack []ast.Node) bool {
	i := len(stack) - 1
	node := stack[i]
	j := i - 1
	if j >= 0 {
		if sel, ok := stack[j].(*ast.SelectorExpr); ok && sel.Sel == node {
			node = sel
			j--
		}
	}
	for j >= 0 {
		switch p := stack[j].(type) {
		case *ast.ParenExpr:
			node = p
			j--
			continue
		case *ast.IndexExpr:
			if p.X == node {
				node = p
				j--
				continue
			}
		case *ast.IndexListExpr:
			if p.X == node {
				node = p
				j--
				continue
			}
		}
		break
	}
	if j < 0 {
		return false
	}
	call, ok := stack[j].(*ast.CallExpr)
	return ok && call.Fun == node
}

// up returns the position in the stack of the parent of the node at i, past parentheses.
func up(stack []ast.Node, i int) int {
	j := i - 1
	for j >= 0 {
		if _, ok := stack[j].(*ast.ParenExpr); !ok {
			break
		}
		j--
	}
	return j
}

// nodeAt returns the node at a position in the stack, or nil.
func nodeAt(stack []ast.Node, i int) ast.Node {
	if i < 0 {
		return nil
	}
	return stack[i]
}

// isVar reports whether an expression is the variable.
func isVar(info *types.Info, e ast.Expr, v *types.Var) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && info.Uses[id] == v
}

// isConstructor reports whether a function of an *api package creates a client, a trigger, a hook or a subgraph.
func isConstructor(name string) bool {
	switch name {
	case "NewClient", "NewMulticastClient", "NewMulticastTrigger", "NewHook", "NewSubgraph":
		return true
	}
	return false
}

// requestMethod returns the name of a method that makes a request of a microservice, or empty if it is not one.
func requestMethod(fn *types.Func) string {
	sig := fn.Type().(*types.Signature)
	if sig.Recv() == nil {
		return ""
	}
	path := pkgPath(fn)
	switch fn.Name() {
	case "GET", "POST":
		// Also through an interface of the project or a type parameter that a microservice can be given as
		abstract := isAbstract(sig.Recv().Type()) && signatureOf(sig) == shorthands[fn.Name()]
		if path == connectorPkg || path == servicePkg || abstract {
			return fn.Name()
		}
	case "Request", "Publish":
		if path == connectorPkg || path == servicePkg || isVariadicOf(sig, pubPkg) {
			return fn.Name()
		}
	}
	return ""
}

// shorthands are the signatures of the connector's GET and POST.
var shorthands = map[string]string{
	"GET":  "context.Context,string,false->*net/http.Response,error,",
	"POST": "context.Context,string,any,false->*net/http.Response,error,",
}

// isAbstract reports whether a type is an interface or a type parameter.
func isAbstract(t types.Type) bool {
	t = types.Unalias(t)
	if _, ok := t.(*types.TypeParam); ok {
		return true
	}
	_, ok := t.Underlying().(*types.Interface)
	return ok
}

// isSubscribeMethod reports whether a method subscribes a microservice to a route.
func isSubscribeMethod(fn *types.Func) bool {
	sig := fn.Type().(*types.Signature)
	if sig.Recv() == nil || fn.Name() != "Subscribe" {
		return false
	}
	path := pkgPath(fn)
	return path == connectorPkg || path == servicePkg || isVariadicOf(sig, subPkg)
}

// isVariadicOf reports whether the last parameter of a function is a variadic Option of a package.
func isVariadicOf(sig *types.Signature, pkg string) bool {
	if !sig.Variadic() {
		return false
	}
	slice, ok := sig.Params().At(sig.Params().Len() - 1).Type().(*types.Slice)
	if !ok {
		return false
	}
	named, ok := types.Unalias(slice.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == pkg && named.Obj().Name() == "Option"
}

// pkgPath returns the import path of the package of a function, or empty.
func pkgPath(fn *types.Func) string {
	if fn.Pkg() == nil {
		return ""
	}
	return fn.Pkg().Path()
}

// funcKey identifies a function or a method across the packages whose types are checked and those that are compiled.
func funcKey(fn *types.Func) string {
	return fn.Origin().FullName()
}
