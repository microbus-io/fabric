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
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// maxToolNameLen is the longest tool name ToolName returns.
const maxToolNameLen = 48

// ToolName returns the name an endpoint is presented under as an LLM tool: the endpoint's name followed by an
// underscore and a hash of its method and canonical URL, e.g. Arithmetic_1a2b3c4d5e6f for Arithmetic at POST
// calculator.example:443/arithmetic. The canonical URL is host:port/route, as in the path keys of an OpenAPI document.
// The name is trimmed to keep the tool name within 48 characters.
func ToolName(name string, method string, canonicalURL string) string {
	sum := sha256.Sum256([]byte(strings.ToUpper(method) + " " + canonicalURL))
	suffix := "_" + hex.EncodeToString(sum[:6])
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if isASCIILetter(c) || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	prefix := b.String()
	if prefix == "" || !isASCIILetter(prefix[0]) {
		prefix = "X" + prefix
	}
	if len(prefix) > maxToolNameLen-len(suffix) {
		prefix = prefix[:maxToolNameLen-len(suffix)]
	}
	return prefix + suffix
}

// isASCIILetter reports whether c is an ASCII letter.
func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
