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
	"go/parser"
	"go/token"
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestAPIImports(t *testing.T) {
	assert := testarossa.For(t)
	src := `package svc

import (
	"context"

	"example.com/one/oneapi"
	fm "example.com/two/twoapi"
	threeapi "example.com/three"
	_ "example.com/blank/blankapi"
	. "example.com/dot/dotapi"
	"example.com/api"
)
`
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ImportsOnly)
	assert.NoError(err)
	assert.Equal(map[string]string{
		"oneapi":   "example.com/one/oneapi",
		"fm":       "example.com/two/twoapi",
		"threeapi": "example.com/three",
	}, APIImports(f))
}
