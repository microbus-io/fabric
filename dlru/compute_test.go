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

package dlru_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/testarossa"
)

// heldMaker is a maker that a test holds midway.
type heldMaker struct {
	value   string
	entered chan struct{}
	release chan struct{}
}

func newHeldMaker(value string) *heldMaker {
	return &heldMaker{
		value:   value,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (m *heldMaker) make(ctx context.Context) ([]byte, error) {
	close(m.entered)
	select {
	case <-m.release:
		return []byte(m.value), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func valueMaker(value string) func(ctx context.Context) ([]byte, error) {
	return func(ctx context.Context) ([]byte, error) { return []byte(value), nil }
}

// boundedContext returns a context that ends a test that waits for a computation that nobody releases.
func boundedContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type computeResult struct {
	value string
	err   error
}

// computeInBackground computes a key on a goroutine of its own.
func computeInBackground(ctx context.Context, c *dlru.Cache, key string,
	maker func(ctx context.Context) ([]byte, error),
) <-chan computeResult {
	result := make(chan computeResult, 1)
	go func() {
		value, err := c.LoadOrCompute(ctx, key, maker)
		result <- computeResult{string(value), err}
	}()
	return result
}

// TestDLRU_ComputeWaiterDeadline checks that a caller that waits on the computation of another gives up at its own
// deadline, without a computation of its own, and that the others still get the value.
func TestDLRU_ComputeWaiterDeadline(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	con := startConn(t, ctx, "compute-waiter.dlru")
	defer con.Shutdown(context.Background())
	cache := newCache(t, ctx, con)
	defer cache.Close(context.Background())

	held := newHeldMaker("v")
	first := computeInBackground(ctx, cache, "k", held.make)
	<-held.entered
	var others atomic.Int32
	other := func(ctx context.Context) ([]byte, error) {
		others.Add(1)
		return []byte("other"), nil
	}
	patient := computeInBackground(ctx, cache, "k", other)

	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := cache.LoadOrCompute(short, "k", other)
	assert.True(errors.Is(err, context.DeadlineExceeded))
	assert.True(time.Since(start) < 2*time.Second)

	close(held.release)
	assert.Equal(computeResult{"v", nil}, <-first)
	assert.Equal(computeResult{"v", nil}, <-patient)
	assert.Zero(others.Load())
	value, ok, err := cache.Load(ctx, "k")
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("v", string(value))
}

// TestDLRU_ComputeTakeover checks that when the caller that computes a key is cancelled, one of those that wait for it
// computes in its place, once, and that an error of the maker itself reaches them all.
func TestDLRU_ComputeTakeover(t *testing.T) {
	t.Parallel()

	const waiters = 10
	run := func(t *testing.T, host string, firstErr error) (first computeResult, others []computeResult, computed int32) {
		ctx := boundedContext(t)
		con := startConn(t, ctx, host)
		defer con.Shutdown(context.Background())
		cache := newCache(t, ctx, con)
		defer cache.Close(context.Background())

		firstCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		entered, fail := make(chan struct{}), make(chan struct{})
		firstResult := computeInBackground(firstCtx, cache, "k", func(ctx context.Context) ([]byte, error) {
			close(entered)
			select {
			case <-fail:
				return nil, firstErr
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		<-entered
		var count atomic.Int32
		var results []<-chan computeResult
		for range waiters {
			results = append(results, computeInBackground(ctx, cache, "k", func(ctx context.Context) ([]byte, error) {
				count.Add(1)
				time.Sleep(50 * time.Millisecond) // Widen the window for others to join
				return []byte("v"), nil
			}))
		}
		time.Sleep(100 * time.Millisecond) // Let them join
		if firstErr == nil {
			cancel()
		} else {
			close(fail)
		}
		first = <-firstResult
		for _, result := range results {
			others = append(others, <-result)
		}
		return first, others, count.Load()
	}

	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()
		assert := testarossa.For(t)
		first, others, computed := run(t, "compute-takeover-cancelled.dlru", nil)
		assert.True(errors.Is(first.err, context.Canceled))
		assert.Equal(int32(1), computed)
		for _, other := range others {
			assert.Equal(computeResult{"v", nil}, other)
		}
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		assert := testarossa.For(t)
		first, others, computed := run(t, "compute-takeover-failed.dlru", errors.New("no such row"))
		assert.Error(first.err)
		assert.Zero(computed)
		for _, other := range others {
			if assert.Error(other.err) {
				assert.Equal("no such row", other.err.Error())
			}
		}
	})
}

// TestDLRU_ComputeSuperseded checks that once a key is written, a computation that began earlier, and may have read
// what the write replaces, is neither joined by later callers nor cached.
func TestDLRU_ComputeSuperseded(t *testing.T) {
	t.Parallel()

	for name, write := range map[string]func(ctx context.Context, c *dlru.Cache) error{
		"delete":          func(ctx context.Context, c *dlru.Cache) error { return c.Delete(ctx, "key") },
		"clear":           func(ctx context.Context, c *dlru.Cache) error { return c.Clear(ctx) },
		"delete_prefix":   func(ctx context.Context, c *dlru.Cache) error { return c.DeletePrefix(ctx, "ke") },
		"delete_contains": func(ctx context.Context, c *dlru.Cache) error { return c.DeleteContains(ctx, "ey") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			ctx := boundedContext(t)
			con := startConn(t, ctx, "compute-superseded-"+strings.ReplaceAll(name, "_", "-")+".dlru")
			defer con.Shutdown(context.Background())
			cache := newCache(t, ctx, con)
			defer cache.Close(context.Background())

			held := newHeldMaker("old")
			first := computeInBackground(ctx, cache, "key", held.make)
			<-held.entered
			err := write(ctx, cache)
			assert.NoError(err)
			value, err := cache.LoadOrCompute(ctx, "key", valueMaker("new"))
			assert.NoError(err)
			assert.Equal("new", string(value))

			close(held.release)
			assert.Equal(computeResult{"old", nil}, <-first)
			value, ok, err := cache.Load(ctx, "key")
			assert.NoError(err)
			assert.True(ok)
			assert.Equal("new", string(value))
		})
	}

	t.Run("store", func(t *testing.T) {
		t.Parallel()
		assert := testarossa.For(t)
		ctx := boundedContext(t)
		con := startConn(t, ctx, "compute-superseded-store.dlru")
		defer con.Shutdown(context.Background())
		cache := newCache(t, ctx, con)
		defer cache.Close(context.Background())

		held := newHeldMaker("old")
		first := computeInBackground(ctx, cache, "key", held.make)
		<-held.entered
		err := cache.Store(ctx, "key", []byte("new"))
		assert.NoError(err)
		close(held.release)
		<-first
		value, ok, err := cache.Load(ctx, "key")
		assert.NoError(err)
		assert.True(ok)
		assert.Equal("new", string(value))
	})

	t.Run("other_key_not_affected", func(t *testing.T) {
		t.Parallel()
		assert := testarossa.For(t)
		ctx := boundedContext(t)
		con := startConn(t, ctx, "compute-superseded-other.dlru")
		defer con.Shutdown(context.Background())
		cache := newCache(t, ctx, con)
		defer cache.Close(context.Background())

		held := newHeldMaker("v")
		first := computeInBackground(ctx, cache, "key", held.make)
		<-held.entered
		err := cache.Delete(ctx, "another")
		assert.NoError(err)
		err = cache.DeletePrefix(ctx, "another")
		assert.NoError(err)
		close(held.release)
		<-first
		_, ok, err := cache.Load(ctx, "key")
		assert.NoError(err)
		assert.True(ok)
	})
}

// TestDLRU_ComputeSupersededByPeer checks that a replica that owns a key, or that hears of a bulk delete, does not
// cache a computation that began before a peer deleted the key.
func TestDLRU_ComputeSupersededByPeer(t *testing.T) {
	t.Parallel()
	a, b, alpha, beta := pairOfCaches(t, "compute-superseded-peer.dlru")

	for name, tc := range map[string]struct {
		owner *connector.Connector
		write func(ctx context.Context, key string) error
	}{
		"delete_at_owner": {alpha.Connector, func(ctx context.Context, key string) error { return b.Delete(ctx, key) }},
		"prefix_at_owner": {alpha.Connector, func(ctx context.Context, key string) error { return b.DeletePrefix(ctx, key) }},
		"prefix_at_other": {beta, func(ctx context.Context, key string) error { return b.DeletePrefix(ctx, key) }},
	} {
		t.Run(name, func(t *testing.T) {
			assert := testarossa.For(t)
			ctx := boundedContext(t)
			key := keyOwnedBy(a, name, tc.owner.ID())
			held := newHeldMaker("old")
			first := computeInBackground(ctx, a, key, held.make)
			<-held.entered
			err := tc.write(ctx, key)
			assert.NoError(err)
			close(held.release)
			assert.Equal(computeResult{"old", nil}, <-first)
			_, ok, err := a.Load(ctx, key)
			assert.NoError(err)
			assert.False(ok)
		})
	}
}

// TestDLRU_ComputePanic checks that a maker that panics does so in the caller that ran it, releases the callers that
// wait for it with an error, and leaves the key to be computed by the next.
func TestDLRU_ComputePanic(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	con := startConn(t, ctx, "compute-panic.dlru")
	defer con.Shutdown(context.Background())
	cache := newCache(t, ctx, con)
	defer cache.Close(context.Background())

	held := newHeldMaker("")
	first := make(chan error, 1)
	go func() {
		first <- errors.CatchPanic(func() error {
			_, err := cache.LoadOrCompute(ctx, "k", func(ctx context.Context) ([]byte, error) {
				_, _ = held.make(ctx)
				panic("boom")
			})
			return err
		})
	}()
	<-held.entered
	waiter := computeInBackground(ctx, cache, "k", valueMaker("not run"))
	time.Sleep(50 * time.Millisecond) // Let the other caller join
	close(held.release)
	err := <-first
	if assert.Error(err) {
		assert.Contains(err.Error(), "boom")
	}
	result := <-waiter
	assert.Error(result.err)
	value, err := cache.LoadOrCompute(ctx, "k", valueMaker("v"))
	assert.NoError(err)
	assert.Equal("v", string(value))
}

// TestDLRU_ComputeCountsOneMiss checks that a value that is computed counts as one miss.
func TestDLRU_ComputeCountsOneMiss(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	con := startConn(t, ctx, "compute-counts.dlru")
	defer con.Shutdown(context.Background())
	cache := newCache(t, ctx, con)
	defer cache.Close(context.Background())

	for range 3 {
		_, err := cache.LoadOrCompute(ctx, "k", valueMaker("v"))
		assert.NoError(err)
	}
	assert.Equal(1, cache.Misses())
	assert.Equal(2, cache.Hits())
}
