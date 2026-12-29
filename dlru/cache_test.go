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
	"bytes"
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// eventually polls cond until it returns true or the deadline elapses.
func eventually(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDLRU_StoreLoad(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("storeload.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)
	defer alphaCache.Close(ctx)

	beta := connector.New("storeload.cache.dlru")
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	betaCache, err := dlru.NewCache(ctx, beta, "test")
	assert.NoError(err)
	defer betaCache.Close(ctx)

	// Both replicas should agree on the two-member set before routing.
	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	converged := eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	})
	assert.True(converged)

	// Store a spread of keys via alpha. HRW routes each to its owner, which may be alpha or beta.
	keys := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	for _, k := range keys {
		err = alphaCache.Store(ctx, k, []byte("v-"+k))
		assert.NoError(err)
	}

	// Each key is held by exactly one replica (single copy), and loadable from either.
	for _, k := range keys {
		_, okA := alphaCache.LocalCache().Load(k)
		_, okB := betaCache.LocalCache().Load(k)
		assert.True(okA != okB) // exactly one owner holds it

		valA, foundA, err := alphaCache.Load(ctx, k)
		assert.NoError(err)
		assert.True(foundA)
		assert.Equal("v-"+k, string(valA))

		valB, foundB, err := betaCache.Load(ctx, k)
		assert.NoError(err)
		assert.True(foundB)
		assert.Equal("v-"+k, string(valB))
	}

	// The total element count across both replicas equals the number of distinct keys.
	total := alphaCache.LocalCache().Len() + betaCache.LocalCache().Len()
	assert.Equal(len(keys), total)

	// A missing key is a clean miss from either replica.
	_, found, err := betaCache.Load(ctx, "missing")
	assert.NoError(err)
	assert.False(found)
}

// TestDLRU_TypedValueRoundTrip checks that a struct stored on one replica and loaded on another keeps an integer past
// 2^53 and a duration at its maximum, whichever replica owns the key.
func TestDLRU_TypedValueRoundTrip(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("typedvalue.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)
	defer alphaCache.Close(ctx)

	beta := connector.New("typedvalue.cache.dlru")
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	betaCache, err := dlru.NewCache(ctx, beta, "test")
	assert.NoError(err)
	defer betaCache.Close(ctx)

	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	assert.True(eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	}))

	type Value struct {
		ID   int64         `json:"id"`
		Wait time.Duration `json:"wait"`
	}
	sent := Value{ID: 856049323422744577, Wait: math.MaxInt64}
	for _, key := range []string{"a", "b", "c", "d"} {
		err = alphaCache.Set(ctx, key, sent)
		assert.NoError(err)
		var received Value
		found, err := betaCache.Get(ctx, key, &received)
		if assert.NoError(err) && assert.True(found) {
			assert.Equal(sent, received)
		}
	}
}

func TestDLRU_Delete(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("del.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)
	defer alphaCache.Close(ctx)

	assert.NoError(alphaCache.Store(ctx, "singleton", []byte("V1")))
	assert.NoError(alphaCache.Delete(ctx, "singleton"))
	assert.False(alphaCache.LocalCache().Exists("singleton"))

	beta := connector.New("del.cache.dlru")
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	betaCache, err := dlru.NewCache(ctx, beta, "test")
	assert.NoError(err)
	defer betaCache.Close(ctx)

	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	converged := eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	})
	assert.True(converged)

	var keys []string
	for i := 0; i < 10; i++ {
		keys = append(keys, "key"+strconv.Itoa(i))
	}
	for _, k := range keys {
		err = alphaCache.Store(ctx, k, []byte("v-"+k))
		assert.NoError(err)
	}
	total := alphaCache.LocalCache().Len() + betaCache.LocalCache().Len()
	assert.Equal(len(keys), total)

	// Deleting each key removes it from its owner, and it loads as a miss from either replica.
	for _, k := range keys {
		err = alphaCache.Delete(ctx, k)
		assert.NoError(err)
	}
	remaining := alphaCache.LocalCache().Len() + betaCache.LocalCache().Len()
	assert.Equal(0, remaining)
	for _, k := range keys {
		_, found, err := betaCache.Load(ctx, k)
		assert.NoError(err)
		assert.False(found)
	}
}

func TestDLRU_Clear(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("clear.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)
	defer alphaCache.Close(ctx)

	beta := connector.New("clear.cache.dlru")
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	betaCache, err := dlru.NewCache(ctx, beta, "test")
	assert.NoError(err)
	defer betaCache.Close(ctx)

	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	converged := eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	})
	assert.True(converged)

	var keys []string
	for i := 0; i < 10; i++ {
		keys = append(keys, "key"+strconv.Itoa(i))
	}
	for _, k := range keys {
		err = alphaCache.Store(ctx, k, []byte("v-"+k))
		assert.NoError(err)
	}
	total := alphaCache.LocalCache().Len() + betaCache.LocalCache().Len()
	assert.Equal(len(keys), total)

	// Clear empties every replica's local cache.
	err = alphaCache.Clear(ctx)
	assert.NoError(err)
	cleared := eventually(2*time.Second, func() bool {
		return alphaCache.LocalCache().Len() == 0 && betaCache.LocalCache().Len() == 0
	})
	assert.True(cleared)
}

func TestDLRU_DeletePredicate(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("delpred.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)
	defer alphaCache.Close(ctx)

	beta := connector.New("delpred.cache.dlru")
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	betaCache, err := dlru.NewCache(ctx, beta, "test")
	assert.NoError(err)
	defer betaCache.Close(ctx)

	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	converged := eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	})
	assert.True(converged)

	// A mix of keys, spread across both owners by HRW.
	var userKeys, orderKeys []string
	for i := 0; i < 8; i++ {
		userKeys = append(userKeys, "user:"+strconv.Itoa(i))
		orderKeys = append(orderKeys, "order:"+strconv.Itoa(i))
	}
	for _, k := range append(append([]string{}, userKeys...), orderKeys...) {
		err = alphaCache.Store(ctx, k, []byte("v"))
		assert.NoError(err)
	}
	total := alphaCache.LocalCache().Len() + betaCache.LocalCache().Len()
	assert.Equal(len(userKeys)+len(orderKeys), total)

	// DeletePrefix removes the user:* family from every replica; order:* survives.
	err = alphaCache.DeletePrefix(ctx, "user:")
	assert.NoError(err)
	afterPrefix := eventually(2*time.Second, func() bool {
		return alphaCache.LocalCache().Len()+betaCache.LocalCache().Len() == len(orderKeys)
	})
	assert.True(afterPrefix)
	for _, k := range userKeys {
		_, found, err := betaCache.Load(ctx, k)
		assert.NoError(err)
		assert.False(found)
	}

	// DeleteContains removes what is left; a substring shared by all order keys clears them.
	err = alphaCache.DeleteContains(ctx, "order")
	assert.NoError(err)
	afterContains := eventually(2*time.Second, func() bool {
		return alphaCache.LocalCache().Len()+betaCache.LocalCache().Len() == 0
	})
	assert.True(afterContains)
}

func TestDLRU_Accessors(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("accessors.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)
	defer alphaCache.Close(ctx)

	beta := connector.New("accessors.cache.dlru")
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	betaCache, err := dlru.NewCache(ctx, beta, "test")
	assert.NoError(err)
	defer betaCache.Close(ctx)

	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	converged := eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	})
	assert.True(converged)

	// Set/Get round-trip a JSON-marshaled value across the owner boundary.
	type point struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
	for i, k := range []string{"p1", "p2", "p3", "p4", "p5", "p6"} {
		err = alphaCache.Set(ctx, k, point{X: i, Y: i * 2})
		assert.NoError(err)
	}
	var got point
	found, err := betaCache.Get(ctx, "p3", &got)
	assert.NoError(err)
	assert.True(found)
	assert.Equal(point{X: 2, Y: 4}, got)

	// A missing key is a clean not-found.
	found, err = betaCache.Get(ctx, "absent", &got)
	assert.NoError(err)
	assert.False(found)

	// Weight and Len aggregate the disjoint per-replica shards into the cluster totals.
	n, err := alphaCache.Len(ctx)
	assert.NoError(err)
	assert.Equal(6, n)
	localTotal := alphaCache.LocalCache().Len() + betaCache.LocalCache().Len()
	assert.Equal(6, localTotal)

	wt, err := alphaCache.Weight(ctx)
	assert.NoError(err)
	assert.True(wt > 0)
	assert.Equal(alphaCache.LocalCache().Weight()+betaCache.LocalCache().Weight(), wt)

	// Hits and Misses accumulate across the accessors used above. A hit and a miss are guaranteed.
	assert.True(alphaCache.Hits() > 0 || betaCache.Hits() > 0)
	assert.True(betaCache.Misses() > 0)
}

func TestDLRU_WeightCountsKeys(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := connector.New("weight.counts.keys.cache.dlru")
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)
	c, err := dlru.NewCache(ctx, con, "test")
	if !assert.NoError(err) {
		return
	}
	defer c.Close(ctx)

	err = c.Store(ctx, "key", []byte("value"))
	assert.NoError(err)
	overhead := c.LocalCache().Weight() - len("key") - len("value")
	assert.True(overhead >= 100 && overhead <= 200, "overhead of %d bytes", overhead)
	err = c.Store(ctx, "longer key", []byte("longer value"))
	assert.NoError(err)
	assert.Equal(len("key")+len("value")+len("longer key")+len("longer value")+2*overhead, c.LocalCache().Weight())
}

// TestDLRU_WeightMatchesMemory checks that the elements of a shard take about as much memory as they count for, whether
// they are stored by the replica itself or by a peer. It does not run in parallel, so as to measure only itself.
func TestDLRU_WeightMatchesMemory(t *testing.T) {
	assert := testarossa.For(t)
	ctx := t.Context()
	heap := func() int {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int(stats.HeapAlloc)
	}
	a, b, _, _ := pairOfCaches(t, "weight-matches-memory.dlru")
	before := heap()
	for i := range 20000 {
		err := a.Store(ctx, "key"+strconv.Itoa(i), []byte("12345678"))
		if !assert.NoError(err) {
			return
		}
	}
	grown := heap() - before
	weight := a.LocalCache().Weight() + b.LocalCache().Weight()
	assert.Equal(20000, a.LocalCache().Len()+b.LocalCache().Len())
	assert.True(grown < 2*weight, "heap grew by %d bytes for a weight of %d", grown, weight)
	assert.True(grown > weight/2, "heap grew by %d bytes for a weight of %d", grown, weight)
	runtime.KeepAlive(a)
	runtime.KeepAlive(b)
}

func TestDLRU_LoadOrCompute(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("loadorcompute.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)
	defer alphaCache.Close(ctx)

	// First call computes and stores; a second call hits the cache without recomputing.
	calls := 0
	maker := func(ctx context.Context) ([]byte, error) {
		calls++
		return []byte("computed"), nil
	}
	v, err := alphaCache.LoadOrCompute(ctx, "k", maker)
	assert.NoError(err)
	assert.Equal("computed", string(v))
	assert.Equal(1, calls)

	v, err = alphaCache.LoadOrCompute(ctx, "k", maker)
	assert.NoError(err)
	assert.Equal("computed", string(v))
	assert.Equal(1, calls)

	// A maker error is not cached and propagates to the caller.
	boom := errors.New("boom")
	_, err = alphaCache.LoadOrCompute(ctx, "err", func(ctx context.Context) ([]byte, error) {
		return nil, boom
	})
	assert.Error(err)

	// GetOrCompute marshals the typed value and round-trips it.
	type box struct {
		N int `json:"n"`
	}
	var out box
	err = alphaCache.GetOrCompute(ctx, "box", &out, func(ctx context.Context) (any, error) {
		return box{N: 42}, nil
	})
	assert.NoError(err)
	assert.Equal(42, out.N)
}

func TestDLRU_Options(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("options.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)
	defer alphaCache.Close(ctx)

	beta := connector.New("options.cache.dlru")
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	betaCache, err := dlru.NewCache(ctx, beta, "test")
	assert.NoError(err)
	defer betaCache.Close(ctx)

	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	converged := eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	})
	assert.True(converged)

	// Find a key owned by beta so the option travels over the wire, not just the local path.
	remoteKey := ""
	for i := 0; i < 100; i++ {
		k := "remote-" + strconv.Itoa(i)
		if alphaCache.OwnerOf(k) == beta.ID() {
			remoteKey = k
			break
		}
	}
	assert.NotEqual("", remoteKey)

	// Compress: the stored bytes at the owner are not the plaintext, but Load decompresses back to it.
	payload := []byte(strings.Repeat("compress me ", 64))
	err = alphaCache.Store(ctx, remoteKey, payload, dlru.Compress(true))
	assert.NoError(err)
	stored, ok := betaCache.LocalCache().Load(remoteKey)
	assert.True(ok)
	assert.NotEqual(string(payload), string(stored))
	got, ok, err := alphaCache.Load(ctx, remoteKey)
	assert.NoError(err)
	assert.True(ok)
	assert.Equal(string(payload), string(got))

	// MaxAge: a tiny max-age on load discards a value stored before the window, yielding a miss
	// even though the owner still holds it.
	ageKey := ""
	for i := 0; i < 100; i++ {
		k := "age-" + strconv.Itoa(i)
		if alphaCache.OwnerOf(k) == beta.ID() {
			ageKey = k
			break
		}
	}
	assert.NotEqual("", ageKey)
	err = alphaCache.Store(ctx, ageKey, []byte("v"))
	assert.NoError(err)
	slept := alpha.Sleep(ctx, 10*time.Millisecond)
	assert.NoError(slept)
	_, ok, err = alphaCache.Load(ctx, ageKey, dlru.MaxAge(time.Millisecond))
	assert.NoError(err)
	assert.False(ok)

	// Has and Peek observe presence without requiring the value to be bumped.
	err = alphaCache.Set(ctx, "present", "yes")
	assert.NoError(err)
	has, err := betaCache.Has(ctx, "present")
	assert.NoError(err)
	assert.True(has)
	has, err = betaCache.Has(ctx, "absent")
	assert.NoError(err)
	assert.False(has)
	var peeked string
	found, err := betaCache.Peek(ctx, "present", &peeked)
	assert.NoError(err)
	assert.True(found)
	assert.Equal("yes", peeked)
}

// startConn boots a connector for the given host, failing the test on error.
func startConn(t testing.TB, ctx context.Context, host string) *connector.Connector {
	con := connector.New(host)
	err := con.Startup(ctx)
	if err != nil {
		t.Fatalf("startup %s: %v", host, err)
	}
	return con
}

// newCache builds a Cache on the connector under a fixed name, with short intervals suited to tests.
func newCache(t testing.TB, ctx context.Context, con *connector.Connector) *dlru.Cache {
	c, err := dlru.NewCache(ctx, con, "testcache")
	if err != nil {
		t.Fatalf("newcache: %v", err)
	}
	err = c.SetPingInterval(250 * time.Millisecond)
	if err != nil {
		t.Fatalf("setpinginterval: %v", err)
	}
	c.SetTiming(200*time.Millisecond, 200*time.Millisecond, 300*time.Millisecond)
	return c
}

// converge waits until every cache sees the full membership set.
func converge(t testing.TB, caches ...*dlru.Cache) {
	ok := eventually(3*time.Second, func() bool {
		for _, c := range caches {
			if len(c.Members()) != len(caches) {
				return false
			}
		}
		return true
	})
	if !ok {
		t.Fatalf("caches did not converge to %d members", len(caches))
	}
}

// keyOwnedBy returns a key whose HRW owner is the given peer ID.
func keyOwnedBy(c *dlru.Cache, prefix, owner string) string {
	for i := 0; ; i++ {
		k := prefix + strconv.Itoa(i)
		if c.OwnerOf(k) == owner {
			return k
		}
	}
}

// TestDLRU_RandomActions drives a random sequence of store/load/delete across three replicas and
// checks every load against a reference model. Ported from TestDLRU_RandomActions, extended to actually
// exercise delete (the original's delete branch was unreachable), and to route through Cache's single
// owner rather than the write-local model.
func TestDLRU_RandomActions(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	host := "random.actions.cache.dlru"
	alpha := startConn(t, ctx, host)
	defer alpha.Shutdown(ctx)
	beta := startConn(t, ctx, host)
	defer beta.Shutdown(ctx)
	gamma := startConn(t, ctx, host)
	defer gamma.Shutdown(ctx)

	alphaCache := newCache(t, ctx, alpha)
	defer alphaCache.Close(ctx)
	betaCache := newCache(t, ctx, beta)
	defer betaCache.Close(ctx)
	gammaCache := newCache(t, ctx, gamma)
	defer gammaCache.Close(ctx)
	converge(t, alphaCache, betaCache, gammaCache)

	caches := []*dlru.Cache{alphaCache, betaCache, gammaCache}
	state := map[string][]byte{}
	for range 5000 {
		cache := caches[rand.IntN(len(caches))]
		key := strconv.Itoa(rand.IntN(20))
		switch rand.IntN(4) {
		case 0, 1: // Load
			bump := rand.IntN(2) == 1
			val1, ok1, err := cache.Load(ctx, key, dlru.Bump(bump))
			assert.NoError(err)
			val2, ok2 := state[key]
			assert.Equal(ok2, ok1)
			assert.Equal(val2, val1)

		case 2: // Store
			val := []byte(utils.RandomIdentifier(15))
			err := cache.Store(ctx, key, val)
			assert.NoError(err)
			state[key] = val

		case 3: // Delete
			err := cache.Delete(ctx, key)
			assert.NoError(err)
			delete(state, key)
		}
	}
}

// TestDLRU_InvalidRequests ports TestDLRU_InvalidRequests.
func TestDLRU_InvalidRequests(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	con := startConn(t, ctx, "invalid.requests.cache.dlru")
	defer con.Shutdown(ctx)
	cache := newCache(t, ctx, con)
	defer cache.Close(ctx)

	_, _, err := cache.Load(ctx, "")
	assert.Equal("missing key", err.Error())
	err = cache.Store(ctx, "", nil)
	assert.Equal("missing key", err.Error())
	err = cache.Delete(ctx, "")
	assert.Equal("missing key", err.Error())

	// An unknown action is answered with 501 rather than an error, on both subscriptions
	u := fmt.Sprintf("https://%s.invalid.requests.cache.dlru:127/dcache/testcache/one?do=unknown", con.ID())
	res, err := con.Request(ctx, pub.Method("PUT"), pub.URL(u))
	if assert.NoError(err) {
		assert.Equal(http.StatusNotImplemented, res.StatusCode)
	}
	responses := 0
	u = "https://invalid.requests.cache.dlru:127/dcache/testcache/all?do=unknown"
	for r := range con.Publish(ctx, pub.Method("DELETE"), pub.URL(u)) {
		res, err := r.Get()
		if assert.NoError(err) {
			assert.Equal(http.StatusNotImplemented, res.StatusCode)
		}
		responses++
	}
	assert.Equal(1, responses)

	// A message of a later protocol version is answered with 501 and not acted on
	err = cache.Store(ctx, "later", []byte("kept"))
	assert.NoError(err)
	u = fmt.Sprintf("https://%s.invalid.requests.cache.dlru:127/dcache/testcache/one?do=delete&key=later&ver=999", con.ID())
	res, err = con.Request(ctx, pub.Method("DELETE"), pub.URL(u))
	if assert.NoError(err) {
		assert.Equal(http.StatusNotImplemented, res.StatusCode)
	}
	value, ok, err := cache.Load(ctx, "later")
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("kept", string(value))

	// A name is a letter followed by letters or digits, and the subscription names are derived from it
	_, err = dlru.NewCache(ctx, con, "123")
	assert.Error(err)
	_, err = dlru.NewCache(ctx, con, "my-cache")
	assert.Error(err)
	valid, err := dlru.NewCache(ctx, con, "myCache")
	assert.NoError(err)
	found := 0
	for _, s := range con.Subscriptions() {
		if s.Name == "DcacheMyCacheAll" || s.Name == "DcacheMyCacheOne" {
			found++
		}
	}
	assert.Equal(2, found)
	err = valid.Close(ctx)
	assert.NoError(err)
}

// TestDLRU_OptionGetters ports TestDLRU_Options (the max-age/max-memory getters).
func TestDLRU_OptionGetters(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	con := startConn(t, ctx, "options.getters.cache.dlru")
	defer con.Shutdown(ctx)
	cache := newCache(t, ctx, con)
	defer cache.Close(ctx)

	err := cache.SetMaxAge(5 * time.Hour)
	assert.NoError(err)
	err = cache.SetMaxMemoryMB(8)
	assert.NoError(err)
	assert.Equal(5*time.Hour, cache.MaxAge())
	assert.Equal(8*1024*1024, cache.MaxMemory())
}

// TestDLRU_ComputeStampede ports the stampede-focused subtests of TestDLRU_LoadOrCompute and
// TestDLRU_GetOrCompute that the basic Cache compute test does not cover.
func TestDLRU_ComputeStampede(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	con := startConn(t, ctx, "compute.stampede.cache.dlru")
	defer con.Shutdown(ctx)
	cache := newCache(t, ctx, con)
	defer cache.Close(ctx)

	t.Run("concurrent_callers_share_one_maker", func(t *testing.T) {
		assert := testarossa.For(t)
		const goroutines = 100
		var calls atomic.Int64
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(goroutines)
		results := make([][]byte, goroutines)
		errs := make([]error, goroutines)
		for i := range goroutines {
			go func() {
				defer wg.Done()
				<-release
				results[i], errs[i] = cache.LoadOrCompute(ctx, "stampede-key", func(ctx context.Context) ([]byte, error) {
					calls.Add(1)
					time.Sleep(50 * time.Millisecond) // widen the window for others to join
					return []byte("once"), nil
				})
			}()
		}
		close(release)
		wg.Wait()
		assert.Equal(int64(1), calls.Load())
		for i := range goroutines {
			assert.NoError(errs[i])
			assert.Equal([]byte("once"), results[i])
		}
	})

	t.Run("validates_inputs", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := cache.LoadOrCompute(ctx, "", func(ctx context.Context) ([]byte, error) {
			return nil, nil
		})
		assert.Error(err)
		_, err = cache.LoadOrCompute(ctx, "key", nil)
		assert.Error(err)
	})

	t.Run("forwards_store_options", func(t *testing.T) {
		assert := testarossa.For(t)
		payload := []byte(utils.RandomIdentifier(4 << 10)) // 4KiB
		value, err := cache.LoadOrCompute(ctx, "compressed-key", func(ctx context.Context) ([]byte, error) {
			return payload, nil
		}, dlru.Compress(true))
		assert.NoError(err)
		assert.Equal(payload, value)

		got, ok, err := cache.Load(ctx, "compressed-key")
		assert.NoError(err)
		assert.True(ok)
		assert.Equal(payload, got)
	})
}

// TestDLRU_ComputeFillCopies checks that callers sharing one fill each get their own bytes, and that the bytes of
// a string returned by a maker never reach a caller as a view of the string's memory.
func TestDLRU_ComputeFillCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	con := startConn(t, ctx, "compute.copies.cache.dlru")
	defer con.Shutdown(ctx)
	cache := newCache(t, ctx, con)
	defer cache.Close(ctx)

	t.Run("shared_fill", func(t *testing.T) {
		assert := testarossa.For(t)
		const goroutines = 32
		var calls atomic.Int64
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(goroutines)
		results := make([][]byte, goroutines)
		for i := range goroutines {
			go func() {
				defer wg.Done()
				<-release
				value, err := cache.LoadOrCompute(ctx, "shared-fill", func(ctx context.Context) ([]byte, error) {
					calls.Add(1)
					time.Sleep(50 * time.Millisecond) // Widen the window for others to join
					return []byte("fill"), nil
				})
				if assert.NoError(err) && assert.Len(value, 4) {
					value[0] = byte(i)
					results[i] = value
				}
			}()
		}
		close(release)
		wg.Wait()
		assert.Equal(int64(1), calls.Load())
		for i := range goroutines {
			assert.Equal([]byte{byte(i), 'i', 'l', 'l'}, results[i])
		}
		cached, ok, err := cache.Load(ctx, "shared-fill")
		assert.NoError(err)
		assert.True(ok)
		assert.Equal([]byte("fill"), cached)
	})

	t.Run("typed_and_byte_consumers", func(t *testing.T) {
		assert := testarossa.For(t)
		fill := strings.Repeat("typed", 4)
		const goroutines = 30
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(goroutines)
		byteResults := make([][]byte, goroutines)
		stringResults := make([]string, goroutines)
		for i := range goroutines {
			go func() {
				defer wg.Done()
				<-release
				typedMaker := func(ctx context.Context) (any, error) {
					time.Sleep(50 * time.Millisecond) // Widen the window for others to join
					return fill, nil
				}
				var value []byte
				var err error
				switch i % 3 {
				case 0:
					value, err = cache.LoadOrCompute(ctx, "typed-fill", func(ctx context.Context) ([]byte, error) {
						time.Sleep(50 * time.Millisecond) // Widen the window for others to join
						return []byte(fill), nil
					})
				case 1:
					err = cache.GetOrCompute(ctx, "typed-fill", &value, typedMaker)
				case 2:
					err = cache.GetOrCompute(ctx, "typed-fill", &stringResults[i], typedMaker)
					assert.NoError(err)
					return
				}
				if assert.NoError(err) && assert.Len(value, len(fill)) {
					assert.True(unsafe.SliceData(value) != unsafe.StringData(fill))
					value[0] = byte(i)
					byteResults[i] = value
				}
			}()
		}
		close(release)
		wg.Wait()
		for i := range goroutines {
			if i%3 == 2 {
				assert.Equal(fill, stringResults[i])
			} else {
				assert.Equal(append([]byte{byte(i)}, fill[1:]...), byteResults[i])
			}
		}
		var cached string
		ok, err := cache.Get(ctx, "typed-fill", &cached)
		assert.NoError(err)
		assert.True(ok)
		assert.Equal(fill, cached)
	})

	t.Run("string_maker_to_bytes", func(t *testing.T) {
		assert := testarossa.For(t)
		fill := strings.Repeat("solo", 4)
		var value []byte
		err := cache.GetOrCompute(ctx, "solo-fill", &value, func(ctx context.Context) (any, error) {
			return fill, nil
		})
		assert.NoError(err)
		assert.Equal([]byte(fill), value)
		assert.True(unsafe.SliceData(value) != unsafe.StringData(fill))
	})
}

// TestDLRU_Soak sustains concurrent store/load/delete traffic against a stable core of replicas
// while a churner replica joins and leaves continuously. Run under -race, it stresses the membership,
// generation-gate, offload, and 404-rediscover paths for data races and deadlocks, and checks that
// goroutines do not grow unbounded after the churn stops. It is not a correctness oracle - the reference
// model check lives in FuzzDLRU_, which runs against a quiescent cluster.
func TestDLRU_Soak(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping soak test in -short mode")
	}
	ctx := context.Background()
	host := "soak.cache.dlru"

	// Stable core of two replicas.
	coreCons := make([]*connector.Connector, 0, 2)
	coreCaches := make([]*dlru.Cache, 0, 2)
	for range 2 {
		con := startConn(t, ctx, host)
		coreCons = append(coreCons, con)
		coreCaches = append(coreCaches, newCache(t, ctx, con))
	}
	defer func() {
		for _, c := range coreCaches {
			c.Close(ctx)
		}
		for _, con := range coreCons {
			con.Shutdown(ctx)
		}
	}()
	converge(t, coreCaches...)

	runtime.GC()
	baseline := runtime.NumGoroutine()

	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var failOnce sync.Once
	var failed atomic.Bool
	fail := func(where string, err error) {
		failOnce.Do(func() {
			t.Errorf("soak %s failed: %v", where, err)
			failed.Store(true)
		})
	}
	stop := func() bool { return runCtx.Err() != nil || failed.Load() }

	var wg sync.WaitGroup

	// Operation workers.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop() {
				cache := coreCaches[rand.IntN(len(coreCaches))]
				key := fmt.Sprintf("k%d", rand.IntN(128))
				switch op := rand.IntN(10); {
				case op < 4:
					err := cache.Store(ctx, key, []byte(utils.RandomIdentifier(16)))
					if err != nil {
						fail("store", err)
						return
					}
				case op < 7:
					_, _, err := cache.Load(ctx, key)
					if err != nil {
						fail("load", err)
						return
					}
				case op < 9:
					err := cache.Delete(ctx, key)
					if err != nil {
						fail("delete", err)
						return
					}
				default:
					err := cache.Set(ctx, key, "v")
					if err != nil {
						fail("set", err)
						return
					}
				}
			}
		}()
	}

	// Churn worker: bring a third replica in and out, forcing membership and generation changes plus
	// offload on every departure.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop() {
			con := connector.New(host)
			err := con.Startup(ctx)
			if err != nil {
				fail("churn startup", err)
				return
			}
			churner := newCache(t, ctx, con)
			time.Sleep(150 * time.Millisecond)
			err = churner.Close(ctx)
			if err != nil {
				fail("churn close", err)
				con.Shutdown(ctx)
				return
			}
			err = con.Shutdown(ctx)
			if err != nil {
				fail("churn shutdown", err)
				return
			}
		}
	}()

	wg.Wait()

	// Let the core settle back to two members and any offload goroutines drain, then check the cluster is
	// still functional and goroutines have not leaked.
	converge(t, coreCaches...)
	err := coreCaches[0].Store(ctx, "final", []byte("ok"))
	if err != nil {
		t.Fatalf("post-soak store: %v", err)
	}
	val, ok, err := coreCaches[1].Load(ctx, "final")
	if err != nil {
		t.Fatalf("post-soak load: %v", err)
	}
	if !ok || string(val) != "ok" {
		t.Fatalf("post-soak load: ok=%v val=%q", ok, val)
	}

	time.Sleep(500 * time.Millisecond)
	runtime.GC()
	final := runtime.NumGoroutine()
	t.Logf("goroutines: baseline=%d final=%d", baseline, final)
	// Generous bound: the churner is fully closed, so goroutines should return near the baseline. A gross
	// leak (undrained offload responses, leaked ping loops) would blow well past this.
	if final > baseline+40 {
		t.Errorf("goroutine growth suggests a leak: baseline=%d final=%d", baseline, final)
	}
}

// Shared cluster for the fuzz target, built once and reused across inputs.
var (
	fuzzOnce  sync.Once
	fuzzMu    sync.Mutex
	fuzzAlpha *dlru.Cache
	fuzzBeta  *dlru.Cache
	fuzzCtx   = context.Background()
)

// FuzzDLRU_ drives randomized operation sequences over a small key space against a stable two-replica
// cluster, checking the full key space against a reference model after every operation. Because the cluster
// is quiescent (no membership churn), Cache's single-owner routing is immediately consistent, so the model
// is exact: it also asserts the single-copy invariant (each present key is held by exactly one replica).
func FuzzDLRU_(f *testing.F) {
	f.Add([]byte{0, 0, 5})
	f.Add([]byte{0, 0, 1, 1, 3, 2, 2, 1, 7})
	f.Add([]byte{0, 0, 9, 0, 3, 9, 5, 0, 0, 6, 1, 0})
	f.Add([]byte{4, 0, 0, 0, 1, 1, 2, 2, 2})

	keys := []string{"a0", "a1", "a2", "b0", "b1", "b2", "c0", "c1", "c2"}
	prefixes := []string{"a", "b", "c"}
	digits := []string{"0", "1", "2"}

	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzMu.Lock()
		defer fuzzMu.Unlock()

		fuzzOnce.Do(func() {
			host := "fuzz.cache.dlru"
			a := connector.New(host)
			err := a.Startup(fuzzCtx)
			if err != nil {
				t.Fatalf("fuzz alpha startup: %v", err)
			}
			b := connector.New(host)
			err = b.Startup(fuzzCtx)
			if err != nil {
				t.Fatalf("fuzz beta startup: %v", err)
			}
			fuzzAlpha = newCache(t, fuzzCtx, a)
			fuzzBeta = newCache(t, fuzzCtx, b)
			converge(t, fuzzAlpha, fuzzBeta)
		})

		// Isolate each input.
		err := fuzzAlpha.Clear(fuzzCtx)
		if err != nil {
			t.Fatalf("clear: %v", err)
		}
		model := map[string][]byte{}

		i := 0
		for i+1 < len(data) {
			op, sel := data[i], data[i+1]
			i += 2
			var vb byte
			if i < len(data) {
				vb = data[i]
				i++
			}
			key := keys[int(sel)%len(keys)]
			val := bytes.Repeat([]byte{vb}, 1+int(vb)%8)
			cache := fuzzAlpha
			if sel&1 == 1 {
				cache = fuzzBeta
			}

			switch op % 7 {
			case 0: // store
				err = cache.Store(fuzzCtx, key, val)
				model[key] = val
			case 1: // store compressed
				err = cache.Store(fuzzCtx, key, val, dlru.Compress(true))
				model[key] = val
			case 2: // typed set
				err = cache.Set(fuzzCtx, key, string(val))
				model[key] = val
			case 3: // delete
				err = cache.Delete(fuzzCtx, key)
				delete(model, key)
			case 4: // clear
				err = cache.Clear(fuzzCtx)
				model = map[string][]byte{}
			case 5: // delete prefix
				p := prefixes[int(sel)%len(prefixes)]
				err = cache.DeletePrefix(fuzzCtx, p)
				for k := range model {
					if strings.HasPrefix(k, p) {
						delete(model, k)
					}
				}
			case 6: // delete contains
				d := digits[int(vb)%len(digits)]
				err = cache.DeleteContains(fuzzCtx, d)
				for k := range model {
					if strings.Contains(k, d) {
						delete(model, k)
					}
				}
			}
			if err != nil {
				t.Fatalf("op %d on key %s: %v", op%7, key, err)
			}

			// Verify the full key space from both replicas against the model, plus single-copy placement.
			for _, k := range keys {
				want, present := model[k]
				for _, cc := range []*dlru.Cache{fuzzAlpha, fuzzBeta} {
					got, ok, err := cc.Load(fuzzCtx, k)
					if err != nil {
						t.Fatalf("load %s: %v", k, err)
					}
					if ok != present {
						t.Fatalf("key %s presence: got %v want %v", k, ok, present)
					}
					if present && !bytes.Equal(got, want) {
						t.Fatalf("key %s value: got %q want %q", k, got, want)
					}
				}
				copies := 0
				if _, ok := fuzzAlpha.LocalCache().Load(k); ok {
					copies++
				}
				if _, ok := fuzzBeta.LocalCache().Load(k); ok {
					copies++
				}
				exp := 0
				if present {
					exp = 1
				}
				if copies != exp {
					t.Fatalf("key %s copies: got %d want %d", k, copies, exp)
				}
			}
		}
	})
}

// BenchmarkDLRU_StoreLocal stores a key this replica owns (no round trip).
func BenchmarkDLRU_StoreLocal(b *testing.B) {
	assert := testarossa.For(b)
	ctx := context.Background()
	alpha := startConn(b, ctx, "bench.store.cache.dlru")
	defer alpha.Shutdown(ctx)
	beta := startConn(b, ctx, "bench.store.cache.dlru")
	defer beta.Shutdown(ctx)
	alphaCache := newCache(b, ctx, alpha)
	defer alphaCache.Close(ctx)
	betaCache := newCache(b, ctx, beta)
	defer betaCache.Close(ctx)
	converge(b, alphaCache, betaCache)

	key := keyOwnedBy(alphaCache, "local-", alpha.ID())
	b.ResetTimer()
	for b.Loop() {
		err := alphaCache.Store(ctx, key, []byte("Bar"))
		assert.NoError(err)
	}
	b.StopTimer()
}

// BenchmarkDLRU_StoreRemote stores a key owned by the peer (one unicast round trip).
func BenchmarkDLRU_StoreRemote(b *testing.B) {
	assert := testarossa.For(b)
	ctx := context.Background()
	alpha := startConn(b, ctx, "bench.store.cache.dlru")
	defer alpha.Shutdown(ctx)
	beta := startConn(b, ctx, "bench.store.cache.dlru")
	defer beta.Shutdown(ctx)
	alphaCache := newCache(b, ctx, alpha)
	defer alphaCache.Close(ctx)
	betaCache := newCache(b, ctx, beta)
	defer betaCache.Close(ctx)
	converge(b, alphaCache, betaCache)

	key := keyOwnedBy(alphaCache, "remote-", beta.ID())
	b.ResetTimer()
	for b.Loop() {
		err := alphaCache.Store(ctx, key, []byte("Bar"))
		assert.NoError(err)
	}
	b.StopTimer()
}

// BenchmarkDLRU_LoadLocal loads a key this replica owns (served from local memory).
func BenchmarkDLRU_LoadLocal(b *testing.B) {
	assert := testarossa.For(b)
	ctx := context.Background()
	alpha := startConn(b, ctx, "bench.load.cache.dlru")
	defer alpha.Shutdown(ctx)
	beta := startConn(b, ctx, "bench.load.cache.dlru")
	defer beta.Shutdown(ctx)
	alphaCache := newCache(b, ctx, alpha)
	defer alphaCache.Close(ctx)
	betaCache := newCache(b, ctx, beta)
	defer betaCache.Close(ctx)
	converge(b, alphaCache, betaCache)

	key := keyOwnedBy(alphaCache, "local-", alpha.ID())
	err := alphaCache.Store(ctx, key, []byte("Bar"))
	assert.NoError(err)
	b.ResetTimer()
	for b.Loop() {
		_, ok, err := alphaCache.Load(ctx, key)
		assert.NoError(err)
		assert.True(ok)
	}
	b.StopTimer()
}

// BenchmarkDLRU_LoadRemote loads a key owned by the peer (one unicast round trip).
func BenchmarkDLRU_LoadRemote(b *testing.B) {
	assert := testarossa.For(b)
	ctx := context.Background()
	alpha := startConn(b, ctx, "bench.load.cache.dlru")
	defer alpha.Shutdown(ctx)
	beta := startConn(b, ctx, "bench.load.cache.dlru")
	defer beta.Shutdown(ctx)
	alphaCache := newCache(b, ctx, alpha)
	defer alphaCache.Close(ctx)
	betaCache := newCache(b, ctx, beta)
	defer betaCache.Close(ctx)
	converge(b, alphaCache, betaCache)

	key := keyOwnedBy(alphaCache, "remote-", beta.ID())
	err := alphaCache.Store(ctx, key, []byte("Bar"))
	assert.NoError(err)
	b.ResetTimer()
	for b.Loop() {
		_, ok, err := alphaCache.Load(ctx, key)
		assert.NoError(err)
		assert.True(ok)
	}
	b.StopTimer()
}

// TestDLRU_ConcurrentStartupConvergence pins the startup-convergence contract: when replicas start
// concurrently, every replica must know the full membership set and cross-replica read-after-write must
// succeed immediately, with no settle time. It deliberately leaves the ping interval at its default (one
// minute) so periodic re-discovery cannot mask a join that raced subscription activation - the startup
// join exchange alone must converge the cluster. Regresses the bug where a join broadcast arriving before
// a peer's subscription was active left that peer unaware of the joiner (and routing keys to the wrong
// owner) until the next ping.
func TestDLRU_ConcurrentStartupConvergence(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	const replicas = 3
	for trial := range 8 {
		host := fmt.Sprintf("converge%d.cache.dlru", trial)
		cons := make([]*connector.Connector, replicas)
		for i := range cons {
			cons[i] = startConn(t, ctx, host)
		}

		// Create the caches concurrently so join broadcasts race subscription activation. Default ping
		// interval - no re-discovery to paper over a missed join.
		caches := make([]*dlru.Cache, replicas)
		errs := make([]error, replicas)
		var wg sync.WaitGroup
		for i := range caches {
			wg.Add(1)
			go func() {
				defer wg.Done()
				caches[i], errs[i] = dlru.NewCache(ctx, cons[i], "testcache")
			}()
		}
		wg.Wait()
		for i := range errs {
			assert.NoError(errs[i])
		}

		// Every replica must see the full set as soon as construction returns.
		full := make([]string, replicas)
		for i := range cons {
			full[i] = cons[i].ID()
		}
		slices.Sort(full)
		for i, c := range caches {
			assert.Equal(full, c.Members(), "trial %d replica %d did not converge", trial, i)
		}

		// Cross-replica read-after-write must succeed with no settle time: store via one replica, load via
		// the next. A membership disagreement would route these to different owners and miss.
		for k := 0; k < 4*replicas; k++ {
			key := fmt.Sprintf("k%d", k)
			val := []byte(fmt.Sprintf("v%d", k))
			err := caches[k%replicas].Store(ctx, key, val)
			assert.NoError(err)
			got, ok, err := caches[(k+1)%replicas].Load(ctx, key)
			assert.NoError(err)
			assert.True(ok, "trial %d key %s missing after cross-replica store", trial, key)
			assert.Equal(val, got)
		}

		for _, c := range caches {
			c.Close(ctx)
		}
		for _, con := range cons {
			con.Shutdown(ctx)
		}
	}
}

// TestDLRU_ValueSemantics pins that the cache does not alias caller slices on the local-owner paths:
// mutating a slice after storing it, or mutating a loaded slice, must not corrupt the cached value.
// A single-replica cache always serves locally, which is exactly the path that would alias.
func TestDLRU_ValueSemantics(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	con := startConn(t, ctx, "value.semantics.cache.dlru")
	defer con.Shutdown(ctx)
	cache := newCache(t, ctx, con)
	defer cache.Close(ctx)

	// Mutating the stored slice must not affect the cached value.
	stored := []byte("original")
	err := cache.Store(ctx, "key", stored)
	assert.NoError(err)
	copy(stored, "MUTATED!")
	val, ok, err := cache.Load(ctx, "key")
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("original", string(val))

	// Mutating the loaded slice must not affect the cached value.
	copy(val, "MUTATED!")
	val, ok, err = cache.Load(ctx, "key")
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("original", string(val))
}

// TestDLRU_SubMillisecondTTL pins that a remote load with a sub-millisecond MaxAge round-trips the
// wire: such durations stringify with the Unicode micro sign (e.g. "1.5µs") and must be URL-escaped
// into the ttl query argument for the owner to parse them.
func TestDLRU_SubMillisecondTTL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := startConn(t, ctx, "submsttl.dlru")
	defer alpha.Shutdown(ctx)
	alphaCache := newCache(t, ctx, alpha)
	defer alphaCache.Close(ctx)
	beta := startConn(t, ctx, "submsttl.dlru")
	defer beta.Shutdown(ctx)
	betaCache := newCache(t, ctx, beta)
	defer betaCache.Close(ctx)

	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	converged := eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	})
	assert.True(converged)

	// A key beta owns, so alpha's load routes remotely and carries the ttl on the URL.
	var key string
	for i := 0; ; i++ {
		k := "k" + strconv.Itoa(i)
		if alphaCache.OwnerOf(k) == beta.ID() {
			key = k
			break
		}
	}
	err := alphaCache.Store(ctx, key, []byte("V1"))
	assert.NoError(err)

	// A generous ttl round-trips and hits.
	val, ok, err := alphaCache.Load(ctx, key, dlru.MaxAge(90*time.Minute))
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("V1", string(val))

	// A sub-millisecond ttl parses on the owner; the element is older than it, so it reads as a miss -
	// the point is the absence of a transport or parse error.
	_, ok, err = alphaCache.Load(ctx, key, dlru.MaxAge(1500*time.Nanosecond))
	assert.NoError(err)
	assert.False(ok)
}

// failingActivation wraps a connector, failing every subscription activation.
type failingActivation struct {
	*connector.Connector
}

func (f *failingActivation) ActivateSubscription(names ...string) error {
	return errors.New("induced activation failure")
}

// TestDLRU_ActivationFailureCleanup pins that a NewCache that fails to activate its subscriptions
// unsubscribes them before returning, so the path remains usable on a subsequent attempt.
func TestDLRU_ActivationFailureCleanup(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	con := startConn(t, ctx, "activation.failure.cache.dlru")
	defer con.Shutdown(ctx)

	_, err := dlru.NewCache(ctx, &failingActivation{con}, "cleanup")
	assert.Error(err)

	// The failed construction must not leak its subscriptions: the same path is usable again.
	cache, err := dlru.NewCache(ctx, con, "cleanup")
	assert.NoError(err)
	err = cache.Close(ctx)
	assert.NoError(err)
}

// TestDLRU_MagicWordCollision checks that a value that begins with the magic word of compressed values comes back as it
// was stored, whatever follows the word.
func TestDLRU_MagicWordCollision(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	a, _, alpha, beta := pairOfCaches(t, "magic-word.dlru")
	magicWord := []byte{0x91, 0x19, 0x62, 0x66}

	// The form in which the cache keeps a compressed value, which would expand if it were taken for one
	zeros := make([]byte, 1<<20)
	key := keyOwnedBy(a, "zeros", alpha.ID())
	err := a.Store(ctx, key, zeros, dlru.Compress(true))
	assert.NoError(err)
	compressed, ok := a.LocalCache().Load(key)
	assert.True(ok)
	assert.True(bytes.HasPrefix(compressed, magicWord))
	assert.True(len(compressed) < len(zeros)/100)

	for name, value := range map[string][]byte{
		"not_brotli": append(slices.Clone(magicWord), "not brotli"...),
		"word_alone": magicWord,
		"compressed": slices.Clone(compressed),
		"part":       magicWord[:3],
		"not_first":  append([]byte("x"), magicWord...),
	} {
		for _, owner := range []string{alpha.ID(), beta.ID()} {
			for _, compress := range []bool{false, true} {
				key := keyOwnedBy(a, name, owner)
				err := a.Store(ctx, key, value, dlru.Compress(compress))
				assert.NoError(err)
				loaded, ok, err := a.Load(ctx, key)
				assert.NoError(err)
				assert.True(ok)
				assert.True(bytes.Equal(value, loaded), "%s came back as %d bytes rather than %d", name, len(loaded), len(value))
			}
		}
	}
}

func TestDLRU_CloseWhenDoneSkipsDeparture(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	alpha := connector.New("closedone.cache.dlru")
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)

	beta := connector.New("closedone.cache.dlru")
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	betaCache, err := dlru.NewCache(ctx, beta, "test")
	assert.NoError(err)
	defer betaCache.Close(ctx)

	both := []string{alpha.ID(), beta.ID()}
	slices.Sort(both)
	converged := eventually(2*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), both) && slices.Equal(betaCache.Members(), both)
	})
	assert.True(converged)

	// Store a key that alpha owns
	var alphaKey string
	for i := 0; i < 60 && alphaKey == ""; i++ {
		k := "key" + strconv.Itoa(i)
		if alphaCache.OwnerOf(k) == alpha.ID() {
			alphaKey = k
		}
	}
	assert.NotEqual("", alphaKey)
	err = alphaCache.Store(ctx, alphaKey, []byte("value"))
	assert.NoError(err)

	// Closing on a cancelled context neither announces the departure nor offloads
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err = alphaCache.Close(cancelled)
	assert.NoError(err)
	assert.Zero(alphaCache.LocalCache().Len())
	assert.True(slices.Equal(betaCache.Members(), both))
	assert.Zero(betaCache.LocalCache().Len())
}

func TestDLRU_CloseWaitsOnDiscoveryWithinContext(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	// A peer that answers the cache's broadcasts at once, until it starts holding back its replies to pings
	var holding atomic.Bool
	held := make(chan struct{}, 1)
	release := make(chan struct{})
	peer := connector.New("closediscovery.cache.dlru")
	peer.Subscribe("Hold",
		func(w http.ResponseWriter, r *http.Request) error {
			if holding.Load() && r.URL.Query().Get("do") == "ping" {
				select {
				case held <- struct{}{}:
				default:
				}
				<-release
			}
			return nil
		},
		sub.At("ANY", "https://closediscovery.cache.dlru:127/dcache/test/all"),
		sub.Web(),
		sub.NoQueue(),
	)
	err := peer.Startup(ctx)
	assert.NoError(err)
	defer peer.Shutdown(ctx)

	alpha := connector.New("closediscovery.cache.dlru")
	err = alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	alphaCache, err := dlru.NewCache(ctx, alpha, "test")
	assert.NoError(err)

	// A discovery ping is in flight, waiting for the peer's reply
	holding.Store(true)
	err = alphaCache.SetPingInterval(10 * time.Millisecond)
	assert.NoError(err)
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("no discovery ping reached the peer")
	}

	// Closing on a context that is already done does not wait for it
	expired, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	t0 := time.Now()
	err = alphaCache.Close(expired)
	dur := time.Since(t0)
	close(release)
	assert.NoError(err)
	assert.True(dur < time.Second, "close waited %v for the discovery in flight", dur)
}

func TestDLRU_NoDiscoveryAfterClose(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	// The loop picks at random between its cancellation and a queued discovery, so try several times
	for i := range 8 {
		hostname := fmt.Sprintf("try%d.nodiscovery.cache.dlru", i)

		// A peer that holds back its reply to a ping, and counts the pings that arrive once the cache is closed
		var holding, closed atomic.Bool
		var pingsAfterClose atomic.Int32
		held := make(chan struct{}, 1)
		release := make(chan struct{})
		peer := connector.New(hostname)
		peer.Subscribe("Hold",
			func(w http.ResponseWriter, r *http.Request) error {
				if r.URL.Query().Get("do") != "ping" {
					return nil
				}
				if closed.Load() {
					pingsAfterClose.Add(1)
				}
				if holding.Load() {
					select {
					case held <- struct{}{}:
					default:
					}
					<-release
				}
				return nil
			},
			sub.At("ANY", "https://"+hostname+":127/dcache/test/all"),
			sub.Web(),
			sub.NoQueue(),
		)
		err := peer.Startup(ctx)
		assert.NoError(err)

		alpha := connector.New(hostname)
		err = alpha.Startup(ctx)
		assert.NoError(err)
		alphaCache, err := dlru.NewCache(ctx, alpha, "test")
		assert.NoError(err)

		// One discovery is held in flight, and another is queued behind it
		holding.Store(true)
		alphaCache.TriggerDiscover()
		select {
		case <-held:
		case <-time.After(5 * time.Second):
			t.Fatal("no discovery ping reached the peer")
		}
		alphaCache.TriggerDiscover()

		// Once Close returns, the loop starts no further discovery
		expired, cancel := context.WithTimeout(ctx, 0)
		err = alphaCache.Close(expired)
		cancel()
		assert.NoError(err)
		closed.Store(true)
		close(release)
		time.Sleep(200 * time.Millisecond)
		assert.Zero(pingsAfterClose.Load(), "try %d", i)

		alpha.Shutdown(ctx)
		peer.Shutdown(ctx)
	}
}

// TestDLRU_SumCarriesVersion pins that the broadcasts of Len and Weight carry the protocol version, as every message
// does.
func TestDLRU_SumCarriesVersion(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()

	// A peer of the same host that records the version of each message on the cache's broadcast route, and answers 0
	var versions sync.Map
	peer := connector.New("sumversion.cache.dlru")
	peer.Subscribe("Record",
		func(w http.ResponseWriter, r *http.Request) error {
			versions.Store(r.URL.Query().Get("do"), r.URL.Query().Get("ver"))
			w.Write([]byte("0"))
			return nil
		},
		sub.At("GET", "https://sumversion.cache.dlru:127/dcache/testcache/all"),
		sub.Web(),
		sub.NoQueue(),
	)
	err := peer.Startup(ctx)
	assert.NoError(err)
	defer peer.Shutdown(ctx)

	con := startConn(t, ctx, "sumversion.cache.dlru")
	defer con.Shutdown(ctx)
	cache := newCache(t, ctx, con)
	defer cache.Close(ctx)

	_, err = cache.Len(ctx)
	assert.NoError(err)
	_, err = cache.Weight(ctx)
	assert.NoError(err)
	for _, action := range []string{"len", "weight"} {
		ver, ok := versions.Load(action)
		assert.True(ok, action)
		assert.NotEqual("", ver, action)
	}
}

// TestDLRU_MaxAgeCountsFromStore checks that an element that is loaded all the time is still computed again once it
// reaches the max age, whether this replica owns it or a peer does.
func TestDLRU_MaxAgeCountsFromStore(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	alpha := startConn(t, ctx, "max-age-from-store.dlru")
	defer alpha.Shutdown(context.Background())
	beta := startConn(t, ctx, "max-age-from-store.dlru")
	defer beta.Shutdown(context.Background())
	a := newCache(t, ctx, alpha)
	defer a.Close(context.Background())
	b := newCache(t, ctx, beta)
	defer b.Close(context.Background())
	converge(t, a, b)

	const maxAge = 400 * time.Millisecond
	a.SetMaxAge(maxAge)
	b.SetMaxAge(maxAge)
	for _, owner := range []string{alpha.ID(), beta.ID()} {
		key := keyOwnedBy(a, "k", owner)
		var computed []time.Time
		start := time.Now()
		for time.Since(start) < 4*maxAge {
			var value string
			err := a.GetOrCompute(ctx, key, &value, func(ctx context.Context) (any, error) {
				computed = append(computed, time.Now())
				return "v", nil
			})
			if !assert.NoError(err) {
				return
			}
			time.Sleep(maxAge / 20)
		}
		assert.True(len(computed) >= 3, "computed %d times in 4 max ages", len(computed))
		for i := 1; i < len(computed); i++ {
			assert.True(computed[i].Sub(computed[i-1]) >= maxAge-50*time.Millisecond, "computed again before the max age")
		}
	}
}
