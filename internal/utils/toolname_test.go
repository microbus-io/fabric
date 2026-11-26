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
	"regexp"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestUtils_ToolName(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	const suffixLen = 13 // An underscore and 12 hex digits
	valid := regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,36}$`)
	named := func(name string) *regexp.Regexp {
		return regexp.MustCompile(`^` + regexp.QuoteMeta(name+"_") + `[0-9a-f]{12}$`)
	}

	// Name and hash
	arithmetic := ToolName("Arithmetic", "GET", "calculator.example:443/arithmetic")
	assert.True(named("Arithmetic").MatchString(arithmetic), arithmetic)
	assert.Expect(ToolName("Arithmetic", "POST", "calculator.example:443/arithmetic"), "Arithmetic_770e749299d7")

	// Deterministic, and distinct for each host, route and port
	assert.Expect(ToolName("Arithmetic", "GET", "calculator.example:443/arithmetic"), arithmetic)
	assert.NotEqual(arithmetic, ToolName("Arithmetic", "GET", "calculator.example:443/arithmetic-v2"))
	assert.NotEqual(arithmetic, ToolName("Arithmetic", "GET", "calculator.example:444/arithmetic"))
	assert.NotEqual(arithmetic, ToolName("Arithmetic", "GET", "calc.example:443/arithmetic"))
	assert.NotEqual(
		ToolName("Square", "GET", "calc.example:443/square"),
		ToolName("Square", "GET", "calc_example:443/square"),
	)

	// Distinct for each method, which is case-insensitive
	assert.NotEqual(arithmetic, ToolName("Arithmetic", "POST", "calculator.example:443/arithmetic"))
	assert.Expect(ToolName("Arithmetic", "get", "calculator.example:443/arithmetic"), arithmetic)
	longName := strings.Repeat("VeryLong", 10)
	assert.NotEqual(
		ToolName(longName+"Load", "GET", "calculator.example:443/record"),
		ToolName(longName+"Store", "PUT", "calculator.example:443/record"),
	)

	// Route hostnames with URL special characters
	for _, host := range []string{"my$.xml", "*.xml", ">"} {
		name := ToolName("Lookup", "GET", host+":443/lookup")
		assert.True(named("Lookup").MatchString(name), name)
	}

	// A name with disallowed characters
	specialName := ToolName("Add$Numbers", "GET", "calculator.example:443/add")
	assert.True(named("Add_Numbers").MatchString(specialName), specialName)
	assert.True(valid.MatchString(ToolName("9Lives", "GET", "calculator.example:443/lives")))
	assert.True(valid.MatchString(ToolName("", "GET", "calculator.example:443/")))

	// A long name is trimmed to fit
	trimmed := ToolName(longName, "GET", "calculator.example:443/long")
	assert.True(valid.MatchString(trimmed), trimmed)
	assert.Expect(len(trimmed), maxNameLen+suffixLen)
	assert.True(named(longName[:maxNameLen]).MatchString(trimmed), trimmed)
	assert.NotEqual(trimmed, ToolName(longName+"X", "GET", "calculator.example:443/long-x"))

	// Exactly at the limit is not trimmed
	atLimit := strings.Repeat("A", maxNameLen)
	assert.True(named(atLimit).MatchString(ToolName(atLimit, "GET", "calculator.example:443/a")))
}

func TestUtils_ToolNames(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	names := ToolNames{}
	added, err := names.Claim("Load_0123456789abcdef", "GET", "store.example:443/load")
	assert.NoError(err)
	assert.True(added)

	// The same operation again, with the method in another case
	added, err = names.Claim("Load_0123456789abcdef", "get", "store.example:443/load")
	assert.NoError(err)
	assert.False(added)

	// A different operation under the same name
	added, err = names.Claim("Load_0123456789abcdef", "PUT", "store.example:443/load")
	assert.Error(err)
	assert.False(added)
	added, err = names.Claim("Load_0123456789abcdef", "GET", "other.example:443/load")
	assert.Error(err)
	assert.False(added)

	// Another name
	added, err = names.Claim("Store_0123456789abcdef", "PUT", "store.example:443/load")
	assert.NoError(err)
	assert.True(added)
}
