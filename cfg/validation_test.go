/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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

package cfg

import (
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestCfg_ValidateValue(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	good := []string{
		"str", "lorem ipsum",
		"str [a-z]+", "m",

		"bool", "true",

		"int", "5",
		"int (0,10]", "10",
		"int [0,10)", "0",
		"int [0,)", "100",

		"float", "1.6",
		"float", "+Inf",
		"float", "-Inf",
		"float (,)", "+Inf",
		"float (,)", "-Inf",
		"float (0,10.1]", "10.1",
		"float [0,10)", "0",
		"float [0,10)", "9.99999",
		"float [0,)", "1e5",
		"float [,-2)", "-3",

		"dur", "1s",
		"dur [1s,1h]", "1m",
		"dur [1ns,1ms]", "1us",
		"dur (1s,1h]", "1h",
		"dur [1s,1h)", "1s",
		"dur [1s,)", "123h",

		"set x|y|z", "x",
		"set x||z", "",

		"url", "https://example.com/path",

		"email", "hello@example.com",
		"email", "<hello@example.com>",
		"email", "Hello <hello@example.com>",

		"json", `{"x":5,"y":10}`,
		"json", `[1,2,3,4]`,
		"json", `5`,
		"json", `"x"`,

		"optional", "",
		"optional str [a-z]+", "",
		"optional bool", "",
		"optional int [1,5]", "",
		"optional int [1,5]", "3",
		"Optional float (0,1)", "",
		"optional dur [1s,1h]", "",
		"optional set x|y|z", "",
		"optional url", "",
		"optional url", "https://example.com",
		"OPTIONAL email", "",
		"  optional   json  ", "",
	}

	bad := []string{
		"str [a-z]+", "9",

		"bool", "maybe",

		"int", "x",
		"int", "1.5",
		"int (0,10]", "0",
		"int [0,10)", "10",
		"int [0,)", "-5",

		"float", "x",
		"float (1.2,10]", "1.2",
		"float [0,9.8)", "9.8",
		"float [0,)", "-5",
		"float", "NaN",
		"float (,)", "NaN",
		"float [0,1]", "NaN",
		"float [0,)", "+Inf",
		"float (,0]", "-Inf",
		"float [NaN,1]", "0",
		"float [0,+Inf]", "0",

		"dur", "6x",
		"dur (0s,10s]", "0s",
		"dur [0s,10s)", "10s",
		"dur [0s,)", "-5s",

		"set x|y|z", "q",
		"set x|y|z", "",

		"optional str [a-z]+", "9",
		"optional int [1,5]", "0",
		"optional url", "xyz",
		"optional url", " ",
		"optional json", "[1,",
		"str optional", "",

		"url", "",
		"url", "https:///path",
		"url", "https://",
		"url", "xyz",
		"url", "example.com",

		"email", "",
		"email", "hello",
		"email", "hello@",
		"email", "hello@x",
		"email", "hello <hello>",
		"email", "hello <hello@>",
		"email", "hello <hello@x>",

		"json", "",
		"json", "foo",
		"json", `{"x":5,"y":10`,
		"json", `[1,2,]`,
		"json", `[1,2,3`,
	}

	for i := 0; i < len(good); i += 2 {
		assert.True(Validate(good[i], good[i+1]), "%v %v", good[i], good[i+1])
	}
	for i := 0; i < len(bad); i += 2 {
		assert.False(Validate(bad[i], bad[i+1]), "%v %v", bad[i], bad[i+1])
	}
}

func TestCfg_CheckRule(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	checks := map[string]bool{
		"str":        true,  // No regexp
		"str [0-9]+": true,  // Good regexp
		"str [*.":    false, // Bad regexp

		"bool":          true,  // No spec
		"bool anything": false, // Spec not allowed

		"int":          true,  // No range
		"int (0,99]":   true,  // Good range
		"int (,99]":    true,  // Good range
		"int (,]":      true,  // Good range
		"int 0,99]":    false, // Bad range
		"int [0,99.5]": false, // Bad range

		"float":          true,  // No range
		"float (0,99.9]": true,  // Good range
		"float (0,1e6]":  true,  // Good range
		"float (0,xyz]":  false, // Bad range
		"float [0,+Inf]": false,
		"float [NaN,1]":  false,

		"dur":          true,  // No range
		"dur (1ms,5h]": true,  // Good range
		"dur (1ns,5m]": true,  // Good range
		"dur (1us,5s]": true,  // Good range
		"dur (1x,5s]":  false, // Bad range

		"set x|y|z": true,  // Good set
		"set":       false, // No set

		"url":             true,  // No spec
		"url example.com": false, // Spec not allowed

		"email":          true,  // No spec
		"email anything": false, // Spec not allowed

		"json":          true,  // No spec
		"json anything": false, // Spec not allowed

		"optional":              true, // A string
		"optional url":          true,
		"OPTIONAL int [1,5]":    true,
		"  optional   json":     true,
		"optional set x|y":      true,
		"optional set":          false, // No set
		"optional int [1,x]":    false, // Bad range
		"optional bogus":        false, // Unknown type
		"optional optional url": false, // One prefix only
	}
	for r, ok := range checks {
		assert.Equal(ok, checkRule(r), "%v", r)
	}
}

func TestCfg_CutOptional(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, tc := range []struct {
		rule     string
		rest     string
		optional bool
	}{
		{"", "", false},
		{"url", "url", false},
		{"optional", "", true},
		{"optional url", "url", true},
		{" Optional  json", "json", true},
		{"str optional", "str optional", false},
		{"optionally", "optionally", false},
		{" int [0,10] ", "int [0,10]", false},
	} {
		rest, optional := cutOptional(tc.rule)
		assert.Expect(
			rest, tc.rest,
			optional, tc.optional,
		)
	}
}

// TestCfg_RuleSurroundedBySpaces pins that a rule means the same with spaces around it, rather than be read as a
// regular expression.
func TestCfg_RuleSurroundedBySpaces(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, rule := range []string{" int", "\tint", "int ", "\n  int [0,10]\n", " optional int"} {
		c, err := NewConfig("Count", Validation(rule))
		if assert.NoError(err, "%q", rule) {
			assert.NoError(c.Validate(t.Context(), "7"), "%q", rule)
			assert.Error(c.Validate(t.Context(), "mint"), "%q", rule)
		}
	}
}

func TestCfg_NormalizedType(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	checks := map[string]string{
		"":         "str",
		"str":      "str",
		"string":   "str",
		"text":     "str",
		"TeXT":     "str",
		"xyz":      "str",
		"bool":     "bool",
		"Boolean":  "bool",
		"int":      "int",
		"integer":  "int",
		"long":     "int",
		"float":    "float",
		"double":   "float",
		"decimal":  "float",
		"number":   "float",
		"dur":      "dur",
		"duration": "dur",
		"set":      "set",
		"URL":      "url",
		"eMail":    "email",
		"JSON":     "json",
	}
	for in, exp := range checks {
		norm, _ := normalizedType(in)
		assert.Equal(exp, norm)
	}
}
