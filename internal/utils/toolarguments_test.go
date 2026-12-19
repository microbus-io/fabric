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

package utils

import (
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestUtils_ToolArguments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	assert.Equal(`{"x":1}`, string(ToolArguments(`{"x":1}`)))
	assert.Equal(`{}`, string(ToolArguments("")))
	assert.Equal(`"{\"x\":"`, string(ToolArguments(`{"x":`)))
}

func TestUtils_IsJSONObject(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for _, text := range []string{`{}`, " {\"x\":1}\n"} {
		assert.True(IsJSONObject([]byte(text)), text)
	}
	for _, text := range []string{``, `null`, `[]`, `"{}"`, `{"x":`, `{}{}`} {
		assert.False(IsJSONObject([]byte(text)), text)
	}
}
