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
	"bytes"
	"encoding"
	"encoding/json/jsontext"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
	"unsafe"
)

var reUpperCaseIdentifier = regexp.MustCompile(`^[A-Z][a-zA-Z0-9]*$`)

// IsUpperCaseIdentifier reports whether the text is an identifier such as MyName: an ASCII uppercase letter followed by any
// number of ASCII letters and digits.
func IsUpperCaseIdentifier(id string) bool {
	return reUpperCaseIdentifier.MatchString(id)
}

var reLowerCaseIdentifier = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)

// IsLowerCaseIdentifier reports whether the text is an identifier such as myName: an ASCII lowercase letter followed by any
// number of ASCII letters and digits.
func IsLowerCaseIdentifier(id string) bool {
	return reLowerCaseIdentifier.MatchString(id)
}

// ToKebabCase converts a CamelCase identifier to kebab-case. A number is a word of its own, and a run of uppercase letters is
// one word: HTTPServer2 becomes http-server-2. Consecutive characters that are neither letters nor numbers become a single
// hyphen, also at the start and the end.
func ToKebabCase(id string) string {
	idRunes := []rune(id)
	n := len(idRunes)
	if n == 0 {
		return id
	}
	var sb strings.Builder
	lastSpace := false
	for i := range n {
		var rPrev, rNext rune
		if i > 0 {
			rPrev = idRunes[i-1]
		}
		r := idRunes[i]
		if i < n-1 {
			rNext = idRunes[i+1]
		} else {
			rNext = 'X'
		}
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			if lastSpace {
				continue
			}
			sb.WriteByte('-')
			lastSpace = true
			continue
		}
		if unicode.IsUpper(r) {
			switch {
			case unicode.IsLower(rPrev) || unicode.IsNumber(rPrev):
				// ooXoo ooXOo 00Xoo 00XOo
				sb.WriteByte('-')
			case unicode.IsUpper(rPrev) && unicode.IsUpper(rNext):
				// oOXOo oooOX
				break
			case unicode.IsUpper(rPrev) && unicode.IsLower(rNext):
				// oOXoo
				sb.WriteByte('-')
			}
		}
		if unicode.IsNumber(r) && !unicode.IsNumber(rPrev) && !lastSpace && i > 0 {
			sb.WriteByte('-')
		}
		if unicode.IsLower(r) && unicode.IsNumber(rPrev) {
			sb.WriteByte('-')
		}
		sb.WriteRune(unicode.ToLower(r))
		lastSpace = false
	}
	return sb.String()
}

// ToSnakeCase converts a CamelCase identifier to snake_case. A number is a word of its own, and a run of uppercase letters is
// one word: HTTPServer2 becomes http_server_2. Consecutive characters that are neither letters nor numbers become a single
// underscore, also at the start and the end.
func ToSnakeCase(id string) string {
	return strings.ReplaceAll(ToKebabCase(id), "-", "_")
}

/*
LooksLikeJWT reports whether the token has the form of a JWT, signed or unsigned. It does not decode the token or verify
its signature, so a token that looks like a JWT can still be malformed or forged.

The header must be at least as long as one with both an alg and a typ, so a JWT with a shorter header, such as
{"alg":"RS256"}, is not recognized. The shortest signed JWT that is recognized uses HS256 with an empty payload:

	eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.e30.8VKCTiBegJPuPIZlp0wbV0Sbdn5BS6TE5DCx6oYNc5o

The shortest unsigned one uses alg=none with an empty payload, and ends in a dot because its signature is empty:

	eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0.e30.
*/
func LooksLikeJWT(token string) bool {
	// Floor: 35 (alg=none header) + 1 (dot) + 3 (e30 payload) + 1 (dot) + 0 (empty sig) = 40
	if len(token) < 40 {
		return false
	}
	// A JWT starts with {" which encodes to ey in base64
	if !strings.HasPrefix(token, "ey") {
		return false
	}
	// Identify the sections. Each dot is counted as part of the section that follows it,
	// so sectionLen[1] and sectionLen[2] include their leading dot.
	sectionLen := [3]int{0, 0, 0}
	dots := 0
	for _, rn := range token {
		if rn == '.' {
			dots++
			if dots > 2 {
				return false
			}
		} else if !(rn >= 'A' && rn <= 'Z' || rn >= 'a' && rn <= 'z' || rn >= '0' && rn <= '9' || rn == '-' || rn == '_') {
			return false
		}
		sectionLen[dots]++
	}
	if dots != 2 {
		return false
	}
	// alg=none header is 35 chars; HS256 / EdDSA / RS256 headers are 36+ chars.
	if sectionLen[0] < 35 {
		return false
	}
	if sectionLen[1] < 3 { // dot + at least 2 payload chars
		return false
	}
	// Signature: either empty (just the dot, length 1, for unsigned tokens) or a real
	// signature with at least 43 chars after the dot.
	if sectionLen[2] != 1 && sectionLen[2] < 1+43 {
		return false
	}
	return true
}

// UnsafeStringToBytes converts a string to a slice of bytes with no memory allocation. The slice points to the data of the
// string, so it must never be modified.
func UnsafeStringToBytes(s string) []byte {
	pStr := unsafe.StringData(s)
	return unsafe.Slice(pStr, len(s))
}

// UnsafeBytesToString converts a slice of bytes to a string with no memory allocation. The string points to the data of the
// slice, which must not be modified for as long as the string is in use.
func UnsafeBytesToString(b []byte) string {
	pBytes := unsafe.SliceData(b)
	return unsafe.String(pBytes, len(b))
}

// RandomIdentifier generates a random string of the given length, of the characters a-z, A-Z and 0-9. The digits 0 and 1
// are twice as likely as any other character, 2/64 each rather than 1/64. The randomness is that of the global generator of
// math/rand/v2, a ChaCha8 source seeded by the operating system, whose state cannot feasibly be reconstructed from its output.
func RandomIdentifier(length int) string {
	const letters = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz01"
	bytes := make([]byte, length)
	var x uint64
	for i := range length {
		if i%8 == 0 {
			x = rand.Uint64() // Do not replace the source with a seeded or weaker PRNG
		} else {
			x = x >> 8
		}
		bytes[i] = letters[x&0x3F]
	}
	return UnsafeBytesToString(bytes)
}

// AnyToString returns the string representation of the object. A string is returned as it is. Otherwise, it uses the object's
// MarshalText if there is one that does not fail, then its String method, and then the %v format of package fmt, which is
// also how a nil is written.
func AnyToString(o any) string {
	if s, ok := o.(string); ok {
		return s
	}
	if tm, ok := o.(encoding.TextMarshaler); ok && !IsNil(tm) {
		txt, err := tm.MarshalText()
		if err == nil {
			return UnsafeBytesToString(txt)
		}
	}
	if s, ok := o.(fmt.Stringer); ok && !IsNil(s) {
		return s.String()
	}
	return fmt.Sprintf("%v", o)
}

// TruncateString returns the string cut to at most maxLen bytes, ending in an ellipsis ("...") when it is cut. The cut
// falls at the start of a UTF-8 character, so it does not split one. maxLen should be at least 3, since a string that is
// cut to less becomes the ellipsis alone.
func TruncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	const ellipsis = "..."
	cut := max(maxLen-len(ellipsis), 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}

// IsJSONObject reports whether the text is a single valid JSON object, with or without whitespace around it. An object with a
// duplicate name or with invalid UTF-8 is not valid.
func IsJSONObject(text []byte) bool {
	return bytes.HasPrefix(bytes.TrimSpace(text), []byte("{")) && jsontext.Value(text).IsValid()
}

// UnescapeBraces returns the URL with the braces of its path arguments, such as {name}, written plainly, after the String
// method of a url.URL escaped them. It unescapes all braces ahead of the query, also those that were not of a path argument.
// The query is left as it is.
func UnescapeBraces(u string) string {
	path, query, hasQuery := strings.Cut(u, "?")
	path = strings.ReplaceAll(path, "%7B", "{")
	path = strings.ReplaceAll(path, "%7D", "}")
	if hasQuery {
		path += "?" + query
	}
	return path
}
