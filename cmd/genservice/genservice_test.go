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
	"flag"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
)

// updateGoldens rewrites the committed generated files from genservice output. Run after an intentional
// generator change:
//
//	go test ./cmd/genservice/ -update
var updateGoldens = flag.Bool("update", false, "rewrite committed generated files from genservice output")

// goldenNow is the timestamp passed to emitAll in tests. It never appears in an up-to-date golden:
// emitManifest preserves the committed modifiedAt whenever content is unchanged, so this value only
// surfaces if a manifest actually drifts.
const goldenNow = "2099-01-01T00:00:00Z"

// goldenFixtures are the fixture microservices whose generated files are committed and serve as goldens. Each
// inbound-event source precedes the fixtures that resolve it.
var goldenFixtures = []string{
	"testdata/src",
	"testdata/svc",
	"testdata/configonly",
	"testdata/aliasedsrc",
	"testdata/aliased",
}

// TestGoldens regenerates each fixture and asserts byte equality against its committed output. A
// generator change that alters output fails here with a localized diff; refresh with -update.
func TestGoldens(t *testing.T) {
	for _, dir := range goldenFixtures {
		t.Run(dir, func(t *testing.T) {
			assert := testarossa.For(t)
			outs, err := emitAll(dir, goldenNow)
			if err != nil {
				t.Fatalf("emitAll: %v", err)
			}
			for _, o := range outs {
				want, readErr := os.ReadFile(o.path)
				if *updateGoldens {
					if readErr != nil || !bytes.Equal(want, o.content) {
						if err := os.WriteFile(o.path, o.content, 0o644); err != nil {
							t.Fatalf("update %s: %v", o.path, err)
						}
						t.Logf("updated %s", o.path)
					}
					continue
				}
				if readErr != nil {
					t.Fatalf("read golden %s: %v", o.path, readErr)
				}
				assert.True(bytes.Equal(want, o.content),
					"%s drift (run `go test ./cmd/genservice/ -update`):\n--- want (committed) ---\n%s\n--- got (regenerated) ---\n%s",
					o.path, want, o.content)
			}
		})
	}
}

// TestMicroservicesAreCurrent asserts that the committed generated files of every microservice of the repository are
// what genservice generates, wherever the microservice is.
func TestMicroservicesAreCurrent(t *testing.T) {
	assert := testarossa.For(t)
	root := filepath.Join("..", "..")
	count := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if d.IsDir() || d.Name() != "definition.go" || !strings.HasSuffix(filepath.Dir(path), "api") {
			return nil
		}
		count++
		dir := filepath.Dir(filepath.Dir(path))
		outs, err := emitAll(dir, goldenNow)
		if !assert.NoError(err, dir) {
			return nil
		}
		for _, o := range outs {
			committed, _ := os.ReadFile(o.path)
			assert.True(bytes.Equal(committed, o.content), "%s is out of date (run `go run ./cmd/genservice %s`)", o.path, filepath.ToSlash(strings.TrimPrefix(dir, root+string(filepath.Separator))))
		}
		return nil
	})
	assert.NoError(err)
	assert.NotZero(count)
	t.Logf("%d microservices", count)
}

// TestAPIDirOf asserts that genservice runs on a microservice directory <x> holding <x>api/definition.go, and on no
// other directory.
func TestAPIDirOf(t *testing.T) {
	assert := testarossa.For(t)
	root := t.TempDir()
	for _, api := range []string{"foo/fooapi", "bar/other"} {
		err := os.MkdirAll(filepath.Join(root, api), 0o755)
		assert.NoError(err)
		err = os.WriteFile(filepath.Join(root, api, "definition.go"), []byte("package x\n"), 0o644)
		assert.NoError(err)
	}

	apiDir, err := apiDirOf(filepath.Join(root, "foo"))
	if assert.NoError(err) {
		assert.Equal(filepath.Join(root, "foo/fooapi"), apiDir)
	}
	for _, dir := range []string{"foo/fooapi", "bar", "bar/other"} {
		_, err := apiDirOf(filepath.Join(root, dir))
		assert.Error(err, dir)
	}

	// A relative "." is named after the directory it stands for
	t.Chdir(filepath.Join(root, "foo"))
	apiDir, err = apiDirOf(".")
	if assert.NoError(err) {
		assert.Equal("fooapi", apiDir)
	}
}

// TestNoInternalImports asserts that no generated file imports a package under fabric/internal, which a
// downstream project cannot import.
func TestNoInternalImports(t *testing.T) {
	for _, dir := range goldenFixtures {
		outs, err := emitAll(dir, goldenNow)
		if err != nil {
			t.Fatalf("emitAll: %v", err)
		}
		for _, o := range outs {
			if !strings.HasSuffix(o.path, ".go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), o.path, o.content, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", o.path, err)
			}
			for _, imp := range f.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if strings.HasPrefix(path, "github.com/microbus-io/fabric/internal/") {
					t.Errorf("%s imports %s", o.path, path)
				}
			}
		}
	}
}

// TestFixturesCompile vets the packages of every golden fixture, so a golden that does not compile fails here: go vet
// type-checks each package and its tests, which nothing else does for testdata. It runs the go command, so -short
// skips it.
func TestFixturesCompile(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go command")
	}
	var pkgs []string
	for _, fixture := range goldenFixtures {
		err := filepath.WalkDir(fixture, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			files, err := filepath.Glob(filepath.Join(path, "*.go"))
			if len(files) > 0 {
				pkgs = append(pkgs, "./"+filepath.ToSlash(path))
			}
			return err
		})
		if err != nil {
			t.Fatalf("walk %s: %v", fixture, err)
		}
	}
	out, err := exec.Command("go", append([]string{"vet"}, pkgs...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("go vet %s: %v\n%s", strings.Join(pkgs, " "), err, out)
	}
}

// TestManifestModifiedAtStable asserts the manifest's modifiedAt is preserved when content is
// unchanged, regardless of the supplied timestamp - the property that makes regeneration idempotent
// and -check stable.
func TestManifestModifiedAtStable(t *testing.T) {
	assert := testarossa.For(t)
	outs, err := emitAll("testdata/svc", "2099-12-31T23:59:59Z")
	if err != nil {
		t.Fatalf("emitAll: %v", err)
	}
	for _, o := range outs {
		if filepath.Base(o.path) != "manifest.yaml" {
			continue
		}
		committed, err := os.ReadFile(o.path)
		if err != nil {
			t.Fatal(err)
		}
		assert.True(bytes.Equal(committed, o.content), "manifest modifiedAt is not stable across regeneration")
	}
}
