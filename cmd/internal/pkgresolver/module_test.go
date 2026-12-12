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
	"os"
	"path/filepath"
	"testing"

	"github.com/microbus-io/testarossa"
)

// TestFindModule pins how the module line of a go.mod is read, and that the nearest go.mod is the one that counts.
func TestFindModule(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for _, tc := range []struct{ goMod, want string }{
		{"module example.com/app\n\ngo 1.25\n", "example.com/app"},
		{"// A comment\nmodule example.com/app // The app\n", "example.com/app"},
		{"module \"example.com/app\"\n", "example.com/app"},
		{"module\texample.com/app\r\n", "example.com/app"},
		{"go 1.25\n", ""},
	} {
		root := t.TempDir()
		dir := filepath.Join(root, "a", "b")
		err := os.MkdirAll(dir, 0o755)
		assert.NoError(err)
		err = os.WriteFile(filepath.Join(root, "go.mod"), []byte(tc.goMod), 0o644)
		assert.NoError(err)
		modulePath, moduleRoot, err := FindModule(dir)
		if tc.want == "" {
			assert.Error(err, tc.goMod)
			continue
		}
		assert.Expect(
			modulePath, tc.want,
			moduleRoot, root,
			err, nil,
		)
	}
}
