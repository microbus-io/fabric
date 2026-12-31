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
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FindModule returns the path and the absolute root directory of the module that dir is in, from the nearest go.mod at or
// above it. It is an error if there is no go.mod, or if the nearest one has no module line.
func FindModule(dir string) (modulePath string, moduleRoot string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	for d := abs; ; {
		data, err := os.ReadFile(filepath.Join(d, "go.mod"))
		if err == nil {
			modulePath = moduleDirective(string(data))
			if modulePath == "" {
				return "", "", fmt.Errorf("no module line in %s", filepath.Join(d, "go.mod"))
			}
			return modulePath, d, nil
		}
		if !os.IsNotExist(err) {
			return "", "", err
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", "", fmt.Errorf("go.mod not found above %s", dir)
		}
		d = parent
	}
}

// moduleDirective returns the path of the module line of a go.mod, which may be quoted and followed by a comment, or ""
// if there is none.
func moduleDirective(goMod string) string {
	for line := range strings.Lines(goMod) {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "module" {
			continue
		}
		unquoted, err := strconv.Unquote(fields[1])
		if err == nil {
			return unquoted
		}
		return fields[1]
	}
	return ""
}
