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

package connector

import (
	"net/http"
	"sync"
)

// inbox is a FIFO queue of the messages delivered to a request, its acks, responses and errors. Any number of
// goroutines may push to it, without blocking, and the one goroutine that awaits the request takes from it.
type inbox struct {
	mux    sync.Mutex
	queue  []*http.Response
	closed bool
	ready  chan struct{}
}

// newInbox creates an empty inbox.
func newInbox() *inbox {
	return &inbox{
		ready: make(chan struct{}, 1),
	}
}

// Ready returns a channel that is signaled after a push. One signal can stand for several messages, or for messages
// that were already taken.
func (b *inbox) Ready() <-chan struct{} {
	return b.ready
}

// Push adds a message to the end of the queue. It returns false, and does not add it, if the inbox is closed.
func (b *inbox) Push(message *http.Response) (ok bool) {
	b.mux.Lock()
	if b.closed {
		b.mux.Unlock()
		return false
	}
	b.queue = append(b.queue, message)
	b.mux.Unlock()
	select {
	case b.ready <- struct{}{}:
	default:
	}
	return true
}

// Pop removes the message at the head of the queue and returns it, or nil if the queue is empty.
func (b *inbox) Pop() (message *http.Response) {
	b.mux.Lock()
	defer b.mux.Unlock()
	if len(b.queue) == 0 {
		return nil
	}
	message = b.queue[0]
	b.queue[0] = nil
	b.queue = b.queue[1:]
	return message
}

// Len returns the number of messages in the queue.
func (b *inbox) Len() int {
	b.mux.Lock()
	defer b.mux.Unlock()
	return len(b.queue)
}

// Close refuses further messages, and returns those left in the queue.
func (b *inbox) Close() (remaining []*http.Response) {
	b.mux.Lock()
	defer b.mux.Unlock()
	b.closed = true
	remaining = b.queue
	b.queue = nil
	return remaining
}
