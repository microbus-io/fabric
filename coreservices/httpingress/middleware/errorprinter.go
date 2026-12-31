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
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/httpx"
)

// digestHeaders are the response headers that hold a digest of the content.
var digestHeaders = []string{
	"Content-Digest",
	"Repr-Digest",
	"Digest",
	"Content-Md5",
}

// bodyHeaders are the response headers that describe a body, other than digestHeaders, which an error response
// replaces.
var bodyHeaders = []string{
	"Content-Type",
	"Content-Length",
	"Content-Encoding",
	"Content-Range",
	"Content-Disposition",
	"Etag",
	"Last-Modified",
}

/*
ErrorPrinter returns a middleware that responds with any error that the rest of the chain returns, in JSON. Place it at
the beginning of the chain, since it prints only the errors of the middleware after it.

The redact callback decides for each error whether to hide its details from the client. When redacted, the stack trace is
left out, the message of an error that is not a 4xx is replaced by the standard text of its status code, and only the
properties that are marked as public are printed, whatever the status code. The name of a public property ends with a
bang, such as "retryAfter!", which is not printed. A public property is printed in place of an unmarked property of the
same name.

The error response keeps the headers that the middleware after ErrorPrinter set, such as Access-Control-Allow-Origin or
Retry-After, except those that describe a body, such as Content-Type, which the error replaces.

The error is a JSON object under the property "err" of the root object. The properties of the error are printed beside its
other fields.

	{
		"err": {
			"error": "message",
			"stack": [...],
			"statusCode": 500,
			"trace": "0123456789abcdef0123456789abcdef",
			"propName": "propValue"
		}
	}
*/
func ErrorPrinter(redact func() bool) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			ww := httpx.NewResponseRecorder()
			downstreamErr := next(ww, r) // No trace
			if downstreamErr == nil {
				err = httpx.Copy(w, ww.Result())
				return errors.Trace(err)
			}
			tracedError := errors.Convert(downstreamErr)

			// Status code
			statusCode := tracedError.StatusCode
			if statusCode < 200 || statusCode >= 1000 {
				statusCode = http.StatusInternalServerError
			}
			var printedError *errors.TracedError
			if !redact() {
				unredacted := *tracedError
				unredacted.Properties = printedProperties(tracedError.Properties, false)
				printedError = &unredacted
			} else {
				printedError = &errors.TracedError{
					StatusCode: statusCode,
					Stack:      nil, // Redact stack trace
					Trace:      tracedError.Trace,
					Properties: printedProperties(tracedError.Properties, true),
				}
				// Only reveal 4xx errors to external users
				if statusCode < 400 || statusCode >= 500 {
					text := errors.New("", statusCode).Error() // Use the standard error for the status code
					if text == "" {
						text = "internal server error"
					}
					printedError.Err = fmt.Errorf("%s", text)
				} else {
					printedError.Err = tracedError.Err
				}
			}
			for name, values := range ww.Header() {
				w.Header()[name] = values
			}
			for _, name := range slices.Concat(bodyHeaders, digestHeaders) {
				w.Header().Del(name)
			}
			// Invalid UTF-8 is let through, so that a bad byte does not replace the error with a failure to encode it
			body, err := json.Marshal(struct {
				Err error `json:"err"`
			}{
				Err: printedError,
			}, jsontext.AllowInvalidUTF8(true), jsontext.WithIndent("  "))
			if err != nil {
				// The error cannot be encoded, so the client gets the status alone
				body = fmt.Appendf(nil, `{"err":{"error":%q,"statusCode":%d}}`, strings.ToLower(http.StatusText(statusCode)), statusCode)
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-cache, no-store, max-age=0")
			w.WriteHeader(statusCode)
			_, err = w.Write(body)
			return errors.Trace(err)
		}
	}
}

// printedProperties returns the properties of an error by the names under which they are printed: the public ones without
// their bang, and the others only if not redacted. A public property is printed rather than another of the same name, and
// not at all if its name without the bang is that of a field of the error, such as "statusCode!".
func printedProperties(properties map[string]any, redact bool) map[string]any {
	printed := make(map[string]any, len(properties))
	for name, value := range properties {
		if !redact && !strings.HasSuffix(name, "!") {
			printed[name] = value
		}
	}
	for name, value := range properties {
		publicName, isPublic := strings.CutSuffix(name, "!")
		if isPublic && publicName != "" && !slices.Contains(reservedErrorFields, publicName) {
			printed[publicName] = value
		}
	}
	return printed
}

// reservedErrorFields are the names of the fields of an error, which a property cannot take.
var reservedErrorFields = []string{"error", "statusCode", "faultCode", "stack", "trace"}
