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

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/microbus-io/fabric/httpx"
)

// serviceTestModel is handed to service_test.txt: the ordered scaffolds to render as test functions.
type serviceTestModel struct {
	Scaffolds []scaffoldView
}

// scaffoldView drives one placeholder test function in service_test.txt. Kind selects the template
// branches; the remaining fields fill in the feature's names.
type scaffoldView struct {
	Kind     string    // the feature's kind, such as "Function"
	FuncName string    // full test function name, e.g. TestMyService_MyFunction; also the coverage key
	Marker   string    // the feature name, emitted as the // MARKER comment for feature-code navigation
	APIPkg   string    // this microservice's api package alias, e.g. myserviceapi
	SrcPkg   string    // inbound only: the source event's api package alias
	Claims   string    // the claims that the feature requires, as they can be written in a block comment
	WebShape string    // web only: the shape of the client's method, as webShape returns it
	Remote   bool      // an outbound event that remote clients serve, so a mock of the HTTP ingress stands in for them
	Call     *mockView // the feature's signature, or nil for a kind without In and Out

	imports []importRef // the packages that the compiling part of the scaffold references
}

// UsesTester returns whether the test calls the microservice over the bus.
func (v scaffoldView) UsesTester() bool {
	return v.Kind != "Ticker" && v.Kind != "Config" && v.Kind != "Metric"
}

// Outputs returns the names of the feature's outputs.
func (v scaffoldView) Outputs() []string {
	if v.Call.RetNoErr == "" {
		return nil
	}
	return strings.Split(v.Call.RetNoErr, ", ")
}

// emitServiceTests generates a placeholder test in service_test.go for each feature that does not yet
// have one, matching the per-kind pattern the add-* skills describe. Existing tests are never rewritten:
// a feature is skipped once a function of its test's name (Test<Name>_<Suffix>) exists, so hand-filled
// tests and re-runs are left untouched. It returns a single output for service_test.go when scaffolds were
// added, or nil when every feature is already covered (so -check does not flag an up-to-date directory).
func emitServiceTests(dir, pkg string, svc *service, apiPath string, resolveSource func(string) (*service, error)) ([]output, error) {
	views, err := testScaffoldViews(svc, apiPath, resolveSource)
	if err != nil {
		return nil, err
	}
	if len(views) == 0 {
		return nil, nil
	}
	testPath := filepath.Join(dir, "service_test.go")
	orig, readErr := os.ReadFile(testPath)
	exists := readErr == nil

	existing, err := existingTestFuncs(dir)
	if err != nil {
		return nil, err
	}
	var missing []scaffoldView
	needed := importSet{}
	for _, v := range views {
		if existing[v.FuncName] {
			continue
		}
		missing = append(missing, v)
		needed.add(v.imports...)
	}
	if len(missing) == 0 {
		return nil, nil
	}

	funcs, err := renderTestScaffolds(missing)
	if err != nil {
		return nil, err
	}
	var src []byte
	if exists {
		src, err = appendGoDecls(orig, needed, funcs)
	} else {
		src, err = createGoFile(pkg, needed, funcs)
	}
	if err != nil {
		return nil, err
	}
	return []output{{testPath, src}}, nil
}

// testScaffoldViews projects the service's features into the scaffolds to emit, in source order. Config
// and metric features are included only when they carry a hand-written callback (Callback / Observable),
// matching the kinds that have a *Service method to test.
func testScaffoldViews(svc *service, apiPath string, resolveSource func(string) (*service, error)) ([]scaffoldView, error) {
	var views []scaffoldView
	apiRef := importRef{name: svc.apiPkg, path: apiPath}
	for _, f := range svc.features {
		method, _, ok := handlerMethodName(f)
		if !ok && f.kind != "OutboundEvent" {
			continue
		}
		if f.kind == "OutboundEvent" {
			method = f.name
		}
		v := scaffoldView{
			Kind:     f.kind,
			FuncName: testFuncName(svc, method),
			Marker:   f.name,
			APIPkg:   svc.apiPkg,
			// A */ in the claims would end the block comment they are written in
			Claims:  strings.ReplaceAll(attrString(f.attrs, "RequiredClaims"), "*/", "* /"),
			imports: []importRef{pathRef(impTesting), pathRef(impApplication)},
		}
		if v.UsesTester() {
			v.imports = append(v.imports, pathRef(impConnector))
		}
		switch f.kind {
		case "Web":
			v.WebShape = webShape(attrString(f.attrs, "Method"))
			v.imports = append(v.imports, apiRef)
		case "Function", "Task", "Workflow", "OutboundEvent":
			v.Call = standardMock(f.name, f.name, svc.apiPkg, "", false, svc.fieldsOf(f.in), svc.fieldsOf(f.out))
			if !isRemote(f) {
				// The scaffold of a remote event names the api package only in its hint
				v.imports = append(v.imports, apiRef)
			}
			if f.kind == "Workflow" {
				v.imports = append(v.imports, pathRef(impForeman))
			}
		case "InboundEvent":
			iv, _, _, err := inboundView(svc, f, resolveSource)
			if err != nil {
				return nil, err
			}
			v.SrcPkg = f.srcPkg
			v.Call = standardMock(f.name, f.name, f.srcPkg, "", false, iv.inFields, iv.outFields)
			v.imports = append(v.imports, f.srcRef)
		}
		if isRemote(f) {
			v.Remote = true
			v.imports = append(v.imports, pathRef(impContext), pathRef(impIngress), pathRef(impIngressAPI))
		}
		views = append(views, v)
	}
	return views, nil
}

// isRemote returns whether the feature is an outbound event on port :435, which the remote clients of the HTTP ingress
// serve over their WebSockets, as the microservice fires it through a router of httpingressapi.
func isRemote(f feature) bool {
	if f.kind != "OutboundEvent" {
		return false
	}
	u, err := httpx.ParseURL(httpx.JoinHostAndPath("host", attrString(f.attrs, "Route")))
	return err == nil && u.Port() == "435"
}

// testFuncName builds the test function name from the decorative service Name const and a suffix, e.g.
// TestMyService_MyFunction. This matches the name a human following the add-* skills would author.
func testFuncName(svc *service, suffix string) string {
	return "Test" + svc.name + "_" + suffix
}

// existingTestFuncs returns the set of top-level test function names defined across all of the
// microservice's hand-written _test.go files, so a feature whose test already exists (in any file) is not
// scaffolded again. This mirrors existingServiceMethods on the handler side, keying coverage on the
// function name rather than on the // MARKER comment.
func existingTestFuncs(dir string) (map[string]bool, error) {
	return scanFuncDecls(dir, true, false)
}

// renderTestScaffolds runs the missing scaffolds through service_test.txt. The result is gofmt-normalized
// by the caller when it assembles the final file.
func renderTestScaffolds(views []scaffoldView) ([]byte, error) {
	var buf bytes.Buffer
	err := clientTemplate.ExecuteTemplate(&buf, "service_test.txt", serviceTestModel{Scaffolds: views})
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// createGoFile assembles a fresh source file from the package clause, the needed imports, and the
// rendered declarations, then gofmts the whole thing. Used when service_test.go does not yet exist.
func createGoFile(pkg string, needed importSet, decls []byte) ([]byte, error) {
	set := needed.lines()
	var b bytes.Buffer
	b.WriteString("package ")
	b.WriteString(pkg)
	b.WriteString("\n\nimport (\n")
	writeImportLines(&b, set.Std)
	if len(set.Std) > 0 && len(set.Ext) > 0 {
		b.WriteByte('\n')
	}
	writeImportLines(&b, set.Ext)
	b.WriteString(")\n\n")
	b.Write(decls)
	return format.Source(b.Bytes())
}

// appendGoDecls appends the rendered scaffolds to an existing service_test.go and adds any imports they
// reference that the file does not already bind, by name and path. The added imports go into the existing import block;
// the final gofmt sorts them into their group without disturbing the file's other imports or hand-written code. gofmt
// operates on source text (not an AST reprint), so comments are preserved. Shared by the service_test.go and service.go
// emitters.
func appendGoDecls(orig []byte, needed importSet, decls []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", orig, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var importDecl *ast.GenDecl
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if ok && gd.Tok == token.IMPORT {
			importDecl = gd
			break
		}
	}
	toAdd := importSet{}
	for k, aliased := range needed {
		if !importBinds(f.Imports, k[0], k[1], aliased) {
			toAdd[k] = aliased
		}
	}

	out := orig
	if len(toAdd) > 0 {
		set := toAdd.lines()
		var ins bytes.Buffer
		writeImportLines(&ins, append(set.Std, set.Ext...))
		if importDecl != nil && importDecl.Rparen.IsValid() {
			at := fset.Position(importDecl.Rparen).Offset
			out = spliceBytes(out, at, at, ins.Bytes())
		} else {
			// No block import to extend: open a fresh one right after the package clause.
			at := fset.Position(f.Name.End()).Offset
			block := "\n\nimport (\n" + ins.String() + ")"
			out = spliceBytes(out, at, at, []byte(block))
		}
	}
	out = append(out, '\n', '\n')
	out = append(out, decls...)
	return format.Source(out)
}

// importBinds reports whether one of a hand-written file's imports already binds name to path, as an import the
// file needs would: an import with that alias, or an unaliased one, which binds the name its path suggests (or the
// same name as the unaliased import needed). An unaliased import does not count when another import aliases the
// name to a different path: the needed import is then added, so that the compiler reports the collision instead of
// the new code referring to the other package. A wrong guess leaves the hand-written file failing go vet, where the
// agent may fix it.
func importBinds(imports []*ast.ImportSpec, name, path string, aliased bool) bool {
	for _, imp := range imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err == nil && p != path && imp.Name != nil && imp.Name.Name == name {
			return false
		}
	}
	for _, imp := range imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != path {
			continue
		}
		switch {
		case imp.Name == nil && (!aliased || name == pathPackageName(path)):
			return true
		case imp.Name != nil && imp.Name.Name == name:
			return true
		}
	}
	return false
}

// writeImportLines writes each import spec as a tab-indented import line.
func writeImportLines(b *bytes.Buffer, specs []string) {
	for _, spec := range specs {
		b.WriteByte('\t')
		b.WriteString(spec)
		b.WriteByte('\n')
	}
}

// spliceBytes replaces src[start:end] with repl.
func spliceBytes(src []byte, start, end int, repl []byte) []byte {
	out := make([]byte, 0, len(src)-(end-start)+len(repl))
	out = append(out, src[:start]...)
	out = append(out, repl...)
	out = append(out, src[end:]...)
	return out
}
