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

package middleware

import (
	"net/http"
	"testing"

	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestCharsetUTF8_ContentType(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for contentType, expected := range map[string]string{
		"application/json":              "application/json; charset=utf-8",
		"text/html":                     "text/html; charset=utf-8",
		"text/html; charset=iso-8859-1": "text/html; charset=iso-8859-1",
		"image/png":                     "image/png",
		"":                              "",
	} {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
		err := CharsetUTF8()(func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", contentType)
			return nil
		})(w, r)
		assert.NoError(err)
		assert.Equal(expected, w.Header().Get("Content-Type"))
	}
}
