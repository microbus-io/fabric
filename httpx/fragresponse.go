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

// FragResponse divides an HTTP response into one or more fragments whose bodies do not exceed a given size. The
// framework uses it for a response that is too large for one message on the bus.
type FragResponse struct {
	origResponse  *http.Response
	bodyFragments [][]byte
	noFrags       bool
}

// NewFragResponse divides the response into fragments with bodies of up to fragmentSize bytes. A body that is not a
// [BodyReader] is read to its end, and is not closed. If the response has a body, a fragmentSize that is not positive
// is an error.
func NewFragResponse(r *http.Response, fragmentSize int64) (*FragResponse, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return &FragResponse{origResponse: r, noFrags: true}, nil
	}
	if fragmentSize <= 0 {
		return nil, errors.New("non-positive fragment size")
	}

	result := &FragResponse{origResponse: r}

	if bodyReader, ok := (r.Body).(*BodyReader); ok {
		// BodyReader optimization
		body := bodyReader.Bytes()
		if len(body) <= int(fragmentSize) {
			r.Header.Set("Content-Length", strconv.Itoa(len(body)))
			return &FragResponse{origResponse: r, noFrags: true}, nil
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
func (fr *FragResponse) N() int {
	if fr.noFrags {
		return 1
	}
	return len(fr.bodyFragments)
}

// Fragment returns the fragment at the index, from 1 to [FragResponse.N]. Any other index is an error. If there is only
// one fragment, it may be the original response itself.
func (fr *FragResponse) Fragment(index int) (f *http.Response, err error) {
	if fr.noFrags {
		if index == 1 {
			return fr.origResponse, nil
		}
		return nil, errors.New("index out of bounds")
	}

	if index < 1 || index > len(fr.bodyFragments) {
		return nil, errors.New("index out of bounds")
	}
	body := fr.bodyFragments[index-1]
	n := int64(len(body))

	// Prepare the HTTP response
	fragment := NewResponseRecorder()
	for k, vv := range fr.origResponse.Header {
		fragment.Header()[k] = vv
	}
	fragment.Header().Set("Content-Length", strconv.FormatInt(n, 10))
	frame.Of(fragment).SetFragment(index, len(fr.bodyFragments))
	fragment.WriteHeader(fr.origResponse.StatusCode)
	fragment.Write(body)

	return fragment.Result(), nil
}
