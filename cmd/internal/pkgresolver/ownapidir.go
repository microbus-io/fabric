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

// Package pkgresolver finds the module of a directory, the Go files of a microservice and its *api package, for the
// framework's generators that read source code.
package pkgresolver

import (
	"os"
	"path/filepath"
	"strings"
)

// isAPIPackageName reports whether name follows the *api package naming convention.
func isAPIPackageName(name string) bool {
	return strings.HasSuffix(name, "api") && name != "api"
}

// OwnAPIDir returns the directory of the *api package of the microservice at serviceDir: its first subdirectory, in
// lexical order, whose name ends in "api" and which holds a definition.go. A subdirectory named just "api" does not count.
// OwnAPIDir returns "" without an error if there is none.
func OwnAPIDir(serviceDir string) (string, error) {
	entries, err := os.ReadDir(serviceDir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !e.IsDir() || !isAPIPackageName(e.Name()) {
			continue
		}
		dir := filepath.Join(serviceDir, e.Name())
		_, err := os.Stat(filepath.Join(dir, "definition.go"))
		if err == nil {
			return dir, nil
		}
	}
	return "", nil
}
