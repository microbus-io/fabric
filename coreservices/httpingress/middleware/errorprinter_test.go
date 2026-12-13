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
	"encoding/json"
	"net/http"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestErrorPrinter_Redact(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	printErr := func(redact bool, statusCode int) (status int, printed map[string]any) {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", "/", nil)
		mw := ErrorPrinter(func() bool { return redact })
		err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
			tracedErr := errors.Convert(errors.New("secret detail", statusCode,
				"[secret_cause]",
				"visible", "v",
				"_hidden", "h",
			))
			tracedErr.Hop = 2
			return tracedErr
		})(w, r)
		assert.NoError(err)
		var body struct {
			Err map[string]any `json:"err"`
		}
		err = json.NewDecoder(w.Result().Body).Decode(&body)
		assert.NoError(err)
		return w.StatusCode(), body.Err
	}

	// The message of a 4xx is revealed
	status, printed := printErr(true, http.StatusNotFound)
	assert.Equal(http.StatusNotFound, status)
	assert.Equal("secret detail", printed["error"])
	assert.Equal("v", printed["visible"])
	assert.Nil(printed["_hidden"])
	assert.Nil(printed["stack"])
	assert.Nil(printed["faultCode"])
	assert.Nil(printed["hop"])

	// The message of a 5xx is replaced by the standard text of its status
	for code, text := range map[int]string{
		http.StatusInternalServerError: "internal server error",
		http.StatusNotImplemented:      "not implemented",
		http.StatusServiceUnavailable:  "service unavailable",
		http.StatusGatewayTimeout:      "gateway timeout",
		599:                            "internal server error", // No standard text
	} {
		status, printed = printErr(true, code)
		assert.Equal(code, status)
		assert.Equal(text, printed["error"])
		assert.Equal("v", printed["visible"])
		assert.Nil(printed["_hidden"])
		assert.Nil(printed["stack"])
		assert.Nil(printed["faultCode"])
		assert.Nil(printed["hop"])
	}

	// Nothing is redacted when redaction is off
	status, printed = printErr(false, http.StatusNotImplemented)
	assert.Equal(http.StatusNotImplemented, status)
	assert.Equal("secret detail", printed["error"])
	assert.Equal("h", printed["_hidden"])
	assert.NotNil(printed["stack"])
	assert.Equal("secret_cause", printed["faultCode"])
	assert.Equal(2.0, printed["hop"])
}

func TestErrorPrinter_KeepsHeaders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/", nil)
	mw := ErrorPrinter(func() bool { return true })
	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.Header().Set("Access-Control-Allow-Origin", "https://app.example")
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Retry-After", "30")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", "12")
		w.Header().Set("ETag", `"abc"`)
		w.Header().Set("Content-Digest", "sha-256=:AAAA:")
		w.Header().Set("Cache-Control", "max-age=3600")
		return errors.New("busy", http.StatusServiceUnavailable)
	})(w, r)
	assert.NoError(err)
	res := w.Result()
	assert.Equal(http.StatusServiceUnavailable, res.StatusCode)

	// The headers that middleware set are kept
	assert.Equal("https://app.example", res.Header.Get("Access-Control-Allow-Origin"))
	assert.Equal("Origin", res.Header.Get("Vary"))
	assert.Equal("30", res.Header.Get("Retry-After"))
	assert.Equal("default-src 'none'", res.Header.Get("Content-Security-Policy"))

	// Those that describe the body are replaced
	assert.Equal("application/json", res.Header.Get("Content-Type"))
	assert.Equal("no-cache, no-store, max-age=0", res.Header.Get("Cache-Control"))
	assert.Equal("", res.Header.Get("ETag"))
	assert.Equal("", res.Header.Get("Content-Digest"))
	assert.NotEqual("12", res.Header.Get("Content-Length"))
}
