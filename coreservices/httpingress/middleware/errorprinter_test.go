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
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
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
			return errors.New("secret detail", statusCode,
				"[secret_cause]",
				"shown!", "s",
				"hidden", "h",
				"both", "internal",
				"both!", "public",
				"statusCode!", 1,
			)
		})(w, r)
		assert.NoError(err)
		var body struct {
			Err map[string]any `json:"err"`
		}
		err = json.NewDecoder(w.Result().Body).Decode(&body)
		assert.NoError(err)
		return w.StatusCode(), body.Err
	}

	// Only the public properties are revealed, whatever the status, and they do not replace the fields of the error
	assertPublic := func(printed map[string]any) {
		assert.Equal("s", printed["shown"])
		assert.Equal("public", printed["both"])
		assert.NotEqual(1.0, printed["statusCode"])
		names := slices.Sorted(maps.Keys(printed))
		assert.Equal([]string{"both", "error", "shown", "statusCode"}, names)
	}

	// The message of a 4xx is revealed
	status, printed := printErr(true, http.StatusNotFound)
	assert.Equal(http.StatusNotFound, status)
	assert.Equal("secret detail", printed["error"])
	assertPublic(printed)
	assert.Nil(printed["stack"])
	assert.Nil(printed["faultCode"])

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
		assertPublic(printed)
		assert.Nil(printed["stack"])
		assert.Nil(printed["faultCode"])
	}

	// Nothing is redacted when redaction is off
	status, printed = printErr(false, http.StatusNotImplemented)
	assert.Equal(http.StatusNotImplemented, status)
	assert.Equal("secret detail", printed["error"])
	assert.Equal("s", printed["shown"])
	assert.Equal("h", printed["hidden"])
	assert.Equal("public", printed["both"])
	assert.Equal(float64(http.StatusNotImplemented), printed["statusCode"])
	for name := range printed {
		assert.False(strings.HasSuffix(name, "!"), name)
	}
	assert.NotNil(printed["stack"])
	assert.Equal("secret_cause", printed["faultCode"])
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

// TestErrorPrinter_KeepsHeadersOfLastMiddleware checks that the headers set with an error at the end of the chain reach the
// client through the middleware that hold back the response.
func TestErrorPrinter_KeepsHeadersOfLastMiddleware(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	varyByOrigin := func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Add("Vary", "Origin")
			return next(w, r)
		}
	}
	redact := func() bool { return true }
	for name, mw := range map[string]Middleware{
		"Compress":          Compress(),
		"ErrorPageRedirect": ErrorPageRedirect(http.StatusUnauthorized, "/login"),
	} {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
		r.Header.Set("User-Agent", "Mozilla/5.0")
		err := Group(ErrorPrinter(redact), varyByOrigin, mw)(func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Retry-After", "7")
			w.Header().Add("Vary", "Cookie")
			return errors.New("slow down", http.StatusTooManyRequests)
		})(w, r)
		assert.NoError(err)
		assert.Equal(http.StatusTooManyRequests, w.StatusCode(), name)
		assert.Equal("7", w.Header().Get("Retry-After"), name)
		assert.Equal([]string{"Origin", "Cookie"}, w.Header().Values("Vary"), name)
	}
}
