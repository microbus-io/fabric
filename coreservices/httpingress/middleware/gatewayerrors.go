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

// GatewayErrors returns a middleware that gives an error raised behind the ingress the status code of a gateway. A 408
// that the framework raised when a time budget or a transfer ran out is returned as a 504, and any other error as is.
func GatewayErrors() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			err = next(w, r)
			if err == nil || errors.StatusCode(err) != http.StatusRequestTimeout {
				return err // No trace
			}
			switch errors.FaultCode(err) {
			case "time_budget", "transfer_expired":
				return errors.Trace(err, http.StatusGatewayTimeout)
			}
			return err // No trace
		}
	}
}
