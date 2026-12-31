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

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/metrics/metricsapi"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/service"
)

// Logger returns a middleware that logs each request, other than those to the metrics core microservice, and each error
// that the rest of the chain returns. A 5xx is logged as an error, and any other status as info. The query arguments of
// the request are left out, since they often carry credentials.
func Logger(logger service.Logger) Middleware {
	loggedPath := func(r *http.Request, maxLen int) string {
		return utils.TruncateString(strings.ToValidUTF8(r.URL.Path, "\uFFFD"), maxLen)
	}

	return func(next connector.HTTPHandler) connector.HTTPHandler {
		metricsPrefix := "/" + metricsapi.Hostname
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			if !strings.HasPrefix(r.URL.Path, metricsPrefix) {
				logger.LogInfo(r.Context(), "Request received",
					"path", loggedPath(r, 512),
				)
			}
			err = next(w, r) // No trace
			if err != nil {
				statusCode := errors.StatusCode(err)
				if statusCode < 200 || statusCode >= 1000 {
					statusCode = http.StatusInternalServerError
				}
				logFunc := logger.LogError
				maxLen := 2048
				if statusCode < 500 {
					logFunc = logger.LogInfo
					maxLen = 512
				}
				logFunc(r.Context(), "Serving",
					"error", err,
					"path", loggedPath(r, maxLen),
					"status", statusCode,
				)
			}
			return err // No trace
		}
	}
}
