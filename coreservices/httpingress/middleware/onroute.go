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
	"regexp"
	"strings"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/internal/utils"
)

/*
OnRoute returns a middleware that applies the conditional middleware only to requests whose URL path matches the
predicate. Other requests skip it.
The path of a request starts with the internal hostname, in lowercase and without the default port, such as
/my.example/path, however the client wrote it.

Do not rely on a match for access control. A client can reach an endpoint on port :0 also by naming another port that
the ingress allows, such as /my.example:8443/path. Protect an endpoint with requiredClaims.
*/
func OnRoute(applyToPath func(path string) bool, conditional Middleware) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		nextOnRoute := conditional(next)
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			if applyToPath(r.URL.Path) {
				return nextOnRoute(w, r) // No trace
			} else {
				return next(w, r) // No trace
			}
		}
	}
}

/*
OnRoutePrefix returns a middleware that applies the conditional middleware only to requests whose URL path starts with
the prefix. The path starts with the internal hostname, such as /my.example/path. Do not rely on a match for access
control, since a client may reach the endpoint by another path. Protect an endpoint with requiredClaims.

	httpIngress.Middleware().Append("PrivateImages", middleware.OnRoutePrefix("/images/", middleware.CacheControl("private")))
*/
func OnRoutePrefix(pathPrefix string, conditional Middleware) Middleware {
	if !strings.HasPrefix(pathPrefix, "/") {
		pathPrefix = "/" + pathPrefix
	}
	pathPrefix = utils.NormalizeExternalPath(pathPrefix)
	return OnRoute(func(path string) bool {
		return strings.HasPrefix(path, pathPrefix)
	}, conditional)
}

// OnRouteRegex returns a middleware that applies the conditional middleware only to requests whose URL path matches the
// regexp, anywhere in the path unless the regexp is anchored. The path starts with the internal hostname, in lowercase
// and without the default port, such as /my.example/path. Do not rely on a match for access control, since a client may
// reach the endpoint by another path. Protect an endpoint with requiredClaims.
func OnRouteRegex(re *regexp.Regexp, conditional Middleware) Middleware {
	return OnRoute(func(path string) bool {
		return re.MatchString(path)
	}, conditional)
}
