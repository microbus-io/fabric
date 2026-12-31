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
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/sub"
)

// service is the model extracted from a microservice's api package definition.go (+ sibling files).
type service struct {
	apiPkg         string                // api package name, e.g. "svcapi"
	hostname       string                // value of the Hostname const
	name           string                // value of the Name const, the decorative PascalCase service name
	hasName        bool                  // whether definition.go declares a Name const
	version        int                   // value of the Version const
	hasVersion     bool                  // whether definition.go declares a Version const
	description    string                // value of the Description const
	hasDescription bool                  // whether definition.go declares a Description const
	features       []feature             // declared in source order
	structs        map[string]*structDef // In/Out and domain structs, by type name
	nonStructs     map[string]typeDecl   // each other type the package declares, by type name
	fset           *token.FileSet        // for rendering value expressions back to source
}

// feature is one define.* declaration.
type feature struct {
	name     string // the var name, e.g. "VerifyCredit"
	kind     string // Function | Web | Task | Workflow | OutboundEvent | InboundEvent | Config | Metric | Ticker
	doc      string // godoc on the var, cleaned; may be ""
	in       string // In struct type name; "" if the kind has none
	out      string // Out struct type name; "" if the kind has none
	srcPkg   string // InboundEvent only: the Source's package alias, e.g. "eventsourceapi"
	srcEvent string // InboundEvent only: the Source outbound event name, e.g. "OnRegistered"

	attrs     map[string]ast.Expr // the literal's keyed fields (Method, RequiredClaims, Default, Kind, ...)
	file      *fileImports        // the imports of the file that declares the feature
	valueRefs []importRef         // Config and Metric only: the packages the Value type refers to
	srcRef    importRef           // InboundEvent only: the Source's package
}

// structDef is a struct type and its (flattened) fields.
type structDef struct {
	name     string
	fields   []fieldDef
	embedded []embedded   // the anonymous fields, which are not flattened into fields
	file     *fileImports // the imports of the file that declares the struct
}

// embedded is an anonymous field of a struct.
type embedded struct {
	typ      string // rendered Go type, e.g. "*Pet"
	jsonName string // name in the json tag, "-" if it is not marshaled; empty if it has none
}

// fieldDef is a single struct field.
type fieldDef struct {
	goName   string // Go field name, e.g. "CreditScore" or "HTTPRequestBody"
	typ      string // rendered Go type, e.g. "int", "[]string", "*Pet"
	jsonName string // name encoding/json marshals the field under, e.g. "creditScore"; empty if it is not marshaled
	asString bool   // the json tag carries the ",string" option

	omitZero  bool // the json tag carries the ",omitzero" option
	omitEmpty bool // the json tag carries the ",omitempty" option

	refs []importRef // the packages the type refers to
}

// typeDecl is a type that the api package declares as other than a struct: type X typ, or the alias type X = typ.
type typeDecl struct {
	typ   string
	alias bool
	file  *fileImports // the imports of the file that declares the type
}

// resolveAlias returns the type that typ, if it is an alias that the api package declares, stands for. An alias of
// another package's type, other than time.Duration, is returned as is, since it needs no import of that package.
func (svc *service) resolveAlias(typ string) string {
	for range len(svc.nonStructs) {
		decl := svc.nonStructs[typ]
		if !decl.alias || strings.Contains(decl.typ, ".") && decl.typ != "time.Duration" {
			break
		}
		typ = decl.typ
	}
	return typ
}

// defineKinds is the set of define.* type names recognized as feature declarations.
var defineKinds = map[string]bool{
	"Function": true, "Web": true, "Task": true, "Workflow": true,
	"OutboundEvent": true, "InboundEvent": true, "Config": true, "Metric": true, "Ticker": true,
}

// parseService reads the api package in dir and builds the service model.
func parseService(dir string) (*service, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	svc := &service{
		structs:    map[string]*structDef{},
		nonStructs: map[string]typeDecl{},
		fset:       fset,
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if svc.apiPkg == "" {
			svc.apiPkg = f.Name.Name
		}
		file := importsOf(path, f)
		err = checkTimeImports(file)
		if err != nil {
			return nil, err
		}
		err = checkDefineImport(file)
		if err != nil {
			return nil, err
		}
		collectStructs(svc, f, file)
		collectConsts(svc, f)
		err = collectFeatures(svc, f, file)
		if err != nil {
			return nil, err
		}
	}
	if svc.apiPkg == "" {
		return nil, fmt.Errorf("no Go package found in %s", dir)
	}
	// A feature's name names its handler, its MARKER, and its define var, which generated code in the service
	// package refers to
	for _, ft := range svc.features {
		if !ast.IsExported(ft.name) {
			exported := strings.TrimLeft(ft.name, "_")
			if exported != "" {
				exported = strings.ToUpper(exported[:1]) + exported[1:]
			}
			return nil, fmt.Errorf("declare %s as %s: the name of a feature must be an exported identifier; the rename also renames its handler and its MARKER, and must be carried to references by name such as svc.StopTicker(%q)", ft.name, exported, ft.name)
		}
		// The names of the lifecycle callbacks of the microservice
		if ft.kind == "InboundEvent" && lifecycleNames[ft.srcEvent] {
			return nil, fmt.Errorf("rename the source event %s.%s in its microservice, and inbound event %s after it: an inbound event is named after its source event, and %s is a lifecycle callback of a microservice", ft.srcPkg, ft.srcEvent, ft.name, ft.srcEvent)
		}
		if lifecycleNames[ft.name] {
			return nil, fmt.Errorf("rename %s: it is a lifecycle callback of a microservice, which no feature may be named after, including an outbound event, whose sinks are named after it; renaming an outbound event but not its Route leaves the wire unchanged", ft.name)
		}
		if ft.kind == "Config" && connectorConfigNames[ft.name] {
			return nil, fmt.Errorf("rename config %s, such as to My%s: its getter %s and setter Set%s would hide the methods of the same names that every microservice has; the rename also renames the property in the config files", ft.name, ft.name, ft.name, ft.name)
		}
		// Code names the feature at run time by its Name, and the generated code registers it under it
		if !isStringLit(ft.attrs["Name"]) || attrString(ft.attrs, "Name") != ft.name {
			return nil, fmt.Errorf("set the Name field of %s to %q, the name of its var: code names the feature at run time by it, such as svc.ActivateSubscription(%s.%s.Name)", ft.name, ft.name, svc.apiPkg, ft.name)
		}
		// The source's hook names the subscription after the event
		if ft.kind == "InboundEvent" && ft.srcEvent != "" && ft.srcEvent != ft.name {
			return nil, fmt.Errorf("rename inbound event %s to %s, the name of its source event %s.%s, together with its Name, its MARKER and its handler: an inbound event is named after its source event, which names its subscription; to sink same-named events of two sources, sink the second in another microservice that fires it again under another name", ft.name, ft.srcEvent, ft.srcPkg, ft.srcEvent)
		}
		// Before resolveAll, which would fail on such a Value without saying why
		err := validateConversion(svc, ft.name, ft.attrs["Value"])
		if err != nil {
			return nil, err
		}
	}
	err = svc.resolveAll()
	if err != nil {
		return nil, err
	}
	// A feature's godoc is copied into a raw string literal and a block comment in the generated code
	for _, ft := range svc.features {
		if strings.Contains(ft.doc, "`") {
			return nil, fmt.Errorf("godoc for %s must not contain backticks: the description is embedded into a Go raw string literal in the generated code; rephrase without backticks", ft.name)
		}
		if strings.Contains(ft.doc, "*/") {
			return nil, fmt.Errorf("godoc for %s must not contain */: the description is embedded into a /* */ comment in the generated code; rephrase without it", ft.name)
		}
		err := validateAttrs(svc, ft)
		if err != nil {
			return nil, err
		}
		err = validateDurations(ft)
		if err != nil {
			return nil, err
		}
		err = validateCarriers(svc, ft)
		if err != nil {
			return nil, err
		}
		// Each field of a task's or workflow's In and Out structs is a state field
		if ft.kind == "Task" || ft.kind == "Workflow" {
			err := validateStateFields(svc, ft)
			if err != nil {
				return nil, err
			}
		}
		err = validateParamNames(svc, ft)
		if err != nil {
			return nil, err
		}
		err = validateMagicFields(svc, ft)
		if err != nil {
			return nil, err
		}
		err = validateOutputTags(svc, ft)
		if err != nil {
			return nil, err
		}
		err = validateBodyArguments(svc, ft, dir)
		if err != nil {
			return nil, err
		}
	}
	err = validatePathArguments(svc)
	if err != nil {
		return nil, err
	}
	return svc, nil
}

// lifecycleNames are the names of the lifecycle callbacks of a microservice, which no feature may take.
var lifecycleNames = map[string]bool{
	"OnStartup":  true,
	"OnShutdown": true,
}

// connectorConfigNames are the names that no config may take, since its generated getter and setter would hide the
// connector's without a compile error.
var connectorConfigNames = map[string]bool{
	"Deployment":  true,
	"Description": true,
	"Hostname":    true,
	"ID":          true,
	"IsStarted":   true,
	"Locality":    true,
	"Plane":       true,
}

// routableKinds are the kinds of feature that subscribe to a route.
var routableKinds = map[string]bool{
	"Function":      true,
	"Web":           true,
	"Task":          true,
	"Workflow":      true,
	"OutboundEvent": true,
}

// knownMethods are the methods that a subscription accepts.
var knownMethods = map[string]bool{
	"GET": true, "HEAD": true, "POST": true, "PUT": true, "DELETE": true, "OPTIONS": true, "TRACE": true,
	"PATCH": true, "ANY": true,
}

// goNameProblem returns why a name cannot be a parameter of the generated code, or "" if it can. A predeclared
// function, such as min, may be one, since no generated code calls one where the parameters are in scope.
func goNameProblem(name string) string {
	switch {
	case token.IsKeyword(name):
		return "it is a Go keyword"
	case !token.IsIdentifier(name):
		return "it is not a Go identifier"
	}
	obj := types.Universe.Lookup(name)
	if _, builtin := obj.(*types.Builtin); obj != nil && !builtin {
		return "it is a predeclared Go name"
	}
	return ""
}

// reservedParams maps a feature kind to the names its generated code declares beside the parameters and results
// its fields become: the fixed parameters and results of its signatures, the svc receiver, the error type and
// package, and the t and assert of a test.
var reservedParams = map[string][]string{
	"Function":      {"ctx", "err", "svc", "error", "errors", "t", "assert"},
	"OutboundEvent": {"ctx", "err", "svc", "error", "errors", "t", "assert"},
	"Task":          {"ctx", "err", "svc", "error", "errors", "t", "assert", "flow"},
	"Workflow":      {"ctx", "err", "svc", "error", "errors", "t", "assert", "flow", "status", "yield"},
}

// validateParamNames rejects a field of a feature's In or Out whose parameter name, its Go name with the leading
// capitals lowered, is reserved for the feature's kind or is the parameter name of another of its fields.
func validateParamNames(svc *service, ft feature) error {
	reserved := reservedParams[ft.kind]
	if reserved == nil {
		return nil
	}
	seen := map[string]string{}
	for _, side := range []struct{ kind, typ string }{{"In", ft.in}, {"Out", ft.out}} {
		for _, x := range svc.fieldsOf(side.typ) {
			name := lowerFirst(x.goName)
			field := side.kind + " field " + x.goName
			if !token.IsExported(x.goName) {
				return fmt.Errorf("%s of %s is unexported, which the generated code cannot read or write: export it, giving it a json tag if the wire name must not change", field, ft.name)
			}
			problem := goNameProblem(name)
			if problem != "" {
				return fmt.Errorf("%s of %s becomes the parameter %s, but %s: rename the Go field, keeping its json tag so the wire name does not change", field, ft.name, name, problem)
			}
			if slices.Contains(reserved, name) {
				return fmt.Errorf("%s of %s becomes the parameter %s, a name the generated code of %s already declares: rename the Go field, keeping its json tag so the wire name does not change", field, ft.name, name, ft.name)
			}
			if other, ok := seen[name]; ok {
				return fmt.Errorf("%s of %s becomes the parameter %s, as %s does: rename one of the Go fields, keeping its json tag so the wire name does not change", field, ft.name, name, other)
			}
			seen[name] = field
		}
	}
	return nil
}

// validateDurations rejects a TimeBudget or Interval that time.ParseDuration does not accept or that is not
// positive, and a ticker without an Interval. An empty TimeBudget declares none. validateAttrs has
// checked that each is a string literal.
func validateDurations(ft feature) error {
	for _, field := range []string{"TimeBudget", "Interval"} {
		if _, ok := ft.attrs[field]; !ok {
			continue
		}
		v := attrString(ft.attrs, field)
		if v == "" && field == "TimeBudget" {
			continue
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("%s field of %s must be a positive duration such as \"5s\" or \"1m30s\", not %q", field, ft.name, v)
		}
	}
	if _, ok := ft.attrs["Interval"]; ft.kind == "Ticker" && !ok {
		return fmt.Errorf("Interval field of %s is required: set the duration between iterations, such as \"30s\"", ft.name)
	}
	return nil
}

// collectStructs records every struct type definition and its fields.
func collectStructs(svc *service, f *ast.File, file *fileImports) {
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				svc.nonStructs[ts.Name.Name] = typeDecl{
					typ:   exprString(ts.Type),
					alias: ts.Assign.IsValid(),
					file:  file,
				}
				continue
			}
			sd := &structDef{name: ts.Name.Name, file: file}
			if st.Fields != nil {
				for _, field := range st.Fields.List {
					typ := exprString(field.Type)
					tagName, _, _ := strings.Cut(jsonTag(field.Tag), ",")
					if len(field.Names) == 0 {
						sd.embedded = append(sd.embedded, embedded{typ: typ, jsonName: tagName})
					}
					for _, n := range field.Names {
						name, asString := jsonName(n.Name, field.Tag)
						sd.fields = append(sd.fields, fieldDef{
							goName:    n.Name,
							typ:       typ,
							jsonName:  name,
							asString:  asString,
							omitZero:  hasJSONOption(field.Tag, "omitzero"),
							omitEmpty: hasJSONOption(field.Tag, "omitempty"),
						})
					}
				}
			}
			svc.structs[sd.name] = sd
		}
	}
}

// validateAttrs rejects a define.* field whose value is not a form the attribute readers can read. A reader
// returns its zero value for any other form, which would silently drop the setting from the generated code.
func validateAttrs(svc *service, ft feature) error {
	for _, field := range slices.Sorted(maps.Keys(ft.attrs)) {
		e := ft.attrs[field]
		want := ""
		switch field {
		case "Method", "Route", "RequiredClaims", "Default", "Validation", "OTelName":
			if !isStringLit(e) {
				want = "a string literal"
			}
		case "TimeBudget", "Interval":
			if !isStringLit(e) {
				want = "a duration string literal, such as \"5s\""
			}
		case "Secret", "Callback", "Manual", "Observable":
			if !isBoolLit(e) {
				want = "true or false"
			}
		case "LoadBalancing":
			if !isStringLit(e) && !isDefineConst(e, "Default", "None") {
				want = "define.Default, define.None, or a string literal"
			}
		case "Kind":
			if !isDefineConst(e, "Counter", "Gauge", "Histogram") && !isStringLitOf(e, "counter", "gauge", "histogram") {
				want = "define.Counter, define.Gauge, or define.Histogram, or the string it stands for, such as \"counter\""
			}
		case "Tags", "Labels":
			if !isNilIdent(e) && !isSliceLitOf(e, isStringLit) {
				want = "a []string literal of string literals, or nil"
			}
		case "Buckets":
			if !isNilIdent(e) && !isSliceLitOf(e, isNumericLit) {
				want = "a []float64 literal of numeric literals"
			}
		case "Value":
			if carrierTypeName(e) == "" {
				want = "a type carrier, such as int(0), string(\"\"), or MyStruct{}, or a literal of its type, such as 0, 0.0, \"\" or false"
			}
		}
		if want != "" {
			return fmt.Errorf("%s field of %s must be %s, not %q: genservice reads definition.go by AST walking and cannot resolve a const, variable, or expression here, so the setting would be lost; inline the literal value", field, ft.name, want, exprSource(svc.fset, e))
		}
	}
	if ft.kind == "OutboundEvent" {
		for _, field := range []string{"RequiredClaims", "TimeBudget", "LoadBalancing"} {
			if _, ok := ft.attrs[field]; ok {
				return fmt.Errorf("%s field of %s does not apply to an outbound event: each sink sets its own on its inbound event, and the event takes the deadline of the context that fires it; remove it", field, ft.name)
			}
		}
	}
	carrier := svc.resolveAlias(carrierTypeName(ft.attrs["Value"]))
	if ft.kind == "Config" && isPredeclaredType(carrier) && carrier != "string" && carrier != "int" && carrier != "float64" && carrier != "bool" {
		return fmt.Errorf("Value field of %s is %s, which a config does not carry: use string, int, float64, bool or time.Duration, or a type of this api package", ft.name, carrier)
	}
	if routableKinds[ft.kind] {
		route := attrString(ft.attrs, "Route")
		if route == "" {
			return fmt.Errorf("Route field of %s is required: set it to the path it serves, such as \":443/%s\"", ft.name, kebabCase(ft.name))
		}
		method := attrString(ft.attrs, "Method")
		if !knownMethods[strings.ToUpper(method)] {
			return fmt.Errorf("Method field of %s must be an HTTP method other than CONNECT, such as \"GET\" or \"POST\", or \"ANY\", not %q", ft.name, method)
		}
		// A subscription refuses the same routes when the microservice starts
		noop := func(w http.ResponseWriter, r *http.Request) error { return nil }
		_, err := sub.NewSubscription(ft.name, "any.host", noop, sub.At(method, route), sub.Web())
		if err != nil {
			return fmt.Errorf("Route field of %s is not valid, so the microservice would fail to start: %w", ft.name, err)
		}
	}
	if claims := attrString(ft.attrs, "RequiredClaims"); claims != "" {
		// A subscription refuses the same expressions when the microservice starts
		err := sub.RequiredClaims(claims)(&sub.Subscription{})
		if err != nil {
			return fmt.Errorf("RequiredClaims field of %s is not valid, so the microservice would fail to start: %w", ft.name, err)
		}
	}
	if lb := loadBalancingValue(ft.attrs["LoadBalancing"]); lb != "" && lb != "none" && lb != "default" {
		// A subscription refuses the same queues when the microservice starts
		err := sub.Queue(lb)(&sub.Subscription{})
		if err != nil {
			return fmt.Errorf("LoadBalancing field of %s is not valid, so the microservice would fail to start: %w", ft.name, err)
		}
	}
	if ft.kind == "Metric" {
		seen := map[string]bool{}
		taken := []string{"ctx", "value", "err", "svc", "float64", svc.apiPkg}
		for _, label := range stringSlice(ft.attrs["Labels"]) {
			if token.IsKeyword(label) || !token.IsIdentifier(label) || slices.Contains(taken, label) || seen[label] {
				return fmt.Errorf("label %q of %s becomes a parameter of its recorder, so it must be a Go identifier that is not a keyword, is listed once, and is none of %s, such as \"http_method\"", label, ft.name, strings.Join(taken, ", "))
			}
			seen[label] = true
		}
	}
	if _, ok := ft.attrs["Kind"]; ft.kind == "Metric" && !ok {
		return fmt.Errorf("Kind field of %s is required: set it to define.Counter, define.Gauge, or define.Histogram", ft.name)
	}
	if t := carrierTypeName(ft.attrs["Value"]); ft.kind == "Metric" && t != "" && t != "time.Duration" && !isNumericType(t) {
		return fmt.Errorf("Value field of %s is %s, which a metric does not record: use an integer or floating point type, such as int(0) or float64(0), or time.Duration(0)", ft.name, t)
	}
	if ft.kind == "Metric" && metricKind(ft.attrs["Kind"]) == "histogram" && len(bucketElements(ft.attrs["Buckets"])) == 0 {
		return fmt.Errorf("Buckets field of %s is required for a histogram: set the upper bounds of its buckets, such as []float64{0.1, 1, 10}", ft.name)
	}
	if ft.kind == "Metric" && attrString(ft.attrs, "OTelName") == "" {
		return fmt.Errorf("OTelName field of %s is required: set it to the name of your application followed by that of the metric, such as \"myapplication_%s\"", ft.name, snakeCase(ft.name))
	}
	return nil
}

// isNumericType returns whether name is one of Go's predeclared integer or floating point types.
func isNumericType(name string) bool {
	obj, ok := types.Universe.Lookup(name).(*types.TypeName)
	if !ok {
		return false
	}
	basic, ok := obj.Type().(*types.Basic)
	return ok && basic.Info()&(types.IsInteger|types.IsFloat) != 0
}

// isPredeclaredType returns whether name is one of Go's predeclared types, such as int or error.
func isPredeclaredType(name string) bool {
	_, ok := types.Universe.Lookup(name).(*types.TypeName)
	return ok
}

// validateConversion rejects a Value written as a call that does not convert to a type genservice can write in
// generated code: a call to a function, such as new(int) or a function of the api package, or a conversion to a
// pointer type, such as (*P)(nil). A bare name passes when it is a predeclared type or a type the api package
// declares. A qualified name, such as time.Duration, passes unchecked, since telling a type from a function of
// another package takes type-checking.
func validateConversion(svc *service, feature string, e ast.Expr) error {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	fun := call.Fun
	for {
		paren, ok := fun.(*ast.ParenExpr)
		if !ok {
			break
		}
		fun = paren.X
	}
	switch t := fun.(type) {
	case *ast.StarExpr:
		return fmt.Errorf("Value field of %s is %s, a pointer: write a zero value of the type itself, such as %s{}", feature, exprSource(svc.fset, e), exprString(t.X))
	case *ast.Ident:
		_, declared := svc.nonStructs[t.Name]
		if !isPredeclaredType(t.Name) && svc.structs[t.Name] == nil && !declared {
			return fmt.Errorf("Value field of %s is %s, a call to %s rather than a conversion to a type: write a zero value of the type, such as int(0) or MyStruct{}", feature, exprSource(svc.fset, e), t.Name)
		}
	}
	if fun != call.Fun {
		return fmt.Errorf("Value field of %s is %s: write the conversion without the parentheses around its type", feature, exprSource(svc.fset, e))
	}
	return nil
}

// isNilIdent reports whether e is the identifier nil.
func isNilIdent(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

// isStringLit reports whether e is a string literal.
func isStringLit(e ast.Expr) bool {
	bl, ok := e.(*ast.BasicLit)
	return ok && bl.Kind == token.STRING
}

// isStringLitOf reports whether e is a string literal whose value is one of values.
func isStringLitOf(e ast.Expr, values ...string) bool {
	return isStringLit(e) && slices.Contains(values, stringLitValue(e.(*ast.BasicLit)))
}

// isBoolLit reports whether e is the identifier true or false.
func isBoolLit(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && (id.Name == "true" || id.Name == "false")
}

// isDefineConst reports whether e is one of the named constants of the define package, e.g. define.None.
func isDefineConst(e ast.Expr, names ...string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "define" && slices.Contains(names, sel.Sel.Name)
}

// isNumericLit reports whether e is a numeric literal, possibly signed or combined by a binary operator.
func isNumericLit(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.BasicLit:
		return t.Kind == token.INT || t.Kind == token.FLOAT
	case *ast.UnaryExpr:
		return (t.Op == token.SUB || t.Op == token.ADD) && isNumericLit(t.X)
	case *ast.BinaryExpr:
		return isNumericLit(t.X) && isNumericLit(t.Y)
	}
	return false
}

// isSliceLitOf reports whether e is a composite literal whose every element satisfies elem.
func isSliceLitOf(e ast.Expr, elem func(ast.Expr) bool) bool {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return false
	}
	for _, elt := range cl.Elts {
		if !elem(elt) {
			return false
		}
	}
	return true
}

// validateMagicFields rejects a magic HTTP field of a function or an event that is not tagged json:"-", since it would
// also be sent among the other arguments, and a request body with a method that has none, since it would not be sent.
func validateMagicFields(svc *service, ft feature) error {
	if ft.kind != "Function" && ft.kind != "OutboundEvent" {
		return nil
	}
	for _, magic := range []struct{ typ, goName string }{
		{ft.in, "HTTPRequestBody"},
		{ft.out, "HTTPResponseBody"},
		{ft.out, "HTTPStatusCode"},
	} {
		for _, x := range svc.fieldsOf(magic.typ) {
			if x.goName != magic.goName {
				continue
			}
			if x.jsonName != "" {
				return fmt.Errorf("magic field %s of %s must be tagged json:\"-\"", x.goName, ft.name)
			}
			method := attrString(ft.attrs, "Method")
			if magic.goName == "HTTPRequestBody" && !httpx.MethodWithBody(method) {
				return fmt.Errorf("magic field %s of %s is not sent with the method %s", x.goName, ft.name, method)
			}
		}
	}
	return nil
}

// validateOutputTags rejects a field of a feature's Out whose json tag leaves out a value that is zero or empty, which the
// caller could then not tell from one that is missing, and a pointer whose tag does not leave out nil.
func validateOutputTags(svc *service, ft feature) error {
	if !carrierKinds[ft.kind] {
		return nil
	}
	for _, x := range svc.fieldsOf(ft.out) {
		if x.jsonName == "" {
			continue // A magic field
		}
		if strings.HasPrefix(x.typ, "*") {
			if !x.omitZero || x.omitEmpty {
				return fmt.Errorf("Out field %s of %s is a pointer, whose json tag must have omitzero and not omitempty, so that only a nil is left out of the reply", x.goName, ft.name)
			}
			continue
		}
		if x.omitZero || x.omitEmpty {
			return fmt.Errorf("Out field %s of %s must not have omitzero or omitempty in its json tag, so that a caller, such as an LLM, sees a value that is zero or empty: remove the option, or make the field a pointer if it can have no value", x.goName, ft.name)
		}
	}
	return nil
}

// pathArgument matches a path argument of a route.
var pathArgument = regexp.MustCompile(`\{([^/{}]*?)(\.\.\.)?\}`)

// validatePathArguments rejects two routes that differ only in the names of their path arguments, which are the same path
// to OpenAPI.
func validatePathArguments(svc *service) error {
	type routed struct{ feature, route, path string }
	seen := map[string]routed{}
	for _, ft := range svc.features {
		if !routableKinds[ft.kind] {
			continue
		}
		route := attrString(ft.attrs, "Route")
		u, err := httpx.ParseURL(httpx.JoinHostAndPath(svc.hostname, route))
		if err != nil {
			return fmt.Errorf("route of %s: %w", ft.name, err)
		}
		path := pathArgument.ReplaceAllString(u.Path, "{$1}")
		shape := strings.ToLower(u.Hostname()) + ":" + httpx.EffectivePort(u) + pathArgument.ReplaceAllString(path, "{}")
		other, ok := seen[shape]
		if !ok {
			seen[shape] = routed{ft.name, route, path}
		} else if other.path != path {
			return fmt.Errorf("the routes of %s and %s differ only in the names of their path arguments, %s and %s, and are one path to OpenAPI: name the arguments alike", other.feature, ft.name, other.route, route)
		}
	}
	return nil
}

// jsonName returns the name encoding/json marshals a field under: the json tag's name, else the Go name. It
// returns empty for an unexported field or one tagged "-". asString reports the tag's ",string" option.
func jsonName(goName string, tag *ast.BasicLit) (name string, asString bool) {
	if !ast.IsExported(goName) {
		return "", false
	}
	j := jsonTag(tag)
	if j == "-" {
		return "", false
	}
	name, opts, _ := strings.Cut(j, ",")
	if name == "" {
		name = goName
	}
	return name, slices.Contains(strings.Split(opts, ","), "string")
}

// hasJSONOption reports whether a field's json tag carries the option.
func hasJSONOption(tag *ast.BasicLit, option string) bool {
	_, opts, _ := strings.Cut(jsonTag(tag), ",")
	return slices.Contains(strings.Split(opts, ","), option)
}

// jsonTag returns the value of the json key of a field's tag, or empty if it has none.
func jsonTag(tag *ast.BasicLit) string {
	if tag == nil {
		return ""
	}
	unquoted, err := strconv.Unquote(tag.Value)
	if err != nil {
		return ""
	}
	return reflect.StructTag(unquoted).Get("json")
}

// carrierKinds are the feature kinds that declare In and Out structs.
var carrierKinds = map[string]bool{"Function": true, "Task": true, "Workflow": true, "OutboundEvent": true}

// validateCarriers rejects an In or Out of a function, task, workflow or outbound event that is missing, is not a
// struct declared in the api package, or is not named after the feature (FooIn and FooOut for Foo), and such a
// struct with an embedded field. genservice reads only the declared fields of a struct in the package, so any other
// carrier would generate the feature without its inputs or outputs.
func validateCarriers(svc *service, ft feature) error {
	if !carrierKinds[ft.kind] {
		return nil
	}
	for _, side := range []string{"In", "Out"} {
		want := ft.name + side
		e, ok := ft.attrs[side]
		if !ok {
			return fmt.Errorf("%s of %s is required: declare type %s struct in this api package, with no fields if there are none, and set %s: %s{}", side, ft.name, want, side, want)
		}
		cl, ok := e.(*ast.CompositeLit)
		if !ok || cl.Type == nil {
			return fmt.Errorf("%s of %s must be a struct literal such as %s{}, of a struct declared in this api package", side, ft.name, want)
		}
		id, ok := cl.Type.(*ast.Ident)
		if !ok {
			return fmt.Errorf("%s of %s is %s{}, which is not declared in this api package: declare type %s struct here with the fields it needs, and set %s: %s{}", side, ft.name, exprString(cl.Type), want, side, want)
		}
		sd := svc.structs[id.Name]
		if sd == nil {
			if decl, ok := svc.nonStructs[id.Name]; ok {
				what := "a type defined as " + decl.typ
				if decl.alias {
					what = "an alias of " + decl.typ
				}
				return fmt.Errorf("%s of %s is %s, %s: declare %s as a struct with the fields it needs (type %s struct {...})", side, ft.name, id.Name, what, id.Name, id.Name)
			}
			return fmt.Errorf("%s of %s is %s, which is not declared in this api package: declare type %s struct with the fields it needs", side, ft.name, id.Name, id.Name)
		}
		if id.Name != want {
			return fmt.Errorf("%s of %s is %s: name it %s, after the feature, and set %s: %s{}, giving each feature a struct of its own", side, ft.name, id.Name, want, side, want)
		}
		if len(sd.embedded) > 0 {
			return fmt.Errorf("%s struct %s of %s embeds %s, whose fields genservice does not flatten: declare each field explicitly instead", side, id.Name, ft.name, sd.embedded[0].typ)
		}
	}
	return nil
}

// validateStateFields rejects a task or workflow In or Out field that cannot be carried in the flow's state as
// the generated code reads and writes it.
func validateStateFields(svc *service, ft feature) error {
	for _, side := range []struct{ kind, name string }{{"input", ft.in}, {"output", ft.out}} {
		for _, x := range svc.fieldsOf(side.name) {
			if x.jsonName == "" {
				return fmt.Errorf("%s %s of %s does not marshal to JSON (it is unexported or tagged json:\"-\"), so it cannot be carried in the state; remove it", side.kind, x.goName, ft.name)
			}
			if !workflow.IsValidFieldName(x.jsonName) {
				return fmt.Errorf("%s %s of %s maps to state field %q: a state field name is an ASCII letter or underscore followed by ASCII letters, digits, underscores or hyphens", side.kind, x.goName, ft.name, x.jsonName)
			}
			if x.asString {
				return fmt.Errorf("%s %s of %s must not use the json ,string option: the state holds the field as its bare value; remove it", side.kind, x.goName, ft.name)
			}
		}
	}
	return nil
}

// collectConsts records the Hostname, Version, and Description const values that define the service.
func collectConsts(svc *service, f *ast.File) {
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				bl, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					continue
				}
				switch n.Name {
				case "Hostname":
					svc.hostname = stringLitValue(bl)
				case "Name":
					svc.name = stringLitValue(bl)
					svc.hasName = true
				case "Version":
					v, err := strconv.Atoi(bl.Value)
					if err == nil {
						svc.version = v
						svc.hasVersion = true
					}
				case "Description":
					svc.description = stringLitValue(bl)
					svc.hasDescription = true
				}
			}
		}
	}
}

// collectFeatures records every feature, each declared as var X = define.<Kind>{...} at the package level. It returns
// an error if the file mentions a kind of feature in any other form, which would otherwise go missing.
func collectFeatures(svc *service, f *ast.File, file *fileImports) error {
	declared := map[*ast.SelectorExpr]bool{}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
				continue
			}
			cl, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				continue
			}
			sel, ok := cl.Type.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "define" || !defineKinds[sel.Sel.Name] {
				continue
			}
			ft := feature{name: vs.Names[0].Name, kind: sel.Sel.Name, attrs: attrsOf(cl), file: file}
			ft.doc = cleanDoc(vs.Doc, gen.Doc)
			ft.in = carrierName(ft.attrs["In"])
			ft.out = carrierName(ft.attrs["Out"])
			if ft.kind == "InboundEvent" {
				ft.srcPkg, ft.srcEvent = sourceOf(ft.attrs["Source"])
			}
			svc.features = append(svc.features, ft)
			declared[sel] = true
		}
	}
	var err error
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || err != nil || declared[sel] {
			return err == nil
		}
		pkg, ok := sel.X.(*ast.Ident)
		if ok && pkg.Name == "define" && defineKinds[sel.Sel.Name] {
			pos := svc.fset.Position(sel.Pos())
			err = fmt.Errorf("%s:%d: declare a feature as var MyFeature = define.%s{...}, at the package level, one name to a var, with no type, pointer or function around the literal: genservice recognizes no other use of define.%s in an api package", filepath.Base(pos.Filename), pos.Line, sel.Sel.Name, sel.Sel.Name)
		}
		return err == nil
	})
	return err
}

// attrsOf returns the keyed fields of a composite literal (Method, RequiredClaims, Default, Kind, ...).
func attrsOf(cl *ast.CompositeLit) map[string]ast.Expr {
	out := map[string]ast.Expr{}
	for _, elt := range cl.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		out[key.Name] = kv.Value
	}
	return out
}

// carrierName returns the type name of an In or Out carrier written as a composite literal, such as FooIn{}, or "".
func carrierName(e ast.Expr) string {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return ""
	}
	return exprString(cl.Type)
}

// sourceOf returns the package alias and event name of an InboundEvent's Source (e.g. for
// Source: eventsourceapi.OnRegistered it returns "eventsourceapi", "OnRegistered").
func sourceOf(e ast.Expr) (pkg, name string) {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return "", ""
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", ""
	}
	return x.Name, sel.Sel.Name
}

// fieldsOf returns the fields of the named struct, or nil if the name is empty or the struct has none.
func (svc *service) fieldsOf(name string) []fieldDef {
	if sd := svc.structs[name]; sd != nil {
		return sd.fields
	}
	return nil
}

// exprSource renders an expression node back to Go source (e.g. "10 * time.Second", "[]float64{1, 2}").
func exprSource(fset *token.FileSet, e ast.Expr) string {
	if e == nil {
		return ""
	}
	var b strings.Builder
	err := printer.Fprint(&b, fset, e)
	if err != nil {
		return ""
	}
	return b.String()
}

// attrString returns the unquoted value of a string-literal attribute, or "".
func attrString(attrs map[string]ast.Expr, key string) string {
	e, ok := attrs[key]
	if !ok {
		return ""
	}
	bl, ok := e.(*ast.BasicLit)
	if !ok {
		return ""
	}
	return stringLitValue(bl)
}

// stringLitValue returns the value of a string literal as the compiler reads it (strconv.Unquote): a raw string
// is taken literally, and an interpreted one is unescaped, so \n in a multi-line default or \" in a requiredClaims
// regexp resolves to its real character. A quote character inside the literal is part of the value. It returns ""
// for a literal of another kind.
func stringLitValue(bl *ast.BasicLit) string {
	if bl.Kind != token.STRING {
		return ""
	}
	s, err := strconv.Unquote(bl.Value)
	if err != nil {
		return ""
	}
	return s
}

// attrBool reports whether the attribute is the identifier true.
func attrBool(attrs map[string]ast.Expr, key string) bool {
	id, ok := attrs[key].(*ast.Ident)
	return ok && id.Name == "true"
}

// carrierTypeName returns the type carried by a value carrier: int(0) -> "int", MyStruct{} ->
// "MyStruct", time.Duration(0) -> "time.Duration", or the Go type of a bare literal: 0 -> "int",
// 0.0 -> "float64", "" -> "string", false -> "bool". Empty if the expression is not a carrier.
func carrierTypeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.CallExpr:
		return exprString(t.Fun)
	case *ast.CompositeLit:
		return exprString(t.Type)
	case *ast.BasicLit:
		switch t.Kind {
		case token.INT:
			return "int"
		case token.FLOAT:
			return "float64"
		case token.STRING:
			return "string"
		}
	case *ast.Ident:
		if t.Name == "true" || t.Name == "false" {
			return "bool"
		}
	}
	return ""
}

// stringSlice returns the string literals of a []string composite literal, e.g. []string{"a","b"}.
func stringSlice(e ast.Expr) []string {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var out []string
	for _, elt := range cl.Elts {
		bl, ok := elt.(*ast.BasicLit)
		if ok {
			out = append(out, stringLitValue(bl))
		}
	}
	return out
}

// metricKind resolves a Metric's Kind: define.Counter -> "counter", or a bare string literal.
func metricKind(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.SelectorExpr:
		return strings.ToLower(t.Sel.Name)
	case *ast.BasicLit:
		return stringLitValue(t)
	}
	return ""
}

// loadBalancingValue resolves a LoadBalancing field: define.None -> "none", define.Default ->
// "default", a bare string -> that string, absent/empty -> "".
func loadBalancingValue(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.SelectorExpr:
		switch t.Sel.Name {
		case "None":
			return "none"
		case "Default":
			return "default"
		}
	case *ast.BasicLit:
		return stringLitValue(t)
	}
	return ""
}

// cleanDoc extracts the godoc text from the first non-nil comment group, trimmed.
func cleanDoc(groups ...*ast.CommentGroup) string {
	for _, g := range groups {
		if g != nil {
			return strings.TrimSpace(g.Text())
		}
	}
	return ""
}

// exprString renders a type expression as Go source.
func exprString(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return exprString(t.X) + "." + t.Sel.Name
	case *ast.StarExpr:
		return "*" + exprString(t.X)
	case *ast.ArrayType:
		if t.Len == nil {
			return "[]" + exprString(t.Elt)
		}
		return "[" + exprString(t.Len) + "]" + exprString(t.Elt)
	case *ast.MapType:
		return "map[" + exprString(t.Key) + "]" + exprString(t.Value)
	case *ast.InterfaceType:
		if len(t.Methods.List) == 0 {
			return "any"
		}
		return fmt.Sprintf("%T", e)
	case *ast.BasicLit:
		// The length of an array, in decimal so that it holds no letters, which qualifyTypes would take for a type
		n, err := strconv.ParseInt(t.Value, 0, 64)
		if err != nil {
			return fmt.Sprintf("%T", e)
		}
		return strconv.FormatInt(n, 10)
	case *ast.IndexExpr:
		return exprString(t.X) + "[" + exprString(t.Index) + "]"
	case *ast.IndexListExpr:
		args := make([]string, len(t.Indices))
		for i, arg := range t.Indices {
			args[i] = exprString(arg)
		}
		return exprString(t.X) + "[" + strings.Join(args, ", ") + "]"
	case *ast.Ellipsis:
		return "..." + exprString(t.Elt)
	default:
		return fmt.Sprintf("%T", e)
	}
}

// featureRefs returns the import references of the In/Out struct fields of the features whose kind is in kinds.
// A nil kinds set includes every feature; callers pass the subset whose In/Out they render.
func featureRefs(svc *service, kinds map[string]bool) []importRef {
	var refs []importRef
	for _, f := range svc.features {
		if kinds == nil || kinds[f.kind] {
			refs = append(refs, refsOf(svc.fieldsOf(f.in), svc.fieldsOf(f.out))...)
		}
	}
	return refs
}

// selectorsIn returns the leading identifiers of any pkg.Type selectors in a rendered type string.
func selectorsIn(typ string) []string {
	var out []string
	seen := map[string]bool{}
	i := 0
	for i < len(typ) {
		c := typ[i]
		if !isIdentStart(c) {
			i++
			continue
		}
		j := i
		for j < len(typ) && isIdentCont(typ[j]) {
			j++
		}
		ident := typ[i:j]
		if j < len(typ) && typ[j] == '.' && !seen[ident] {
			seen[ident] = true
			out = append(out, ident)
		}
		i = j + 1
	}
	return out
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentCont(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// qualifyTypes prefixes bare type identifiers in a Go type expression with the package alias, leaving
// builtins, already-qualified selectors, and keywords alone. In/Out struct fields are declared inside
// the api package; rendered into the service package (intermediate.go, mock.go) a bare domain type like
// Applicant must become apiPkg.Applicant. An empty apiPkg returns typ unchanged.
func qualifyTypes(typ, apiPkg string) string {
	if apiPkg == "" {
		return typ
	}
	var sb strings.Builder
	i := 0
	for i < len(typ) {
		c := typ[i]
		if !isIdentStart(c) {
			sb.WriteByte(c)
			i++
			continue
		}
		j := i
		for j < len(typ) && isIdentCont(typ[j]) {
			j++
		}
		ident := typ[i:j]
		precededByDot := i > 0 && typ[i-1] == '.'
		followedByDot := j < len(typ) && typ[j] == '.'
		if precededByDot || followedByDot || types.Universe.Lookup(ident) != nil || token.IsKeyword(ident) {
			sb.WriteString(ident)
		} else {
			sb.WriteString(apiPkg)
			sb.WriteByte('.')
			sb.WriteString(ident)
		}
		i = j
	}
	return sb.String()
}

// kebabCase converts a PascalCase or camelCase identifier to kebab-case.
func kebabCase(s string) string {
	return delimitedCase(s, '-')
}

// snakeCase converts a PascalCase or camelCase identifier to snake_case.
func snakeCase(s string) string {
	return delimitedCase(s, '_')
}

// delimitedCase lowers the capitals of an identifier, separating each from what precedes it with delim.
func delimitedCase(s string, delim byte) string {
	var sb strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				sb.WriteByte(delim)
			}
			r += 'a' - 'A'
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// pascalCase capitalizes the first letter of s, the cheap "PascalCase of a lowercase package name" form
// used to build the mock test function name. Vanity-cased package dirs come out naively (chatgptllm ->
// Chatgptllm).
func pascalCase(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if r[0] >= 'a' && r[0] <= 'z' {
		r[0] = r[0] - ('a' - 'A')
	}
	return string(r)
}

// lowerFirst lowercases the leading run of capitals, leaving the last capital of an acronym run that
// is followed by lowercase. HTTPRequestBody -> httpRequestBody, SSN -> ssn, ApplicantName -> applicantName.
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	if !isUpperRune(r[0]) {
		return s
	}
	end := 1
	for end < len(r) && isUpperRune(r[end]) {
		end++
	}
	if end < len(r) {
		end--
		if end < 1 {
			end = 1
		}
	}
	for i := 0; i < end; i++ {
		r[i] = r[i] - 'A' + 'a'
	}
	return string(r)
}

func isUpperRune(r rune) bool { return r >= 'A' && r <= 'Z' }
