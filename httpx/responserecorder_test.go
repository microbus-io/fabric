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
	"strings"
	"testing"

	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/utils"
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
