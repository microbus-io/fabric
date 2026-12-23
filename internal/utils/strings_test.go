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
	"errors"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/testarossa"
)

func TestUtils_ToKebabCase(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	testCases := map[string]string{
		"fooBar":     "foo-bar",
		"FooBar":     "foo-bar",
		"fooBAR":     "foo-bar",
		"FooBAR":     "foo-bar",
		"urlEncoder": "url-encoder",
		"URLEncoder": "url-encoder",
		"foobarX":    "foobar-x",
		"a":          "a",
		"A":          "a",
		"HTTP":       "http",
		"":           "",

		"Foo BAR":    "foo-bar",
		"Foo  b A R": "foo-b-a-r",
		"Foo_BAR":    "foo-bar",
		"Foo___bAR":  "foo-b-ar",
		"Foo_ BAR":   "foo-bar",
		"Foo _ BAR":  "foo-bar",
		" FooBAR":    "-foo-bar",
		"_FooBAR":    "-foo-bar",
		"_ Foo-_BAR": "-foo-bar",

		"Foo123":        "foo-123",
		"123-foo":       "123-foo",
		" 123-foo":      "-123-foo",
		"_123-foo_":     "-123-foo-",
		"Foo123Bar":     "foo-123-bar",
		"Foo123bar":     "foo-123-bar",
		"Foo 123 bar":   "foo-123-bar",
		"foo 1 2 3 bar": "foo-1-2-3-bar",
	}
	for id, expected := range testCases {
		actual := ToKebabCase(id)
		assert.Equal(expected, actual, "expected %s, got %s, in %s", expected, actual, id)
	}
}

func TestUtils_RandomIdentifier(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	re := regexp.MustCompile(`^[a-zA-Z0-9]+$`)
	for i := 1; i < 1024; i++ {
		id := RandomIdentifier(i)
		assert.Len(id, i)
		match := re.MatchString(id)
		assert.True(match)
	}
}

func TestUtils_LooksLikeJWT(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	newSignedToken := func(claims jwt.MapClaims) string {
		x := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		s, _ := x.SignedString([]byte("0123456789abcdef0123456789abcdef"))
		return s
	}

	assert.True(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.eyABCDEFGHIJKLMNOPQRSTUVWZYZabcdefghijklmnopqrstuvwzyz01234567890-_.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"))
	assert.True(LooksLikeJWT(newSignedToken(jwt.MapClaims{})))
	assert.True(LooksLikeJWT(newSignedToken(jwt.MapClaims{"claim": "something"})))
	assert.True(LooksLikeJWT(newSignedToken(nil)))
	// Unsigned tokens (alg=none header is 35 chars; signature section is empty)
	assert.True(LooksLikeJWT("eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0.e30."))
	assert.True(LooksLikeJWT("eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0.eyJzdWIiOiJ0ZXN0In0."))

	// Bad characters
	assert.False(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.e$$.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"))
	assert.False(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.e==.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX")) // No padding
	assert.False(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.e+/.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX")) // Base64 URL

	// Incorrect dots
	assert.False(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX:eyABCDEFGHIJKLMNOPQRSTUVWZYZabcdefghijklmnopqrstuvwzyz01234567890-_:XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"))
	assert.False(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.eyABCDEFGHIJKLMNOPQRSTUVWZYZabcdefghijklmnopqrstuvwzyz01234567890-_.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"))

	// Too short
	assert.False(LooksLikeJWT("eyXXX.eyABCDEFGHIJKLMNOPQRSTUVWZYZabcdefghijklmnopqrstuvwzyz01234567890-_.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"))
	assert.False(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.e.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"))
	assert.False(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.e30.XXX"))
	assert.False(LooksLikeJWT("eyXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.X.X"))
	assert.False(LooksLikeJWT("eyX.X.X"))

	// No ey
	assert.False(LooksLikeJWT("xxXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX.eyABCDEFGHIJKLMNOPQRSTUVWZYZabcdefghijklmnopqrstuvwzyz01234567890-_.XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"))
}

func TestUtil_AnyToString(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	tc := map[string]any{
		"string":        "string",
		"5":             5,
		"123.45":        123.45,
		"TextMarshaler": &textMarshaler{},
		"Stringer":      &stringer{},
		"Error!":        errors.New("Error!"),
		"true":          true,
		"false":         false,
	}
	for expected, o := range tc {
		actual := AnyToString(o)
		assert.Equal(expected, actual)
	}
}

type textMarshaler struct{}

func (tm *textMarshaler) MarshalText() ([]byte, error) {
	return []byte("TextMarshaler"), nil
}

type stringer struct{}

func (s *stringer) String() string {
	return "Stringer"
}

func TestUtils_TruncateString(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal("", TruncateString("", 8))
	assert.Equal("abcdefgh", TruncateString("abcdefgh", 8))
	assert.Equal("abcde...", TruncateString("abcdefghi", 8))

	// A cut that would fall inside a character falls before it
	assert.Equal("abcd...", TruncateString("abcd\u00e9fghi", 8))
	assert.Equal("ab...", TruncateString("ab\u20acdefghi", 7))
	for n := 3; n <= 40; n++ {
		cut := TruncateString(strings.Repeat("\u00e9\u20ac\U0001F600", 10), n)
		assert.True(utf8.ValidString(cut), n)
		assert.True(len(cut) <= n, n)
	}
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

func TestUtils_UnescapeBraces(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for u, expected := range map[string]string{
		"https://my.host/items/%7Bid%7D":            "https://my.host/items/{id}",
		"https://my.host/items/%7Bid%7D?id=%7Bx%7D": "https://my.host/items/{id}?id=%7Bx%7D",
		"https://my.host/items?q={x}&r=%7By%7D?%7B": "https://my.host/items?q={x}&r=%7By%7D?%7B",
		"https://my.host/%7Bpath...%7D?":            "https://my.host/{path...}?",
		"https://my.host/items/1":                   "https://my.host/items/1",
	} {
		assert.Equal(expected, UnescapeBraces(u))
	}
}
