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

package pkgresolver

import (
	"go/ast"
	"strconv"
	"strings"
)

// APIImports returns the import path of each *api package that a file imports, by the name the file gives it. An import
// counts as an *api package when its path or its alias names one, so a renamed import such as fm ".../foremanapi" is
// included. Aliases are scoped to a file: two files of a package may bind the same alias to different paths.
func APIImports(f *ast.File) map[string]string {
	imports := map[string]string{}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		base := path[strings.LastIndex(path, "/")+1:]
		alias := base
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias == "_" || alias == "." || !isAPIPackageName(base) && !isAPIPackageName(alias) {
			continue
		}
		imports[alias] = path
	}
	return imports
}

// isAPIPackageName reports whether name follows the *api package naming convention.
func isAPIPackageName(name string) bool {
	return strings.HasSuffix(name, "api") && name != "api"
}
