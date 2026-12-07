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
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

// encode returns the data encoded with the coding.
func encode(coding string, data []byte) []byte {
	var buf bytes.Buffer
	var w io.WriteCloser
	switch coding {
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "zlib":
		w = zlib.NewWriter(&buf)
	case "flate":
		w, _ = flate.NewWriter(&buf, flate.DefaultCompression)
	case "br":
		w = brotli.NewWriter(&buf)
	}
	w.Write(data)
	w.Close()
	return buf.Bytes()
}

// closeCounter is a body that counts its closes.
type closeCounter struct {
	io.Reader
	closes int
}

func (cc *closeCounter) Close() error {
	cc.closes++
	return nil
}

func TestDecompress_Decode(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var body []byte
	var r *http.Request
	handler := Decompress()(func(w http.ResponseWriter, req *http.Request) (err error) {
		r = req
		body, err = io.ReadAll(req.Body)
		return errors.Trace(err)
	})
	plain := []byte(strings.Repeat("hello world ", 100))

	// Each coding is decoded, whatever its case, and deflate as zlib or raw
	testCases := []struct {
		header string
		coding string
	}{
		{"gzip", "gzip"},
		{"x-gzip", "gzip"},
		{"GZip", "gzip"},
		{"deflate", "zlib"},
		{"deflate", "flate"},
		{"br", "br"},
		{"identity, br", "br"},
	}
	for _, tc := range testCases {
		encoded := encode(tc.coding, plain)
		req, _ := http.NewRequest("POST", "/", bytes.NewReader(encoded))
		req.Header.Set("Content-Encoding", tc.header)
		req.Header.Set("Content-Length", "123")
		err := handler(httpx.NewResponseRecorder(), req)
		if assert.NoError(err, tc.header) {
			assert.Equal(plain, body, tc.header)
			assert.Equal("", r.Header.Get("Content-Encoding"))
			assert.Equal("", r.Header.Get("Content-Length"))
			assert.Equal(int64(-1), r.ContentLength)
		}
	}

	// A body without a coding is passed on as it is
	original := io.NopCloser(strings.NewReader("hello"))
	req, _ := http.NewRequest("POST", "/", nil)
	req.Body = original
	req.ContentLength = 5
	err := handler(httpx.NewResponseRecorder(), req)
	if assert.NoError(err) {
		assert.Equal("hello", string(body))
		assert.Equal(int64(5), r.ContentLength)
	}
	req, _ = http.NewRequest("POST", "/", strings.NewReader("hello"))
	req.Header.Set("Content-Encoding", "identity")
	err = handler(httpx.NewResponseRecorder(), req)
	if assert.NoError(err) {
		assert.Equal("hello", string(body))
		assert.Equal("", r.Header.Get("Content-Encoding"))
	}

	// An empty body has nothing to decode
	req, _ = http.NewRequest("GET", "/", http.NoBody)
	req.Header.Set("Content-Encoding", "gzip")
	err = handler(httpx.NewResponseRecorder(), req)
	if assert.NoError(err) {
		assert.Len(body, 0)
		assert.Equal("", r.Header.Get("Content-Encoding"))
	}
}

func TestDecompress_Refuse(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	reached := false
	handler := Decompress()(func(w http.ResponseWriter, r *http.Request) (err error) {
		reached = true
		return nil
	})

	// A coding that is not decoded, and more than one coding, are refused
	for _, header := range [][]string{{"compress"}, {"zstd"}, {"gzip, br"}, {"gzip", "gzip"}} {
		req, _ := http.NewRequest("POST", "/", strings.NewReader("hello"))
		for _, h := range header {
			req.Header.Add("Content-Encoding", h)
		}
		err := handler(httpx.NewResponseRecorder(), req)
		assert.Equal(http.StatusUnsupportedMediaType, errors.StatusCode(err), header)
	}
	assert.False(reached)
}

func TestDecompress_WithRequestBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var body []byte
	chain := func(limit int64) func(coding string, data []byte) error {
		handler := Decompress()(RequestBody(func() int64 { return limit })(func(w http.ResponseWriter, r *http.Request) (err error) {
			body = r.Body.(*httpx.BodyReader).Bytes()
			return nil
		}))
		return func(coding string, data []byte) error {
			req, _ := http.NewRequest("POST", "/", bytes.NewReader(data))
			req.Header.Set("Content-Encoding", coding)
			return handler(httpx.NewResponseRecorder(), req)
		}
	}
	send := chain(1024)

	// RequestBody holds the decoded body
	err := send("gzip", encode("gzip", []byte("hello")))
	if assert.NoError(err) {
		assert.Equal("hello", string(body))
	}

	// A body that decodes past the memory limit is refused, however small it was encoded
	bomb := encode("gzip", make([]byte, 64*1024))
	assert.True(len(bomb) < 1024)
	err = send("gzip", bomb)
	assert.Equal(http.StatusRequestEntityTooLarge, errors.StatusCode(err))

	// A body that fails to decode is the client's error, whether its header or its data is broken
	err = send("gzip", []byte("not gzip"))
	assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	truncated := encode("gzip", []byte(strings.Repeat("hello", 100)))
	err = send("gzip", truncated[:len(truncated)/2])
	assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	err = send("deflate", []byte{0xff, 0xff, 0xff})
	assert.Equal(http.StatusBadRequest, errors.StatusCode(err))

	// The body and its decoder are closed
	original := &closeCounter{Reader: bytes.NewReader(encode("br", []byte("hello")))}
	req, _ := http.NewRequest("POST", "/", nil)
	req.Body = original
	req.ContentLength = -1
	req.Header.Set("Content-Encoding", "br")
	err = Decompress()(RequestBody(func() int64 { return 1024 })(func(w http.ResponseWriter, r *http.Request) (err error) {
		return nil
	}))(httpx.NewResponseRecorder(), req)
	assert.NoError(err)
	assert.Equal(1, original.closes)
}
