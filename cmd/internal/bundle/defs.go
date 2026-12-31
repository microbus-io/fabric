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
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
)

// apiPackage is the *api package of a microservice.
type apiPackage struct {
	path     string
	hostname string
	defs     map[string]Def // by the name of the feature
}

// Def is a feature that a definition.go declares. The method and the route are as definition.go writes them, and empty for
// a feature that has none, such as a config.
type Def struct {
	Kind   string // the name of its type in the define package, such as Function
	Method string
	Route  string
}

// readAPIPackage reads the definition.go in dir, or returns nil if there is none, or it declares no Hostname: the
// package is not the *api package of a microservice. Each define.* var gives its method and route, and the kinds that
// have neither, such as configs, give an empty def.
func readAPIPackage(path string, dir string) (*apiPackage, error) {
	fileName := filepath.Join(dir, "definition.go")
	_, err := os.Stat(fileName)
	if os.IsNotExist(err) {
		return nil, nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), fileName, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	api := &apiPackage{path: path, defs: map[string]Def{}}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if gen.Tok == token.CONST && name.Name == "Hostname" {
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok {
						return nil, fmt.Errorf("%s: write the Hostname constant as a single string literal", fileName)
					}
					api.hostname, _ = strconv.Unquote(lit.Value)
					continue
				}
				cl, ok := vs.Values[i].(*ast.CompositeLit)
				if gen.Tok != token.VAR || !ok {
					continue
				}
				sel, ok := cl.Type.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "define" {
					continue
				}
				d := Def{Kind: sel.Sel.Name}
				for _, elt := range cl.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, _ := kv.Key.(*ast.Ident)
					val, _ := kv.Value.(*ast.BasicLit)
					if key == nil || val == nil {
						continue
					}
					switch key.Name {
					case "Method":
						d.Method, _ = strconv.Unquote(val.Value)
					case "Route":
						d.Route, _ = strconv.Unquote(val.Value)
					}
				}
				api.defs[name.Name] = d
			}
		}
	}
	if api.hostname == "" {
		return nil, nil
	}
	return api, nil
}
