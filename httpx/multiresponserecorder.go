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

	"github.com/microbus-io/errors"
)

// Ensure interfaces
var _ = http.ResponseWriter(&MultiResponseRecorder{})
var _ = Answerer(&MultiResponseRecorder{})

/*
Answerer sends any number of answers to one request. The [http.ResponseWriter] that a web handler is given on the bus
implements it. The handler writes each answer to the [http.ResponseWriter] as it would an only response, and then sends
it. What it wrote and did not send when it returns is the last answer, unless it returns an error, which is then the last
answer instead.

	func (svc *Service) MyProxy(w http.ResponseWriter, r *http.Request) (err error) {
		answerer := w.(httpx.Answerer)
		answerer.AnswerNothing() // Unless something matches
		for _, match := range svc.matches(r) {
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte(match))
			err = answerer.Answer()
			if err != nil {
				return errors.Trace(err)
			}
		}
		return nil
	}

As any [http.ResponseWriter], it is not safe to write to from several goroutines. Those that prepare answers in parallel
take turns to write and send them, under one lock.
*/
type Answerer interface {
	// Answer sends what was written to the [http.ResponseWriter] to the caller at once, as one answer, and clears it for
	// the next one. Headers are not carried over, and Header returns another map from then on.
	// If the answer cannot be sent, such as because its headers are too large, the caller gets an error in its place, and
	// Answer returns the error. The other answers are not affected, so the handler can go on, and need not return it.
	Answer() error
	// AnswerError sends an error to the caller at once, as one answer, in place of the body and the status code that were
	// written to the [http.ResponseWriter], which it clears. Headers go with the error, such as one that tells whose answer
	// it is. The error it returns is that of the send.
	AnswerError(err error) error
	// AnswerNothing clears what was written to the [http.ResponseWriter]. A handler that has no answer at all calls it, since
	// one that neither answers nor writes anything sends an empty response.
	// If no one has an answer, a unicast fails with a 404 marked undelivered, after which its caller may send the request
	// again. So a handler that did something with the request answers, if only with an empty response.
	AnswerNothing()
}

// MultiResponseRecorder is a [ResponseRecorder] that is also an [Answerer]. It hands over each response that is recorded
// when the handler answers, and then records another.
type MultiResponseRecorder struct {
	*ResponseRecorder
	send     func(res *http.Response, err error) error
	answered bool
	closed   bool
	mux      sync.Mutex
}

// NewMultiResponseRecorder creates a new response recorder that calls send with each answer. If the answer is an error,
// the response has only headers. The error that send returns is returned to the handler.
func NewMultiResponseRecorder(send func(res *http.Response, err error) error) *MultiResponseRecorder {
	return &MultiResponseRecorder{
		ResponseRecorder: NewResponseRecorder(),
		send:             send,
	}
}

// Answer sends what was recorded as one answer, and clears it for the next one.
// It implements the [Answerer] interface.
func (mrr *MultiResponseRecorder) Answer() error {
	mrr.mux.Lock()
	defer mrr.mux.Unlock()
	if mrr.closed {
		return errors.New("the handler returned")
	}
	mrr.answered = true
	res := mrr.Result()
	mrr.Clear() // Detaches the response from the recorder
	err := mrr.send(res, nil)
	return errors.Trace(err)
}

// AnswerError sends an error as one answer, with the headers that were recorded, and clears what was recorded.
// It implements the [Answerer] interface.
func (mrr *MultiResponseRecorder) AnswerError(err error) error {
	mrr.mux.Lock()
	defer mrr.mux.Unlock()
	if mrr.closed {
		return errors.New("the handler returned")
	}
	mrr.answered = true
	res := &http.Response{Header: mrr.Header()}
	mrr.Clear() // Detaches the headers from the recorder
	if err == nil {
		err = errors.New("nil error")
	}
	err = mrr.send(res, err)
	return errors.Trace(err)
}

// AnswerNothing clears what was recorded, and tells that no answer is not an omission.
// It implements the [Answerer] interface.
func (mrr *MultiResponseRecorder) AnswerNothing() {
	mrr.mux.Lock()
	defer mrr.mux.Unlock()
	if mrr.closed {
		return
	}
	mrr.answered = true
	mrr.Clear()
}

// Close refuses further answers, and tells if the handler is done with its answers. Otherwise, what is recorded is its last
// answer, or its only one.
func (mrr *MultiResponseRecorder) Close() (done bool) {
	mrr.mux.Lock()
	defer mrr.mux.Unlock()
	mrr.closed = true
	return mrr.answered && mrr.IsEmpty()
}
