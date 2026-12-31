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
	"context"
	"net/http"
	"time"

	"github.com/microbus-io/fabric/connector"
)

// Timeout returns a middleware that limits the time that the rest of the chain has for a request, by the deadline of the
// request's context. An earlier deadline stays in effect. A budget of zero or less sets no limit. In the default chain of
// the ingress, the budget starts once the body of the request was read.
func Timeout(budget func() time.Duration) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			ctx := r.Context()
			timeBudget := budget()
			if timeBudget > 0 {
				var cancel context.CancelFunc
				delegateCtx, cancel := context.WithTimeout(ctx, timeBudget)
				defer cancel()
				r = r.WithContext(delegateCtx)
			}
			return next(w, r) // No trace
		}
	}
}
