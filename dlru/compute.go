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
	"slices"
	"strings"
	"time"

	"github.com/microbus-io/errors"
)

// computation is one run of a maker for a key, which other callers that miss on the key wait for.
type computation struct {
	done      chan struct{} // Closed when the value is ready, or the run failed
	value     []byte        // Set before done is closed, as are the next two
	err       error
	abandoned bool // Whether the run failed because the caller that ran it was cancelled or ran out of time
	waiters   int  // How many callers joined the run
}

// computeOnce runs compute on the goroutine of its caller, unless a run for the key is in progress. It then waits for
// the result of that run instead, for as long as ctx allows. If that run fails because its caller was cancelled or ran
// out of time, one of the callers that waited takes over with a run of its own. A value that compute did not find in
// the cache is passed to store, which only the caller that ran it waits for. Each caller gets its own copy of the
// value.
func (c *Cache) computeOnce(ctx context.Context, key string, compute func() (value []byte, cached bool, err error),
	store func(value []byte, run *computation),
) ([]byte, error) {
	err := ctx.Err()
	if err != nil {
		return nil, errors.Trace(err)
	}
	c.computeMux.Lock()
	for {
		run, ok := c.computing[key]
		if !ok {
			break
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
	run := &computation{done: make(chan struct{})}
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
		run.value, cached, run.err = compute()
		run.abandoned = run.err != nil && outOfTime(ctx, run.err)
		if run.err == nil {
			released = true
			close(run.done)
			if !cached {
				store(run.value, run)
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

// storeComputed puts the result of a run in this replica's shard, if the run is still current. It checks and stores
// under one lock, which a write of the key takes before it applies, so that the result never replaces what was written
// since.
func (c *Cache) storeComputed(key string, value []byte, run *computation) {
	ownKey, ownValue := strings.Clone(key), slices.Clone(value) // Before the lock, since a value can be large
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	if c.computing[key] == run {
		c.adoptLocal(ownKey, ownValue)
	}
}

// adoptComputed puts the result of a peer's run in this replica's shard, which takes over the key and value, unless
// this replica has a run of its own in progress for the key. That one is the better of the two: the owner of a key
// detaches its runs at every write of the key, while a peer does not hear of them all.
func (c *Cache) adoptComputed(key string, value []byte) {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	if c.computing[key] == nil {
		c.adoptLocal(key, value)
	}
}

// isCurrent reports whether callers that miss on the key still join the run, so whether the key has not been written
// since the run began.
func (c *Cache) isCurrent(key string, run *computation) bool {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	return c.computing[key] == run
}

// supersede detaches the runs in progress of the keys that match from later callers, since the keys are being written.
// A run that began earlier may have read what the write replaces.
func (c *Cache) supersede(match func(key string) bool) {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	for key := range c.computing {
		if match(key) {
			delete(c.computing, key)
		}
	}
}

// supersedeAll detaches all the runs in progress from later callers, since the shard is being cleared.
func (c *Cache) supersedeAll() {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	clear(c.computing)
}

// supersedeKey detaches the run in progress of a key from later callers, since the key is being written.
func (c *Cache) supersedeKey(key string) {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	delete(c.computing, key)
}
