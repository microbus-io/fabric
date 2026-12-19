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

func TestUtils_ToolText(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	assert.Equal(`{"a":1}`, ToolText([]byte(`{"a":1}`)))
	assert.Equal("", ToolText(nil))
	assert.Equal("# Title\n\u00e9", ToolText([]byte("# Title\n\u00e9")))
	assert.Equal("<html></html>", ToolText([]byte("<html></html>")))
	assert.Equal("iVBORw==", ToolText([]byte("\x89PNG")))
	// Valid UTF-8, but not text
	assert.Equal("AAEC", ToolText([]byte{0, 1, 2}))
	assert.Equal("JVBERi0xLjc=", ToolText([]byte("%PDF-1.7")))
}
