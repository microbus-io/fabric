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
	"strconv"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
)

// FragRequest divides an HTTP request into one or more fragments whose bodies do not exceed a given size. The framework
// uses it for a request that is too large for one message on the bus.
type FragRequest struct {
	origRequest   *http.Request
	bodyFragments [][]byte
	noFrags       bool
}

// NewFragRequest divides the request into fragments with bodies of up to fragmentSize bytes. A body that is not a
// [BodyReader] is read to its end, and is not closed. If the request has a body, a fragmentSize that is not positive is
// an error.
func NewFragRequest(r *http.Request, fragmentSize int64) (*FragRequest, error) {
	if r.Body == nil {
		return &FragRequest{origRequest: r, noFrags: true}, nil
	}
	if fragmentSize <= 0 {
		return nil, errors.New("non-positive fragment size")
	}

	result := &FragRequest{origRequest: r}

	if bodyReader, ok := (r.Body).(*BodyReader); ok {
		// BodyReader optimization
		body := bodyReader.Bytes()
		if len(body) <= int(fragmentSize) {
			r.Header.Set("Content-Length", strconv.Itoa(len(body)))
			r.ContentLength = int64(len(body))
			if len(body) == 0 {
				r.Body = http.NoBody
			}
			return &FragRequest{origRequest: r, noFrags: true}, nil
		}
		for s := int64(0); s < int64(len(body)); s += fragmentSize {
			if s+fragmentSize < int64(len(body)) {
				result.bodyFragments = append(result.bodyFragments, body[s:s+fragmentSize])
			} else {
				result.bodyFragments = append(result.bodyFragments, body[s:])
			}
		}
	} else {
		// Any reader
		for {
			var buf bytes.Buffer
			lr := io.LimitReader(r.Body, int64(fragmentSize))
			n, err := io.Copy(&buf, lr)
			if err != nil {
				return nil, errors.Trace(err)
			}
			if n == 0 && len(result.bodyFragments) > 0 {
				break // The body ended with the fragment before
			}
			result.bodyFragments = append(result.bodyFragments, buf.Bytes())
			if n < fragmentSize {
				break
			}
		}
	}

	return result, nil
}

// N returns the number of fragments, which is at least 1.
func (fr *FragRequest) N() int {
	if fr.noFrags {
		return 1
	}
	return len(fr.bodyFragments)
}

// Fragment returns the fragment at the index, from 1 to [FragRequest.N]. Any other index is an error. If there is only
// one fragment, it may be the original request itself.
func (fr *FragRequest) Fragment(index int) (f *http.Request, err error) {
	if fr.noFrags {
		if index == 1 {
			return fr.origRequest, nil
		}
		return nil, errors.New("index out of bounds")
	}

	if index < 1 || index > len(fr.bodyFragments) {
		return nil, errors.New("index out of bounds")
	}
	body := fr.bodyFragments[index-1]
	n := int64(len(body))

	// Prepare the HTTP request
	fragment, err := http.NewRequestWithContext(
		fr.origRequest.Context(), fr.origRequest.Method, fr.origRequest.URL.String(), bytes.NewReader(body),
	)
	if err != nil {
		return nil, errors.Trace(err)
	}
	fragment.Host = fr.origRequest.Host
	for k, vv := range fr.origRequest.Header {
		fragment.Header[k] = vv
	}
	fragment.Header.Set("Content-Length", strconv.FormatInt(n, 10))
	frame.Of(fragment).SetFragment(index, len(fr.bodyFragments))

	return fragment, nil
}
