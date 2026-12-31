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
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/testarossa"
)

func TestHttpx_DefragAddHardening(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	frag := func(index, max int) *http.Request {
		r, _ := http.NewRequest("POST", "https://example.com/", strings.NewReader("x"))
		frame.Of(r).SetFragment(index, max)
		return r
	}

	// An index beyond the declared count is rejected
	d := NewDefragRequest()
	_, err := d.Add(frag(4, 3))
	assert.Error(err)

	// A later fragment declaring a different count is rejected; the pinned count wins
	d = NewDefragRequest()
	_, err = d.Add(frag(1, 3))
	assert.NoError(err)
	_, err = d.Add(frag(2, 5))
	assert.Error(err)

	// A duplicate index is rejected and does not corrupt completion accounting
	d = NewDefragRequest()
	_, err = d.Add(frag(1, 2))
	assert.NoError(err)
	final, err := d.Add(frag(1, 2))
	assert.Error(err)
	assert.False(final)
	// The genuine second fragment still completes the assembly
	final, err = d.Add(frag(2, 2))
	assert.NoError(err)
	assert.True(final)
}

func TestHttpx_FragRequest(t *testing.T) {
	t.Parallel()

	// Using BodyReader
	request(t, 128*1024, 1024, true)
	request(t, 128*1024+16, 1024, true)
	request(t, 1024, 32*1024, true)

	// Using ByteReader
	request(t, 128*1024, 1024, false)
	request(t, 128*1024+16, 1024, false)
	request(t, 1024, 32*1024, false)
}

func request(t *testing.T, bodySize int64, fragmentSize int64, optimized bool) {
	assert := testarossa.For(t)

	body := []byte(utils.RandomIdentifier(int(bodySize)))
	var bodyReader io.Reader
	if optimized {
		bodyReader = NewBodyReader(body)
	} else {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequest("GET", "https://www.example.com", bodyReader)
	req.Header.Add("Foo", "Bar 1")
	req.Header.Add("Foo", "Bar 2")
	assert.NoError(err)

	// Fragment
	remaining := bodySize
	fragReqs := []*http.Request{}
	frag, err := NewFragRequest(req, fragmentSize)
	assert.NoError(err)
	for i := 1; i <= frag.N(); i++ {
		r, err := frag.Fragment(i)
		assert.NoError(err)
		assert.NotNil(r)
		fragReqs = append(fragReqs, r)

		contentLen := r.Header.Get("Content-Length")
		if remaining > fragmentSize {
			assert.Equal(strconv.FormatInt(fragmentSize, 10), contentLen)
		} else {
			assert.Equal(strconv.FormatInt(remaining, 10), contentLen)
		}
		remaining -= fragmentSize
	}

	// A part with a known length can omit the redundant header.
	if !optimized {
		fragReqs[len(fragReqs)-1].Header.Del("Content-Length")
	}

	// Defragment
	var countInt atomic.Int32
	defrag := NewDefragRequest()
	var wg sync.WaitGroup
	for _, r := range fragReqs {
		wg.Add(1)
		go func() {
			final, err := defrag.Add(r)
			assert.NoError(err)
			if final {
				countInt.Add(1)
			}
			wg.Done()
		}()
	}
	wg.Wait()
	assert.Equal(int32(1), countInt.Load())
	intReq, err := defrag.Integrated()
	assert.NoError(err)
	assert.NotNil(intReq)

	assert.Equal(int64(len(body)), intReq.ContentLength)
	if frag.N() > 1 {
		assert.Nil(intReq.GetBody)
	} else if !optimized {
		assert.NotNil(intReq.GetBody)
	}
	var wire bytes.Buffer
	assert.NoError(intReq.Write(&wire))
	written, err := http.ReadRequest(bufio.NewReader(&wire))
	if assert.NoError(err) {
		assert.Equal(int64(len(body)), written.ContentLength)
		intBody, err := io.ReadAll(written.Body)
		assert.NoError(err)
		assert.Equal(body, intBody)
	}

	contentLen := intReq.Header.Get("Content-Length")
	assert.True(contentLen == strconv.Itoa(len(body)))

	if assert.Len(intReq.Header["Foo"], 2) {
		assert.Equal("Bar 1", intReq.Header["Foo"][0])
		assert.Equal("Bar 2", intReq.Header["Foo"][1])
	}
}

func TestHttpx_FragResponse(t *testing.T) {
	t.Parallel()

	// Using BodyReader
	response(t, 128*1024, 1024, true)
	response(t, 128*1024+16, 1024, true)
	response(t, 1024, 32*1024, true)

	// Using ByteReader
	response(t, 128*1024, 1024, false)
	response(t, 128*1024+16, 1024, false)
	response(t, 1024, 32*1024, false)
}

func response(t *testing.T, bodySize int64, fragmentSize int64, optimized bool) {
	assert := testarossa.For(t)

	body := []byte(utils.RandomIdentifier(int(bodySize)))

	var res *http.Response
	if optimized {
		rec := NewResponseRecorder()
		rec.Header().Add("Foo", "Bar 1")
		rec.Header().Add("Foo", "Bar 2")
		n, err := rec.Write(body)
		assert.NoError(err)
		assert.Equal(len(body), n)
		res = rec.Result()
	} else {
		rec := httptest.NewRecorder()
		rec.Header().Add("Foo", "Bar 1")
		rec.Header().Add("Foo", "Bar 2")
		n, err := rec.Write(body)
		assert.NoError(err)
		assert.Equal(len(body), n)
		res = rec.Result()
	}

	// Fragment
	remaining := bodySize
	fragRess := []*http.Response{}
	frag, err := NewFragResponse(res, fragmentSize)
	assert.NoError(err)
	for i := 1; i <= frag.N(); i++ {
		r, err := frag.Fragment(i)
		assert.NoError(err)
		assert.NotNil(r)
		fragRess = append(fragRess, r)

		contentLen := r.Header.Get("Content-Length")
		if remaining > fragmentSize {
			assert.Equal(strconv.FormatInt(fragmentSize, 10), contentLen)
		} else {
			assert.Equal(strconv.FormatInt(remaining, 10), contentLen)
		}
		remaining -= fragmentSize
	}

	// A part with a known length can omit the redundant header.
	if !optimized {
		fragRess[len(fragRess)-1].Header.Del("Content-Length")
	}

	// Defragment
	var countInt atomic.Int32
	defrag := NewDefragResponse()
	var wg sync.WaitGroup
	for _, r := range fragRess {
		wg.Add(1)
		go func() {
			final, err := defrag.Add(r)
			assert.NoError(err)
			if final {
				countInt.Add(1)
			}
			wg.Done()
		}()
	}
	wg.Wait()
	assert.Equal(int32(1), countInt.Load())
	intRes, err := defrag.Integrated()
	assert.NoError(err)
	assert.NotNil(intRes)

	assert.Equal(int64(len(body)), intRes.ContentLength)
	var wire bytes.Buffer
	assert.NoError(intRes.Write(&wire))
	written, err := http.ReadResponse(bufio.NewReader(&wire), nil)
	if assert.NoError(err) {
		assert.Equal(int64(len(body)), written.ContentLength)
		intBody, err := io.ReadAll(written.Body)
		assert.NoError(err)
		assert.Equal(body, intBody)
	}

	contentLen := intRes.Header.Get("Content-Length")
	assert.True(contentLen == strconv.Itoa(len(body)))

	if assert.Len(intRes.Header["Foo"], 2) {
		assert.Equal("Bar 1", intRes.Header["Foo"][0])
		assert.Equal("Bar 2", intRes.Header["Foo"][1])
	}
}

func TestHttpx_DefragRequestEmptyBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	defrag := NewDefragRequest()
	for i := range 2 {
		r, err := http.NewRequest(http.MethodPost, "/path", http.NoBody)
		if !assert.NoError(err) {
			return
		}
		frame.Of(r).SetFragment(i+1, 2)
		_, err = defrag.Add(r)
		assert.NoError(err)
	}
	r, err := defrag.Integrated()
	if assert.NoError(err) && assert.NotNil(r) {
		assert.Equal(int64(0), r.ContentLength)
		assert.Equal("0", r.Header.Get("Content-Length"))
		assert.Equal(http.NoBody, r.Body)
	}
}

func TestHttpx_DefragRequestNoContentLen(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	bodySize := 128*1024 + 16
	body := []byte(utils.RandomIdentifier(int(bodySize)))
	req, err := http.NewRequest("GET", "https://www.example.com", bytes.NewReader(body))
	assert.NoError(err)

	// Fragment the request
	frag, err := NewFragRequest(req, 1024)
	assert.NoError(err)
	for i := 1; i <= frag.N(); i++ {
		r, err := frag.Fragment(i)
		assert.NoError(err)
		assert.NotNil(r)
		assert.True(r.ContentLength > 0)
		assert.NotEqual("", r.Header.Get("Content-Length"))
	}

	// Defrag should still work without knowing the content length
	defrag := NewDefragRequest()
	for i := 1; i <= frag.N(); i++ {
		r, _ := frag.Fragment(i)
		if i > 1 {
			r.Header.Del("Content-Length")
			r.ContentLength = -1
		}
		_, err := defrag.Add(r)
		assert.NoError(err)
	}
	intReq, err := defrag.Integrated()
	assert.NoError(err)
	assert.NotNil(intReq)
	assert.Equal(-1, int(intReq.ContentLength))
	assert.Equal("", intReq.Header.Get("Content-Length"))
	intBody, err := io.ReadAll(intReq.Body)
	assert.NoError(err)
	assert.Equal(body, intBody)
}

func TestHttpx_DefragResponseNoContentLen(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	bodySize := 128*1024 + 16
	body := []byte(utils.RandomIdentifier(int(bodySize)))

	rec := httptest.NewRecorder()
	n, err := rec.Write(body)
	assert.NoError(err)
	assert.Equal(len(body), n)
	res := rec.Result()

	// Fragment the request
	frag, err := NewFragResponse(res, 1024)
	assert.NoError(err)
	for i := 1; i <= frag.N(); i++ {
		r, err := frag.Fragment(i)
		assert.NoError(err)
		assert.NotNil(r)
		assert.True(r.ContentLength > 0)
		assert.NotEqual("", r.Header.Get("Content-Length"))
	}

	// Defrag should still work without knowing the content length
	defrag := NewDefragResponse()
	for i := 1; i <= frag.N(); i++ {
		r, _ := frag.Fragment(i)
		if i > 1 {
			r.Header.Del("Content-Length")
			r.ContentLength = -1
		}
		_, err := defrag.Add(r)
		assert.NoError(err)
	}
	intRes, err := defrag.Integrated()
	assert.NoError(err)
	assert.NotNil(intRes)
	assert.Equal(-1, int(intRes.ContentLength))
	assert.Equal("", intRes.Header.Get("Content-Length"))
	intBody, err := io.ReadAll(intRes.Body)
	assert.NoError(err)
	assert.Equal(body, intBody)
}

func TestHttpx_FragRequestZero(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r, err := http.NewRequest("POST", "/", strings.NewReader("hello"))
	assert.NoError(err)
	_, err = NewFragRequest(r, 0)
	assert.Contains(err, "non-positive")
}

func TestHttpx_FragResponseZero(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	rec := NewResponseRecorder()
	rec.Write([]byte("hello"))
	r := rec.Result()
	_, err := NewFragResponse(r, 0)
	assert.Contains(err, "non-positive")
}

// TestHttpx_FragExactMultiple checks that a body whose length is a multiple of the size of a fragment is not followed by
// an empty fragment, whatever the type of its reader.
func TestHttpx_FragExactMultiple(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, tc := range []struct {
		body string
		n    int
	}{
		{"", 1}, {"abc", 1}, {"abcd", 1}, {"abcde", 2}, {"abcdefgh", 2}, {"abcdefghi", 3},
	} {
		req, err := http.NewRequest("POST", "https://www.example.com", io.NopCloser(strings.NewReader(tc.body)))
		assert.NoError(err)
		fragReq, err := NewFragRequest(req, 4)
		if assert.NoError(err) {
			assert.Equal(tc.n, fragReq.N(), tc.body)
		}
		res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}
		fragRes, err := NewFragResponse(res, 4)
		if assert.NoError(err) {
			assert.Equal(tc.n, fragRes.N(), tc.body)
		}
	}
}

// TestHttpx_FragRequestKeepsContextAndHost checks that each fragment has the context and the host of the request.
func TestHttpx_FragRequestKeepsContextAndHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := http.NewRequestWithContext(t.Context(), "POST", "https://www.example.com", strings.NewReader("abcde"))
	assert.NoError(err)
	req.Host = "other.example.com"
	frag, err := NewFragRequest(req, 4)
	if !assert.NoError(err) {
		return
	}
	for i := 1; i <= frag.N(); i++ {
		f, err := frag.Fragment(i)
		if assert.NoError(err) {
			assert.Equal(t.Context(), f.Context())
			assert.Equal("other.example.com", f.Host)
		}
	}
}

// TestHttpx_DefragIntegratedTwice checks that asking again for the integrated message returns the same one.
func TestHttpx_DefragIntegratedTwice(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	defragReq, defragRes := NewDefragRequest(), NewDefragResponse()
	for i, body := range []string{"abcd", "efgh"} {
		req, err := http.NewRequest("POST", "https://www.example.com", NewBodyReader([]byte(body)))
		assert.NoError(err)
		req.ContentLength = int64(len(body))
		frame.Of(req).SetFragment(i+1, 2)
		_, err = defragReq.Add(req)
		assert.NoError(err)
		res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: NewBodyReader([]byte(body)), ContentLength: int64(len(body))}
		frame.Of(res).SetFragment(i+1, 2)
		_, err = defragRes.Add(res)
		assert.NoError(err)
	}
	for range 2 {
		req, err := defragReq.Integrated()
		if assert.NoError(err) {
			assert.Equal(int64(8), req.ContentLength)
			assert.Equal("8", req.Header.Get("Content-Length"))
		}
		res, err := defragRes.Integrated()
		if assert.NoError(err) {
			assert.Equal(int64(8), res.ContentLength)
			assert.Equal("8", res.Header.Get("Content-Length"))
		}
	}
	req, _ := defragReq.Integrated()
	b, err := io.ReadAll(req.Body)
	assert.NoError(err)
	assert.Equal("abcdefgh", string(b))
	res, _ := defragRes.Integrated()
	b, err = io.ReadAll(res.Body)
	assert.NoError(err)
	assert.Equal("abcdefgh", string(b))
}
