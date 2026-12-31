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

package openapi

import (
	"net/url"
	"strings"

	"github.com/microbus-io/fabric/httpx"
)

// Endpoint describes a single endpoint of a microservice, such as an RPC function.
type Endpoint struct {
	Hostname     string // The hostname of the microservice, which Render takes from the Service if empty
	Type         string // One of the feature types, such as FeatureFunction
	Name         string // The name of the feature in PascalCase
	Method       string // An HTTP method, or ANY or empty for all methods
	Route        string // As in the definition of the endpoint, such as /path, :444/path or //host/path
	Summary      string // The Go signature of the endpoint, which Render simplifies
	Description  string
	InputArgs    any  // A struct whose fields are the input arguments, not a pointer to one, or nil if there are none
	OutputArgs   any  // A struct whose fields are the output arguments, not a pointer to one, or nil if there are none
	RequiresAuth bool // Only an actor with certain claims may call the endpoint
}

// URL returns the full URL of the endpoint, such as https://my.service.example:444/path/{id}. If the route includes a
// host, that host takes the place of the endpoint's hostname. Path arguments are left in curly braces.
func (e *Endpoint) URL() string {
	return httpx.JoinHostAndPath(e.Hostname, e.Route)
}

// Port returns the port in the route of the endpoint, as a string. The default is "443". Port "0" stands for any port but
// 127 and 666.
//
// The route can take any of these forms:
//   - ":NNN" or ":NNN/path", with the port
//   - "//host:NNN/path", "https://host:NNN/path" or "http://host:NNN/path", with a host and the port
//   - any other form, such as "/path", "//host/path" or empty, for the default port, which is "80" if the route starts
//     with "http://"
func (e *Endpoint) Port() string {
	route := e.Route
	if strings.HasPrefix(route, ":") {
		rest := route[1:]
		if i := strings.Index(rest, "/"); i >= 0 {
			return rest[:i]
		}
		return rest
	}
	if strings.HasPrefix(route, "//") || strings.Contains(route, "://") {
		u, err := url.Parse(route)
		if err == nil {
			if p := u.Port(); p != "" {
				return p
			}
			if u.Scheme == "http" {
				return "80"
			}
		}
	}
	return "443"
}
