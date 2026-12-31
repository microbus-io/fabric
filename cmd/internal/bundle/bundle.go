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

/*
Package bundle finds the microservices of an application, and what each of them calls on the bus, from the code that is
built into the application. gencreds derives the NATS permissions of each microservice from it, and gentopology the edges
of its diagram.

[Resolve] reads a whole application, and [ResolveService] a single microservice. Both run the go command, so the code must
compile. A call that the code does not show in full is granted more broadly than what it makes, or not at all, with a
warning in [App.Warnings] that says what to change in the code.
*/
package bundle

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/microbus-io/fabric/cmd/internal/pkgresolver"
	"github.com/microbus-io/fabric/cmd/internal/schema"
)

// App is an application: the microservices that its code creates, and what they call.
type App struct {
	Services []*Service        // sorted by hostname
	Dirs     map[string]string // the directory of each package built into the application but the standard library's, by import path
	Warnings []string          // of what the code does not show or what may be refused, each after its file or file:line, sorted
}

// Service is a microservice of the application. Packages with the same hostname, such as a microservice and a stand-in for
// it, make one Service, which names the first of them by import path and has the calls of all.
type Service struct {
	Hostname string
	Package  string           // the import path of its package
	Dir      string           // the absolute path of its directory
	Manifest *schema.Manifest // its manifest.yaml
	Calls    []Call           // what it does on the bus, in the order of their positions, without repeats
}

// The kinds of a call.
const (
	Publish   = "PUB"       // a request or an event to the route on the host
	Hook      = "HOOK"      // a subscription to an event that the host fires
	Subscribe = "SUBSCRIBE" // a subscription of the microservice to a route of its own
	Subgraph  = "SUBGRAPH"  // a workflow of the host that the foreman runs as a subgraph, which the microservice sends nothing to
)

// Call is something that a microservice does on the bus.
type Call struct {
	Kind    string // Publish, Hook, Subscribe or Subgraph
	Host    string // the hostname that the route is resolved against, * for any, or empty for the microservice's own if Subscribe
	ForHost string // the hostname that ForHost of a client sets in place of Host: empty for none, or * if it is not a literal
	Method  string // such as GET, or ANY, also if the code does not show it
	Route   string // such as /path, :444/path or //host/path; * for any path on any port other than :127 and :666
	API     string // the import path of the *api package of the endpoint, or empty for a URL or a subscription
	Pos     string // file:line, relative to the main module, or after the import path of the package if it is in another module
}

// frameworkModule is the module of Microbus.
const frameworkModule = "github.com/microbus-io/fabric"

// goPackage is what `go list` tells of a package.
type goPackage struct {
	ImportPath     string
	Name           string
	Dir            string
	Export         string
	GoFiles        []string
	CgoFiles       []string
	IgnoredGoFiles []string
	Imports        []string
	ImportMap      map[string]string
	Standard       bool
	Module         *struct {
		Path string
		Dir  string
		Main bool
	}
}

/*
Resolve returns the application whose main package is in the directory of the file mainGo. Its microservices are those
whose NewService the code that the application can run uses. One that is made in another way, such as with NewMock, is left
out without a warning.

Resolve lists the packages with the go command, so the application has only the code that is built into it, for the system
and the build tags that GOOS, GOARCH and GOFLAGS set in the environment. Set them as the deployment does.

It is an error if the code does not compile, if the application has no microservices, or if one of them has no valid
manifest.yaml. What the code does not show is a warning in [App.Warnings], and not an error.
*/
func Resolve(mainGo string) (*App, error) {
	abs, err := filepath.Abs(mainGo)
	if err != nil {
		return nil, err
	}
	_, err = os.Stat(abs)
	if err != nil {
		return nil, err
	}
	return resolve(filepath.Dir(abs), false)
}

// ResolveService returns the microservice in dir as an application of its own. The dir must be that of the package of a
// microservice. The calls are those of its own code and of the packages that it imports: calls that other code makes with
// the microservice, such as the code of a main.go, are left out.
func ResolveService(dir string) (*App, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return resolve(abs, true)
}

// resolve lists the package in dir and those that it is built of, checks the types of those that can make calls, and
// finds what each microservice calls. If isService, the package in dir is a microservice, which is in the application.
func resolve(dir string, isService bool) (*App, error) {
	pkgs, err := goList(dir)
	if err != nil {
		return nil, err
	}
	main := pkgs[len(pkgs)-1] // Each package comes after those that it imports
	a := &analyzer{
		fset:      token.NewFileSet(),
		byPath:    map[string]*goPackage{},
		apis:      map[string]*apiPackage{},
		roots:     map[string]*Service{},
		owners:    map[string]*Service{},
		summaries: map[string]map[string]*action{},
		funcs:     map[string]declared{},
		valueUses: map[string][]valueUse{},
		mainPath:  main.ImportPath,
		grants:    map[string]map[Call]bool{},
		warnings:  map[string]bool{},
	}
	if main.Module != nil {
		a.moduleDir = main.Module.Dir
		a.modulePath = main.Module.Path
	}
	app := &App{Dirs: map[string]string{}}
	for _, p := range pkgs {
		a.byPath[p.ImportPath] = p
		if !p.Standard {
			app.Dirs[p.ImportPath] = p.Dir
		}
	}

	// The *api packages and the microservices
	manifestErrs := map[string]error{}
	for _, p := range pkgs {
		if p.Standard {
			continue
		}
		api, err := readAPIPackage(p.ImportPath, p.Dir)
		if err != nil {
			return nil, err
		}
		if api != nil {
			a.apis[p.ImportPath] = api
			continue
		}
		apiDir, err := pkgresolver.OwnAPIDir(p.Dir)
		if err != nil {
			return nil, err
		}
		if apiDir == "" || p == main && !isService {
			continue
		}
		own, err := readAPIPackage("", apiDir)
		if err != nil {
			return nil, err
		}
		if own == nil {
			continue
		}
		s := &Service{Hostname: own.hostname, Package: p.ImportPath, Dir: p.Dir}
		s.Manifest, err = schema.ReadManifest(filepath.Join(p.Dir, "manifest.yaml"))
		if err != nil {
			manifestErrs[p.ImportPath] = fmt.Errorf("read %s: %w", filepath.Join(p.Dir, "manifest.yaml"), err)
		}
		a.roots[p.ImportPath] = s
	}
	// The packages in the directory of a microservice are its code, other than its *api package and those of a
	// microservice in a directory inside it
	for _, p := range pkgs {
		if p.Standard || a.apis[p.ImportPath] != nil {
			continue
		}
		var owner *Service
		for _, s := range a.roots {
			if (p.Dir == s.Dir || strings.HasPrefix(p.Dir, s.Dir+string(filepath.Separator))) && (owner == nil || len(s.Dir) > len(owner.Dir)) {
				owner = s
			}
		}
		if owner != nil && (p != main || isService) {
			a.owners[p.ImportPath] = owner
		}
	}

	// The packages that can make calls: those that use Microbus, directly or through another, and those of the main
	// module, which a microservice can be passed to as an interface of its own. Those that the application and the
	// connector are built of are the framework's, whose requests are covered by the rules that every microservice has,
	// or are made on behalf of the code that calls them.
	framework := frameworkPackages(a.byPath)
	canCall := map[string]bool{}
	for _, p := range pkgs {
		if p.Standard {
			continue
		}
		canCall[p.ImportPath] = strings.HasPrefix(p.ImportPath, frameworkModule+"/") || a.apis[p.ImportPath] != nil ||
			p.Module != nil && p.Module.Main ||
			slices.ContainsFunc(p.Imports, func(imp string) bool { return canCall[imp] })
	}
	imp := importer.ForCompiler(a.fset, "gc", func(path string) (io.ReadCloser, error) {
		p := a.byPath[path]
		if p == nil || p.Export == "" {
			return nil, fmt.Errorf("no compiled form of %s", path)
		}
		return os.Open(p.Export)
	})
	for _, p := range pkgs {
		if p.Standard || !canCall[p.ImportPath] || framework[p.ImportPath] && a.apis[p.ImportPath] == nil {
			continue
		}
		cp, err := a.check(p, imp)
		if err != nil {
			return nil, err
		}
		a.pkgs = append(a.pkgs, cp)
		a.ignoredFiles(p)
	}

	a.analyze()
	a.discover()

	// The microservices of the application
	created := a.created
	if isService {
		created = map[*Service]bool{a.roots[main.ImportPath]: true}
	}
	for s := range created {
		err := manifestErrs[s.Package]
		if err != nil {
			return nil, err
		}
		app.Services = append(app.Services, s)
	}
	if len(app.Services) == 0 {
		return nil, fmt.Errorf("%s creates no microservices: no NewService() of a microservice is called", main.Dir)
	}
	// Packages with the same hostname, such as a microservice and a stand-in for it, share its credentials, which grant
	// what each calls
	sort.Slice(app.Services, func(i, j int) bool {
		x, y := app.Services[i], app.Services[j]
		return x.Hostname < y.Hostname || x.Hostname == y.Hostname && x.Package < y.Package
	})
	app.Services = slices.CompactFunc(app.Services, func(x *Service, y *Service) bool { return x.Hostname == y.Hostname })
	a.resolve(app.Services)
	for _, s := range app.Services {
		for c := range a.grants[s.Hostname] {
			s.Calls = append(s.Calls, c)
		}
		sortCalls(s.Calls)
	}
	for w := range a.warnings {
		app.Warnings = append(app.Warnings, w)
	}
	sort.Strings(app.Warnings)
	return app, nil
}

// goList returns the package in dir and all that it is built of, each after those that it imports, with the compiled
// form of each.
func goList(dir string) ([]*goPackage, error) {
	cmd := exec.Command("go", "list", "-export", "-deps",
		"-json=ImportPath,Name,Dir,Export,GoFiles,CgoFiles,IgnoredGoFiles,Imports,ImportMap,Standard,Module", ".")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = bytes.TrimSpace(ee.Stderr)
		}
		return nil, fmt.Errorf("go list in %s: %w: %s", dir, err, stderr)
	}
	var pkgs []*goPackage
	decoder := jsontext.NewDecoder(bytes.NewReader(out))
	for {
		p := &goPackage{}
		err := json.UnmarshalDecode(decoder, p)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("go list in %s: %w", dir, err)
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("go list in %s: no package", dir)
	}
	return pkgs, nil
}

// frameworkPackages returns the packages of the framework that the application and the connector are built of.
func frameworkPackages(byPath map[string]*goPackage) map[string]bool {
	framework := map[string]bool{}
	var mark func(path string)
	mark = func(path string) {
		if byPath[path] == nil || framework[path] || !strings.HasPrefix(path, frameworkModule+"/") {
			return
		}
		framework[path] = true
		for _, imp := range byPath[path].Imports {
			mark(imp)
		}
	}
	mark(frameworkModule + "/application")
	mark(frameworkModule + "/connector")
	return framework
}

// checkedPackage is a package whose types are checked from its code.
type checkedPackage struct {
	path  string
	files []*ast.File
	info  *types.Info
	types *types.Package
	api   *apiPackage // if it is an *api package
	owner *Service    // the microservice whose code it is, if any
}

// check parses a package and checks its types, with the compiled form of the packages that it imports.
func (a *analyzer) check(p *goPackage, imp types.Importer) (*checkedPackage, error) {
	cp := &checkedPackage{
		path:  p.ImportPath,
		api:   a.apis[p.ImportPath],
		owner: a.owners[p.ImportPath],
		info: &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		},
	}
	for _, name := range slices.Concat(p.GoFiles, p.CgoFiles) {
		f, err := parser.ParseFile(a.fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		cp.files = append(cp.files, f)
	}
	var typeErrs []error
	conf := types.Config{
		Importer: importerFunc(func(path string) (*types.Package, error) {
			if mapped := p.ImportMap[path]; mapped != "" {
				path = mapped
			}
			return imp.Import(path)
		}),
		FakeImportC: true,
		Error:       func(err error) { typeErrs = append(typeErrs, err) },
	}
	cp.types, _ = conf.Check(p.ImportPath, a.fset, cp.files, cp.info)
	if len(typeErrs) > 0 && len(p.CgoFiles) == 0 {
		return nil, fmt.Errorf("check the types of %s: %w", p.ImportPath, typeErrs[0])
	}
	return cp, nil
}

// importerFunc is a function that imports a package.
type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// ignoredFiles warns of each file of a package that the build leaves out and that may make calls or create a
// microservice, since its calls are not seen. The application may be built for another system than the one that the
// tools run on.
func (a *analyzer) ignoredFiles(p *goPackage) {
	for _, name := range p.IgnoredGoFiles {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil || f.Name.Name != p.Name {
			continue
		}
		if isIgnoreTag(f) {
			continue // A program of its own, such as a generator
		}
		mayCall := requestsByName(f)
		for _, spec := range f.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			isMain := a.modulePath != "" && (path == a.modulePath || strings.HasPrefix(path, a.modulePath+"/"))
			mayCall = mayCall || strings.HasPrefix(path, frameworkModule+"/") || strings.HasSuffix(path, "api") || isMain
		}
		if mayCall {
			a.warn(at(a.fileName(filepath.Join(p.Dir, name)), "the build leaves this file out, so the calls that it makes, and the microservices that it creates, get no credentials; run with the GOOS, GOARCH and build tags of the deployment"))
		}
	}
}

// requestsByName reports whether a file, whose types are not known, has a call with the form of a request of a
// microservice that needs no import: x.GET(ctx, url), x.POST(ctx, url, body), or x.Request or x.Publish with options that
// are spread.
func requestsByName(f *ast.File) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return !found
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if ok {
			switch sel.Sel.Name {
			case "GET":
				found = found || len(call.Args) == 2
			case "POST":
				found = found || len(call.Args) == 3
			case "Request", "Publish":
				found = found || call.Ellipsis.IsValid()
			}
		}
		return !found
	})
	return found
}

// isIgnoreTag reports whether the build constraint of a file is "ignore".
func isIgnoreTag(f *ast.File) bool {
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, c := range group.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			expr, err := constraint.Parse(c.Text)
			if err == nil && expr.String() == "ignore" {
				return true
			}
		}
	}
	return false
}

// fileName returns the name of a file for messages: relative to the main module, or after the import path of its
// package.
func (a *analyzer) fileName(path string) string {
	if a.moduleDir != "" {
		rel, err := filepath.Rel(a.moduleDir, path)
		if err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	dir := filepath.Dir(path)
	for _, p := range a.byPath {
		if p.Dir == dir {
			return p.ImportPath + "/" + filepath.Base(path)
		}
	}
	return path
}

// sortCalls sorts calls by their position, and then by what they are.
func sortCalls(calls []Call) {
	sort.Slice(calls, func(i, j int) bool {
		x, y := calls[i], calls[j]
		if x.Pos != y.Pos {
			return lessPos(x.Pos, y.Pos)
		}
		return fmt.Sprint(x) < fmt.Sprint(y)
	})
}

// lessPos orders two positions of the form file:line by file, and then by line as a number.
func lessPos(x string, y string) bool {
	xFile, xLine, _ := strings.Cut(x, ":")
	yFile, yLine, _ := strings.Cut(y, ":")
	if xFile != yFile {
		return xFile < yFile
	}
	xn, _ := strconv.Atoi(xLine)
	yn, _ := strconv.Atoi(yLine)
	return xn < yn
}
