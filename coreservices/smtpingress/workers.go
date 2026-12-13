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

package smtpingress

import "sync"

// maxWorkers is the highest value that the validation of the Workers config allows.
const maxWorkers = 1024

// workerSlots hold a slot for each message that can be processed at once, whose number can change while some are taken.
// A slot is taken by receiving from free, and given back with release.
type workerSlots struct {
	free   chan struct{}
	mux    sync.Mutex
	size   int
	excess int // Slots to retire when they are released
}

// newWorkerSlots returns no slots. Call resize to add them.
func newWorkerSlots() *workerSlots {
	return &workerSlots{free: make(chan struct{}, maxWorkers)}
}

// resize changes the number of slots. Slots that are taken beyond it are retired when they are released.
func (w *workerSlots) resize(size int) {
	w.mux.Lock()
	defer w.mux.Unlock()
	for ; w.size < size; w.size++ {
		if w.excess > 0 {
			w.excess--
		} else {
			w.free <- struct{}{}
		}
	}
	for ; w.size > size; w.size-- {
		select {
		case <-w.free:
		default:
			w.excess++
		}
	}
}

// release gives back a slot.
func (w *workerSlots) release() {
	w.mux.Lock()
	defer w.mux.Unlock()
	if w.excess > 0 {
		w.excess--
	} else {
		w.free <- struct{}{}
	}
}
