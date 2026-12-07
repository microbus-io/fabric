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
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

// testBody returns its data, then the error, or panics with the error if panics is set. Its Close panics if
// closePanics is set.
type testBody struct {
	data        string
	err         error
	panics      bool
	closePanics bool
}

func (tb *testBody) Close() error {
	if tb.closePanics {
		panic("close")
	}
	return nil
}

func (tb *testBody) Read(p []byte) (n int, err error) {
	if tb.data == "" {
		if tb.panics {
			panic(tb.err)
		}
		return 0, tb.err
	}
	n = copy(p, tb.data)
	tb.data = tb.data[n:]
	return n, nil
}

func TestRequestBody_Read(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var body io.ReadCloser
	var contentLength int64
	handler := RequestBody(func() int64 { return 1024 })(func(w http.ResponseWriter, r *http.Request) (err error) {
		body = r.Body
		contentLength = r.ContentLength
		return nil
	})
	serve := func(b io.Reader, cl int64) error {
		r, _ := http.NewRequest("POST", "/", b)
		r.ContentLength = cl
		return handler(httpx.NewResponseRecorder(), r)
	}

	// A body is read to its end, whether its length is declared or not, and passed on in a BodyReader
	for _, cl := range []int64{5, -1} {
		err := serve(strings.NewReader("hello"), cl)
		if assert.NoError(err) {
			bodyReader, ok := body.(*httpx.BodyReader)
			if assert.True(ok) {
				assert.Equal("hello", string(bodyReader.Bytes()))
			}
			assert.Equal(int64(5), contentLength)
		}
	}

	// An empty body is passed on as NoBody, and a declared empty body is not read
	err := serve(&testBody{err: io.EOF}, -1)
	if assert.NoError(err) {
		assert.Equal(http.NoBody, body)
		assert.Zero(contentLength)
	}
	err = serve(&testBody{err: errors.New("read"), panics: true}, 0)
	if assert.NoError(err) {
		assert.Equal(http.NoBody, body)
	}
}

func TestRequestBody_Errors(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	reached := false
	handler := RequestBody(func() int64 { return 1024 })(func(w http.ResponseWriter, r *http.Request) (err error) {
		reached = true
		return nil
	})
	serve := func(body io.Reader) error {
		r, _ := http.NewRequest("POST", "/", body)
		r.ContentLength = 5
		return handler(httpx.NewResponseRecorder(), r)
	}

	// A read error is answered by its cause, and the request is not passed on
	testCases := []struct {
		body   io.Reader
		status int
	}{
		{&testBody{data: "hel", err: io.ErrUnexpectedEOF}, http.StatusBadRequest},
		{&testBody{data: "hel", err: fmt.Errorf("read: %w", os.ErrDeadlineExceeded)}, http.StatusRequestTimeout},
		{http.MaxBytesReader(nil, io.NopCloser(strings.NewReader("hello")), 3), http.StatusRequestEntityTooLarge},
		{
			&testBody{data: "hel", err: errors.New("unsupported", http.StatusUnsupportedMediaType)},
			http.StatusUnsupportedMediaType,
		},
	}
	for _, tc := range testCases {
		err := serve(tc.body)
		assert.Equal(tc.status, errors.StatusCode(err))
	}
	assert.False(reached)

	// The message is the middleware's own, and leaves out the cause
	err := serve(&testBody{data: "hel", err: errors.New("at 10.0.0.5", http.StatusBadRequest)})
	assert.NotContains(err.Error(), "10.0.0.5")
}

func TestRequestBody_MemoryLimit(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := RequestBody(func() int64 { return 10 })
	serve := func(body io.Reader, cl int64, next func() error) error {
		r, _ := http.NewRequest("POST", "/", body)
		r.ContentLength = cl
		return errors.CatchPanic(func() error {
			return mw(func(w http.ResponseWriter, r *http.Request) (err error) {
				return next()
			})(httpx.NewResponseRecorder(), r)
		})
	}
	pass := func() error { return nil }

	// A body counts toward the limit until the rest of the chain returns, whether its length is declared or not
	for _, cl := range []int64{6, -1} {
		err := serve(strings.NewReader("123456"), cl, func() error {
			return serve(strings.NewReader("123456"), cl, pass)
		})
		assert.Equal(http.StatusRequestEntityTooLarge, errors.StatusCode(err))
	}

	// The memory is released on every path, a panic in Read, Close or the rest of the chain included
	err := serve(strings.NewReader("12345678901"), -1, pass)
	assert.Equal(http.StatusRequestEntityTooLarge, errors.StatusCode(err))
	err = serve(&testBody{data: "hel", err: io.ErrUnexpectedEOF}, -1, pass)
	assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	err = serve(&testBody{data: "hel", err: errors.New("exploded"), panics: true}, -1, pass)
	assert.Error(err)
	err = serve(&testBody{data: "hello", err: io.EOF, closePanics: true}, -1, pass)
	assert.Error(err)
	err = serve(strings.NewReader("hello"), -1, func() error { panic("next") })
	assert.Error(err)
	err = serve(strings.NewReader("1234567890"), 10, pass)
	assert.NoError(err)
}
