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

package pub

import (
	"iter"
	"sync"
)

// NewSoloResponseQueue returns an iterator that yields a single response.
func NewSoloResponseQueue(r *Response) iter.Seq[*Response] {
	return func(yield func(*Response) bool) {
		yield(r)
	}
}

// ResponseQueue is a first-in, first-out queue of responses that is safe for concurrent use. It is meant for the
// framework, which collects the responses to a multicast in one.
type ResponseQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []*Response
	cursor int
	closed bool
}

// NewResponseQueue creates an empty queue with room for sz responses. The queue grows beyond that as needed.
func NewResponseQueue(sz int) *ResponseQueue {
	q := &ResponseQueue{}
	if sz > 0 {
		q.queue = make([]*Response, 0, sz)
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// Push appends a response to the end of the queue.
func (q *ResponseQueue) Push(r *Response) {
	q.mu.Lock()
	q.queue = append(q.queue, r)
	q.mu.Unlock()
	q.cond.Signal()
}

// Close signals that no more responses will be pushed.
func (q *ResponseQueue) Close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.cond.Broadcast()
}

// Len returns the number of responses that were pushed to the queue, including those that [ResponseQueue.Q] already
// yielded.
func (q *ResponseQueue) Len() int {
	q.mu.Lock()
	n := len(q.queue)
	q.mu.Unlock()
	return n
}

// PeekHead blocks until a first response is pushed to the queue, then returns it without removing it. It returns nil if
// the queue is closed with no responses, or if [ResponseQueue.Q] already yielded the first response.
func (q *ResponseQueue) PeekHead() *Response {
	q.mu.Lock()
	for len(q.queue) == 0 && !q.closed {
		q.cond.Wait()
	}
	var r *Response
	if len(q.queue) > 0 {
		r = q.queue[0]
	}
	q.mu.Unlock()
	return r
}

// Q returns an iterator that yields the responses in the order they were pushed. It blocks when it runs out of
// responses, until more are pushed or the queue is closed. Each response is yielded once, so a second iteration
// continues where the first one stopped.
func (q *ResponseQueue) Q() iter.Seq[*Response] {
	return func(yield func(*Response) bool) {
		for {
			q.mu.Lock()
			for q.cursor >= len(q.queue) && !q.closed {
				q.cond.Wait()
			}
			if q.cursor >= len(q.queue) {
				q.mu.Unlock()
				return
			}
			r := q.queue[q.cursor]
			q.queue[q.cursor] = nil // Release the consumed response rather than hold it for the whole iteration
			q.cursor++
			q.mu.Unlock()
			if !yield(r) {
				return
			}
		}
	}
}
