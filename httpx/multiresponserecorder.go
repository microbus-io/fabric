/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/microbus-io/errors"
)

// Ensure interfaces
var _ = http.ResponseWriter(&MultiResponseRecorder{})
var _ = Answerer(&MultiResponseRecorder{})

/*
Answerer sends any number of answers to one request. The [http.ResponseWriter] that a web handler is given on the bus
implements it. A handler that uses it answers only through it, and what it writes to the [http.ResponseWriter] is
ignored.

	func (svc *Service) MyProxy(w http.ResponseWriter, r *http.Request) (err error) {
		answerer := w.(httpx.Answerer)
		answerer.NoAnswer() // Unless there is one
		for res := range matches {
			err = answerer.Answer(res)
			if err != nil {
				return errors.Trace(err)
			}
		}
		return nil
	}
*/
type Answerer interface {
	// Answer sends an answer to the caller at once. It can be called from several goroutines, until the handler returns.
	// The response must not be used after the call.
	// If the answer cannot be sent, such as because its body cannot be read, the caller gets an error in its place, and
	// Answer returns the error. The other answers are not affected, so the handler can go on, and need not return it.
	Answer(res *http.Response) error
	// NoAnswer tells that the handler has no answer, other than those that it sends with Answer, if any.
	NoAnswer()
}

// MultiResponseRecorder is a [ResponseRecorder] that is also an [Answerer]. It records the response that a handler
// writes to it, and hands over each response that the handler answers with.
type MultiResponseRecorder struct {
	*ResponseRecorder
	send     func(res *http.Response, err error) error
	answered atomic.Bool
	closed   bool
	mux      sync.RWMutex // Read-locked while an answer is sent
}

// NewMultiResponseRecorder creates a new response recorder that calls send with each answer, or with the error of one
// that cannot be read. The calls can be concurrent. The error that send returns is returned to the handler.
func NewMultiResponseRecorder(send func(res *http.Response, err error) error) *MultiResponseRecorder {
	return &MultiResponseRecorder{
		ResponseRecorder: NewResponseRecorder(),
		send:             send,
	}
}

// Answer sends an answer to the caller at once.
// It implements the [Answerer] interface.
func (mrr *MultiResponseRecorder) Answer(res *http.Response) error {
	mrr.mux.RLock()
	defer mrr.mux.RUnlock()
	if mrr.closed {
		return errors.New("the handler returned")
	}
	mrr.answered.Store(true)
	if res == nil {
		err := mrr.send(nil, errors.New("nil response"))
		return errors.Trace(err)
	}
	// An answer goes out as if the handler wrote it
	rr := NewResponseRecorder()
	err := Copy(rr, res)
	if err != nil {
		err = mrr.send(nil, errors.Trace(err))
		return errors.Trace(err)
	}
	if rr.statusCode == 0 {
		rr.statusCode = http.StatusOK
	}
	err = mrr.send(rr.Result(), nil)
	return errors.Trace(err)
}

// NoAnswer tells that the handler has no answer, other than those that it sends with Answer, if any.
// It implements the [Answerer] interface.
func (mrr *MultiResponseRecorder) NoAnswer() {
	mrr.answered.Store(true)
}

// Close refuses further answers, once those being sent are out, and tells if the handler used the [Answerer], in which
// case the recorded response is to be ignored.
func (mrr *MultiResponseRecorder) Close() (answered bool) {
	mrr.mux.Lock()
	defer mrr.mux.Unlock()
	mrr.closed = true
	return mrr.answered.Load()
}
