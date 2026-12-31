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
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
)

// DefragRequest puts the fragments of an HTTP request back together. The framework uses it for a request that is too
// large for one message on the bus. It is safe for concurrent use.
type DefragRequest struct {
	fragments    map[int]*http.Request
	maxIndex     int
	arrived      int
	integrated   *http.Request // Set once, since integrating changes the first fragment
	lastActivity atomic.Int64
	mux          sync.Mutex
}

// NewDefragRequest creates a [DefragRequest] without any fragments.
func NewDefragRequest() *DefragRequest {
	st := &DefragRequest{
		fragments: map[int]*http.Request{},
	}
	st.lastActivity.Store(time.Now().UnixMilli())
	return st
}

// LastActivity returns the time since the last fragment was added, or since the [DefragRequest] was created if none was.
func (st *DefragRequest) LastActivity() time.Duration {
	return time.Duration(time.Now().UnixMilli()-st.lastActivity.Load()) * time.Millisecond
}

// Integrated returns the whole request, or nil without an error if not all of its fragments were added yet. The request
// is the first fragment, whose body and Content-Length header are replaced. Calling Integrated again returns the same
// request, whose body can be read only once. Closing its body does not close the bodies of the fragments, which remain the
// caller's to close.
func (st *DefragRequest) Integrated() (integrated *http.Request, err error) {
	st.mux.Lock()
	defer st.mux.Unlock()
	if st.arrived == 0 || st.arrived != st.maxIndex {
		return nil, nil
	}
	if st.integrated != nil {
		return st.integrated, nil
	}
	// Serialize the bodies of all fragments
	bodies := []io.Reader{}
	var contentLength int64
	for i := 1; i <= int(st.maxIndex); i++ {
		fragment, ok := st.fragments[i]
		if !ok || fragment == nil {
			return nil, errors.New("missing fragment %d", i)
		}
		if fragment.Body == nil {
			return nil, errors.New("missing body of fragment %d", i)
		}
		bodies = append(bodies, fragment.Body)
		length := fragment.ContentLength
		if length == 0 && fragment.Body != http.NoBody {
			length = -1
		}
		contentLength = extendFragmentContentLength(contentLength, fragment.Header.Get("Content-Length"), length)
	}

	// Set the integrated body on the first fragment
	firstFragment, ok := st.fragments[1]
	if !ok || firstFragment == nil {
		return nil, errors.New("missing first fragment")
	}
	frame.Of(firstFragment).SetFragment(1, 1) // Clear the header
	firstFragment.ContentLength = contentLength
	if contentLength < 0 {
		firstFragment.Header.Del("Content-Length")
	} else {
		firstFragment.Header.Set("Content-Length", strconv.FormatInt(contentLength, 10))
	}
	if contentLength == 0 {
		firstFragment.Body = http.NoBody
	} else {
		firstFragment.Body = io.NopCloser(io.MultiReader(bodies...))
	}
	if st.maxIndex > 1 {
		firstFragment.GetBody = nil
	}
	st.integrated = firstFragment
	return firstFragment, nil
}

// extendFragmentContentLength adds a fragment length, or returns -1 when the total is unknown.
func extendFragmentContentLength(total int64, header string, length int64) int64 {
	if total < 0 {
		return -1
	}
	if header != "" {
		var err error
		length, err = strconv.ParseInt(header, 10, 64)
		if err != nil {
			return -1
		}
	}
	if length < 0 || length > math.MaxInt64-total {
		return -1
	}
	return total + length
}

// Add adds a fragment, in any order, and reports whether it was the last one missing, after which
// [DefragRequest.Integrated] returns the whole request. A fragment is refused with a 400 error if its index is out of
// range or was already added, or if it declares another number of fragments than the first one did.
func (st *DefragRequest) Add(r *http.Request) (final bool, err error) {
	index, max := frame.Of(r).Fragment()
	if max < 1 || index < 1 || index > max {
		return false, errors.New("invalid fragment %d of %d", index, max, http.StatusBadRequest)
	}
	st.mux.Lock()
	defer st.mux.Unlock()
	if st.maxIndex == 0 {
		st.maxIndex = max
	} else if max != st.maxIndex {
		return false, errors.New("inconsistent fragment count %d, expected %d", max, st.maxIndex, http.StatusBadRequest)
	}
	if _, exists := st.fragments[index]; exists {
		return false, errors.New("duplicate fragment %d", index, http.StatusBadRequest)
	}
	st.fragments[index] = r
	st.arrived++
	st.lastActivity.Store(time.Now().UnixMilli())
	return st.arrived == st.maxIndex, nil
}
