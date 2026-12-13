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

	"github.com/microbus-io/errors"
)

// computation is one run of a maker for a key, which other callers that miss on the key wait for.
type computation struct {
	done      chan struct{} // Closed when the run ends
	value     []byte        // Set before done is closed, as are the next two
	err       error
	abandoned bool // Whether the run failed after the context of the caller that ran it ended
	waiters   int  // How many callers joined the run
}

// computeOnce runs f on the goroutine of its caller, unless a run for the key is in progress. It then waits for the
// result of that run instead, for as long as ctx allows. If that run fails because the context of its caller ended, one
// of the callers that waited takes over with its own f. Each caller gets its own copy of the value.
func (c *Cache) computeOnce(ctx context.Context, key string, f func(run *computation) ([]byte, error)) ([]byte, error) {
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
	run := &computation{
		done: make(chan struct{}),
		err:  errors.New("computation did not complete"), // What the others get if f panics
	}
	c.computing[key] = run
	c.computeMux.Unlock()

	shared := false
	func() {
		defer func() { // Also if f panics
			shared = c.endComputation(key, run)
		}()
		run.value, run.err = f(run)
		run.abandoned = run.err != nil && ctx.Err() != nil
	}()
	if shared {
		return slices.Clone(run.value), run.err // No trace
	}
	return run.value, run.err // No trace
}

// endComputation releases the callers that wait for a run, and reports whether there were any.
func (c *Cache) endComputation(key string, run *computation) (shared bool) {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	if c.computing[key] == run {
		delete(c.computing, key)
	}
	close(run.done)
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
