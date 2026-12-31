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
	"net/url"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/trc"
	"go.opentelemetry.io/otel/trace"
)

// Hosts returns a middleware that refuses with a 421 a request addressed to a host that isAllowed does not allow.
// The host passed to isAllowed is the request's Host as the client wrote it, port included. It is empty if the request
// has none. The hostname of an allowed host, without a trailing dot, is recorded as the server address of the request's
// trace span.
func Hosts(isAllowed func(host string) bool) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if !isAllowed(r.Host) {
				return errors.New("disallowed host '%s'", r.Host, http.StatusMisdirectedRequest)
			}
			hostname := strings.TrimSuffix((&url.URL{Host: r.Host}).Hostname(), ".")
			if hostname != "" {
				trc.NewSpan(trace.SpanFromContext(r.Context())).SetAttributes("server.address", hostname)
			}
			return next(w, r) // No trace
		}
	}
}
