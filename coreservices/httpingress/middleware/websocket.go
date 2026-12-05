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
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"golang.org/x/net/http/httpguts"
)

// WebSocket returns a middleware for WebSocket upgrades. It refuses an upgrade from an origin that allowedOrigin does
// not admit with a 403, and strips the protocol headers of an upgrade that it admits, so that the endpoint the upgrade
// names sees a plain request. An upgrade without an Origin, which non-browser clients send, is admitted. Other
// requests pass through untouched.
func WebSocket(allowedOrigin func(r *http.Request, origin string) bool) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if !isWebSocketUpgrade(r) {
				return next(w, r) // No trace
			}
			origin := r.Header.Get("Origin")
			if origin != "" && !allowedOrigin(r, origin) {
				return errors.New("disallowed origin '%s'", origin, http.StatusForbidden)
			}
			for _, value := range r.Header.Values("Connection") {
				for name := range strings.SplitSeq(value, ",") {
					r.Header.Del(strings.TrimSpace(name))
				}
			}
			r.Header.Del("Connection")
			r.Header.Del("Upgrade")
			for name := range r.Header {
				if strings.HasPrefix(name, "Sec-Websocket-") {
					delete(r.Header, name)
				}
			}
			return next(w, r) // No trace
		}
	}
}

// isWebSocketUpgrade reports whether r asks to upgrade to a WebSocket.
func isWebSocketUpgrade(r *http.Request) bool {
	return httpguts.HeaderValuesContainsToken(r.Header.Values("Upgrade"), "websocket")
}
