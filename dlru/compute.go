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

package dlru

import (
	"context"
	"hash/maphash"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/microbus-io/errors"
)

// computation is one run of a maker for a key, which other callers that miss on the key wait for.
type computation struct {
	done      chan struct{} // Closed when the value is ready, or the run failed
	value     []byte        // Set before done is closed, as are the next two
	err       error
	abandoned bool   // Whether the run failed because the caller that ran it was cancelled or ran out of time
	waiters   int    // How many callers joined the run
	missedAt  uint64 // The revision of the key that its caller missed at, which later callers must match to join
	rev       uint64 // The revision of the key right before the maker ran
}

// computeOnce runs compute on the goroutine of its caller, unless a run for the key is in progress. It then waits for
// the result of that run instead, for as long as ctx allows. If that run fails because its caller was cancelled or ran
// out of time, one of the callers that waited takes over with a run of its own. A value that compute did not find in
// the cache is passed to store, which only the caller that ran it waits for. Each caller gets its own copy of the
// value.
func (c *Cache) computeOnce(ctx context.Context, key string, missedAt uint64,
	compute func(run *computation) (value []byte, cached bool, err error), store func(run *computation),
) ([]byte, error) {
	err := ctx.Err()
	if err != nil {
		return nil, errors.Trace(err)
	}
	c.computeMux.Lock()
	for {
		run, ok := c.computing[key]
		if !ok || run.missedAt != missedAt {
			break // The key was written since that run began, so its value may be outdated
		}
		run.waiters++
		c.computeMux.Unlock()
		select {
		case <-run.done:
		case <-ctx.Done():
			return nil, errors.Trace(ctx.Err())
		}
		if run.err == nil {
			return slices.Clone(run.value), nil
		}
		if !run.abandoned || ctx.Err() != nil {
			return nil, run.err // No trace
		}
		c.computeMux.Lock()
	}
	run := &computation{
		done:     make(chan struct{}),
		missedAt: missedAt,
	}
	c.computing[key] = run
	c.computeMux.Unlock()

	shared := false
	func() {
		released := false
		defer func() { // Also if compute panics
			shared = c.endComputation(key, run)
			if !released {
				if run.err == nil {
					run.err = errors.New("computation did not complete")
				}
				close(run.done)
			}
		}()
		var cached bool
		run.value, cached, run.err = compute(run)
		run.abandoned = run.err != nil && outOfTime(ctx, run.err)
		if run.err == nil {
			released = true
			close(run.done)
			if !cached {
				store(run)
			}
		}
	}()
	if shared {
		return slices.Clone(run.value), run.err // No trace
	}
	return run.value, run.err // No trace
}

// outOfTime reports whether a run failed with err because ctx, the context of its caller, ended or was about to. A
// request to a microservice fails for the latter, since it is given less time than its caller has.
func outOfTime(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	deadline, ok := ctx.Deadline()
	return ok && errors.FaultCode(err) == "time_budget" && time.Until(deadline) < time.Second
}

// endComputation has callers that miss on the key from now on start a run of their own, and reports whether any joined
// this one.
func (c *Cache) endComputation(key string, run *computation) (shared bool) {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	if c.computing[key] == run {
		delete(c.computing, key)
	}
	return run.waiters > 0
}

// isCurrent reports whether a run is still the one of its key, so whether neither supersede nor a run that began after
// a write has replaced it.
func (c *Cache) isCurrent(key string, run *computation) bool {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	return c.computing[key] == run
}

// supersede detaches the runs in progress of the keys that match, for a bulk delete, which every replica hears. To
// raise every revision instead would keep the values of all other keys that are being computed from being stored too.
func (c *Cache) supersede(match func(key string) bool) {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	for key := range c.computing {
		if match(key) {
			delete(c.computing, key)
		}
	}
}

// revisionSlots is how many revisions a shard tells apart. Keys that share one only keep each other's computed values
// from being stored now and then.
const revisionSlots = 1024

// revisions tells whether a key of a shard may have been written since an earlier time. The revision of a key changes
// when it is written, and that of every key when the shard is cleared or may have lost keys to another owner. The
// revisions of two shards differ.
type revisions struct {
	mux    sync.Mutex
	seed   maphash.Seed
	base   uint64 // Random, so that no revision is seen again once it is replaced
	raised [revisionSlots]uint64
}

// at returns the revision of a key.
func (r *revisions) at(key string) uint64 {
	r.mux.Lock()
	defer r.mux.Unlock()
	return r.base + r.raised[maphash.String(r.seed, key)%revisionSlots]
}

// raise changes the revision of a key. Call it before the key is written.
func (r *revisions) raise(key string) {
	r.mux.Lock()
	defer r.mux.Unlock()
	r.raised[maphash.String(r.seed, key)%revisionSlots]++
}

// raiseAll changes the revision of every key.
func (r *revisions) raiseAll() {
	r.mux.Lock()
	defer r.mux.Unlock()
	r.base = rand.Uint64()
}

// ifAt runs f if a key is at a revision, which does not change while it runs.
func (r *revisions) ifAt(key string, rev uint64, f func()) {
	r.mux.Lock()
	defer r.mux.Unlock()
	if r.base+r.raised[maphash.String(r.seed, key)%revisionSlots] == rev {
		f()
	}
}
