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

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
)

// InternalHeaders returns a middleware that removes the internal headers of the bus from the request and from the
// response: those that start with Microbus-, and Traceparent and Tracestate. It also removes the Connection and Keep-Alive
// headers from both, since they are about the client's connection to the ingress, and Upgrade and Proxy-Connection from
// the response, since HTTP/2 does not allow them. Place it before any middleware that sets a Microbus- header of the
// request, such as [ClientIP] and [Authorization].
func InternalHeaders() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			// Do not accept internal headers
			for h := range r.Header {
				if isInternalHeader(h) {
					r.Header.Del(h)
				}
			}
			err = next(w, r)
			// Do not leak internal headers
			for h := range w.Header() {
				if isInternalHeader(h) || h == "Upgrade" || h == "Proxy-Connection" {
					w.Header().Del(h)
				}
			}
			return err // No trace
		}
	}
}

// isInternalHeader reports whether the header, given by its canonical name, must not pass between the client and the
// bus.
func isInternalHeader(h string) bool {
	return strings.HasPrefix(h, frame.HeaderPrefix) || h == "Traceparent" || h == "Tracestate" ||
		h == "Connection" || h == "Keep-Alive"
}
