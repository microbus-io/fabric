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
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/microbus-io/testarossa"
)

// updateGoldens rewrites the committed diagrams from genworkflowmmd output. Run after an intentional change to
// the generator or to the renderer:
//
//	go test ./cmd/genworkflowmmd/ -update
var updateGoldens = flag.Bool("update", false, "rewrite committed diagrams from genworkflowmmd output")

// TestRun renders the fixture's workflows end to end: it generates, compiles and runs the throwaway program
// against the fixture package, so a change in the renderer's API fails here rather than in housekeeping.
func TestRun(t *testing.T) {
	assert := testarossa.For(t)
	dir, err := filepath.Abs("testdata/flowsvc")
	if !assert.NoError(err) {
		return
	}
	goldens := map[string][]byte{}
	for _, name := range []string{"APPROVAL.mmd", "REVIEW.mmd"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if !*updateGoldens && !assert.NoError(err, "missing golden %s (run with -update)", name) {
			return
		}
		goldens[name] = data
	}
	t.Cleanup(func() {
		if *updateGoldens {
			return
		}
		// Restore the goldens so a failing run does not leave the tree modified
		for name, data := range goldens {
			os.WriteFile(filepath.Join(dir, name), data, 0o644)
		}
	})

	err = run(dir, false)
	if !assert.NoError(err) {
		return
	}

	for name, want := range goldens {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if !assert.NoError(err) {
			continue
		}
		assert.NotZero(len(got), "%s is empty", name)
		if !*updateGoldens {
			assert.Equal(string(want), string(got), "%s drift (run `go test ./cmd/genworkflowmmd/ -update`)", name)
		}
	}
	_, err = os.Stat(filepath.Join(dir, "HELPER.mmd"))
	assert.True(os.IsNotExist(err), "a method that is not a graph builder must not be rendered")
}

// TestRun_LeavesOtherFiles runs on a copy of the fixture that has a tmp directory of its own.
func TestRun_LeavesOtherFiles(t *testing.T) {
	assert := testarossa.For(t)
	dir, err := os.MkdirTemp("testdata", "case-") // Within the module, where the generated program builds
	if !assert.NoError(err) {
		return
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	source, err := os.ReadFile("testdata/flowsvc/service.go")
	if !assert.NoError(err) {
		return
	}
	err = os.Mkdir(filepath.Join(dir, "tmp"), 0o755)
	if !assert.NoError(err) {
		return
	}
	files := map[string]string{
		"service.go":    string(source),
		"tmp/main.go":   "package main // Not generated",
		"tmp/notes.txt": "keep",
	}
	for name, content := range files {
		err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
		if !assert.NoError(err) {
			return
		}
	}

	err = run(dir, false)
	if !assert.NoError(err) {
		return
	}
	for name, content := range files {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if assert.NoError(err) {
			assert.Equal(content, string(got), name)
		}
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, "tmp-genworkflowmmd-*"))
	assert.NoError(err)
	assert.Len(leftovers, 0)

	// The directory of the program is kept only if asked for
	err = run(dir, true)
	assert.NoError(err)
	kept, err := filepath.Glob(filepath.Join(dir, "tmp-genworkflowmmd-*", "main.go"))
	assert.NoError(err)
	assert.Len(kept, 1)
}
