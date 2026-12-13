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
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestGatewayErrors_StatusCode(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	testCases := []struct {
		err        error
		statusCode int
		faultCode  string
	}{
		{errors.New("timeout", http.StatusRequestTimeout, "[time_budget]"), http.StatusGatewayTimeout, "time_budget"},
		{errors.New("timeout", http.StatusRequestTimeout, "[transfer_expired]"), http.StatusGatewayTimeout, "transfer_expired"},
		// A 408 that is the client's doing, or that a handler returned as its own answer
		{errors.New("timeout", http.StatusRequestTimeout), http.StatusRequestTimeout, ""},
		// A handler that gave the error a status of its own
		{errors.New("timeout", http.StatusConflict, "[time_budget]"), http.StatusConflict, "time_budget"},
		{errors.New("ack timeout", http.StatusNotFound, "[ack_timeout]"), http.StatusNotFound, "ack_timeout"},
		{errors.New("failed"), http.StatusInternalServerError, ""},
	}
	for _, tc := range testCases {
		err := GatewayErrors()(func(w http.ResponseWriter, r *http.Request) error {
			return tc.err
		})(httpx.NewResponseRecorder(), nil)
		assert.Error(err)
		assert.Equal(tc.statusCode, errors.StatusCode(err))
		assert.Equal(tc.faultCode, errors.FaultCode(err))
	}

	err := GatewayErrors()(func(w http.ResponseWriter, r *http.Request) error {
		return nil
	})(httpx.NewResponseRecorder(), nil)
	assert.NoError(err)
}
