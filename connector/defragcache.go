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
	"time"

	"github.com/microbus-io/errors"
)

// defraggable is the shared surface of the two fragment assemblers the connector holds, so one cache and one
// sweeper serve both request and response reassembly.
type defraggable interface {
	LastActivity() time.Duration
}

// defragEntry is one in-progress transfer.
type defragEntry[T defraggable] struct {
	defragger  T
	deadline   time.Time
	activation uint64          // the activation of a subscription that a request arrives on, 0 for a response
	reject     func(err error) // tells the sender of a request, or the caller awaiting a response, of an error
}

// defragCache holds in-progress fragment reassemblies keyed by transfer. Entries are created only by
// fragment 1, torn down on completion, and swept on inactivity or lifetime expiry.
//
// The cache owns its sweeper goroutine. It starts lazily when the first entry is admitted and stops itself once
// the cache drains, so a connector that never reassembles a fragment runs no sweeper at all, and the goroutine
// lingers only while some transfer is still hanging (a lost fragment). The sweeper exists solely to reclaim those
// hung transfers; a transfer that completes normally is removed actively by remove.
type defragCache[T defraggable] struct {
	mu          sync.Mutex
	entries     map[transferKey]*defragEntry[T]
	inactivity  time.Duration // gap after which a transfer is stale; doubles as the sweep interval
	stopping    bool          // set at shutdown; blocks new sweepers
	sweeperStop chan struct{} // closed at shutdown to end the sweeper at once
	sweeperDone chan struct{} // non-nil while a sweeper runs, closed by it on exit
	stalled     string        // the fault code of a transfer that stalls
}

// newDefragCache creates a cache whose stalled transfers fail with the fault code stalled: undelivered for requests,
// whose handler has not run, and severed for responses, whose handler has.
func newDefragCache[T defraggable](stalled string) *defragCache[T] {
	return &defragCache[T]{
		entries:     map[transferKey]*defragEntry[T]{},
		sweeperStop: make(chan struct{}),
		stalled:     stalled,
	}
}

// configureSweeper sets the inactivity threshold (derived from the connector's measured round-trip). Called at startup,
// before any fragment can arrive. The sweeper ticks at the same interval: there is no point checking for staleness more
// often than a transfer can become stale.
func (dc *defragCache[T]) configureSweeper(inactivity time.Duration) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	dc.inactivity = inactivity
}

// stop blocks new sweepers, ends a running one and waits for it to exit. Idempotent.
func (dc *defragCache[T]) stop() {
	dc.mu.Lock()
	if !dc.stopping {
		dc.stopping = true
		close(dc.sweeperStop)
	}
	done := dc.sweeperDone
	dc.mu.Unlock()
	if done != nil {
		<-done
	}
}

// len reports the number of entries currently held.
func (dc *defragCache[T]) len() int {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	return len(dc.entries)
}

// admit registers a new transfer under key, carrying the lifetime deadline, and lazily starts the sweeper. It
// returns false if an entry already exists for the key. reject is called, at most once, if the transfer is dropped
// before it completes: by the sweeper, by fail, or by rejectActivation if a request's subscription goes off the bus.
func (dc *defragCache[T]) admit(key transferKey, d T, deadline time.Time, activation uint64, reject func(err error)) (admitted bool) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if _, exists := dc.entries[key]; exists {
		return false
	}
	dc.entries[key] = &defragEntry[T]{
		defragger:  d,
		deadline:   deadline,
		activation: activation,
		reject:     reject,
	}
	dc.maybeStartSweeperLocked()
	return true
}

// maybeStartSweeperLocked starts the sweeper goroutine if one is not already running and the cache is neither
// shutting down nor unconfigured. Caller holds mu.
func (dc *defragCache[T]) maybeStartSweeperLocked() {
	if dc.stopping || dc.sweeperDone != nil || dc.inactivity <= 0 {
		return
	}
	done := make(chan struct{})
	dc.sweeperDone = done
	go dc.sweepLoop(done, dc.inactivity)
}

// sweepLoop sweeps on each tick and exits once the cache is empty (its normal end, after the last transfer
// completes) or the cache is stopping. It clears sweeperDone and closes done on exit so a later admit starts a
// fresh sweeper and stop can join it.
func (dc *defragCache[T]) sweepLoop(done chan struct{}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-dc.sweeperStop:
		}
		dc.sweep(time.Now(), interval)
		dc.mu.Lock()
		if len(dc.entries) == 0 || dc.stopping {
			if dc.sweeperDone == done {
				dc.sweeperDone = nil
			}
			dc.mu.Unlock()
			close(done)
			return
		}
		dc.mu.Unlock()
	}
}

// defragger returns the assembler for a transfer, or ok=false if the key is absent.
func (dc *defragCache[T]) defragger(key transferKey) (d T, ok bool) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	entry, exists := dc.entries[key]
	if !exists {
		var zero T
		return zero, false
	}
	return entry.defragger, true
}

// remove drops a transfer, whether it completed or hit a framing violation, and returns its entry, or nil if the
// transfer was dropped already. A fragment arriving afterwards finds no entry and is rejected.
func (dc *defragCache[T]) remove(key transferKey) (entry *defragEntry[T]) {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	entry = dc.entries[key]
	delete(dc.entries, key)
	return entry
}

// fail drops a transfer that cannot complete, and rejects it with err.
func (dc *defragCache[T]) fail(key transferKey, err error) {
	dc.mu.Lock()
	entry, ok := dc.entries[key]
	delete(dc.entries, key)
	dc.mu.Unlock()
	if ok {
		entry.reject(err)
	}
}

// rejectActivation drops the transfers of the requests that arrive on an activation of a subscription, and answers
// their senders with err.
func (dc *defragCache[T]) rejectActivation(activation uint64, err error) {
	var rejects []func(err error)
	dc.mu.Lock()
	for key, entry := range dc.entries {
		if entry.activation == activation {
			rejects = append(rejects, entry.reject)
			delete(dc.entries, key)
		}
	}
	dc.mu.Unlock()
	for _, reject := range rejects {
		reject(err)
	}
}

// sweep drops and rejects transfers that have stalled (no fragment within inactivity) or outlived their deadline. The
// sweeper goroutine calls it with the configured timing, and tests to drive expiry deterministically.
func (dc *defragCache[T]) sweep(now time.Time, inactivity time.Duration) {
	type rejection struct {
		reject func(err error)
		err    error
	}
	var rejects []rejection
	dc.mu.Lock()
	for key, entry := range dc.entries {
		var err error
		if now.After(entry.deadline) {
			err = errors.New("transfer outlived its time budget", http.StatusGatewayTimeout)
		} else if entry.defragger.LastActivity() > inactivity {
			err = errors.New("transfer stalled", http.StatusServiceUnavailable, "["+dc.stalled+"]")
		} else {
			continue
		}
		rejects = append(rejects, rejection{entry.reject, err})
		delete(dc.entries, key)
	}
	dc.mu.Unlock()
	for _, r := range rejects {
		r.reject(r.err)
	}
}

// clear drops every entry. Called during shutdown teardown.
func (dc *defragCache[T]) clear() {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	clear(dc.entries)
}
