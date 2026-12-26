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

	"github.com/microbus-io/fabric/connector"
)

// WebSocketConnect returns a middleware that ends the chain for requests to open a WebSocket, as told by the predicate.
// It responds to them with a 101 status, on which the ingress goes on to open the connection.
func WebSocketConnect(isConnect func(r *http.Request) bool) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if isConnect(r) {
				w.WriteHeader(http.StatusSwitchingProtocols)
				return nil
			}
			return next(w, r) // No trace
		}
	}
}
