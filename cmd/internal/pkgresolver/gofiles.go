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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// GoFiles returns the paths of the non-test .go files of the microservice at dir, its subdirectories included, in
// lexical order. It leaves out the *api package of the microservice, and that of any microservice nested in it, and the
// directories that are named testdata or start with a dot or an underscore. It does not apply build constraints, so a file
// that the build leaves out is included.
func GoFiles(dir string) (paths []string, err error) {
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path == dir {
				return nil
			}
			if name == "testdata" || name[0] == '.' || name[0] == '_' {
				return filepath.SkipDir
			}
			_, err := os.Stat(filepath.Join(path, "definition.go"))
			if err == nil && isAPIPackageName(name) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			paths = append(paths, path)
		}
		return nil
	})
	return paths, err
}
