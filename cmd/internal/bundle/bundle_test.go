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
	"go/token"
	"os"
	"path/filepath"
	"testing"

	"github.com/microbus-io/testarossa"
)

// TestResolve_MainGo pins which arguments of app.Add are resolved to a microservice, and that the others are reported.
func TestResolve_MainGo(t *testing.T) {
	assert := testarossa.For(t)
	root := t.TempDir()
	manifest := func(hostname string) string { return "general:\n  hostname: " + hostname + "\n" }
	for name, content := range map[string]string{
		"go.mod":              "module example.com/app\n\ngo 1.25\n",
		"one/service.go":      "package one\n\nfunc NewService() int { return 0 }\n",
		"one/manifest.yaml":   manifest("one.example"),
		"two/service.go":      "package two\n\nfunc NewService() int { return 0 }\n",
		"two/manifest.yaml":   manifest("two.example"),
		"three/service.go":    "package three\n",
		"three/manifest.yaml": manifest("three.example"),
		"main/main.go": `package main

import (
	"example.com/app/one"
	alias "example.com/app/two"
	_ "example.com/app/three"
)

func main() {
	app.Add(
		alias.NewService().Init(nil),
		one.NewService(),
		one.NewService(),
	)
	app.Add(services...)
}
`,
	} {
		path := filepath.Join(root, name)
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		assert.NoError(err)
		err = os.WriteFile(path, []byte(content), 0o644)
		assert.NoError(err)
	}
	var lines []int
	services, err := Resolve(filepath.Join(root, "main", "main.go"), "", func(pos token.Position) {
		lines = append(lines, pos.Line)
	})
	assert.NoError(err)
	assert.Equal([]int{15}, lines)
	if assert.Len(services, 2) {
		assert.Equal("one.example", services[0].Hostname)
		assert.Equal("two.example", services[1].Hostname)
		assert.Equal("two", filepath.Base(services[1].Dir))
	}
}
