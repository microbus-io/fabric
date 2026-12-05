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

package httpingressapi

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/pub"
)

// Do sends an HTTP request to the WebSocket connection at the client's host, ext-{conn}.id-{ingress
// instance}.http.ingress.core, as WSConn.Host reports it, and returns the
// connection's reply. The URL is treated as in a call to a microservice. Only its path and query are sent, and a path
// that does not start with exactly one slash is refused.
func (c Client) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil || req.URL.Opaque != "" {
		return nil, errors.New("invalid WebSocket request URL", http.StatusBadRequest)
	}
	path := req.URL.RequestURI()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, errors.New("invalid WebSocket request path '%s'", path, http.StatusBadRequest)
	}
	c.opts = slices.Concat(c.opts, []pub.Option{pub.CopyHeaders(req.Header.Clone())})
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	return c.WSRelay(ctx, method, path, req.Body)
}
