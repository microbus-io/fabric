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

	"github.com/microbus-io/errors"
)

// maxNameLen is the number of characters of the endpoint's name that ToolName keeps.
const maxNameLen = 24

// ToolName returns the name an endpoint is presented under as an LLM tool: the endpoint's name followed by an
// underscore and a 12-digit hash of its method and canonical URL, e.g. Arithmetic_770e749299d7 for Arithmetic at
// POST calculator.example:443/arithmetic. The canonical URL is host:port/route, as in the path keys of an OpenAPI
// document. The method may be in any case.
//
// In the endpoint's name, a character other than an ASCII letter, a digit, an underscore or a hyphen becomes underscores, one
// for each of its bytes, and a name that does not start with a letter gets an X in front. The result is trimmed to 24
// characters, so a tool name is at most 37 characters long.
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
	if len(prefix) > maxNameLen {
		prefix = prefix[:maxNameLen]
	}
	return prefix + suffix
}

// ToolNames records the operation each tool name stands for, by method and canonical URL. Create one with make or a literal,
// and guard it with a lock if goroutines share it.
type ToolNames map[string]string

// Claim records that a tool name stands for the operation at method and canonicalURL. It reports whether the name is
// new, and returns an error if the name already stands for a different operation. For names that [ToolName] returns, that
// takes two endpoints with the same trimmed name and the same hash.
func (tn ToolNames) Claim(name string, method string, canonicalURL string) (bool, error) {
	op := strings.ToUpper(method) + " " + canonicalURL
	other, ok := tn[name]
	if !ok {
		tn[name] = op
		return true, nil
	}
	if other != op {
		return false, errors.New("tool name '%s' stands for both '%s' and '%s'", name, other, op)
	}
	return false, nil
}

// isASCIILetter reports whether c is an ASCII letter.
func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
