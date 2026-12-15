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

package geminillm

import (
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestGeminiRetryWait(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	wait := func(v string) string {
		d, ok := geminiRetryWait(v)
		if !ok {
			return "none"
		}
		return d.String()
	}
	assert.Equal("none", wait(""))
	assert.Equal("none", wait("soon"))
	assert.Equal("43s", wait("42s")) // A second for the truncation
	assert.Equal("1s", wait("-5s"))
	assert.Equal("24h0m0s", wait("1000000h"))
	assert.Equal("24h0m0s", wait("9223372036s")) // Would overflow with the margin
}
