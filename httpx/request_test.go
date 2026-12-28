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
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestHttpx_Request(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := NewRequest("GET", "https://example.com", nil)
	if assert.NoError(err) {
		assert.Equal("GET", req.Method)
		assert.Equal("https://example.com", req.URL.String())
	}

	req, err = NewRequest("POST", "https://example.com", []byte("hello"))
	if assert.NoError(err) {
		assert.Equal("POST", req.Method)
		assert.Equal("https://example.com", req.URL.String())
		assert.Equal("text/plain; charset=utf-8", req.Header.Get("Content-Type"))
		body, _ := io.ReadAll(req.Body)
		assert.Equal("hello", string(body))
	}

	req, err = NewRequest("POST", "https://example.com", "<html><body>hello</body></html>")
	if assert.NoError(err) {
		assert.Equal("POST", req.Method)
		assert.Equal("https://example.com", req.URL.String())
		assert.Equal("text/html; charset=utf-8", req.Header.Get("Content-Type"))
		body, _ := io.ReadAll(req.Body)
		assert.Equal("<html><body>hello</body></html>", string(body))
	}

	req, err = NewRequest("POST", "https://example.com", `{"foo":"bar"}`)
	if assert.NoError(err) {
		assert.Equal("POST", req.Method)
		assert.Equal("https://example.com", req.URL.String())
		assert.Equal("application/json", req.Header.Get("Content-Type"))
		body, _ := io.ReadAll(req.Body)
		assert.Equal(`{"foo":"bar"}`, string(body))
	}

	req, err = NewRequest("POST", "https://example.com", []byte(`[1,2,3,4]`))
	if assert.NoError(err) {
		assert.Equal("POST", req.Method)
		assert.Equal("https://example.com", req.URL.String())
		assert.Equal("application/json", req.Header.Get("Content-Type"))
		body, _ := io.ReadAll(req.Body)
		assert.Equal(`[1,2,3,4]`, string(body))
	}

	req, err = NewRequest("PUT", "https://example.com", strings.NewReader("hello"))
	if assert.NoError(err) {
		assert.Equal("PUT", req.Method)
		assert.Equal("https://example.com", req.URL.String())
		// A reader is buffered, so its content type is detected the same as for []byte and string
		assert.Equal("text/plain; charset=utf-8", req.Header.Get("Content-Type"))
		assert.Equal("5", req.Header.Get("Content-Length"))
		body, _ := io.ReadAll(req.Body)
		assert.Equal("hello", string(body))
	}

	req, err = NewRequest("PUT", "https://example.com", url.Values{
		"a": []string{"a1"},
		"b": []string{"b1", "b2"},
		"c": []string{"c1"},
	})
	if assert.NoError(err) {
		assert.Equal("PUT", req.Method)
		assert.Equal("https://example.com", req.URL.String())
		assert.Equal("application/x-www-form-urlencoded", req.Header.Get("Content-Type"))
		body, _ := io.ReadAll(req.Body)
		assert.Equal("a=a1&b=b1&b=b2&c=c1", string(body))
	}

	req, err = NewRequest("PUT", "https://example.com", QArgs{
		"a": "a1",
		"b": "b1",
		"c": "c1",
	})
	if assert.NoError(err) {
		assert.Equal("PUT", req.Method)
		assert.Equal("https://example.com", req.URL.String())
		assert.Equal("application/x-www-form-urlencoded", req.Header.Get("Content-Type"))
		body, _ := io.ReadAll(req.Body)
		assert.Equal("a=a1&b=b1&c=c1", string(body))
	}

	j := struct {
		S string `json:"s"`
		I int    `json:"i"`
		B bool   `json:"b"`
	}{
		S: "String",
		I: 123,
		B: true,
	}
	req, err = NewRequest("PUT", "https://example.com", &j)
	if assert.NoError(err) {
		assert.Equal("PUT", req.Method)
		assert.Equal("https://example.com", req.URL.String())
		assert.Equal("application/json", req.Header.Get("Content-Type"))
		body, _ := io.ReadAll(req.Body)
		assert.Equal(`{"s":"String","i":123,"b":true}`, string(body))
	}
}

// countingBody is a body that counts how many times it is closed.
type countingBody struct {
	io.Reader
	closes int
}

func (cb *countingBody) Close() error {
	cb.closes++
	return nil
}

func TestHttpx_RequestClosesReaderBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// A reader read to the end is closed
	body := &countingBody{Reader: strings.NewReader("hello")}
	r, err := NewRequest("POST", "https://example.com/", body)
	if assert.NoError(err) {
		b, _ := io.ReadAll(r.Body)
		assert.Equal("hello", string(b))
	}
	assert.Equal(1, body.closes)

	// A reader whose read fails is closed too
	body = &countingBody{Reader: iotest.ErrReader(io.ErrUnexpectedEOF)}
	_, err = NewRequest("POST", "https://example.com/", body)
	assert.Error(err)
	assert.Equal(1, body.closes)
}

func TestHttpx_MustRequest(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := context.Background()

	req := MustNewRequest("POST", "https://example.com", nil)
	assert.NotNil(req)
	err := errors.CatchPanic(func() error {
		MustNewRequest("POST", "@$^%&", nil)
		return nil
	})
	assert.Error(err)

	req = MustNewRequestWithContext(ctx, "POST", "https://example.com", nil)
	assert.NotNil(req)
	err = errors.CatchPanic(func() error {
		MustNewRequestWithContext(ctx, "POST", "@$^%&", nil)
		return nil
	})
	assert.Error(err)
}

func TestHttpx_ReadRequest(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	body := []byte("hello world body")
	req, err := http.NewRequest("POST", "https://example.com/path?q=1", bytes.NewReader(body))
	assert.NoError(err)
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("X-Custom", "value")
	req.ContentLength = int64(len(body))

	var buf bytes.Buffer
	err = req.Write(&buf)
	assert.NoError(err)

	parsed, err := ReadRequest(buf.Bytes())
	assert.NoError(err)
	assert.Equal("POST", parsed.Method)
	assert.Equal("/path", parsed.URL.Path)
	assert.Equal("q=1", parsed.URL.RawQuery)
	assert.Equal("value", parsed.Header.Get("X-Custom"))

	// The body is wrapped as a zero-copy, re-readable BodyReader over the tail of the buffer
	br, ok := parsed.Body.(*BodyReader)
	assert.True(ok)

	got, err := io.ReadAll(parsed.Body)
	assert.NoError(err)
	assert.Equal(body, got)

	br.Reset()
	got, err = io.ReadAll(parsed.Body)
	assert.NoError(err)
	assert.Equal(body, got)
}

func TestHttpx_ReadRequestEmptyBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := http.NewRequest("GET", "https://example.com/ping", nil)
	assert.NoError(err)

	var buf bytes.Buffer
	err = req.Write(&buf)
	assert.NoError(err)

	parsed, err := ReadRequest(buf.Bytes())
	assert.NoError(err)
	assert.Equal("GET", parsed.Method)

	got, err := io.ReadAll(parsed.Body)
	assert.NoError(err)
	assert.Len(got, 0)
}

func TestHttpx_ReadRequestLengthMismatch(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, raw := range []string{
		"POST /path HTTP/1.1\r\nHost: example.com\r\nContent-Length: 3\r\n\r\nhello world",
		"POST /path HTTP/1.1\r\nHost: example.com\r\nContent-Length: 30\r\n\r\nhello world",
		"POST /path HTTP/1.1\r\nHost: example.com\r\n\r\nhello world",
		"POST /path HTTP/1.1\r\nHost: example.com\r\nTransfer-Encoding: chunked\r\n\r\nb\r\nhello world\r\n0\r\n\r\nextra",
		"POST /path HTTP/1.1\r\nHost: example.com\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\nhello world\r\n0\r\n\r\n",
		"POST /path HTTP/1.1\r\nHost: example.com\r\nTransfer-Encoding: chunked\r\n\r\nb\r\nhello world\r\n0\r\nX-Check: 1\r\n\r\n",
		"POST /path HTTP/1.1\nHost: example.com\nContent-Length: 30\n\nhello world",
		"POST /path HTTP/1.1\nHost: example.com\nTransfer-Encoding: chunked\n\nzz\r\nhello world\r\n0\r\n\r\n",
		"POST /path HTTP/1.1\r\nHost: example.com\r\nContent-Length: 11\r\n",
	} {
		_, err := ReadRequest([]byte(raw))
		if assert.Error(err, raw) {
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err), raw)
		}
	}

	for raw, want := range map[string]string{
		"POST /path HTTP/1.1\r\nHost: example.com\r\nContent-Length: 11\r\n\r\nhello world":                           "hello world",
		"POST /path HTTP/1.1\r\nHost: example.com\r\nTransfer-Encoding: chunked\r\n\r\nb\r\nhello world\r\n0\r\n\r\n": "hello world",
		"POST /path HTTP/1.1\r\nHost: example.com\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n":                     "",
		"POST /path HTTP/1.1\nHost: example.com\nContent-Length: 11\n\nhello world":                                   "hello world",
	} {
		parsed, err := ReadRequest([]byte(raw))
		if !assert.NoError(err, raw) {
			continue
		}
		assert.Equal(int64(len(want)), parsed.ContentLength, raw)
		assert.Equal(strconv.Itoa(len(want)), parsed.Header.Get("Content-Length"), raw)
		assert.Len(parsed.TransferEncoding, 0, raw)
		_, ok := parsed.Body.(*BodyReader)
		assert.True(ok, raw)
		got, err := io.ReadAll(parsed.Body)
		assert.NoError(err)
		assert.Equal(want, string(got), raw)
	}
}

func TestHttpx_ReadRequestEmptyBodyReader(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// An empty body of unset length is serialized with chunked framing, as senders on earlier releases do
	req, err := http.NewRequest("POST", "https://example.com/path", NewBodyReader(nil))
	assert.NoError(err)
	var buf bytes.Buffer
	err = req.WriteProxy(&buf)
	assert.NoError(err)
	assert.Contains(buf.String(), "Transfer-Encoding: chunked")

	parsed, err := ReadRequest(buf.Bytes())
	if assert.NoError(err) {
		assert.Equal(int64(0), parsed.ContentLength)
		got, err := io.ReadAll(parsed.Body)
		assert.NoError(err)
		assert.Len(got, 0)
	}
}

func TestHttpx_FragRequestContentLengthFraming(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, body := range []string{"", "hello world"} {
		req, err := http.NewRequest("POST", "https://example.com/path", NewBodyReader([]byte(body)))
		if !assert.NoError(err) {
			continue
		}
		frag, err := NewFragRequest(req, 1024)
		if !assert.NoError(err) || !assert.Equal(1, frag.N()) {
			continue
		}
		fragment, err := frag.Fragment(1)
		if !assert.NoError(err) {
			continue
		}
		var buf bytes.Buffer
		err = fragment.WriteProxy(&buf)
		assert.NoError(err)
		assert.NotContains(buf.String(), "chunked", body)

		parsed, err := ReadRequest(buf.Bytes())
		if assert.NoError(err, body) {
			assert.Equal(int64(len(body)), parsed.ContentLength)
			got, err := io.ReadAll(parsed.Body)
			assert.NoError(err)
			assert.Equal(body, string(got))
		}
	}
}

func TestHttpx_RequestBodyResentOnRedirect(t *testing.T) {
	t.Parallel()

	// The first request is redirected with its method and body
	newClient := func(received *[]string) *http.Client {
		return &http.Client{
			Transport: redirectOnce(func(r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				*received = append(*received, string(body))
			}),
		}
	}
	t.Run("new", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, body := range []any{"hello", []byte("hello"), strings.NewReader("hello")} {
			r, err := NewRequest(http.MethodPost, "https://example.com/", body)
			if !assert.NoError(err) {
				continue
			}
			var received []string
			res, err := newClient(&received).Do(r)
			if assert.NoError(err) {
				assert.Equal(http.StatusOK, res.StatusCode)
				assert.Equal([]string{"hello", "hello"}, received)
			}
		}
	})
	t.Run("replaced", func(t *testing.T) {
		assert := testarossa.For(t)
		r, err := http.NewRequest(http.MethodPost, "https://example.com/", strings.NewReader("old"))
		if !assert.NoError(err) {
			return
		}
		err = SetRequestBody(r, "new")
		if !assert.NoError(err) {
			return
		}
		var received []string
		_, err = newClient(&received).Do(r)
		if assert.NoError(err) {
			assert.Equal([]string{"new", "new"}, received)
		}
	})
}

// TestHttpx_SetRequestBodyStrictJSON checks that raw JSON with a duplicate name or invalid UTF-8 is labeled JSON, so that the
// receiver refuses it with a 400, rather than taking it for a body of another kind and ignoring it.
func TestHttpx_SetRequestBodyStrictJSON(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, body := range []string{`{"name":"a","name":"b"}`, "{\"name\":\"\xff\"}"} {
		r, err := NewRequest("POST", "https://example.com/path", []byte(body))
		if !assert.NoError(err) {
			continue
		}
		assert.Equal("application/json", r.Header.Get("Content-Type"), body)
		var in struct {
			Name string `json:"name"`
		}
		err = ReadInputPayload(r, "/path", &in)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err), body)
	}
}

func TestHttpx_SetRequestBodyNone(t *testing.T) {
	t.Parallel()

	var nilPtr *struct{ X int }
	var nilBytes []byte
	for _, body := range []any{nil, http.NoBody, nilPtr, nilBytes, []byte{}, ""} {
		assert := testarossa.For(t)
		r, err := NewRequest(http.MethodPost, "https://example.com/", "earlier")
		if !assert.NoError(err) {
			continue
		}
		r.Header.Set("Content-Type", "application/json")
		err = SetRequestBody(r, body)
		if !assert.NoError(err) {
			continue
		}
		assert.Equal(http.NoBody, r.Body)
		assert.Zero(r.ContentLength)
		assert.Equal("", r.Header.Get("Content-Length"))
		assert.Equal("application/json", r.Header.Get("Content-Type")) // The caller's to keep
		getBody, err := r.GetBody()
		if assert.NoError(err) {
			assert.Equal(http.NoBody, getBody)
		}
	}
}

func TestHttpx_SetRequestBodyEmptyHasNoContentType(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, body := range []any{[]byte{}, "", url.Values{}, QArgs{}, strings.NewReader("")} {
		r, err := http.NewRequest(http.MethodPost, "https://example.com/", nil)
		if !assert.NoError(err) {
			continue
		}
		err = SetRequestBody(r, body)
		if assert.NoError(err) {
			assert.Equal(http.NoBody, r.Body, "%T", body)
			_, hasContentType := r.Header["Content-Type"]
			assert.False(hasContentType, "%T", body)
		}
	}
}

func TestHttpx_SetRequestBodyClearsChunkedFraming(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, body := range []any{nil, "new"} {
		r, err := http.NewRequest(http.MethodPost, "https://example.com/", strings.NewReader("old"))
		if !assert.NoError(err) {
			continue
		}
		r.TransferEncoding = []string{"chunked"}
		r.Trailer = http.Header{"X-Checksum": nil}
		err = SetRequestBody(r, body)
		if assert.NoError(err) {
			assert.Nil(r.TransferEncoding)
			assert.Nil(r.Trailer)
		}
	}
}

// redirectOnce is a transport that answers each request with a 307 until it is redirected. It is called with every
// request.
type redirectOnce func(r *http.Request)

func (f redirectOnce) RoundTrip(r *http.Request) (*http.Response, error) {
	f(r)
	res := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       http.NoBody,
		Request:    r,
	}
	if r.URL.Path != "/redirected" {
		res.StatusCode = http.StatusTemporaryRedirect
		res.Header.Set("Location", "/redirected")
	}
	return res, nil
}
