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
	"cmp"
	"fmt"
	"go/ast"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// importRef is a package that generated code refers to: the name it refers to the package by, its import path, and
// whether the api package imports it under that name as an alias, as generated code then does too.
type importRef struct {
	name    string
	path    string
	aliased bool
}

// pathRef is a framework import, which generated code refers to by the name its path suggests.
func pathRef(path string) importRef {
	return importRef{name: pathPackageName(path), path: path}
}

// pathPackageName returns the name a package at path is taken to declare: the last element of the path, or the
// element before a major version element, as in math/rand/v2 or github.com/golang-jwt/jwt/v5.
func pathPackageName(path string) string {
	elems := strings.Split(path, "/")
	name := elems[len(elems)-1]
	if len(elems) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
		name = elems[len(elems)-2]
	}
	return name
}

// importSet collects the imports of a generated file, one per name and path. The value reports whether the import
// is written with its alias.
type importSet map[[2]string]bool

// add adds the imports of refs.
func (s importSet) add(refs ...importRef) {
	for _, r := range refs {
		k := [2]string{r.name, r.path}
		s[k] = s[k] || r.aliased
	}
}

// addPaths adds framework imports, each under the name its path suggests.
func (s importSet) addPaths(paths ...string) {
	for _, p := range paths {
		s.add(pathRef(p))
	}
}

// merge adds the imports of other.
func (s importSet) merge(other importSet) {
	for k, aliased := range other {
		s[k] = s[k] || aliased
	}
}

// lines renders the set as import specs, partitioned into the std and external groups, each sorted by path.
func (s importSet) lines() importLines {
	// Sort as gofmt does: by path, then by the alias written, which is empty for an unaliased import
	written := func(k [2]string) string {
		if s[k] {
			return k[0]
		}
		return ""
	}
	keys := slices.Collect(maps.Keys(s))
	slices.SortFunc(keys, func(a, b [2]string) int {
		return cmp.Or(strings.Compare(a[1], b[1]), strings.Compare(written(a), written(b)))
	})
	var lines importLines
	for _, k := range keys {
		spec := strconv.Quote(k[1])
		if s[k] {
			spec = k[0] + " " + spec
		}
		if isStdlib(k[1]) {
			lines.Std = append(lines.Std, spec)
		} else {
			lines.Ext = append(lines.Ext, spec)
		}
	}
	return lines
}

// importLines holds the import specs of a generated file, such as "time" or jwt "github.com/golang-jwt/jwt/v5", in
// the std and external groups.
type importLines struct {
	Std []string
	Ext []string
}

// fileImports is one file of the api package and its imports, which the package qualifiers in that file resolve
// against.
type fileImports struct {
	name  string
	specs []fileImport
}

// fileImport is one import of a file: its alias, empty when it has none, and its path.
type fileImport struct {
	alias string
	path  string
}

// importsOf returns the imports of a parsed file.
func importsOf(name string, f *ast.File) *fileImports {
	fi := &fileImports{name: name}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		fi.specs = append(fi.specs, fileImport{alias: alias, path: path})
	}
	return fi
}

// checkTimeImports rejects an import of a file that binds the name time to anything but the standard time package,
// or the standard time package to another name. Generated code imports the time package as time.
func checkTimeImports(file *fileImports) error {
	for _, s := range file.specs {
		if s.alias == "_" || s.alias == "." {
			continue
		}
		name := s.alias
		if name == "" {
			name = pathPackageName(s.path)
		}
		switch {
		case s.path == "time" && name != "time":
			return fmt.Errorf("%s: import the time package without an alias, not as %s: generated code imports it as time", file.name, name)
		case s.path != "time" && name == "time":
			return fmt.Errorf("%s: import %s under an alias other than time: generated code imports the standard time package as time", file.name, s.path)
		}
	}
	return nil
}

// checkDefineImport rejects an alias on the define package, whose declarations genservice recognizes by the name
// define.
func checkDefineImport(file *fileImports) error {
	for _, s := range file.specs {
		if s.path == impDefine && s.alias != "" && s.alias != "define" && s.alias != "_" {
			return fmt.Errorf("%s: import %s without an alias: genservice recognizes the features by the name define", file.name, s.path)
		}
	}
	return nil
}

// resolve returns the import of file that binds qualifier q: the import aliased q, or else the unaliased import whose
// path suggests q (pathPackageName). A package whose name is not the one its path suggests must be aliased in the
// api package.
func resolve(file *fileImports, q string) (importRef, error) {
	var bare, suggested []string
	for _, s := range file.specs {
		switch {
		case s.alias == q:
			return importRef{name: q, path: s.path, aliased: true}, nil
		case s.alias != "":
		case pathPackageName(s.path) == q:
			suggested = append(suggested, s.path)
		default:
			bare = append(bare, s.path)
		}
	}
	switch len(suggested) {
	case 1:
		return importRef{name: q, path: suggested[0]}, nil
	case 0:
		hint := ""
		if len(bare) > 0 {
			hint = fmt.Sprintf(" (among %s)", strings.Join(bare, ", "))
		}
		return importRef{}, fmt.Errorf("%s: no import binds %s by its path: import the package that declares %s%s under the alias %s", file.name, q, q, hint, q)
	}
	return importRef{}, fmt.Errorf("%s: imports %s all suggest the name %s: import the one meant under the alias %s", file.name, strings.Join(suggested, ", "), q, q)
}

// resolveAll resolves the qualifiers of everything generated code copies from the api package, each in the file that
// declares it: the field types of the In and Out structs of the features, the value types of configs and metrics,
// and the source package of each inbound event.
func (svc *service) resolveAll() error {
	resolveExpr := func(file *fileImports, typ string) ([]importRef, error) {
		// exprString writes a node it cannot render as its AST type, such as *ast.StructType
		if strings.Contains(typ, "*ast.") {
			return nil, fmt.Errorf("%s: genservice cannot write the type %s in generated code; declare it as a named type in the api package", file.name, typ)
		}
		var refs []importRef
		for _, q := range selectorsIn(typ) {
			ref, err := resolve(file, q)
			if err != nil {
				return nil, err
			}
			refs = append(refs, ref)
		}
		return refs, nil
	}
	resolved := map[*structDef]bool{}
	for i := range svc.features {
		ft := &svc.features[i]
		for _, name := range []string{ft.in, ft.out} {
			sd := svc.structs[name]
			if sd == nil || resolved[sd] {
				continue
			}
			resolved[sd] = true
			for j := range sd.fields {
				refs, err := resolveExpr(sd.file, sd.fields[j].typ)
				if err != nil {
					return fmt.Errorf("field %s of %s: %w", sd.fields[j].goName, sd.name, err)
				}
				sd.fields[j].refs = refs
			}
		}
		if ft.kind == "Config" || ft.kind == "Metric" {
			refs, err := resolveExpr(ft.file, carrierTypeName(ft.attrs["Value"]))
			if err != nil {
				return fmt.Errorf("value of %s: %w", ft.name, err)
			}
			ft.valueRefs = refs
		}
		if ft.kind == "InboundEvent" && ft.srcPkg != "" {
			ref, err := resolve(ft.file, ft.srcPkg)
			if err != nil {
				return fmt.Errorf("source of %s: %w", ft.name, err)
			}
			ft.srcRef = ref
		}
	}
	return nil
}

// refsOf returns the import references of the fields' types.
func refsOf(fields ...[]fieldDef) []importRef {
	var refs []importRef
	for _, group := range fields {
		for _, fld := range group {
			refs = append(refs, fld.refs...)
		}
	}
	return refs
}
