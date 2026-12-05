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

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestWebSocket_Upgrade(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := WebSocket(func(r *http.Request, origin string) bool {
		return origin == "https://allowed.example"
	})
	upgrade := func(origin string) *http.Request {
		r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
		r.Header.Set("Connection", "Upgrade, X-Hop")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Protocol", "microbus.v1")
		r.Header.Set("X-Hop", "hop")
		r.Header.Set("Cookie", "session=1")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	var seen http.Header
	next := func(w http.ResponseWriter, r *http.Request) error {
		seen = r.Header.Clone()
		return nil
	}

	// A disallowed origin is refused
	seen = nil
	err := mw(next)(httpx.NewResponseRecorder(), upgrade("https://untrusted.example"))
	assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	assert.Nil(seen)

	// An allowed origin, or none, passes on a plain request
	for _, origin := range []string{"https://allowed.example", ""} {
		seen = nil
		err = mw(next)(httpx.NewResponseRecorder(), upgrade(origin))
		if assert.NoError(err) && assert.NotNil(seen) {
			for _, name := range []string{"Connection", "Upgrade", "X-Hop", "Sec-Websocket-Key", "Sec-Websocket-Version",
				"Sec-Websocket-Protocol"} {
				assert.Equal("", seen.Get(name), name)
			}
			assert.Equal("session=1", seen.Get("Cookie"))
			assert.Equal(origin, seen.Get("Origin"))
		}
	}

	// A request that is not an upgrade passes untouched, whatever its origin
	seen = nil
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://untrusted.example")
	r.Header.Set("Connection", "keep-alive")
	err = mw(next)(httpx.NewResponseRecorder(), r)
	if assert.NoError(err) && assert.NotNil(seen) {
		assert.Equal("keep-alive", seen.Get("Connection"))
	}
}

func TestWebSocket_CorsPassesUpgrades(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	called := false
	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) {
		called = true
		return "", false, true
	})
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://untrusted.example")
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	err := mw(func(w http.ResponseWriter, r *http.Request) error { return nil })(w, r)
	assert.NoError(err)
	assert.False(called)
	assert.Equal("", w.Header().Get("Access-Control-Allow-Origin"))
}
