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

// Hosts returns a middleware that refuses with a 421 a request addressed to a host that isAllowed does not allow.
// The host passed to isAllowed is the request's Host, port included.
func Hosts(isAllowed func(host string) bool) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if !isAllowed(r.Host) {
				return errors.New("disallowed host '%s'", r.Host, http.StatusMisdirectedRequest)
			}
			return next(w, r) // No trace
		}
	}
}
