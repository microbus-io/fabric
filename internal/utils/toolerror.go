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
	"net/http"

	"github.com/microbus-io/errors"
)

// ToolError returns the status code and the message with which to tell an LLM or an MCP client that a tool failed. The
// status is the one that the HTTP ingress shows an external client: a time budget that ran out is a 504, and a tool whose
// microservice is missing is a 502, since the caller did not choose its URL. When redacted, only a 4xx keeps its message,
// and others get the standard text of their status.
func ToolError(err error, redact bool) (statusCode int, message string) {
	statusCode = errors.StatusCode(err)
	switch {
	case statusCode == http.StatusRequestTimeout && errors.FaultCode(err) == "time_budget":
		statusCode = http.StatusGatewayTimeout
	case statusCode == http.StatusNotFound && errors.FaultCode(err) == "ack_timeout":
		statusCode = http.StatusBadGateway
	}
	if !redact {
		return statusCode, err.Error()
	}
	if statusCode >= 400 && statusCode < 500 {
		return statusCode, err.Error()
	}
	if http.StatusText(statusCode) == "" {
		statusCode = http.StatusInternalServerError
	}
	return statusCode, errors.New("", statusCode).Error()
}
