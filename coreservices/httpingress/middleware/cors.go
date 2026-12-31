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
Access-Control-Request-Method) and refuses requests from disallowed origins with a 403.

The allowedOrigin callback decides for each request that has an Origin header. It returns the value to set in
Access-Control-Allow-Origin, whether the origin is trusted to make credentialed requests, and whether to refuse the
request. The literal "*" value allows any origin, and is never credentialed. With an empty value that is not refused, the
request goes on and no CORS headers are added, so browsers allow only same-origin reads of the response, unless the
microservice sets CORS headers of its own.

The Authorization cookie is removed from the request of an allowed origin that is not credentialed. The CORS headers of
an allowed origin replace those that the rest of the chain set. Every response varies by Origin.
*/
func Cors(
	allowedOrigin func(r *http.Request, origin string) (allowed string, credentialed bool, refuse bool),
) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			// https://developer.mozilla.org/en-US/docs/Web/HTTP/CORS
			w.Header().Add("Vary", "Origin")
			origin := r.Header.Get("Origin")
			if origin == "" {
				return next(w, r) // No trace
			}
			allowed, credentialed, refuse := allowedOrigin(r, origin)
			if refuse {
				return errors.New("disallowed origin '%s'", origin, http.StatusForbidden)
			}
			if r.Method == "OPTIONS" && r.Header.Get("Access-Control-Request-Method") != "" {
				// CORS preflight requests are returned empty. One without CORS headers fails in the browser.
				setCorsHeaders(w.Header(), r, allowed, credentialed)
				w.WriteHeader(http.StatusNoContent)
				return nil
			}
			if allowed != "" && !credentialed {
				// The browser attaches it to a form that the origin posts, though the origin has no credentials
				dropAuthorizationCookie(r, func(value string) bool { return true })
			}
			err := next(w, r)
			setCorsHeaders(w.Header(), r, allowed, credentialed)
			return err // No trace
		}
	}
}

// setCorsHeaders sets the CORS headers of the response to a request whose origin is allowed, in place of any that the
// response has. An empty allowed value leaves the response as it is.
func setCorsHeaders(h http.Header, r *http.Request, allowed string, credentialed bool) {
	if allowed == "" {
		return
	}
	// https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers
	h.Set("Access-Control-Allow-Origin", allowed)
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
		return
	}
	// Uncredentialed mode: a page cannot read a response to a request with credentials, and the * values below act
	// as true wildcards.
	// Authorization is carved out of the Allow-Headers wildcard by spec and must be named.
	h.Del("Access-Control-Allow-Credentials")
	h.Set("Access-Control-Allow-Methods", "*")
	h.Set("Access-Control-Allow-Headers", "*, Authorization")
	h.Set("Access-Control-Expose-Headers", "*")
}
