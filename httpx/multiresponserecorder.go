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
it. What the handler wrote and did not send when it returns is the last answer. If the handler returns an error, the
error is the last answer instead. A multicast yields each answer as it arrives, and a unicast returns the first.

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

Like any [http.ResponseWriter], it is not safe for concurrent use. Goroutines that prepare answers in parallel must take
turns to write and send them, under one lock. Once the handler returns, no more answers are sent, and an attempt to send
one returns an error.
*/
type Answerer interface {
	// Answer sends what was written to the [http.ResponseWriter] to the caller at once, as one answer, and clears it for
	// the next one. Headers are not carried over, and Header returns another map from then on.
	//
	// Answer returns an error if the answer cannot be sent. If that is because its headers are too large, the caller gets
	// an error in its place. The other answers are not affected, so the handler can go on, and need not return the error.
	Answer() error
	// AnswerError sends an error to the caller at once, as one answer, and clears what was written to the
	// [http.ResponseWriter]. The headers that were written go with the error, such as one that tells whose answer it is,
	// but the body and the status code do not. A nil err is sent as an error too. AnswerError returns an error if the answer
	// cannot be sent, or if its headers are too large to go with it.
	AnswerError(err error) error
	// AnswerNothing clears what was written to the [http.ResponseWriter], and declares that the handler may have no answer.
	// Without this call, a handler that neither answers nor writes anything sends an empty response.
	//
	// If no one has an answer, a unicast fails with a 404 error marked undelivered, after which its caller may send the
	// request again. So a handler that did something with the request should answer, if only with an empty response.
	AnswerNothing()
}

// MultiResponseRecorder is a [ResponseRecorder] that is also an [Answerer]. Each time that the handler answers, it hands
// over the response that was recorded, and starts to record another. The framework gives one to each web handler, and a
// test can use one to collect the answers of a handler.
type MultiResponseRecorder struct {
	*ResponseRecorder
	send     func(res *http.Response, err error) error
	answered bool
	closed   bool
	mux      sync.Mutex
}

// NewMultiResponseRecorder creates a [MultiResponseRecorder] that calls send with each answer. If the answer is an error,
// err is not nil and the response has only headers. The handler gets the error that send returns.
func NewMultiResponseRecorder(send func(res *http.Response, err error) error) *MultiResponseRecorder {
	return &MultiResponseRecorder{
		ResponseRecorder: NewResponseRecorder(),
		send:             send,
	}
}

// Answer sends what was recorded as one answer, and clears it for the next one. It returns an error if the answer cannot
// be sent, or if the recorder is closed. It implements the [Answerer] interface.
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

// AnswerError sends an error as one answer, with the headers that were recorded, and clears what was recorded. It returns
// an error if the answer cannot be sent, or if the recorder is closed. It implements the [Answerer] interface.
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

// AnswerNothing clears what was recorded, and declares that the handler may have no answer. It implements the [Answerer]
// interface.
func (mrr *MultiResponseRecorder) AnswerNothing() {
	mrr.mux.Lock()
	defer mrr.mux.Unlock()
	if mrr.closed {
		return
	}
	mrr.answered = true
	mrr.Clear()
}

// Close refuses further answers, and reports whether the handler is done with its answers. If it is not, what is recorded
// is its last answer, or its only one. Call Close when the handler returns.
func (mrr *MultiResponseRecorder) Close() (done bool) {
	mrr.mux.Lock()
	defer mrr.mux.Unlock()
	mrr.closed = true
	return mrr.answered && mrr.IsEmpty()
}
