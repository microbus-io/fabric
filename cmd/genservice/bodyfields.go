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
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"slices"
	"strings"
)

// validateBodyArguments rejects an argument of a function or an event that has the name of a field of its HTTPRequestBody, so
// that each name stands for one value. dir is the directory of the api package.
func validateBodyArguments(svc *service, ft feature, dir string) error {
	if ft.kind != "Function" && ft.kind != "OutboundEvent" {
		return nil
	}
	args := svc.fieldsOf(ft.in)
	for _, body := range args {
		if body.goName != "HTTPRequestBody" || len(args) == 1 {
			continue
		}
		names, err := svc.bodyFieldNames(body.typ, svc.structs[ft.in].file, dir)
		if err != nil {
			return fmt.Errorf("httpRequestBody of %s: %w", ft.name, err)
		}
		for _, arg := range args {
			if arg.jsonName == "" || !slices.Contains(names, arg.jsonName) {
				continue
			}
			return fmt.Errorf("argument %s of %s has the name of a field of its httpRequestBody, and each name must stand for one value: rename the argument, such as to %s, in %s, its json tag, the handler if there is one, and the Route if it is in the path", arg.jsonName, ft.name, lowerFirst(typeName(body.typ))+arg.goName, ft.in)
		}
	}
	return nil
}

// baseType returns the name of a rendered type without its pointer and its type arguments. It is not the name of a type
// if typ is a list or a map.
func baseType(typ string) string {
	typ, _, _ = strings.Cut(strings.TrimLeft(typ, "*"), "[")
	return typ
}

// typeName returns the name of a rendered type without its package, its pointer and its type arguments.
func typeName(typ string) string {
	typ = baseType(typ)
	return typ[strings.LastIndex(typ, ".")+1:]
}

// structRef is a struct and the package that declares it.
type structRef struct {
	pkg *service
	def *structDef
}

// bodyFieldNames returns the names in JSON of the fields of the type typ, as rendered from file, and of the structs that it
// embeds, or none if it is not a struct. dir is the directory from which other packages are found.
func (svc *service) bodyFieldNames(typ string, file *fileImports, dir string) (names []string, err error) {
	body, err := svc.findStruct(typ, file, dir)
	if err != nil {
		return nil, err
	}
	visited := map[*structDef]bool{
		nil: true, // Not a struct
	}
	pending := []structRef{body}
	for len(pending) > 0 {
		s := pending[0]
		pending = pending[1:]
		if visited[s.def] {
			continue
		}
		visited[s.def] = true
		for _, x := range s.def.fields {
			names = append(names, x.jsonName)
		}
		for _, x := range s.def.embedded {
			if x.jsonName != "" {
				names = append(names, x.jsonName) // Is a field of its own
				continue
			}
			child, err := s.pkg.findStruct(x.typ, s.def.file, dir)
			if err != nil {
				return nil, err
			}
			if child.def == nil && ast.IsExported(typeName(x.typ)) {
				names = append(names, typeName(x.typ)) // Not a struct, so a field by the name of its type
				continue
			}
			pending = append(pending, child)
		}
	}
	return names, nil
}

// findStruct returns the struct that the type typ, as rendered from file, stands for. It follows aliases and defined types,
// also into other packages. The struct has no def if the type is of another kind, or if its package has another name than its
// path suggests, which only generated code must resolve.
func (svc *service) findStruct(typ string, file *fileImports, dir string) (structRef, error) {
	typ = baseType(typ)
	qualifier, name, qualified := strings.Cut(typ, ".")
	if qualified {
		ref, err := resolve(file, qualifier)
		if err != nil {
			return structRef{}, nil
		}
		other, err := parseTypes(ref.path, dir)
		if err != nil {
			return structRef{}, err
		}
		return other.findStruct(name, nil, dir)
	}
	decl, ok := svc.nonStructs[typ]
	if ok {
		return svc.findStruct(decl.typ, decl.file, dir)
	}
	return structRef{pkg: svc, def: svc.structs[typ]}, nil
}

// parseTypes reads the type declarations of the package that code in dir imports by path, which need not be an api package.
func parseTypes(path string, dir string) (*service, error) {
	cmd := exec.Command("go", "list", "-f",
		`{{range .GoFiles}}{{$.Dir}}/{{.}}{{"\n"}}{{end}}{{range .CgoFiles}}{{$.Dir}}/{{.}}{{"\n"}}{{end}}`, "--", path)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = bytes.TrimSpace(ee.Stderr)
		}
		return nil, fmt.Errorf("go list %s: %w: %s", path, err, stderr)
	}
	svc := &service{
		structs:    map[string]*structDef{},
		nonStructs: map[string]typeDecl{},
	}
	for file := range strings.Lines(strings.TrimSpace(string(out))) {
		file = strings.TrimSpace(file)
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		collectStructs(svc, f, importsOf(file, f))
	}
	return svc, nil
}
