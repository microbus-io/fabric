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
	"bytes"
	"io"
	"net/http"
	"os"
	"sync/atomic"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/httpx"
)

/*
RequestBody returns a middleware that reads the body of the request into memory. It passes the request on with its
body replaced by an [httpx.BodyReader] over the bytes, or by [http.NoBody] when the body is empty, and with its
ContentLength set to the number of bytes read.

The bodies held by the requests in flight through the middleware may together take at most the number of bytes that limit
returns, and a request that would exceed it is refused with a 413. A body is held until the rest of the chain returns. A
body cut short, before its declared length or in the middle of a chunk, is refused with a 400, and one still being read
past the server's read timeout with a 408.
*/
func RequestBody(limit func() int64) Middleware {
	var used atomic.Int64
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			if r.Body == nil || r.ContentLength == 0 {
				r.Body = http.NoBody
				return next(w, r) // No trace
			}
			held := int64(0)
			defer func() {
				used.Add(-held) // Release the memory when the chain returns, or panics
			}()
			body, err := readBody(r, limit(), &used, &held)
			if err != nil {
				return errors.Trace(err)
			}
			r.ContentLength = int64(len(body))
			r.Body = http.NoBody
			if len(body) > 0 {
				r.Body = httpx.NewBodyReader(body)
			}
			return next(w, r) // No trace
		}
	}
}

// readBody reads the body of the request to its end and closes it. It adds the bytes it holds to used and to held, and
// refuses a body that takes used past limit.
func readBody(r *http.Request, limit int64, used *atomic.Int64, held *int64) (body []byte, err error) {
	defer r.Body.Close()
	if r.ContentLength > 0 && used.Load()+r.ContentLength > limit {
		return nil, errors.New("insufficient memory", http.StatusRequestEntityTooLarge)
	}
	bufSize := r.ContentLength
	if bufSize < 0 || bufSize > 64*1024 {
		bufSize = 64 * 1024 // Max 64KB
	}
	var result bytes.Buffer
	buf := make([]byte, bufSize)
	for {
		n, err := r.Body.Read(buf)
		if n > 0 {
			*held += int64(n)
			if used.Add(int64(n)) > limit {
				return nil, errors.New("insufficient memory", http.StatusRequestEntityTooLarge)
			}
			result.Write(buf[:n])
		}
		if err == io.EOF {
			return result.Bytes(), nil
		}
		if err != nil {
			return nil, readError(err)
		}
	}
}

// readError returns the error with which to answer a request whose body failed to read. Its message is fixed, and
// leaves out the cause.
func readError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return errors.New("request body too large", http.StatusRequestEntityTooLarge)
	}
	statusCode := errors.StatusCode(err)
	if statusCode >= 400 && statusCode < 500 {
		return errors.New("failed to read request body", statusCode)
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return errors.New("timed out reading request body", http.StatusRequestTimeout)
	}
	return errors.New("failed to read request body", http.StatusBadRequest)
}
