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
	"fmt"
	"go/format"
	"slices"
	"strings"
)

// mockModel is the tree handed to mock.txt and mock_test.txt. The mock lives in the service package
// and references the api package by import path, so In/Out field types are qualified and the api path
// is part of the model. Imports is the set for mock.go; TestImports the (largely disjoint) set for
// mock_test.go.
type mockModel struct {
	Header       string
	Package      string // service package name, e.g. "svc"
	APIPkg       string // api package name, e.g. "svcapi"
	TestFuncName string // e.g. "TestSvc_Mock"
	Imports      importLines
	TestImports  importLines
	Methods      []*mockView
	Manual       []string    // the names of the manual subscriptions, e.g. "svcapi.Greet.Name"
	manualRefs   []importRef // the packages that qualify Manual
}

// mockView is one mockable ToDo method. Kind selects the emission shape: a standard setter/executor
// pair, a web handler pair, or the workflow-graph variant (synthetic subgraph delegating to a typed
// handler).
type mockView struct {
	Name      string // method name, e.g. "Greet" or "OnObserveQueueDepth"
	Marker    string // MARKER comment value, e.g. "Greet" or "QueueDepth"
	Kind      string // standard | web | graph
	Sig       string // standard: full param decl, e.g. "ctx context.Context, flow *workflow.Flow, item string"
	Results   string // standard: full result decl, e.g. "done bool, err error"
	Args      string // standard: executor call args, e.g. "ctx, flow, item"
	LValues   string // standard: assignment LHS when there are outputs, e.g. "done, err"
	RetNoErr  string // standard: output names for the return statement, e.g. "done"
	SingleErr bool   // standard: the result list is just (err error)
	usesFlow  bool   // standard: the method carries a *workflow.Flow param (a task)

	refs []importRef // the packages the field types refer to
	pkg  importRef   // the package that qualifies the bare field types, if any

	// Graph-only.
	APIPkg      string       // api package alias, for the synthetic task's In/Out references
	KebabRoute  string       // kebab-cased name, for the synthetic mock route
	InType      string       // e.g. "svcapi.MainFlowIn"
	OutType     string       // e.g. "svcapi.MainFlowOut"
	HandlerSig  string       // typed handler func signature
	HandlerArgs string       // ", _in.Item, _in.Count"
	HandlerOut  string       // "_out.Done, err"
	StateWrites []stateWrite // the handler's outputs, written to the flow's state

	// Test-only.
	TestVarDecls []paramDecl // fields of the subtest's _sublocal struct: the zero In struct, if any
	TestArgs     string      // direct call args, e.g. "ctx, nil, _sublocal.in.Item"
	TestLHS      string      // call assignment LHS, e.g. "_, err"
}

// paramDecl is a name/type pair for a field of the _sublocal struct of a subtest.
type paramDecl struct {
	Name string
	Type string
}

// emitMock renders the service package's mock.go.
func emitMock(svc *service, pkg, apiPath, header string, resolveSource func(string) (*service, error)) ([]byte, error) {
	m, err := buildMockModel(svc, pkg, apiPath, header, resolveSource)
	if err != nil {
		return nil, err
	}
	return renderMock(m, "mock.txt")
}

// emitMockTest renders the service package's mock_test.go.
func emitMockTest(svc *service, pkg, apiPath, header string, resolveSource func(string) (*service, error)) ([]byte, error) {
	m, err := buildMockModel(svc, pkg, apiPath, header, resolveSource)
	if err != nil {
		return nil, err
	}
	return renderMock(m, "mock_test.txt")
}

// renderMock executes the named template against the model and gofmts the result.
func renderMock(m *mockModel, tmpl string) ([]byte, error) {
	var buf bytes.Buffer
	err := clientTemplate.ExecuteTemplate(&buf, tmpl, m)
	if err != nil {
		return nil, err
	}
	out, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("gofmt: %w\n%s", err, numberLines(buf.Bytes()))
	}
	return out, nil
}

// buildMockModel projects the parsed service into the mock model: the mockable methods in ToDo order
// and the two computed import sets.
func buildMockModel(svc *service, pkg, apiPath, header string, resolveSource func(string) (*service, error)) (*mockModel, error) {
	err := validateForClient(svc)
	if err != nil {
		return nil, err
	}
	apiRef := importRef{name: svc.apiPkg, path: apiPath}
	m := &mockModel{
		Header:       header,
		Package:      pkg,
		APIPkg:       svc.apiPkg,
		TestFuncName: "Test" + pascalCase(pkg) + "_Mock",
	}
	withPkg := func(mv *mockView, pkg importRef) *mockView {
		mv.pkg = pkg
		return mv
	}
	// Methods are grouped by kind in the same order the ToDo interface declares them.
	var funcs, webs, tasks, workflows, inbound, tickers, observe, changed []*mockView
	for _, f := range svc.features {
		switch f.kind {
		case "Function":
			funcs = append(funcs, withPkg(standardMock(f.name, f.name, svc.apiPkg, svc.apiPkg+"."+f.in, false, svc.fieldsOf(f.in), svc.fieldsOf(f.out)), apiRef))
		case "Web":
			webs = append(webs, &mockView{
				Name:   f.name,
				Marker: f.name,
				Kind:   "web",
			})
		case "Task":
			tasks = append(tasks, withPkg(standardMock(f.name, f.name, svc.apiPkg, svc.apiPkg+"."+f.in, true, svc.fieldsOf(f.in), svc.fieldsOf(f.out)), apiRef))
		case "Workflow":
			workflows = append(workflows, withPkg(graphMock(f.name, svc.apiPkg, f.in, f.out, svc.fieldsOf(f.in), svc.fieldsOf(f.out)), apiRef))
		case "InboundEvent":
			iv, _, _, err := inboundView(svc, f, resolveSource)
			if err != nil {
				return nil, err
			}
			inbound = append(inbound, withPkg(standardMock(f.name, f.name, f.srcPkg, f.srcPkg+"."+iv.In, false, iv.inFields, iv.outFields), f.srcRef))
		case "Ticker":
			tickers = append(tickers, standardMock(f.name, f.name, "", "", false, nil, nil))
		case "Metric":
			if attrBool(f.attrs, "Observable") {
				observe = append(observe, standardMock("OnObserve"+f.name, f.name, "", "", false, nil, nil))
			}
		case "Config":
			if attrBool(f.attrs, "Callback") {
				changed = append(changed, standardMock("OnChanged"+f.name, f.name, "", "", false, nil, nil))
			}
		}
	}
	// The mock activates its manual subscriptions itself, having no resource to wait for
	for _, f := range svc.features {
		if !attrBool(f.attrs, "Manual") {
			continue
		}
		switch f.kind {
		case "Function", "Web", "Task", "Workflow", "InboundEvent":
			m.Manual = append(m.Manual, svc.apiPkg+"."+f.name+".Name")
			m.manualRefs = append(m.manualRefs, apiRef)
		}
	}
	m.Methods = append(m.Methods, funcs...)
	m.Methods = append(m.Methods, webs...)
	m.Methods = append(m.Methods, tasks...)
	m.Methods = append(m.Methods, workflows...)
	m.Methods = append(m.Methods, inbound...)
	m.Methods = append(m.Methods, tickers...)
	m.Methods = append(m.Methods, observe...)
	m.Methods = append(m.Methods, changed...)

	m.Imports = mockImports(m)
	m.TestImports = mockTestImports(m)
	return m, nil
}

// standardMock builds the view for a setter/executor pair. method is the Go method name; marker the
// MARKER comment value; apiPkg the alias used to qualify bare In/Out field types ("" for none);
// inType the qualified In struct, whose zero value the subtest passes field by field; hasFlow adds a
// *workflow.Flow parameter (tasks).
func standardMock(method, marker, apiPkg, inType string, hasFlow bool, in, out []fieldDef) *mockView {
	sigParts := []string{"ctx context.Context"}
	execArgs := []string{"ctx"}
	testArgs := []string{"ctx"}
	if hasFlow {
		sigParts = append(sigParts, "flow *workflow.Flow")
		execArgs = append(execArgs, "flow")
		testArgs = append(testArgs, "nil")
	}
	// The subtest reads its arguments off one zero In struct in its _sublocal, so no local is named after a field
	var varDecls []paramDecl
	if len(in) > 0 {
		varDecls = []paramDecl{{Name: "in", Type: inType}}
	}
	for _, x := range in {
		n := lowerFirst(x.goName)
		t := qualifyTypes(x.typ, apiPkg)
		sigParts = append(sigParts, n+" "+t)
		execArgs = append(execArgs, n)
		testArgs = append(testArgs, "_sublocal.in."+x.goName)
	}
	var resParts, outNames []string
	for _, x := range out {
		n := lowerFirst(x.goName)
		resParts = append(resParts, n+" "+qualifyTypes(x.typ, apiPkg))
		outNames = append(outNames, n)
	}
	mv := &mockView{
		Name:         method,
		Marker:       marker,
		Kind:         "standard",
		Sig:          strings.Join(sigParts, ", "),
		Results:      strings.Join(append(resParts, "err error"), ", "),
		Args:         strings.Join(execArgs, ", "),
		SingleErr:    len(out) == 0,
		usesFlow:     hasFlow,
		TestVarDecls: varDecls,
		TestArgs:     strings.Join(testArgs, ", "),
		refs:         refsOf(in, out),
	}
	if len(out) > 0 {
		mv.LValues = strings.Join(append(append([]string{}, outNames...), "err"), ", ")
		mv.RetNoErr = strings.Join(outNames, ", ")
	}
	lhs := make([]string, 0, len(out)+1)
	for range out {
		lhs = append(lhs, "_")
	}
	mv.TestLHS = strings.Join(append(lhs, "err"), ", ")
	return mv
}

// graphMock builds the workflow-graph mock view. The synthetic task delegates to a typed handler
// reconstructed from the workflow's In/Out structs, named inName and outName in the api package.
func graphMock(name, apiPkg, inName, outName string, in, out []fieldDef) *mockView {
	mv := &mockView{
		Name:       name,
		Marker:     name,
		Kind:       "graph",
		APIPkg:     apiPkg,
		KebabRoute: kebabCase(name),
		InType:     apiPkg + "." + inName,
		OutType:    apiPkg + "." + outName,
		refs:       refsOf(in, out),
	}
	sig := "func(ctx context.Context, flow *workflow.Flow"
	for _, x := range in {
		sig += ", " + lowerFirst(x.goName) + " " + qualifyTypes(x.typ, apiPkg)
	}
	sig += ") ("
	for _, x := range out {
		sig += lowerFirst(x.goName) + " " + qualifyTypes(x.typ, apiPkg) + ", "
	}
	mv.HandlerSig = sig + "err error)"

	var hargs strings.Builder
	for _, x := range in {
		fmt.Fprintf(&hargs, ", _in.%s", x.goName)
	}
	mv.HandlerArgs = hargs.String()

	var outNames []string
	for _, x := range out {
		outNames = append(outNames, "_out."+x.goName)
	}
	mv.HandlerOut = strings.Join(append(append([]string{}, outNames...), "err"), ", ")

	mv.StateWrites = stateWrites(out, func(x fieldDef) string { return "&_out." + x.goName })
	return mv
}

// mockImports computes the import set for mock.go: a per-kind base plus the paths resolved from the
// qualified type expressions the generated code references.
func mockImports(m *mockModel) importLines {
	imports := importSet{}
	imports.addPaths(impContext, impErrors, impConnector)
	var hasWeb, hasGraph, hasFlow bool
	for _, mv := range m.Methods {
		switch mv.Kind {
		case "web":
			hasWeb = true
		case "graph":
			hasGraph = true
		}
		if mv.usesFlow {
			hasFlow = true
		}
		imports.add(mv.importRefs(mv.Sig, mv.Results, mv.HandlerSig, mv.InType)...)
	}
	imports.add(m.manualRefs...)
	if hasWeb || hasGraph {
		imports.addPaths(impHTTP)
	}
	if hasFlow || hasGraph {
		imports.addPaths(impWorkflow)
	}
	if hasGraph {
		imports.addPaths(impJSON)
		imports.addPaths(impHTTPX)
		imports.addPaths(impSub)
		imports.addPaths(impRand)
		imports.addPaths(impStrconv)
	}
	return imports.lines()
}

// mockTestImports computes the import set for mock_test.go.
func mockTestImports(m *mockModel) importLines {
	imports := importSet{}
	imports.addPaths(impTesting, impConnector, impTestarossa)
	for _, mv := range m.Methods {
		switch {
		case mv.Kind == "web":
			imports.addPaths(impHTTP, impHTTPX)
		case mv.Kind == "graph":
			imports.addPaths(impContext, impWorkflow)
		default:
			// Every non-web no-op handler signature spells out context.Context. Add the import explicitly
			// rather than relying on it leaking in via the api package's client.go (which a config-only or
			// web-only microservice does not import).
			imports.addPaths(impContext)
		}
		if mv.usesFlow {
			imports.addPaths(impWorkflow)
		}
		exprs := []string{mv.Sig, mv.Results, mv.HandlerSig}
		for _, d := range mv.TestVarDecls {
			exprs = append(exprs, d.Type)
		}
		imports.add(mv.importRefs(exprs...)...)
	}
	return imports.lines()
}

// importRefs returns the references of the method's field types, and the package that qualifies their bare types
// when one of the rendered exprs refers to it.
func (mv *mockView) importRefs(exprs ...string) []importRef {
	refs := slices.Clone(mv.refs)
	if mv.pkg.name != "" && slices.Contains(selectorsIn(strings.Join(exprs, " ")), mv.pkg.name) {
		refs = append(refs, mv.pkg)
	}
	return refs
}
