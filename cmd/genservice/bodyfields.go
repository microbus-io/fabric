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
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// validateBodyArguments rejects an argument of a function or an event that has the name of a field of its HTTPRequestBody, so
// that each name stands for one value. dir is the directory of the api package.
func validateBodyArguments(svc *service, ft feature, dir string) error {
	if ft.kind != "Function" && ft.kind != "OutboundEvent" {
		return nil
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	args := svc.fieldsOf(ft.in)
	for _, body := range args {
		if body.goName != "HTTPRequestBody" || len(args) == 1 {
			continue
		}
		names, err := svc.jsonFieldNames(body.typ, svc.structs[ft.in].file, dir)
		if err != nil {
			return fmt.Errorf("httpRequestBody of %s: %w", ft.name, err)
		}
		for _, arg := range args {
			if !slices.Contains(names, arg.jsonName) {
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

// jsonFieldNames returns the names of the fields that encoding/json gives the type typ, as rendered from file, or none if
// it is not a struct. dir is the absolute path from which other packages are found.
func (svc *service) jsonFieldNames(typ string, file *fileImports, dir string) (names []string, err error) {
	root, err := svc.findStruct(typ, file, dir)
	if err != nil || root.def == nil {
		return nil, err
	}
	// As in encoding/json, a name goes to the least deeply embedded field that has it. Of several at that depth, it goes to
	// the only one whose tag gives it, or else to none.
	type occurrences struct{ tagged, untagged int }
	taken := map[string]bool{}
	visited := map[*structDef]bool{}
	level := []structRef{root}
	for len(level) > 0 {
		fields := map[string]occurrences{}
		add := func(name string, tagged bool) {
			n := fields[name]
			if tagged {
				n.tagged++
			} else {
				n.untagged++
			}
			fields[name] = n
		}
		var next []structRef
		embeddings := map[*structDef]int{}
		for _, s := range level {
			visited[s.def] = true
			for _, x := range s.def.fields {
				if x.jsonName != "" {
					add(x.jsonName, x.tagged)
				}
			}
			for _, x := range s.def.embedded {
				child, err := s.pkg.findStruct(x.typ, s.def.file, dir)
				if err != nil {
					return nil, err
				}
				switch {
				case x.jsonName == "-":
				case child.def == nil && !ast.IsExported(typeName(x.typ)):
				case x.jsonName != "":
					add(x.jsonName, true)
				case child.def == nil:
					add(typeName(x.typ), false)
				case !visited[child.def] && embeddings[child.def] < 2: // Two are enough to be ambiguous
					embeddings[child.def]++
					next = append(next, child)
				}
			}
		}
		for name, n := range fields {
			if !taken[name] && (n.tagged == 1 || n.tagged == 0 && n.untagged == 1) {
				names = append(names, name)
			}
			taken[name] = true
		}
		level = next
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
		ctx := build.Default
		ctx.Dir = dir // Where it runs the go command, which finds the packages of the module of dir and its dependencies
		pkg, err := ctx.Import(ref.path, dir, build.FindOnly)
		if err != nil {
			return structRef{}, err
		}
		other, err := parseTypes(pkg.Dir)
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

// parseTypes reads the type declarations of the package in dir, which need not be an api package.
func parseTypes(dir string) (*service, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	svc := &service{
		structs:    map[string]*structDef{},
		nonStructs: map[string]typeDecl{},
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		collectStructs(svc, f, importsOf(path, f))
	}
	return svc, nil
}
