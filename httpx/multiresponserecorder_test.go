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
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestHttpx_MultiResponseRecorder(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// A handler that does not answer writes its response as to any recorder
	mrr := NewMultiResponseRecorder(nil)
	mrr.WriteHeader(http.StatusTeapot)
	mrr.Write([]byte("written"))
	assert.False(mrr.Close())
	assert.Equal(http.StatusTeapot, mrr.StatusCode())
	assert.Equal(len("written"), mrr.ContentLength())

	// One that has no answer says so
	mrr = NewMultiResponseRecorder(nil)
	mrr.NoAnswer()
	assert.True(mrr.Close())

	// Answers can be sent from several goroutines, until the handler returns
	var mux sync.Mutex
	got := map[string]bool{}
	mrr = NewMultiResponseRecorder(func(res *http.Response, _ error) error {
		body, err := io.ReadAll(res.Body)
		mux.Lock()
		got[string(body)] = true
		mux.Unlock()
		return err
	})
	var wg sync.WaitGroup
	for _, body := range []string{"a", "b", "c", "d"} {
		wg.Go(func() {
			rr := NewResponseRecorder()
			rr.Write([]byte(body))
			err := mrr.Answer(rr.Result())
			assert.NoError(err)
		})
	}
	wg.Wait()
	assert.True(mrr.Close())
	assert.Len(got, 4)
	assert.Error(mrr.Answer(NewResponseRecorder().Result()))
	assert.Len(got, 4)
}

func TestHttpx_MultiResponseRecorderAnswer(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var sent *http.Response
	var failure error
	var sendErr error
	mrr := NewMultiResponseRecorder(func(res *http.Response, err error) error {
		sent, failure = res, err
		return errors.Trace(sendErr)
	})

	// A response written by hand goes out as if a handler wrote it
	err := mrr.Answer(&http.Response{Body: io.NopCloser(strings.NewReader("hello"))})
	if assert.NoError(err) {
		assert.Equal(http.StatusOK, sent.StatusCode)
		assert.Equal("5", sent.Header.Get("Content-Length"))
		assert.Equal(int64(5), sent.ContentLength)
	}
	err = mrr.Answer(&http.Response{StatusCode: http.StatusNoContent})
	if assert.NoError(err) {
		assert.Equal(http.StatusNoContent, sent.StatusCode)
		assert.Equal(http.NoBody, sent.Body)
	}

	// The bytes of a response in memory are not copied
	body := []byte("hello")
	err = mrr.Answer(&http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: NewBodyReader(body)})
	if assert.NoError(err) {
		assert.True(&body[0] == &sent.Body.(*BodyReader).Bytes()[0])
	}

	// The error of a response that cannot be read is sent in its place, and the handler gets the error of the send
	sendErr = errors.New("sent")
	err = mrr.Answer(&http.Response{Body: io.NopCloser(iotest.ErrReader(errors.New("unreadable")))})
	assert.Contains(err, "sent")
	assert.Contains(failure, "unreadable")
	assert.Nil(sent)
	assert.Contains(mrr.Answer(nil), "sent")
	assert.Contains(failure, "nil response")
	assert.Nil(sent)
	assert.Contains(mrr.Answer(NewResponseRecorder().Result()), "sent")
	assert.NoError(failure)
	assert.NotNil(sent)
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
