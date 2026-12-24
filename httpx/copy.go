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

package httpx

import (
	"bytes"
	"io"
	"net/http"

	"github.com/microbus-io/errors"
)

/*
Copy writes the [http.Response] to the [http.ResponseWriter]: headers are added, the body is appended, and the
status code is overwritten. Like [io.Copy], it writes the body from its current read position to its end, and
leaves it fully read.

As an optimization, when the response body is a [BodyReader] and the writer is a [ResponseRecorder] or a
[MultiResponseRecorder], Copy hands parts of the response to the recorder rather than copying them: the header map if
the recorder has no headers yet, and the unread body bytes if the recorder has no body yet. The response must not be used after either
transfer, and the bytes should be considered read-only.
*/
func Copy(w http.ResponseWriter, res *http.Response) error {
	// Optimize for ResponseRecorder and BodyReader
	rr, ok1 := w.(*ResponseRecorder)
	if mrr, ok := w.(*MultiResponseRecorder); ok {
		rr, ok1 = mrr.ResponseRecorder, true
	}
	br, ok2 := res.Body.(*BodyReader)
	if ok1 && ok2 {
		if len(rr.header) == 0 && res.Header != nil {
			rr.header = res.Header
		} else {
			for k, vv := range res.Header {
				for _, v := range vv {
					w.Header().Add(k, v)
				}
			}
		}
		rr.statusCode = res.StatusCode
		rr.statusSet = true
		if br.bytes != nil {
			if rr.body == nil || rr.body.Len() == 0 {
				// This is somewhat risky: bytes are now owned by the buffer.
				// The memory savings are appealing to take this risk.
				rr.body = bytes.NewBuffer(br.take())
			} else {
				_, err := io.Copy(w, res.Body)
				if err != nil {
					return errors.Trace(err)
				}
			}
		}
		return nil
	}

	for k, vv := range res.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	if res.Body != nil {
		_, err := io.Copy(w, res.Body)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}
