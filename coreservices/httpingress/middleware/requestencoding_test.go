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

package middleware

import (
	"net/http"
	"strings"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestRequestEncoding_Refuse(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	reached := false
	handler := RequestEncoding()(func(w http.ResponseWriter, r *http.Request) (err error) {
		reached = true
		return nil
	})
	serve := func(body string, codings ...string) (w *httpx.ResponseRecorder, err error) {
		r, _ := http.NewRequest("POST", "/", strings.NewReader(body))
		if body == "" {
			r.Body = http.NoBody
		}
		for _, coding := range codings {
			r.Header.Add("Content-Encoding", coding)
		}
		reached = false
		w = httpx.NewResponseRecorder()
		return w, handler(w, r)
	}

	// A body without a coding, or with identity only, passes
	for _, codings := range [][]string{
		nil,
		{""},
		{"identity"},
		{"IDENTITY"},
		{"identity, identity"},
		{"identity", " identity "},
		{", identity,"},
	} {
		_, err := serve("hello", codings...)
		assert.NoError(err, "%v", codings)
		assert.True(reached, "%v", codings)
	}

	// A body with any other coding is refused, even when listed with identity or on a line of its own
	for _, codings := range [][]string{
		{"gzip"},
		{"GZIP"},
		{"br"},
		{"deflate"},
		{"zstd"},
		{"unknown"},
		{"identity, gzip"},
		{"identity", "gzip"},
		{"gzip, gzip"},
	} {
		w, err := serve("hello", codings...)
		assert.Equal(http.StatusUnsupportedMediaType, errors.StatusCode(err), "%v", codings)
		assert.False(reached, "%v", codings)
		assert.Equal("identity", w.Header().Get("Accept-Encoding"), "%v", codings)
	}

	// A request without a body passes, whatever its coding
	_, err := serve("", "gzip")
	assert.NoError(err)
	assert.True(reached)
}
