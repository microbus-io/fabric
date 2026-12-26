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
	"testing"

	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestWebSocketConnect(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	handler := WebSocketConnect(func(r *http.Request) bool {
		return r.URL.Path == "/connect"
	})(func(w http.ResponseWriter, r *http.Request) error {
		w.WriteHeader(http.StatusTeapot)
		return nil
	})
	for path, expected := range map[string]int{
		"/connect": http.StatusSwitchingProtocols,
		"/other":   http.StatusTeapot,
	} {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", path, nil)
		err := handler(w, r)
		assert.NoError(err)
		assert.Equal(expected, w.StatusCode())
	}
}
