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

// BlockedPaths returns a middleware that refuses with a 404 a request whose path isBlocked reports as blocked.
// The path passed to isBlocked is the full path of the URL, decoded and without query arguments. If it names a
// microservice, it starts with its hostname in lowercase, such as /my.example/path.
func BlockedPaths(isBlocked func(path string) bool) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		notFound := errors.New("", http.StatusNotFound)
		return func(w http.ResponseWriter, r *http.Request) error {
			if isBlocked(r.URL.Path) {
				w.WriteHeader(http.StatusNotFound)
				return notFound
			}
			return next(w, r) // No trace
		}
	}
}
