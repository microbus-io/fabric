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
	"crypto/rand"
	"io"
	"iter"
	mathrand "math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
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
	maker func(ctx context.Context) ([]byte, error), options ...dlru.StoreOption,
) <-chan computeResult {
	result := make(chan computeResult, 1)
	go func() {
		value, err := c.LoadOrCompute(ctx, key, maker, options...)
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
		other := "another"
		for cache.ShareRevision("key", other) {
			other += "x"
		}
		err := cache.Delete(ctx, other)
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

// TestDLRU_ComputeDeletedWhileStoring checks that a computed value does not come back after a delete that is made while
// the value is on its way into the cache, which takes longest when it is compressed.
func TestDLRU_ComputeDeletedWhileStoring(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	a, b, alpha, beta := pairOfCaches(t, "compute-deleted-while-storing.dlru")

	value := make([]byte, 4<<20)
	_, err := rand.Read(value) // Random bytes take the longest to compress
	assert.NoError(err)
	key := keyOwnedBy(a, "local", alpha.ID())
	for i := range 10 {
		returned := make(chan struct{})
		first := computeInBackground(ctx, a, key, func(ctx context.Context) ([]byte, error) {
			defer close(returned)
			return value, nil
		}, dlru.Compress(true))
		<-returned
		time.Sleep(time.Duration(i) * 100 * time.Microsecond)
		err := a.Delete(ctx, key)
		assert.NoError(err)
		assert.NoError((<-first).err)
		_, ok, err := a.Load(ctx, key)
		assert.NoError(err)
		if !assert.False(ok, "try %d", i) {
			return // The next try would find the value, and not run its maker
		}
	}

	// The same for a value that is about to be sent to the replica that owns the key
	key = keyOwnedBy(a, "remote", beta.ID())
	a.Seams().Break(dlru.CheckpointBeforeSend)
	defer a.Seams().Resume(dlru.CheckpointBeforeSend)
	first := computeInBackground(ctx, a, key, valueMaker("old"))
	assert.True(a.Seams().Wait(ctx, dlru.CheckpointBeforeSend))
	err = b.Clear(ctx)
	assert.NoError(err)
	a.Seams().Resume(dlru.CheckpointBeforeSend)
	assert.Equal(computeResult{"old", nil}, <-first)
	_, ok, err := a.Load(ctx, key)
	assert.NoError(err)
	assert.False(ok)
}

// TestDLRU_ComputeSupersededByReset checks that a computation that began before a replica cleared its shard, because of
// a reset of its own or the rejoin of a peer, does not put its value back.
func TestDLRU_ComputeSupersededByReset(t *testing.T) {
	t.Parallel()

	for name, rejoinOfPeer := range map[string]bool{"own-reset": false, "peer-rejoin": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			ctx := boundedContext(t)
			a, b, alpha, beta := pairOfCaches(t, "compute-superseded-"+name+".dlru")
			key := keyOwnedBy(a, "key", alpha.ID())
			held := newHeldMaker("old")
			first := computeInBackground(ctx, a, key, held.make)
			<-held.entered
			if rejoinOfPeer {
				b.Reset(ctx, true)
			} else {
				resetAttempt(t, beta, alpha.Connector, a)
			}
			if !eventually(4*time.Second, func() bool {
				return a.State() == dlru.StateActive && b.State() == dlru.StateActive &&
					a.AttemptOf(beta.ID()) == b.Attempt() && b.AttemptOf(alpha.ID()) == a.Attempt()
			}) {
				t.Fatal("the replicas did not agree after the reset")
			}
			close(held.release)
			assert.Equal(computeResult{"old", nil}, <-first)
			_, ok, err := a.Load(ctx, key)
			assert.NoError(err)
			assert.False(ok)
		})
	}
}

// TestDLRU_CancelledCallHasNoEffect checks that a call on a context that is done neither runs a maker nor keeps the
// value of another from being cached.
func TestDLRU_CancelledCallHasNoEffect(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	con := startConn(t, ctx, "cancelled-call.dlru")
	defer con.Shutdown(context.Background())
	cache := newCache(t, ctx, con)
	defer cache.Close(context.Background())
	done, cancel := context.WithCancel(ctx)
	cancel()

	_, err := cache.LoadOrCompute(done, "cold", func(ctx context.Context) ([]byte, error) {
		t.Error("the maker ran")
		return nil, nil
	})
	assert.True(errors.Is(err, context.Canceled))

	held := newHeldMaker("v")
	first := computeInBackground(ctx, cache, "key", held.make)
	<-held.entered
	err = cache.Delete(done, "key")
	assert.True(errors.Is(err, context.Canceled))
	err = cache.Store(done, "key", []byte("other"))
	assert.True(errors.Is(err, context.Canceled))
	close(held.release)
	assert.Equal(computeResult{"v", nil}, <-first)
	value, ok, err := cache.Load(ctx, "key")
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("v", string(value))
}

// TestDLRU_ComputeTakeoverAfterTimeBudget checks that a caller that waits takes over when a request that the maker
// makes runs out of the time of the first caller, and that it does not when the request ran out of a time budget of its
// own.
func TestDLRU_ComputeTakeoverAfterTimeBudget(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)

	var requests atomic.Int32
	slow := connector.New("slow.compute-time-budget.dlru")
	err := slow.Subscribe("Slow", func(w http.ResponseWriter, r *http.Request) error {
		if requests.Add(1) == 1 || r.URL.Query().Get("always") == "true" {
			<-r.Context().Done()
			return r.Context().Err()
		}
		w.Write([]byte("v"))
		return nil
	}, sub.At("GET", "/slow"), sub.Web())
	assert.NoError(err)
	err = slow.Subscribe("Budget", func(w http.ResponseWriter, r *http.Request) error {
		<-r.Context().Done()
		return r.Context().Err()
	}, sub.At("GET", "/budget"), sub.Web(), sub.TimeBudget(500*time.Millisecond))
	assert.NoError(err)
	err = slow.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer slow.Shutdown(context.Background())
	con := startConn(t, ctx, "compute-time-budget.dlru")
	defer con.Shutdown(context.Background())
	cache := newProtocolTestCache(t, con)

	var runs atomic.Int32
	requestMaker := func(url string) func(ctx context.Context) ([]byte, error) {
		return func(ctx context.Context) ([]byte, error) {
			runs.Add(1)
			res, err := con.Request(ctx, pub.GET(url))
			if err != nil {
				return nil, errors.Trace(err)
			}
			return io.ReadAll(res.Body)
		}
	}

	// The first caller has little time
	maker := requestMaker("https://slow.compute-time-budget.dlru/slow")
	short, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	first := computeInBackground(short, cache, "key", maker)
	if !assert.True(eventually(2*time.Second, func() bool { return runs.Load() == 1 })) {
		return
	}
	second := computeInBackground(ctx, cache, "key", maker)
	assert.Error((<-first).err)
	assert.Equal(computeResult{"v", nil}, <-second)
	assert.Equal(int32(2), runs.Load())

	// The endpoint has little time, so another try would fail too
	runs.Store(0)
	maker = requestMaker("https://slow.compute-time-budget.dlru/budget")
	first = computeInBackground(ctx, cache, "other", maker)
	if !assert.True(eventually(2*time.Second, func() bool { return runs.Load() == 1 })) {
		return
	}
	second = computeInBackground(ctx, cache, "other", maker)
	assert.Error((<-first).err)
	assert.Error((<-second).err)
	assert.Equal(int32(1), runs.Load())
}

// TestDLRU_ComputeOwnerOverPeer checks that the value that a peer computed before a delete neither replaces nor
// discards the one that the owner of the key began to compute after it.
func TestDLRU_ComputeOwnerOverPeer(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	a, b, _, beta := pairOfCaches(t, "compute-owner-over-peer.dlru")
	key := keyOwnedBy(a, "key", beta.ID())

	older, newer := newHeldMaker("old"), newHeldMaker("new")
	peer := computeInBackground(ctx, a, key, older.make)
	<-older.entered
	err := b.Delete(ctx, key)
	assert.NoError(err)
	owner := computeInBackground(ctx, b, key, newer.make)
	<-newer.entered
	close(older.release)
	assert.Equal(computeResult{"old", nil}, <-peer)
	_, ok, err := a.Load(ctx, key)
	assert.NoError(err)
	assert.False(ok)

	close(newer.release)
	assert.Equal(computeResult{"new", nil}, <-owner)
	value, ok, err := a.Load(ctx, key)
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("new", string(value))
}

// TestDLRU_ComputeWaitersSkipStore checks that the callers that wait for a computation, or come while its value is
// being stored, get the value without waiting for the store.
func TestDLRU_ComputeWaitersSkipStore(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	a, _, _, beta := pairOfCaches(t, "compute-waiters-skip-store.dlru")
	key := keyOwnedBy(a, "key", beta.ID())

	held := newHeldMaker("v")
	first := computeInBackground(ctx, a, key, held.make)
	<-held.entered
	second := computeInBackground(ctx, a, key, valueMaker("second"))
	if !assert.True(eventually(2*time.Second, func() bool { return a.Waiters(key) == 1 })) {
		return
	}
	a.Seams().Break(dlru.CheckpointBeforeSend)
	defer a.Seams().Resume(dlru.CheckpointBeforeSend)
	close(held.release)
	assert.True(a.Seams().Wait(ctx, dlru.CheckpointBeforeSend))
	assert.Equal(computeResult{"v", nil}, <-second)
	assert.Equal(computeResult{"v", nil}, <-computeInBackground(ctx, a, key, valueMaker("third")))
	assert.Len(first, 0)
	a.Seams().Resume(dlru.CheckpointBeforeSend)
	assert.Equal(computeResult{"v", nil}, <-first)
	value, ok, err := a.Load(ctx, key)
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("v", string(value))
}

// TestDLRU_ComputeLateAtOwner checks that a value that a peer computed before its key was written is not cached by the
// owner of the key, whoever wrote it, nor once the key has moved to another owner and back.
func TestDLRU_ComputeLateAtOwner(t *testing.T) {
	t.Parallel()
	ctx := boundedContext(t)
	cons, caches := startCluster(t, ctx, "compute-late-at-owner.dlru", 3)
	a, owner, other := caches[0], caches[1], caches[2]

	for name, tc := range map[string]struct {
		write func(key string) error
		want  string
	}{
		"owner_stores":  {func(key string) error { return owner.Store(ctx, key, []byte("new")) }, "new"},
		"other_stores":  {func(key string) error { return other.Store(ctx, key, []byte("new")) }, "new"},
		"other_deletes": {func(key string) error { return other.Delete(ctx, key) }, ""},
		"owner_computes": {func(key string) error {
			err := owner.Delete(ctx, key)
			if err != nil {
				return err
			}
			_, err = owner.LoadOrCompute(ctx, key, valueMaker("new"))
			return err
		}, "new"},
		"owner_changes_and_returns": {func(key string) error {
			con := startConn(t, ctx, "compute-late-at-owner.dlru")
			defer con.Shutdown(context.Background())
			joiner := newProtocolTestCache(t, con)
			converge(t, append([]*dlru.Cache{joiner}, caches...)...)
			err := joiner.Close(ctx)
			converge(t, caches...)
			return err
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			assert := testarossa.For(t)
			key := keyOwnedBy(a, name, cons[1].ID())
			held := newHeldMaker("old")
			first := computeInBackground(ctx, a, key, held.make)
			<-held.entered
			err := tc.write(key)
			assert.NoError(err)
			close(held.release)
			assert.Equal(computeResult{"old", nil}, <-first)
			value, ok, err := other.Load(ctx, key)
			assert.NoError(err)
			assert.Equal(tc.want != "", ok)
			assert.Equal(tc.want, string(value))
		})
	}
}

// TestDLRU_ComputeFollowsDatabase computes keys on every replica from a stand-in for a database, while the database
// changes, with a store or a delete of the key that changed, or neither, and a replica joins and leaves. No load may
// return an earlier value than one that a load returned before it, nor than one that a write stored or deleted.
func TestDLRU_ComputeFollowsDatabase(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	const host = "compute-follows-database.dlru"
	_, caches := startCluster(t, ctx, host, 3)

	const keys = 20
	var database, floor [keys]atomic.Int64 // The current value of each row, and the earliest that a load may return
	raiseFloor := func(k int, row int64) {
		for {
			was := floor[k].Load()
			if row <= was || floor[k].CompareAndSwap(was, row) {
				return
			}
		}
	}
	load := func(c *dlru.Cache, k int) {
		atLeast := floor[k].Load()
		value, ok, err := c.Load(ctx, strconv.Itoa(k))
		assert.NoError(err)
		if ok {
			row, err := strconv.ParseInt(string(value), 10, 64)
			assert.NoError(err)
			assert.True(row >= atLeast, "key %d returned %d after %d", k, row, atLeast)
			raiseFloor(k, row)
		}
	}
	var rowLocks [keys]sync.Mutex
	done := make(chan struct{})
	time.AfterFunc(1500*time.Millisecond, func() { close(done) })
	running := func() bool {
		select {
		case <-done:
			return false
		default:
			return true
		}
	}
	var workers sync.WaitGroup
	for w := range 9 {
		workers.Go(func() {
			for running() {
				k := mathrand.IntN(keys)
				_, err := caches[w%3].LoadOrCompute(ctx, strconv.Itoa(k), func(ctx context.Context) ([]byte, error) {
					row := database[k].Load()
					time.Sleep(time.Duration(mathrand.IntN(3000)) * time.Microsecond)
					return []byte(strconv.FormatInt(row, 10)), nil
				})
				assert.NoError(err)
				load(caches[mathrand.IntN(3)], mathrand.IntN(keys))
			}
		})
	}
	for w := range 3 {
		workers.Go(func() {
			for running() {
				k := mathrand.IntN(keys)
				rowLocks[k].Lock()
				row := database[k].Add(1)
				var err error
				switch mathrand.IntN(3) {
				case 0:
					err = caches[w].Delete(ctx, strconv.Itoa(k))
					raiseFloor(k, row)
				case 1:
					err = caches[w].Store(ctx, strconv.Itoa(k), []byte(strconv.FormatInt(row, 10)))
					raiseFloor(k, row)
				}
				rowLocks[k].Unlock()
				assert.NoError(err)
				time.Sleep(time.Duration(mathrand.IntN(2000)) * time.Microsecond)
			}
		})
	}
	con := startConn(t, ctx, host)
	defer con.Shutdown(context.Background())
	workers.Go(func() {
		for running() {
			joiner, err := dlru.NewCache(ctx, con, protocolTestCacheName)
			if !assert.NoError(err) {
				return
			}
			time.Sleep(20 * time.Millisecond)
			err = joiner.Close(ctx)
			assert.NoError(err)
		}
	})
	workers.Wait()

	for k := range keys {
		load(caches[0], k)
	}
}

// TestDLRU_ComputeSlowerOfTwo checks that of two values computed on two replicas after the same miss, with no write of
// the key in between, the one that comes last does not replace the first, which may have been read already.
func TestDLRU_ComputeSlowerOfTwo(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	cons, caches := startCluster(t, ctx, "compute-slower-of-two.dlru", 3)
	key := keyOwnedBy(caches[0], "key", cons[1].ID())

	slower, faster := newHeldMaker("v1"), newHeldMaker("v2")
	first := computeInBackground(ctx, caches[0], key, slower.make)
	<-slower.entered
	second := computeInBackground(ctx, caches[2], key, faster.make)
	<-faster.entered
	close(faster.release)
	assert.Equal(computeResult{"v2", nil}, <-second)
	close(slower.release)
	assert.Equal(computeResult{"v1", nil}, <-first)
	value, ok, err := caches[1].Load(ctx, key)
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("v2", string(value))
}

// TestDLRU_ComputeNotJoinedAfterWrite checks that a caller that comes after a write does not join a computation that
// began before it, also while the owner of the key is pending, so that neither caller learns the revision of the key.
func TestDLRU_ComputeNotJoinedAfterWrite(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	a, b, _, beta := pairOfCaches(t, "compute-not-joined-after-write.dlru")
	key := keyOwnedBy(a, "key", beta.ID())
	b.Seams().Break(dlru.CheckpointBeforeTally)
	defer b.Seams().Resume(dlru.CheckpointBeforeTally)
	b.Reset(ctx, false)
	assert.True(b.Seams().Wait(ctx, dlru.CheckpointBeforeTally))

	held := newHeldMaker("old")
	first := computeInBackground(ctx, a, key, held.make)
	<-held.entered
	joined := computeInBackground(ctx, a, key, valueMaker("second"))
	assert.True(eventually(2*time.Second, func() bool { return a.Waiters(key) == 1 }))
	err := a.Delete(ctx, key)
	assert.NoError(err)
	value, err := a.LoadOrCompute(ctx, key, valueMaker("new"))
	assert.NoError(err)
	assert.Equal("new", string(value))
	close(held.release)
	assert.Equal(computeResult{"old", nil}, <-first)
	assert.Equal(computeResult{"old", nil}, <-joined)
}

// TestDLRU_ComputeBulkDeletedBeforeSend checks that a computed value is not sent to the owner of its key once a bulk
// delete of the key has completed.
func TestDLRU_ComputeBulkDeletedBeforeSend(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := boundedContext(t)
	a, b, _, beta := pairOfCaches(t, "compute-bulk-deleted-before-send.dlru")
	key := keyOwnedBy(a, "key", beta.ID())
	a.Seams().Break(dlru.CheckpointBeforeSend)
	defer a.Seams().Resume(dlru.CheckpointBeforeSend)
	first := computeInBackground(ctx, a, key, valueMaker("old"))
	assert.True(a.Seams().Wait(ctx, dlru.CheckpointBeforeSend))
	err := b.DeletePrefix(ctx, "key")
	assert.NoError(err)
	a.Seams().Resume(dlru.CheckpointBeforeSend)
	assert.Equal(computeResult{"old", nil}, <-first)
	_, ok, err := a.Load(ctx, key)
	assert.NoError(err)
	assert.False(ok)
}

// lateAnnounceTransport delivers each announce of its replica once more, a while later, as one that was held up is.
type lateAnnounceTransport struct {
	*cutOffTransport
	late sync.WaitGroup
}

func (s *lateAnnounceTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err == nil && u.Query().Get("do") == "announce" {
		s.late.Go(func() {
			time.Sleep(time.Duration(mathrand.IntN(400)) * time.Millisecond)
			lateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			for r := range s.cutOffTransport.Publish(lateCtx, opts...) {
				r.Get()
			}
		})
	}
	return s.cutOffTransport.Publish(ctx, opts...)
}

// TestDLRU_ComputeFollowsDatabaseAfterCutOffs computes keys from a stand-in for a database, while the database changes
// and replicas are cut off, some for long enough to be dropped, and announces are delivered late. The contract does not
// cover what a replica serves while it is cut off, so the loads are checked each time that the replicas have converged,
// before anything is computed again: none may return an earlier value than one that a load returned, or a write stored
// or deleted.
func TestDLRU_ComputeFollowsDatabaseAfterCutOffs(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	const replicas, keys, rounds = 4, 20, 3
	var transports []*lateAnnounceTransport
	var caches []*dlru.Cache
	for range replicas {
		con := startConn(t, ctx, "compute-after-cut-offs.dlru")
		defer con.Shutdown(context.Background())
		transport := &lateAnnounceTransport{cutOffTransport: &cutOffTransport{Connector: con}}
		defer transport.late.Wait()
		cache := newProtocolTestCache(t, transport)
		cache.SetTiming(100*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
		err := cache.SetPingInterval(100 * time.Millisecond)
		assert.NoError(err)
		transports, caches = append(transports, transport), append(caches, cache)
	}
	converge(t, caches...)

	var database, floor [keys]atomic.Int64
	var rowLocks [keys]sync.Mutex
	raiseFloor := func(k int, row int64) {
		for {
			was := floor[k].Load()
			if row <= was || floor[k].CompareAndSwap(was, row) {
				return
			}
		}
	}
	hits := 0
	for round := range rounds {
		var stopped atomic.Bool
		var workers sync.WaitGroup
		for w := range 2 * replicas {
			workers.Go(func() {
				for !stopped.Load() {
					k := mathrand.IntN(keys)
					cache := caches[w%replicas]
					cache.LoadOrCompute(ctx, strconv.Itoa(k), func(ctx context.Context) ([]byte, error) {
						row := database[k].Load()
						time.Sleep(time.Duration(mathrand.IntN(3000)) * time.Microsecond)
						return []byte(strconv.FormatInt(row, 10)), nil
					})
					value, ok, err := cache.Load(ctx, strconv.Itoa(k))
					if err == nil && ok {
						row, _ := strconv.ParseInt(string(value), 10, 64)
						raiseFloor(k, row)
					}
				}
			})
			workers.Go(func() {
				for !stopped.Load() {
					k := mathrand.IntN(keys)
					rowLocks[k].Lock()
					row := database[k].Add(1)
					err := errors.New("not written")
					switch mathrand.IntN(3) {
					case 0:
						err = caches[w%replicas].Delete(ctx, strconv.Itoa(k))
					case 1:
						err = caches[w%replicas].Store(ctx, strconv.Itoa(k), []byte(strconv.FormatInt(row, 10)))
					}
					if err == nil { // The outcome is unknown otherwise
						raiseFloor(k, row)
					}
					rowLocks[k].Unlock()
					time.Sleep(time.Duration(mathrand.IntN(4000)) * time.Microsecond)
				}
			})
		}
		for range 3 {
			transport := transports[mathrand.IntN(replicas)]
			transport.setCutOff(t, true)
			time.Sleep(time.Duration(mathrand.IntN(400)) * time.Millisecond)
			transport.setCutOff(t, false)
			time.Sleep(time.Duration(mathrand.IntN(200)) * time.Millisecond)
		}
		stopped.Store(true)
		workers.Wait()
		for _, transport := range transports {
			transport.late.Wait()
		}
		if !eventually(15*time.Second, func() bool {
			for _, c := range caches {
				c.TriggerDiscover()
				for i, peer := range caches {
					if c.State() != dlru.StateActive || len(c.Members()) != replicas ||
						c.AttemptOf(transports[i].ID()) != peer.Attempt() {
						return false
					}
				}
			}
			return true
		}) {
			t.Fatal("the replicas did not converge")
		}
		for k := range keys {
			for i, c := range caches {
				value, ok, err := c.Load(ctx, strconv.Itoa(k))
				assert.NoError(err)
				if ok {
					hits++
					row, _ := strconv.ParseInt(string(value), 10, 64)
					assert.True(row >= floor[k].Load(), "round %d: key %d at replica %d returned %d after %d", round, k, i, row, floor[k].Load())
				}
			}
		}
	}
	t.Logf("%d of %d loads hit after the replicas converged", hits, rounds*keys*replicas)
}

// unansweredLoadsTransport has the loads that its replica sends go unanswered, while its writes are.
type unansweredLoadsTransport struct {
	*connector.Connector
}

func (s *unansweredLoadsTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err == nil && u.Query().Get("do") == "load" {
		return nil, errors.New("ack timeout", http.StatusNotFound, "[ack_timeout]")
	}
	return s.Connector.Request(ctx, opts...)
}

// TestDLRU_ComputeNotJoinedAfterOwnWrite checks that once a write returns, a caller on the same replica does not join a
// computation that began before that, whether it began before the write was sent or while it was under way, also if the
// owner of the key does not answer loads.
func TestDLRU_ComputeNotJoinedAfterOwnWrite(t *testing.T) {
	t.Parallel()
	for name, duringWrite := range map[string]bool{"before": false, "during": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			ctx := boundedContext(t)
			host := "compute-not-joined-own-write-" + name + ".dlru"
			alpha := startConn(t, ctx, host)
			defer alpha.Shutdown(context.Background())
			a := newProtocolTestCache(t, &unansweredLoadsTransport{Connector: alpha})
			beta := startConn(t, ctx, host)
			defer beta.Shutdown(context.Background())
			b := newProtocolTestCache(t, beta)
			converge(t, a, b)
			key := keyOwnedBy(a, "key", beta.ID())

			held := newHeldMaker("old")
			var first <-chan computeResult
			if !duringWrite {
				first = computeInBackground(ctx, a, key, held.make)
				<-held.entered
			}
			a.Seams().Break(dlru.CheckpointBeforeSend)
			defer a.Seams().Resume(dlru.CheckpointBeforeSend)
			deleted := make(chan error, 1)
			go func() { deleted <- a.Delete(ctx, key) }()
			assert.True(a.Seams().Wait(ctx, dlru.CheckpointBeforeSend))
			if duringWrite {
				first = computeInBackground(ctx, a, key, held.make)
				<-held.entered
			}
			a.Seams().Resume(dlru.CheckpointBeforeSend)
			assert.NoError(<-deleted)

			later := computeInBackground(ctx, a, key, valueMaker("new"))
			select {
			case result := <-later:
				assert.Equal(computeResult{"new", nil}, result)
			case <-time.After(2 * time.Second):
				t.Error("the later caller waits for the earlier computation")
			}
			close(held.release)
			assert.Equal(computeResult{"old", nil}, <-first)
		})
	}
}
