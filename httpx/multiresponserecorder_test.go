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
	"net/http"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestHttpx_MultiResponseRecorder(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var sent []*http.Response
	var failed http.Header
	var failure, sendErr error
	mrr := NewMultiResponseRecorder(func(res *http.Response, err error) error {
		if err == nil {
			sent = append(sent, res)
		} else {
			failed = res.Header
		}
		failure = err
		return sendErr
	})

	// Each answer is what was written since the last one
	mrr.Header().Set("Foo", "Bar")
	mrr.WriteHeader(http.StatusTeapot)
	mrr.Write([]byte("first"))
	assert.NoError(mrr.Answer())
	mrr.Write([]byte("second"))
	assert.NoError(mrr.Answer())
	assert.NoError(mrr.Answer())
	mrr.Header().Set("Foo", "Baz")
	mrr.Write([]byte("fourth"))
	if assert.Len(sent, 3) {
		// Those that were sent are detached from the recorder
		for i, want := range []struct {
			status int
			foo    string
			body   string
		}{
			{http.StatusTeapot, "Bar", "first"},
			{http.StatusOK, "", "second"},
			{http.StatusOK, "", ""},
		} {
			body, err := io.ReadAll(sent[i].Body)
			assert.NoError(err)
			assert.Equal(want.status, sent[i].StatusCode)
			assert.Equal(want.foo, sent[i].Header.Get("Foo"))
			assert.Equal(want.body, string(body))
		}
	}

	// An error is sent in place of what was written, with its headers
	assert.NoError(mrr.AnswerError(errors.New("failed")))
	assert.Contains(failure, "failed")
	assert.Equal("Baz", failed.Get("Foo"))
	assert.Zero(mrr.ContentLength())
	assert.Len(mrr.Header(), 0)
	assert.NoError(mrr.AnswerError(nil))
	assert.Error(failure)
	assert.Len(sent, 3)

	// The handler gets the error of the send
	sendErr = errors.New("unsent")
	assert.Contains(mrr.Answer(), "unsent")
	assert.Contains(mrr.AnswerError(errors.New("failed")), "unsent")
	assert.Contains(failure, "failed")
	sendErr = nil

	// No answer is accepted once the handler returned
	assert.True(mrr.Close())
	n := len(sent)
	assert.Error(mrr.Answer())
	assert.Error(mrr.AnswerError(errors.New("failed")))
	assert.Len(sent, n)
}

// TestHttpx_MultiResponseRecorderClose checks that what a handler leaves in the recorder is told from nothing at all.
func TestHttpx_MultiResponseRecorderClose(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		handler func(mrr *MultiResponseRecorder)
		done    bool
	}{
		{"untouched", func(mrr *MultiResponseRecorder) {}, false}, // An ordinary empty response
		{"written", func(mrr *MultiResponseRecorder) { mrr.Write([]byte("x")) }, false},
		{"answered", func(mrr *MultiResponseRecorder) { mrr.Write([]byte("x")); mrr.Answer() }, true},
		{"error", func(mrr *MultiResponseRecorder) { mrr.AnswerError(errors.New("failed")) }, true},
		{"nothing", func(mrr *MultiResponseRecorder) { mrr.AnswerNothing() }, true},
		{"written_and_nothing", func(mrr *MultiResponseRecorder) { mrr.Write([]byte("x")); mrr.AnswerNothing() }, true},
		{"answered_and_body", func(mrr *MultiResponseRecorder) { mrr.Answer(); mrr.Write([]byte("x")) }, false},
		{"answered_and_status", func(mrr *MultiResponseRecorder) { mrr.Answer(); mrr.WriteHeader(http.StatusOK) }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			mrr := NewMultiResponseRecorder(func(res *http.Response, err error) error {
				return nil
			})
			test.handler(mrr)
			testarossa.For(t).Equal(test.done, mrr.Close())
		})
	}
}

func TestHttpx_CopyToMultiResponseRecorder(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// The bytes are handed over, as to a ResponseRecorder
	body := []byte("hello")
	mrr := NewMultiResponseRecorder(nil)
	err := Copy(mrr, &http.Response{
		StatusCode: http.StatusTeapot,
		Header:     http.Header{"Foo": []string{"Bar"}},
		Body:       NewBodyReader(body),
	})
	assert.NoError(err)
	res := mrr.Result()
	assert.Equal(http.StatusTeapot, res.StatusCode)
	assert.Equal("Bar", res.Header.Get("Foo"))
	assert.True(&body[0] == &res.Body.(*BodyReader).Bytes()[0])
}
