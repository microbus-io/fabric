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

package httpx

import "net/http"

// standardMethods is the set of standard HTTP methods, other than CONNECT.
var standardMethods = map[string]bool{
	http.MethodGet:     true,
	http.MethodHead:    true,
	http.MethodPost:    true,
	http.MethodPut:     true,
	http.MethodDelete:  true,
	http.MethodOptions: true,
	http.MethodTrace:   true,
	http.MethodPatch:   true,
}

// IsStandardMethod reports whether the method is GET, HEAD, POST, PUT, DELETE, OPTIONS, TRACE or PATCH, in uppercase.
// These are the methods a microservice accepts on a request. CONNECT is not one of them, since it asks a proxy for a
// tunnel to a host rather than addressing a resource.
func IsStandardMethod(method string) bool {
	return standardMethods[method]
}
