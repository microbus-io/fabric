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

	"github.com/microbus-io/fabric/connector"
)

// forwardingHeaders are the headers, other than those starting with X-Forwarded, in which proxies pass the client's
// address or the host it addressed, in lowercase with hyphens.
var forwardingHeaders = map[string]bool{
	"forwarded":                true,
	"forwarded-for":            true,
	"x-real-ip":                true,
	"client-ip":                true,
	"x-client-ip":              true,
	"x-cluster-client-ip":      true,
	"cf-connecting-ip":         true,
	"cf-connecting-ipv6":       true,
	"true-client-ip":           true,
	"fastly-client-ip":         true,
	"fly-client-ip":            true,
	"x-appengine-user-ip":      true,
	"x-envoy-external-address": true,
	"x-original-forwarded-for": true,
	"x-original-host":          true,
	"x-host":                   true,
}

// isForwardingHeader reports whether the header is a forwarding header, whatever its case and whether it is spelled
// with hyphens or underscores.
func isForwardingHeader(name string) bool {
	name = strings.ReplaceAll(strings.ToLower(name), "_", "-")
	return strings.HasPrefix(name, "x-forwarded") || forwardingHeaders[name]
}

/*
XForwarded returns a middleware that deletes the forwarding headers of the request: every header starting with
X-Forwarded, Forwarded, and the headers in which common proxies pass the client's address or the host it addressed,
such as X-Real-IP, CF-Connecting-IP and X-Original-Host. Names are matched regardless of case and of hyphens or
underscores. Neither the middleware after it nor the microservices behind the ingress see them. Place it after
[ClientIP], which reads X-Forwarded-For and records the IP address of the client for microservices to read.
*/
func XForwarded() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			for k := range r.Header {
				if isForwardingHeader(k) {
					delete(r.Header, k) // By its key as is, which may not be canonical
				}
			}
			return next(w, r) // No trace
		}
	}
}
