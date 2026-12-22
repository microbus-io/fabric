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

package utils

import (
	"context"
	"net/http"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestUtils_ToolError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name            string
		err             error
		statusCode      int
		message         string
		redactedCode    int
		redactedMessage string
	}{
		{"no_status", errors.New("SELECT secret"), 500, "SELECT secret", 500, "internal server error"},
		{"bad_gateway", errors.New("dial db.internal", 502), 502, "dial db.internal", 502, "bad gateway"},
		{"bad_request", errors.New("city is required", 400), 400, "city is required", 400, "city is required"},
		{"not_found", errors.New("no such order", 404), 404, "no such order", 404, "no such order"},
		{"time_budget", errors.New("SELECT secret", context.DeadlineExceeded, 408, "[time_budget]"),
			504, "SELECT secret: context deadline exceeded", 504, "gateway timeout"},
		{"ack_timeout", errors.New("ack timeout: https://my.host/path", 404, "[ack_timeout]"),
			502, "ack timeout: https://my.host/path", 502, "bad gateway"},
		{"own_timeout", errors.New("took too long", 408), 408, "took too long", 408, "took too long"},
		{"impossible_status", errors.New("secret", 999), 999, "secret", 500, "internal server error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)

			statusCode, message := ToolError(tc.err, false)
			assert.Expect(statusCode, tc.statusCode, message, tc.message)
			statusCode, message = ToolError(tc.err, true)
			assert.Expect(statusCode, tc.redactedCode, message, tc.redactedMessage)
			assert.NotEqual("", http.StatusText(statusCode))
		})
	}
}
