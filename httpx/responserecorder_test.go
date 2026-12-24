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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/testarossa"
)

func TestHttpx_ResponseRecorder(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	rr := NewResponseRecorder()

	// Write once
	rr.Header().Set("Foo", "Bar")
	rr.WriteHeader(http.StatusTeapot)

	bin := []byte("Lorem Ipsum")
	n, err := rr.Write(bin)
	assert.NoError(err)
	assert.Equal(len(bin), n)

	result := rr.Result()
	assert.Equal(bin, result.Body.(*BodyReader).Bytes())

	var buf bytes.Buffer
	err = result.Write(&buf)
	assert.NoError(err)
	assert.Equal("HTTP/1.1 418 I'm a teapot\r\nContent-Length: 11\r\nFoo: Bar\r\n\r\nLorem Ipsum", buf.String())

	// Write second time
	rr.Header().Set("Foo", "Baz")
	rr.WriteHeader(http.StatusConflict)

	bin2 := []byte(" Dolor Sit Amet")
	n, err = rr.Write(bin2)
	assert.NoError(err)
	assert.Equal(len(bin2), n)
	bin = append(bin, bin2...)

	result = rr.Result()
	assert.Equal(bin, result.Body.(*BodyReader).Bytes())

	buf.Reset()
	err = result.Write(&buf)
	assert.NoError(err)
	assert.Equal("HTTP/1.1 409 Conflict\r\nContent-Length: 26\r\nFoo: Baz\r\n\r\nLorem Ipsum Dolor Sit Amet", buf.String())
}

func TestHttpx_ResponseRecorderWithoutBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	rr := NewResponseRecorder()
	rr.WriteHeader(http.StatusNoContent)
	result := rr.Result()
	assert.Equal(http.NoBody, result.Body)
	assert.Equal(int64(0), result.ContentLength)

	// A response without a body is not fragmented
	fragger, err := NewFragResponse(result, 1024)
	assert.NoError(err)
	assert.Equal(1, fragger.N())
	fragment, err := fragger.Fragment(1)
	assert.NoError(err)
	assert.Equal("", fragment.Header.Get(frame.HeaderFragment))
}

func TestHttpx_ResponseRecorderInterimStatus(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		statuses []int
		want     int
		body     string
	}{
		{"implicit_final", []int{http.StatusEarlyHints}, http.StatusOK, "hello"},
		{"explicit_final", []int{http.StatusEarlyHints, http.StatusNotFound}, http.StatusNotFound, "hello"},
		{"after_final", []int{http.StatusNotFound, http.StatusProcessing}, http.StatusNotFound, "hello"},
		{"switching_protocols", []int{http.StatusSwitchingProtocols}, http.StatusSwitchingProtocols, ""},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			rr := NewResponseRecorder()
			rr.Header().Set("Link", "</style.css>; rel=preload")
			for _, status := range tc.statuses {
				rr.WriteHeader(status)
			}
			if tc.body != "" {
				rr.Write([]byte(tc.body))
			}
			res := rr.Result()
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.Expect(
				res.StatusCode, tc.want,
				string(body), tc.body,
				res.Header.Get("Link"), "</style.css>; rel=preload",
			)
		})
	}
}

func TestHttpx_FrameOfResponseRecorder(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	utilsRecorder := NewResponseRecorder()
	utilsRecorder.Header().Set(frame.HeaderMsgId, "123")
	assert.Equal("123", frame.Of(utilsRecorder).MessageID())
	httpResponse := utilsRecorder.Result()
	assert.Equal("123", frame.Of(httpResponse).MessageID())
}

func TestHttpx_Copy(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	payload := utils.RandomIdentifier(256 * 1024)

	recorder := NewResponseRecorder()
	recorder.Write([]byte(payload))
	b, err := io.ReadAll(recorder.Result().Body)
	assert.NoError(err)
	assert.Equal(payload, string(b))

	recorder = NewResponseRecorder()
	n, err := io.Copy(recorder, io.LimitReader(strings.NewReader(payload), int64(len(payload))))
	assert.NoError(err)
	assert.Equal(int(n), len(payload))
	b, err = io.ReadAll(recorder.Result().Body)
	assert.NoError(err)
	assert.Equal(payload, string(b))
}

func TestHttpx_CopyHeaderlessResponse(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	recorder := NewResponseRecorder()
	err := Copy(recorder, &http.Response{StatusCode: http.StatusAccepted, Body: NewBodyReader([]byte("cached"))})
	assert.NoError(err)
	if !assert.NotNil(recorder.Header()) {
		return
	}
	recorder.Header().Set("X-Test", "value")
	res := recorder.Result()
	assert.Equal(http.StatusAccepted, res.StatusCode)
	assert.Equal("value", res.Header.Get("X-Test"))
	assert.Equal("6", res.Header.Get("Content-Length"))
	b, err := io.ReadAll(res.Body)
	assert.NoError(err)
	assert.Equal("cached", string(b))
}

// TestHttpx_CopyPartiallyRead verifies that Copy writes the unread rest of a body and leaves it fully read, whether
// the body is a BodyReader or not, and whether the writer is an empty recorder, a recorder that already has a body,
// or another writer.
func TestHttpx_CopyPartiallyRead(t *testing.T) {
	t.Parallel()

	payload := "Lorem Ipsum Dolor Sit Amet"
	sources := map[string]func() io.ReadCloser{
		"body_reader": func() io.ReadCloser { return NewBodyReader([]byte(payload)) },
		"other":       func() io.ReadCloser { return io.NopCloser(strings.NewReader(payload)) },
	}
	recorded := func(rr *ResponseRecorder) string {
		res := rr.Result()
		if res.Body == nil {
			return ""
		}
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	writers := map[string]func() (w http.ResponseWriter, written func() string){
		"empty_recorder": func() (http.ResponseWriter, func() string) {
			rr := NewResponseRecorder()
			return rr, func() string { return recorded(rr) }
		},
		"written_recorder": func() (http.ResponseWriter, func() string) {
			rr := NewResponseRecorder()
			rr.Write([]byte("<<"))
			return rr, func() string { return strings.TrimPrefix(recorded(rr), "<<") }
		},
		"other": func() (http.ResponseWriter, func() string) {
			rec := httptest.NewRecorder()
			return rec, func() string { return rec.Body.String() }
		},
	}
	for sourceName, newSource := range sources {
		for writerName, newWriter := range writers {
			for _, consumed := range []int{0, 6, len(payload)} {
				t.Run(fmt.Sprintf("%s_to_%s_after_%d", sourceName, writerName, consumed), func(t *testing.T) {
					assert := testarossa.For(t)
					body := newSource()
					_, err := io.ReadFull(body, make([]byte, consumed))
					assert.NoError(err)
					w, written := newWriter()
					err = Copy(w, &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body})
					assert.NoError(err)
					assert.Equal(payload[consumed:], written())
					n, err := body.Read(make([]byte, 1))
					assert.Zero(n)
					assert.Equal(io.EOF, err)
				})
			}
		}
	}
}

// Writes that follow Copy leave alone the array that the copied bytes are a part of.
func TestHttpx_WriteAfterCopy(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	page := append(make([]byte, 0, 64), "page"...)
	endings := []string{"-alice", "-bob"}
	recorders := make([]*ResponseRecorder, len(endings))
	for i, ending := range endings {
		recorders[i] = NewResponseRecorder()
		err := Copy(recorders[i], &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: NewBodyReader(page)})
		assert.NoError(err)
		_, err = recorders[i].Write([]byte(ending))
		assert.NoError(err)
	}
	for i, ending := range endings {
		body, err := io.ReadAll(recorders[i].Result().Body)
		if assert.NoError(err) {
			assert.Equal("page"+ending, string(body))
		}
	}
}

func TestHttpx_ResponseRecorderIsEmpty(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	rr := NewResponseRecorder()
	assert.True(rr.IsEmpty())
	assert.Equal(http.StatusOK, rr.StatusCode())
	rr.Header().Get("Foo")
	rr.WriteHeader(http.StatusEarlyHints) // Not a final status
	assert.True(rr.IsEmpty())

	for _, write := range []func(){
		func() { rr.Header().Set("Foo", "Bar") },
		func() { rr.WriteHeader(http.StatusOK) },
		func() { rr.WriteHeader(0); assert.Zero(rr.StatusCode()) },
		func() { rr.Write([]byte("body")) },
		func() { rr.Write(nil) },
		func() { Copy(rr, &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}) },
		func() { Copy(rr, &http.Response{StatusCode: http.StatusOK, Body: NewBodyReader(nil)}) },
	} {
		write()
		assert.False(rr.IsEmpty())
		rr.Clear()
		assert.True(rr.IsEmpty())
	}
}
