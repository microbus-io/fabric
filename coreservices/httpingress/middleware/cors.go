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

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
)

/*
Cors returns a middleware that responds to CORS preflight requests (OPTIONS with Origin and
Access-Control-Request-Method) and blocks requests from disallowed origins.
allowedOrigin decides for a request with an Origin header. It returns the value to set in
Access-Control-Allow-Origin, whether the origin is trusted to make credentialed requests, and whether to refuse the
request with a 403. The literal "*" value allows any origin; it is never credentialed. An empty value that is not
refused passes the request on with no CORS headers, so browsers allow only same-origin reads of its response.
*/
func Cors(
	allowedOrigin func(r *http.Request, origin string) (allowed string, credentialed bool, refuse bool),
) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			// https://developer.mozilla.org/en-US/docs/Web/HTTP/CORS
			origin := r.Header.Get("Origin")
			if origin != "" {
				allowed, credentialed, refuse := allowedOrigin(r, origin)
				if refuse {
					return errors.New("disallowed origin '%s'", origin, http.StatusForbidden)
				}
				preflight := r.Method == "OPTIONS" && r.Header.Get("Access-Control-Request-Method") != ""
				if allowed == "" {
					if preflight {
						// A preflight without CORS headers fails in the browser
						w.WriteHeader(http.StatusNoContent)
						return nil
					}
					return next(w, r) // No trace
				}
				// https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", allowed)
				if allowed != "*" {
					// A reflected origin varies by request; a shared cache must not serve it across origins
					h.Add("Vary", "Origin")
				}
				if credentialed && allowed != "*" {
					// Credentialed mode: a * is taken literally rather than as a wildcard,
					// so the preflight's requested method and headers are reflected instead
					h.Set("Access-Control-Allow-Credentials", "true")
					if r.Method == "OPTIONS" {
						reqMethod := r.Header.Get("Access-Control-Request-Method")
						if reqMethod != "" {
							h.Set("Access-Control-Allow-Methods", reqMethod)
							h.Add("Vary", "Access-Control-Request-Method")
						}
						reqHeaders := r.Header.Get("Access-Control-Request-Headers")
						if reqHeaders != "" {
							h.Set("Access-Control-Allow-Headers", reqHeaders)
							h.Add("Vary", "Access-Control-Request-Headers")
						}
					}
				} else {
					// Uncredentialed mode: the browser blocks credentials, and the * values below act
					// as true wildcards.
					// Authorization is carved out of the Allow-Headers wildcard by spec and must be named.
					h.Set("Access-Control-Allow-Methods", "*")
					h.Set("Access-Control-Allow-Headers", "*, Authorization")
					h.Set("Access-Control-Expose-Headers", "*")
				}
				if preflight {
					// CORS preflight requests are returned empty
					w.WriteHeader(http.StatusNoContent)
					return nil
				}
			}
			return next(w, r) // No trace
		}
	}
}
