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

package main

import (
	"go/parser"
	"testing"
	"time"

	"github.com/microbus-io/testarossa"
)

func TestRenderDurationExpr(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	imports := map[string]string{
		"time":  "time",
		"clock": "time",
		"other": "example.com/other",
	}
	testCases := []struct {
		expr     string
		expected string
	}{
		// A count of a unit keeps its form as written
		{"5 * time.Second", "5s"},
		{"time.Hour", "1h"},
		{"1.5 * time.Second", "1.5s"},
		{"90 * time.Second", "90s"},
		{"5 * clock.Second", "5s"},
		{"clock.Minute", "1m"},
		// Other constant expressions are evaluated
		{"time.Second * 5", "5s"},
		{"5*time.Minute + 30*time.Second", "5m30s"},
		{"time.Duration(1500) * time.Millisecond", "1.5s"},
		{"(5 * time.Second)", "5s"},
		{"5000000000", "5s"},
		{"time.Second / 2", "500ms"},
		{"3 / 2 * time.Second", "1s"},
		{"0x10 * time.Second", "16s"},
		{"time.Duration(float64(time.Second) * 1.5)", "1.5s"},
		{"-time.Second", "-1s"},
		// What cannot be evaluated is rendered as its source text
		{"other.Timeout", "other.Timeout"},
		{"2 * other.Timeout", "2 * other.Timeout"},
		{"time.Second / 0", "time.Second / 0"},
	}
	for _, tc := range testCases {
		e, err := parser.ParseExpr(tc.expr)
		if !assert.NoError(err, tc.expr) {
			continue
		}
		actual := renderDurationExpr(e, imports)
		assert.Equal(tc.expected, actual, tc.expr)
		if tc.expected != tc.expr {
			_, err := time.ParseDuration(actual)
			assert.NoError(err, "%s renders %s", tc.expr, actual)
		}
	}
	assert.Equal("", renderDurationExpr(nil, imports))
}
