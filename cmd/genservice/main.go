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

/*
Genservice generates the boilerplate of a microservice from the definition.go of its api package: client.go,
intermediate.go, mock.go, mock_test.go and manifest.yaml. Run it after each change to definition.go.

Usage:

	genservice [-check] <dir> [<dir>...]

Each dir is the directory of a microservice. The api package is in a subdirectory of the same name with the suffix api,
such as orders/ordersapi/definition.go for the directory orders.

Genservice also updates the hand-written code of the microservice. It sets the godoc of the handler of each feature to the
description of the feature in definition.go, and adds a placeholder to service.go for a handler that is missing, and to
service_test.go for a test that is missing. It never changes the body of a handler or a test.

With -check, genservice writes nothing, and exits with code 2 if any file is out of date, which suits CI. It exits with
code 1 on an error, and 0 when everything is current.
*/
package main

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/microbus-io/fabric/cmd/internal/pkgresolver"
)

// output is one file the generator produces: its path and gofmt'd/serialized content.
type output struct {
	path    string
	content []byte
}

func main() {
	check := false
	var dirs []string
	for _, arg := range os.Args[1:] {
		switch arg {
		case "-check", "--check":
			check = true
		default:
			dirs = append(dirs, arg)
		}
	}
	if len(dirs) == 0 {
		fmt.Fprintln(os.Stderr, "usage: genservice [-check] <dir> [<dir>...]")
		os.Exit(2)
	}

	stale := false
	for _, dir := range dirs {
		outs, err := emitAll(dir, time.Now().UTC().Format(time.RFC3339))
		if err != nil {
			fmt.Fprintf(os.Stderr, "genservice: %s: %v\n", dir, err)
			os.Exit(1)
		}
		for _, o := range outs {
			existing, err := os.ReadFile(o.path)
			if err == nil && bytes.Equal(existing, o.content) {
				continue
			}
			if check {
				fmt.Fprintf(os.Stderr, "genservice: %s is out of date\n", o.path)
				stale = true
				continue
			}
			err = os.WriteFile(o.path, o.content, 0o644)
			if err != nil {
				fmt.Fprintf(os.Stderr, "genservice: %s: %v\n", o.path, err)
				os.Exit(1)
			}
			fmt.Printf("genservice: wrote %s\n", o.path)
		}
	}
	if check && stale {
		os.Exit(2)
	}
}

// apiDirOf returns the api package <x>/<x>api of the microservice directory <x>.
func apiDirOf(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	apiDir := filepath.Join(dir, filepath.Base(abs)+"api")
	if !fileExists(filepath.Join(apiDir, "definition.go")) {
		return "", fmt.Errorf("not a microservice directory: %s not found", filepath.Join(apiDir, "definition.go"))
	}
	return apiDir, nil
}

// emitAll returns the files to generate for the microservice directory dir, without writing them. now is the
// RFC 3339 timestamp used for a fresh or content-changed manifest.
func emitAll(dir, now string) ([]output, error) {
	apiDir, err := apiDirOf(dir)
	if err != nil {
		return nil, err
	}
	svc, err := parseService(apiDir)
	if err != nil {
		return nil, err
	}
	modPath, modDir, err := pkgresolver.FindModule(dir)
	if err != nil {
		return nil, err
	}
	apiPath := importPathOf(modPath, modDir, apiDir)
	resourcesPath := importPathOf(modPath, modDir, dir) + "/resources"
	pkgPath := importPathOf(modPath, modDir, dir)
	pkg, err := packageName(dir)
	if err != nil {
		return nil, err
	}
	sources := map[string]*service{}
	resolveSource := func(importPath string) (*service, error) {
		if src, ok := sources[importPath]; ok {
			return src, nil
		}
		srcDir, ok := inModuleDir(modPath, modDir, importPath)
		if !ok {
			return nil, fmt.Errorf("source package %s is outside module %s", importPath, modPath)
		}
		src, err := parseService(srcDir)
		if err != nil {
			return nil, err
		}
		sources[importPath] = src
		return src, nil
	}

	clientPath := filepath.Join(apiDir, "client.go")
	clientSrc, err := emitClient(svc, existingHeader(clientPath))
	if err != nil {
		return nil, err
	}
	interPath := filepath.Join(dir, "intermediate.go")
	interSrc, err := emitIntermediate(svc, pkg, apiPath, resourcesPath, existingHeader(interPath), resolveSource)
	if err != nil {
		return nil, err
	}
	mocks, err := buildMockModel(svc, pkg, apiPath, resolveSource)
	if err != nil {
		return nil, err
	}
	mockPath := filepath.Join(dir, "mock.go")
	mockSrc, err := renderMock(mocks, "mock.txt", existingHeader(mockPath))
	if err != nil {
		return nil, err
	}
	mockTestPath := filepath.Join(dir, "mock_test.go")
	mockTestSrc, err := renderMock(mocks, "mock_test.txt", existingHeader(mockTestPath))
	if err != nil {
		return nil, err
	}
	manifestPath := filepath.Join(dir, "manifest.yaml")
	existingManifest, _ := os.ReadFile(manifestPath)
	manifestSrc, err := emitManifest(svc, pkgPath, now, existingManifest, resolveSource)
	if err != nil {
		return nil, err
	}
	outs := []output{
		{clientPath, clientSrc},
		{interPath, interSrc},
		{mockPath, mockSrc},
		{mockTestPath, mockTestSrc},
		{manifestPath, manifestSrc},
	}
	codeOuts, err := emitServiceCode(dir, svc, apiPath, resolveSource)
	if err != nil {
		return nil, err
	}
	outs = append(outs, codeOuts...)
	testOuts, err := emitServiceTests(dir, pkg, svc, apiPath, resolveSource)
	if err != nil {
		return nil, err
	}
	return append(outs, testOuts...), nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// importPathOf computes the import path of targetDir within the module.
func importPathOf(modulePath, moduleDir, targetDir string) string {
	abs, err := filepath.Abs(targetDir)
	if err != nil {
		return modulePath
	}
	rel, err := filepath.Rel(moduleDir, abs)
	if err != nil || rel == "." {
		return modulePath
	}
	return modulePath + "/" + filepath.ToSlash(rel)
}

// inModuleDir maps an in-module import path to its on-disk directory via string math against the
// module root. Returns false for paths outside the module (which would need `go list` to resolve).
func inModuleDir(modulePath, moduleDir, importPath string) (string, bool) {
	if importPath == modulePath {
		return moduleDir, true
	}
	rest, found := strings.CutPrefix(importPath, modulePath+"/")
	if !found {
		return "", false
	}
	return filepath.Join(moduleDir, filepath.FromSlash(rest)), true
}

// packageName parses the Go package name declared in dir.
func packageName(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.PackageClauseOnly)
		if err != nil {
			return "", err
		}
		return f.Name.Name, nil
	}
	return "", fmt.Errorf("no Go files in %s", dir)
}
