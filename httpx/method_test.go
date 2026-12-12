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

package httpx

import (
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestHttpx_IsStandardMethod(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, m := range []string{"GET", "HEAD", "POST", "PUT", "DELETE", "OPTIONS", "TRACE", "PATCH"} {
		assert.True(IsStandardMethod(m), m)
	}
	for _, m := range []string{"", "get", "Get", "ANY", "CONNECT", "FOO", "PROPFIND", "GET "} {
		assert.False(IsStandardMethod(m), m)
	}
}
