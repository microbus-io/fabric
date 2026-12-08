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
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
)

/*
RequestEncoding returns a middleware that refuses with a 415 a request whose body has a Content-Encoding other than
identity, such as gzip, before the body is read. A request without a body passes, whatever its Content-Encoding.

To accept compressed bodies on some routes, apply the middleware to the other routes only:

	httpIngress.Middleware().Replace(httpingress.RequestEncoding, middleware.OnRoute(func(path string) bool {
		return !strings.HasPrefix(path, "/ingest.example/")
	}, middleware.RequestEncoding()))
*/
func RequestEncoding() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
				return next(w, r) // No trace
			}
			for _, line := range r.Header.Values("Content-Encoding") {
				for coding := range strings.SplitSeq(line, ",") {
					coding = strings.TrimSpace(coding)
					if coding != "" && !strings.EqualFold(coding, "identity") {
						w.Header().Set("Accept-Encoding", "identity")
						return errors.New("unsupported content encoding", http.StatusUnsupportedMediaType)
					}
				}
			}
			return next(w, r) // No trace
		}
	}
}
