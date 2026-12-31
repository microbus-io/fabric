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
	"github.com/microbus-io/fabric/httpx"
)

// SecureRedirect returns a middleware that redirects a GET request from HTTP port 80 to HTTPS port 443, while
// isSecurePort443 returns true. The port is that of the Host header, which is 80 if the header has none. A request without
// a Host is not redirected, since it names no host to redirect to.
//
// A proxy that decrypts HTTPS and forwards plain HTTP to an ingress that also serves HTTPS on port 443 can make the
// browser redirect without end. Have the proxy forward to port 443, or do not serve HTTPS on the ingress.
func SecureRedirect(isSecurePort443 func() bool) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			if r.TLS == nil && r.Method == "GET" && r.URL.Host != "" && httpx.EffectivePort(r.URL) == "80" && isSecurePort443() {
				u := *r.URL
				u.Scheme = "https"
				u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
				s := u.String()
				http.Redirect(w, r, s, http.StatusTemporaryRedirect)
				return nil
			}
			return next(w, r) // No trace
		}
	}
}
