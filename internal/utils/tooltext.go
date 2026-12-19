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
	"encoding/base64"
	"net/http"
	"strings"
	"unicode/utf8"
)

// ToolText returns the body of a tool's reply as text for an LLM or an MCP client. One that is not text, such as an
// image, is encoded in base64.
func ToolText(body []byte) string {
	// Binary data can be valid UTF-8 too
	if utf8.Valid(body) && strings.HasPrefix(http.DetectContentType(body), "text/") {
		return string(body)
	}
	return base64.StdEncoding.EncodeToString(body)
}
