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

func TestOwnAPIDir(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	for _, name := range []string{"api/definition.go", "aapi/other.go", "myapi/definition.go", "zapi/definition.go"} {
		path := filepath.Join(dir, name)
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		assert.NoError(err)
		err = os.WriteFile(path, []byte("package x\n"), 0o644)
		assert.NoError(err)
	}
	got, err := OwnAPIDir(dir)
	assert.NoError(err)
	assert.Equal(filepath.Join(dir, "myapi"), got)

	got, err = OwnAPIDir(filepath.Join(dir, "aapi"))
	assert.NoError(err)
	assert.Equal("", got)
}
