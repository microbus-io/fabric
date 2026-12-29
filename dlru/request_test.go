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
	"crypto/rand"
	"encoding/json/v2"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
)

// logCountingTransport counts the warnings that the cache logs.
type logCountingTransport struct {
	*connector.Connector
	warnings atomic.Int32
}

func (s *logCountingTransport) LogWarn(ctx context.Context, msg string, args ...any) {
	s.warnings.Add(1)
	s.Connector.LogWarn(ctx, msg, args...)
}

// pairOfCaches starts two replicas of a cache and waits for them to agree on their view.
func pairOfCaches(t *testing.T, host string) (a, b *dlru.Cache, alpha *logCountingTransport, beta *connector.Connector) {
	alpha = &logCountingTransport{Connector: startConn(t, t.Context(), host)}
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	a = newProtocolTestCache(t, alpha)
	beta = startConn(t, t.Context(), host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	b = newProtocolTestCache(t, beta)
	if !eventually(3*time.Second, func() bool {
		return a.State() == dlru.StateActive && b.State() == dlru.StateActive && len(a.Members()) == 2 && len(b.Members()) == 2
	}) {
		t.Fatal("the replicas did not form one cache")
	}
	return a, b, alpha, beta
}

// TestDLRU_CallerFrameNotSent checks that a cache works in a request whose actor's token has expired, or that is at the
// maximum call depth, since neither is of any concern to the replicas of the cache.
func TestDLRU_CallerFrameNotSent(t *testing.T) {
	t.Parallel()

	expired := func(t *testing.T) context.Context {
		req, err := pub.NewRequest(pub.GET("https://any.host/"), pub.Actor(map[string]any{
			"iss": "https://access.token.core",
			"sub": "someone",
			"exp": time.Now().Add(-time.Hour).Unix(),
		}))
		if err != nil {
			t.Fatal(err)
		}
		ctx := frame.CloneContext(t.Context())
		frame.Of(ctx).Set(frame.HeaderActor, req.Header.Get(frame.HeaderActor))
		return ctx
	}
	deep := func(t *testing.T) context.Context {
		ctx := frame.CloneContext(t.Context())
		frame.Of(ctx).SetCallDepth(1000)
		return ctx
	}
	for name, newContext := range map[string]func(t *testing.T) context.Context{"expired_token": expired, "call_depth": deep} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			a, b, alpha, beta := pairOfCaches(t, "caller-frame-"+strings.ReplaceAll(name, "_", "-")+".dlru")
			for i := range 50 {
				err := a.Store(t.Context(), "fill"+strconv.Itoa(i), []byte("v"))
				assert.NoError(err)
			}
			held, attempt := b.LocalCache().Len(), b.Attempt()
			assert.NotZero(held)

			ctx := newContext(t)
			// The context is one that fails a request to the other replica
			_, err := alpha.Request(ctx, pub.GET("https://"+beta.ID()+"."+beta.Hostname()+":888/ping"))
			if assert.Error(err) {
				assert.NotEqual("undelivered", errors.FaultCode(err))
			}
			for _, owner := range []string{alpha.ID(), beta.ID()} {
				key := keyOwnedBy(a, "key", owner)
				_, ok, err := a.Load(ctx, key)
				assert.NoError(err)
				assert.False(ok)
				err = a.Store(ctx, key, []byte("v"))
				assert.NoError(err)
				value, ok, err := a.Load(ctx, key)
				assert.NoError(err)
				assert.True(ok)
				assert.Equal("v", string(value))
				err = a.Delete(ctx, key)
				assert.NoError(err)
			}
			n, err := a.Len(ctx)
			assert.NoError(err)
			assert.Equal(50, n)
			assert.Equal(held, b.LocalCache().Len())
			assert.Equal(attempt, b.Attempt())
			err = a.Clear(ctx)
			assert.NoError(err)
			assert.Equal(0, b.LocalCache().Len())
		})
	}
}

// TestDLRU_ComputedValueReturnedWhenNotStored checks that a computed value reaches the caller when its owner does not
// take it. An owner that does not ack has most likely crashed, and is not logged. Any other failure is.
func TestDLRU_ComputedValueReturnedWhenNotStored(t *testing.T) {
	t.Parallel()

	compute := func(assert *testarossa.Asserter, c *dlru.Cache, key string) {
		var value string
		err := c.GetOrCompute(t.Context(), key, &value, func(ctx context.Context) (any, error) { return "v", nil })
		assert.NoError(err)
		assert.Equal("v", value)
	}
	t.Run("crashed", func(t *testing.T) {
		t.Parallel()
		assert := testarossa.For(t)
		a, b, alpha, beta := pairOfCaches(t, "computed-crashed.dlru")
		key := keyOwnedBy(a, "key", beta.ID())
		a.Seams().Break(dlru.CheckpointBeforeDiscover) // Keep the crashed replica in the view
		defer a.Seams().Resume(dlru.CheckpointBeforeDiscover)
		b.Seams().Inject(dlru.FaultSkipGoodbye)
		b.Close(context.Background())

		err := a.Store(t.Context(), key, []byte("v"))
		if assert.Error(err) {
			assert.Equal("undelivered", errors.FaultCode(err))
			assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
		}
		for range 3 {
			compute(assert, a, key)
		}
		assert.Zero(alpha.warnings.Load())
	})
	t.Run("failing", func(t *testing.T) {
		t.Parallel()
		assert := testarossa.For(t)
		a, b, alpha, beta := pairOfCaches(t, "computed-failing.dlru")
		key := keyOwnedBy(a, "key", beta.ID())
		a.Seams().Break(dlru.CheckpointBeforeDiscover)
		defer a.Seams().Resume(dlru.CheckpointBeforeDiscover)
		defer b.Seams().Withdraw(dlru.FaultMute)

		var value string
		err := a.GetOrCompute(t.Context(), key, &value, func(ctx context.Context) (any, error) {
			b.Seams().InjectN(dlru.FaultMute, math.MaxInt) // The load is answered, and the store fails
			return "v", nil
		})
		assert.NoError(err)
		assert.Equal("v", value)
		assert.Equal(int32(1), alpha.warnings.Load())
	})
}

// TestDLRU_ForeignHostRefused checks that the cache takes messages only from the replicas of its own microservice.
func TestDLRU_ForeignHostRefused(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	a, _, alpha, beta := pairOfCaches(t, "foreign-host.dlru")
	stranger := startConn(t, ctx, "stranger.dlru")
	defer stranger.Shutdown(context.Background())

	for _, owner := range []string{alpha.ID(), beta.ID()} {
		key := keyOwnedBy(a, "key", owner)
		err := a.Store(ctx, key, []byte("v"))
		assert.NoError(err)
		for _, action := range []string{"load", "store", "delete", "invalidate", "clear", "len", "ping", "reset", "announce", "goodbye"} {
			u := "https://" + owner + ".foreign-host.dlru:127/dcache/testcache/one?ver=1&att=1&to=1&do=" + action + "&key=" + key
			_, err := stranger.Request(ctx, pub.POST(u), pub.Header(frame.HeaderFromHost, "foreign-host.dlru"))
			if assert.Error(err, action) {
				assert.Equal(http.StatusInternalServerError, errors.StatusCode(err), action)
				assert.Contains(err.Error(), "private to its replicas")
			}
		}
		for r := range stranger.Publish(ctx, pub.Method("DELETE"), pub.URL("https://foreign-host.dlru:127/dcache/testcache/all?ver=1&do=clear")) {
			_, err := r.Get()
			assert.Error(err)
		}
		value, ok, err := a.Load(ctx, key)
		assert.NoError(err)
		assert.True(ok)
		assert.Equal("v", string(value))
	}
}

// TestDLRU_KeyLength checks that the longest key reaches the replica that owns it, also when every byte of it is
// escaped on the way, and that a longer one is refused before it is sent, which leaves the owner's shard alone.
func TestDLRU_KeyLength(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	const limit = 16 << 10
	a, b, alpha, beta := pairOfCaches(t, "key-length.dlru")
	for i := range 50 {
		err := a.Store(ctx, "fill"+strconv.Itoa(i), []byte("v"))
		assert.NoError(err)
	}
	held, attempt := b.LocalCache().Len(), b.Attempt()

	for _, owner := range []string{alpha.ID(), beta.ID()} {
		// A key of the length that the owner holds
		ownedOfLength := func(length int) string {
			for i := 0; ; i++ {
				suffix := strconv.Itoa(i)
				key := strings.Repeat("\x01", length-len(suffix)) + suffix
				if a.OwnerOf(key) == owner {
					return key
				}
			}
		}
		key := ownedOfLength(limit)
		err := a.Store(ctx, key, []byte("v"))
		assert.NoError(err)
		value, ok, err := a.Load(ctx, key)
		assert.NoError(err)
		assert.True(ok)
		assert.Equal("v", string(value))
		err = a.Delete(ctx, key)
		assert.NoError(err)

		key = ownedOfLength(limit + 1)
		tooLong := func(err error) {
			if assert.Error(err) {
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
			}
		}
		tooLong(a.Store(ctx, key, []byte("v")))
		tooLong(a.Set(ctx, key, "v"))
		tooLong(a.Delete(ctx, key))
		_, _, err = a.Load(ctx, key)
		tooLong(err)
		_, err = a.Has(ctx, key)
		tooLong(err)
		_, err = a.LoadOrCompute(ctx, key, func(ctx context.Context) ([]byte, error) { return []byte("v"), nil })
		tooLong(err)
	}
	err := a.DeletePrefix(ctx, strings.Repeat("x", limit))
	assert.NoError(err)
	err = a.DeletePrefix(ctx, strings.Repeat("x", limit+1))
	assert.Error(err)
	err = a.DeleteContains(ctx, strings.Repeat("x", limit+1))
	assert.Error(err)
	assert.Equal(held, b.LocalCache().Len())
	assert.Equal(attempt, b.Attempt())
}

// TestDLRU_ErrorsOmitKey checks that the error of a write whose outcome is unknown does not disclose the key.
func TestDLRU_ErrorsOmitKey(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	a, _, _, beta := pairOfCaches(t, "errors-omit-key.dlru")
	key := keyOwnedBy(a, "secret", beta.ID())
	for _, s := range beta.Subscriptions() {
		if s.Manual {
			beta.DeactivateSubscription(ctx, s.Name)
		}
	}
	err := a.Delete(ctx, key)
	if assert.Error(err) {
		data, jsonErr := json.Marshal(errors.Convert(err))
		assert.NoError(jsonErr)
		assert.NotContains(string(data), "secret")
	}
}

// TestDLRU_ValueSizes checks that values of any size come back as they were stored at a peer.
func TestDLRU_ValueSizes(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	a, _, _, beta := pairOfCaches(t, "value-sizes.dlru")
	for _, size := range []int{0, 1, 511, 512, 513, 64 << 10, 1 << 20, 5<<20 + 1} {
		key := keyOwnedBy(a, "size"+strconv.Itoa(size)+"-", beta.ID())
		value := make([]byte, size)
		_, err := rand.Read(value)
		assert.NoError(err)
		err = a.Store(ctx, key, value)
		assert.NoError(err)
		loaded, ok, err := a.Load(ctx, key)
		assert.NoError(err)
		assert.True(ok)
		assert.True(bytes.Equal(value, loaded), "size %d", size)
	}
}
