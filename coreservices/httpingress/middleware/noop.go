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
	"github.com/microbus-io/fabric/connector"
)

// NoOp returns a middleware that delegates to the next middleware in the chain without taking any action.
// Use it to mark a position in the chain at which to insert other middleware.
func NoOp() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return next
	}
}
