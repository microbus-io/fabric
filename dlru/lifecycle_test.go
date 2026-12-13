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
	"iter"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
)

// cacheSubscriptions counts the subscriptions of the test cache on a connector.
func cacheSubscriptions(con *connector.Connector) (count int) {
	for _, s := range con.Subscriptions() {
		if s.Name == "DcacheTestcacheAll" || s.Name == "DcacheTestcacheOne" {
			count++
		}
	}
	return count
}

// heldGoodbyeTransport holds every goodbye until it is released, and counts them.
type heldGoodbyeTransport struct {
	*connector.Connector
	goodbyes atomic.Int32
	held     chan struct{}
	release  chan struct{}
}

func (s *heldGoodbyeTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err == nil && u.Query().Get("do") == "goodbye" {
		if s.goodbyes.Add(1) == 1 {
			close(s.held)
		}
		select {
		case <-s.release:
		case <-ctx.Done():
		}
	}
	return s.Connector.Publish(ctx, opts...)
}

// TestDLRU_OverlappingCloses checks that a cache is taken down once. A call of Close that overlaps with another fails
// and leaves it to that one, and one that comes after does nothing, so that a cache created since under the same name
// keeps its subscriptions.
func TestDLRU_OverlappingCloses(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	svc := &heldGoodbyeTransport{
		Connector: startConn(t, ctx, "overlapping-closes.dlru"),
		held:      make(chan struct{}),
		release:   make(chan struct{}),
	}
	defer svc.Shutdown(context.Background())
	cache, err := dlru.NewCache(ctx, svc, protocolTestCacheName)
	if !assert.NoError(err) {
		return
	}
	assert.Equal(2, cacheSubscriptions(svc.Connector))

	first := make(chan error, 1)
	go func() { first <- cache.Close(ctx) }()
	<-svc.held
	for range 3 {
		err = cache.Close(ctx)
		if assert.Error(err) {
			assert.Contains(err.Error(), "already closing")
		}
	}
	assert.Len(first, 0)
	assert.Equal(2, cacheSubscriptions(svc.Connector))
	close(svc.release)
	assert.NoError(<-first)
	assert.Equal(int32(1), svc.goodbyes.Load())
	assert.Equal(0, cacheSubscriptions(svc.Connector))

	again, err := dlru.NewCache(ctx, svc, protocolTestCacheName)
	if !assert.NoError(err) {
		return
	}
	err = cache.Close(ctx)
	assert.NoError(err)
	assert.Equal(2, cacheSubscriptions(svc.Connector))
	err = again.Close(ctx)
	assert.NoError(err)
}

// TestDLRU_CreateOnDoneContext checks that a cache is not created on a context that is done, which leaves the other
// replicas of the cache and the name alone.
func TestDLRU_CreateOnDoneContext(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	const host = "create-on-done-context.dlru"
	alpha := startConn(t, ctx, host)
	defer alpha.Shutdown(context.Background())
	a := newProtocolTestCache(t, alpha)
	err := a.Store(ctx, "key", []byte("v"))
	assert.NoError(err)

	beta := startConn(t, ctx, host)
	defer beta.Shutdown(context.Background())
	done, cancel := context.WithCancel(ctx)
	cancel()
	_, err = dlru.NewCache(done, beta, protocolTestCacheName)
	assert.True(errors.Is(err, context.Canceled))
	assert.Equal(0, cacheSubscriptions(beta))
	assert.Len(a.Members(), 1)

	_, err = beta.NewDistribCache(done, "Items", 1<<20, time.Hour)
	assert.True(errors.Is(err, context.Canceled))
	items, err := beta.NewDistribCache(ctx, "Items", 1<<20, time.Hour)
	if assert.NoError(err) {
		err = items.Close(ctx)
		assert.NoError(err)
	}
}

// cancelOnActivateTransport cancels a context once subscriptions are activated.
type cancelOnActivateTransport struct {
	*connector.Connector
	cancel context.CancelFunc
}

func (s *cancelOnActivateTransport) ActivateSubscription(names ...string) error {
	err := s.Connector.ActivateSubscription(names...)
	s.cancel()
	return err
}

// TestDLRU_CreateCancelledMidway checks that a cache whose context ends before it announces itself is not created.
func TestDLRU_CreateCancelledMidway(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc := &cancelOnActivateTransport{
		Connector: startConn(t, t.Context(), "create-cancelled-midway.dlru"),
		cancel:    cancel,
	}
	defer svc.Shutdown(context.Background())
	_, err := dlru.NewCache(ctx, svc, protocolTestCacheName)
	assert.True(errors.Is(err, context.Canceled))
	assert.Equal(0, cacheSubscriptions(svc.Connector))
	newProtocolTestCache(t, svc.Connector) // The name is free
}
