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

func TestInternalHeaders_BothWays(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	names := []string{"Microbus-Client-Ip", "Traceparent", "Tracestate", "Connection", "Keep-Alive"}
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	for _, name := range append(names, "X-Other", "Upgrade") {
		r.Header.Set(name, "from the client")
	}
	err := InternalHeaders()(func(w http.ResponseWriter, r *http.Request) error {
		for _, name := range names {
			assert.Equal("", r.Header.Get(name), name)
		}
		assert.Equal("from the client", r.Header.Get("X-Other"))
		assert.Equal("from the client", r.Header.Get("Upgrade")) // Asks for another protocol, such as WebSocket
		for _, name := range append(names, "X-Other", "Upgrade", "Proxy-Connection") {
			w.Header().Set(name, "from the microservice")
		}
		return nil
	})(w, r)
	assert.NoError(err)
	for _, name := range append(names, "Upgrade", "Proxy-Connection") {
		assert.Equal("", w.Header().Get(name), name)
	}
	assert.Equal("from the microservice", w.Header().Get("X-Other"))
}
