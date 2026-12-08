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
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/testarossa"
)

// startCluster starts a connector and a cache for each of the given number of replicas of a host, and waits for
// them to converge.
func startCluster(t *testing.T, ctx context.Context, host string, n int) ([]*connector.Connector, []*dlru.Cache) {
	var cons []*connector.Connector
	var caches []*dlru.Cache
	for range n {
		con := startConn(t, ctx, host)
		t.Cleanup(func() { con.Shutdown(context.Background()) })
		cache := newCache(t, ctx, con)
		t.Cleanup(func() { cache.Close(context.Background()) })
		cons = append(cons, con)
		caches = append(caches, cache)
	}
	converge(t, caches...)
	// Wait out the window in which the first replica, which activated alone, rejoins when a peer joins it, so that a
	// late rejoin does not disturb the test
	time.Sleep(2 * caches[0].PingInterval())
	converge(t, caches...)
	return cons, caches
}

// memberIDs returns the sorted IDs of the given connectors.
func memberIDs(cons ...*connector.Connector) []string {
	var ids []string
	for _, con := range cons {
		ids = append(ids, con.ID())
	}
	slices.Sort(ids)
	return ids
}

func TestDLRU_Membership(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "membership.cache.dlru", 3)
	for _, c := range caches {
		assert.Equal(memberIDs(cons...), c.Members())
		assert.Equal(dlru.StateActive, c.State())
	}

	// A replica that leaves with a goodbye is removed at once
	err := caches[2].Close(ctx)
	assert.NoError(err)
	assert.Equal(dlru.StateClosed, caches[2].State())
	assert.Equal(memberIDs(cons[0], cons[1]), caches[0].Members())
	assert.Equal(memberIDs(cons[0], cons[1]), caches[1].Members())

	// A replica that disappears without one is removed by rediscovery, after a second probe
	gamma := startConn(t, ctx, "membership.cache.dlru")
	defer gamma.Shutdown(ctx)
	gammaCache := newCache(t, ctx, gamma)
	converge(t, caches[0], caches[1], gammaCache)
	gammaCache.Seams().Inject(dlru.FaultSkipGoodbye)
	err = gammaCache.Close(ctx)
	assert.NoError(err)
	assert.Len(caches[0].Members(), 3)
	caches[0].TriggerDiscover()
	removed := eventually(3*time.Second, func() bool {
		return slices.Equal(caches[0].Members(), memberIDs(cons[0], cons[1]))
	})
	assert.True(removed)
	assert.Equal(dlru.StateActive, caches[0].State())
}

func TestDLRU_ColdJoin(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "coldjoin.cache.dlru", 1)
	alpha, alphaCache := cons[0], caches[0]
	const numKeys = 50
	for i := range numKeys {
		err := alphaCache.Store(ctx, "key"+strconv.Itoa(i), []byte("v"))
		assert.NoError(err)
	}
	assert.Equal(numKeys, alphaCache.LocalCache().Len())

	beta := startConn(t, ctx, "coldjoin.cache.dlru")
	defer beta.Shutdown(ctx)
	betaCache := newCache(t, ctx, beta)
	defer betaCache.Close(ctx)
	converge(t, alphaCache, betaCache)

	// The keys that move to the joiner are dropped, not shipped, and the rest stay in place
	members := memberIDs(alpha, beta)
	moved := 0
	for i := range numKeys {
		key := "key" + strconv.Itoa(i)
		if dlru.OwnerOfIn(key, members) == beta.ID() {
			moved++
			assert.False(alphaCache.LocalCache().Exists(key))
			_, ok, err := alphaCache.Load(ctx, key)
			assert.NoError(err)
			assert.False(ok)
		} else {
			assert.True(alphaCache.LocalCache().Exists(key))
		}
	}
	assert.NotZero(moved)
	assert.Zero(betaCache.LocalCache().Len())
	assert.Equal(numKeys-moved, alphaCache.LocalCache().Len())
}

func TestDLRU_ColdLeave(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "coldleave.cache.dlru", 2)
	alpha, alphaCache, betaCache := cons[0], caches[0], caches[1]
	const numKeys = 50
	for i := range numKeys {
		err := alphaCache.Store(ctx, "key"+strconv.Itoa(i), []byte("v"))
		assert.NoError(err)
	}
	alphaLen := alphaCache.LocalCache().Len()
	assert.NotZero(betaCache.LocalCache().Len())

	// The leaver's keys are dropped, not shipped
	err := betaCache.Close(ctx)
	assert.NoError(err)
	assert.Equal([]string{alpha.ID()}, alphaCache.Members())
	assert.Equal(alphaLen, alphaCache.LocalCache().Len())
	hits := 0
	for i := range numKeys {
		_, ok, err := alphaCache.Load(ctx, "key"+strconv.Itoa(i))
		assert.NoError(err)
		if ok {
			hits++
		}
	}
	assert.Equal(alphaLen, hits)
}

// TestDLRU_JoinWaitsForPeersToForgetACrashedMember checks that a joiner whose peers still list a crashed member stays
// pending, and that its repeated announce makes them rediscover, so that it activates once they agree with it.
func TestDLRU_JoinWaitsForPeersToForgetACrashedMember(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "crashedmember.cache.dlru", 3)
	for _, c := range caches {
		err := c.SetPingInterval(time.Minute)
		assert.NoError(err)
	}
	caches[2].Seams().Inject(dlru.FaultSkipGoodbye)
	err := caches[2].Close(ctx)
	assert.NoError(err)
	assert.Equal(memberIDs(cons...), caches[0].Members())

	// Only the joiner's repeated announce makes the survivors rediscover within the ping interval of a minute
	start := time.Now()
	newcomer := startConn(t, ctx, "crashedmember.cache.dlru")
	t.Cleanup(func() { newcomer.Shutdown(context.Background()) })
	joiner := newCache(t, ctx, newcomer)
	t.Cleanup(func() { joiner.Close(context.Background()) })
	agreed := eventually(3*time.Second, func() bool {
		want := memberIDs(cons[0], cons[1], newcomer)
		return joiner.State() == dlru.StateActive && slices.Equal(joiner.Members(), want) &&
			slices.Equal(caches[0].Members(), want) && slices.Equal(caches[1].Members(), want)
	})
	assert.True(agreed, "joiner=%v survivors=%v %v", joiner.Members(), caches[0].Members(), caches[1].Members())
	assert.True(time.Since(start) < 3*time.Second, "the joiner ran out of repeats rather than reaching agreement")
}

// TestDLRU_PendingJoinerRefusesWrites pins gap 1 of the earlier design. A joiner accepts nothing until every member
// has given up its keys, so an old owner that has not processed the announce yet stays the only replica that
// accepts its key, and a write sent to the joiner meanwhile removes the old owner's copy.
func TestDLRU_PendingJoinerRefusesWrites(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	host := "pendingjoiner.cache.dlru"

	cons, caches := startCluster(t, ctx, host, 2)
	alpha, beta := cons[0], cons[1]
	alphaCache, betaCache := caches[0], caches[1]
	gamma := startConn(t, ctx, host)
	defer gamma.Shutdown(ctx)

	// A key that beta owns now and that moves to gamma once it joins
	var key string
	for i := 0; key == ""; i++ {
		k := "key" + strconv.Itoa(i)
		ownedByBeta := dlru.OwnerOfIn(k, memberIDs(alpha, beta)) == beta.ID()
		movesToGamma := dlru.OwnerOfIn(k, memberIDs(alpha, beta, gamma)) == gamma.ID()
		if ownedByBeta && movesToGamma {
			key = k
		}
	}
	err := alphaCache.Store(ctx, key, []byte("v1"))
	assert.NoError(err)
	assert.True(betaCache.LocalCache().Exists(key))

	// gamma joins while beta is slow to process its announce
	betaCache.Seams().Break(dlru.CheckpointAnnounceReceived)
	var gammaCache *dlru.Cache
	joined := make(chan struct{})
	go func() {
		gammaCache, _ = dlru.NewCache(ctx, gamma, ":444/testcache")
		close(joined)
	}()
	assert.True(betaCache.Seams().WaitTimeout(ctx, dlru.CheckpointAnnounceReceived, 5*time.Second))
	routed := eventually(2*time.Second, func() bool {
		return alphaCache.OwnerOf(key) == gamma.ID()
	})
	assert.True(routed)

	// A writer that knows gamma reaches the pending joiner, whose refusal invalidates beta's copy
	err = alphaCache.Store(ctx, key, []byte("v2"))
	assert.NoError(err)
	assert.False(betaCache.LocalCache().Exists(key))
	_, ok, err := betaCache.Load(ctx, key)
	assert.NoError(err)
	assert.False(ok)

	// beta is still the only acceptor in its own view, and takes a lagging write
	err = betaCache.Store(ctx, key, []byte("v3"))
	assert.NoError(err)
	assert.True(betaCache.LocalCache().Exists(key))

	// Once beta gives the key up, gamma activates and starts empty
	betaCache.Seams().Resume(dlru.CheckpointAnnounceReceived)
	<-joined
	assert.NotNil(gammaCache)
	defer gammaCache.Close(ctx)
	active := eventually(3*time.Second, func() bool {
		return gammaCache.State() == dlru.StateActive
	})
	assert.True(active)
	assert.False(betaCache.LocalCache().Exists(key))
	for _, c := range []*dlru.Cache{alphaCache, betaCache, gammaCache} {
		_, ok, err := c.Load(ctx, key)
		assert.NoError(err)
		assert.False(ok)
	}
}

// TestDLRU_UnansweredWriteIsFenced pins finding 3 of the second review. A store that its owner acks but does not
// answer may still be applied later. The reset its sender prompts makes the owner refuse it, so it cannot overwrite
// a later store.
func TestDLRU_UnansweredWriteIsFenced(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "fenced.cache.dlru", 2)
	beta := cons[1]
	alphaCache, betaCache := caches[0], caches[1]
	key := keyOwnedBy(alphaCache, "key", beta.ID())
	err := alphaCache.Store(ctx, key, []byte("v0"))
	assert.NoError(err)
	attempt := betaCache.Attempt()

	// beta takes the store but does not answer it within the write's budget
	betaCache.Seams().Break(dlru.CheckpointWriteReceived)
	err = alphaCache.Store(ctx, key, []byte("v1"))
	assert.NoError(err)
	assert.True(betaCache.Attempt() > attempt)
	assert.False(betaCache.LocalCache().Exists(key))
	rejoined := eventually(3*time.Second, func() bool {
		return betaCache.State() == dlru.StateActive && alphaCache.AttemptOf(beta.ID()) == betaCache.Attempt()
	})
	assert.True(rejoined)

	// The late store names beta's earlier attempt and is refused, so a later store keeps its value
	betaCache.Seams().Resume(dlru.CheckpointWriteReceived)
	err = alphaCache.Store(ctx, key, []byte("v2"))
	assert.NoError(err)
	time.Sleep(100 * time.Millisecond)
	value, ok, err := alphaCache.Load(ctx, key)
	assert.NoError(err)
	assert.True(ok)
	assert.Equal("v2", string(value))
}

// TestDLRU_UnconfirmedResetFails checks that a write whose owner neither answers it nor confirms the reset returns
// an error, since its outcome is unknown.
func TestDLRU_UnconfirmedResetFails(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "unconfirmed.cache.dlru", 3)
	beta := cons[1]
	alphaCache, betaCache := caches[0], caches[1]
	key := keyOwnedBy(alphaCache, "key", beta.ID())

	betaCache.Seams().InjectN(dlru.FaultMute, math.MaxInt)
	err := alphaCache.Store(ctx, key, []byte("v1"))
	assert.Error(err)
	stored := betaCache.Seams().Trips(dlru.FaultMute)
	// The write reached the muted owner, rather than failing on its way there
	assert.NotZero(stored)
	err = alphaCache.Delete(ctx, key)
	assert.Error(err)
	assert.True(betaCache.Seams().Trips(dlru.FaultMute) > stored)
	betaCache.Seams().Withdraw(dlru.FaultMute)
}

// TestDLRU_DisagreementClearsTheCache checks that a replica left out of a peer's view while alive rejoins once the
// disagreement is found, which clears every shard, since each side may have accepted the same keys.
func TestDLRU_DisagreementClearsTheCache(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "disagreement.cache.dlru", 3)
	alpha, beta := cons[0], cons[1]
	alphaCache, betaCache := caches[0], caches[1]
	for i := range 30 {
		err := alphaCache.Store(ctx, "key"+strconv.Itoa(i), []byte("v"))
		assert.NoError(err)
	}

	// beta stalls, and alpha removes it after two failed probes
	betaCache.Seams().InjectN(dlru.FaultMute, math.MaxInt)
	alphaCache.TriggerDiscover()
	removed := eventually(3*time.Second, func() bool {
		return !slices.Contains(alphaCache.Members(), beta.ID())
	})
	assert.True(removed)
	betaCache.Seams().Withdraw(dlru.FaultMute)

	// alpha refuses a write from beta, which it no longer lists
	key := keyOwnedBy(betaCache, "alpha", alpha.ID())
	err := betaCache.Store(ctx, key, []byte("from beta"))
	assert.NoError(err)
	value, _ := alphaCache.LocalCache().Load(key)
	assert.NotEqual("from beta", string(value))

	// Finding the disagreement makes beta rejoin, which clears every shard
	alphaCache.TriggerDiscover()
	cleared := eventually(5*time.Second, func() bool {
		for _, c := range caches {
			if len(c.Members()) != 3 || c.State() != dlru.StateActive || c.LocalCache().Len() != 0 {
				return false
			}
		}
		return true
	})
	assert.True(cleared)
}

// TestDLRU_SurvivorKeepsItsKeys checks that the survivor of a two-replica cache, which hears from no peer once the
// other crashes, removes it without clearing its own keys.
func TestDLRU_SurvivorKeepsItsKeys(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "nopeer.cache.dlru", 2)
	alpha := cons[0]
	alphaCache, betaCache := caches[0], caches[1]
	for i := range 20 {
		err := alphaCache.Store(ctx, "key"+strconv.Itoa(i), []byte("v"))
		assert.NoError(err)
	}
	owned := alphaCache.LocalCache().Len()
	assert.NotZero(owned)
	attempt := alphaCache.Attempt()

	// The survivor removes the crashed peer once its probe fails, and keeps the keys it owned
	betaCache.Seams().Inject(dlru.FaultSkipGoodbye)
	err := betaCache.Close(ctx)
	assert.NoError(err)
	// No goodbye was sent, so only the failed probe can remove the peer
	assert.Equal(1, betaCache.Seams().Trips(dlru.FaultSkipGoodbye))
	alphaCache.TriggerDiscover()
	removed := eventually(3*time.Second, func() bool {
		return slices.Equal(alphaCache.Members(), []string{alpha.ID()})
	})
	assert.True(removed)
	assert.Equal(attempt, alphaCache.Attempt())
	assert.Equal(dlru.StateActive, alphaCache.State())
	assert.Equal(owned, alphaCache.LocalCache().Len())
}

// TestDLRU_StaleGoodbyeIgnored pins finding 5 of the second review. A goodbye delayed past a restart of the same
// connector names an earlier attempt, and does not remove the cache that replaced it.
func TestDLRU_StaleGoodbyeIgnored(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	cons, caches := startCluster(t, ctx, "stalegoodbye.cache.dlru", 2)
	alpha, beta := cons[0], cons[1]
	alphaCache, betaCache := caches[0], caches[1]

	// alpha is slow to process beta's goodbye
	alphaCache.Seams().Break(dlru.CheckpointGoodbyeReceived)
	closeCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	err := betaCache.Close(closeCtx)
	cancel()
	assert.NoError(err)
	assert.True(alphaCache.Seams().WaitTimeout(ctx, dlru.CheckpointGoodbyeReceived, time.Second))

	// beta's connector replaces its cache under the same ID and a higher attempt
	betaCache2 := newCache(t, ctx, beta)
	defer betaCache2.Close(ctx)
	assert.True(betaCache2.Attempt() > betaCache.Attempt())
	known := eventually(2*time.Second, func() bool {
		return alphaCache.AttemptOf(beta.ID()) == betaCache2.Attempt()
	})
	assert.True(known)

	// The late goodbye names the earlier attempt and changes nothing
	alphaCache.Seams().Resume(dlru.CheckpointGoodbyeReceived)
	time.Sleep(100 * time.Millisecond)
	assert.Equal(memberIDs(alpha, beta), alphaCache.Members())
	key := keyOwnedBy(alphaCache, "key", beta.ID())
	err = alphaCache.Store(ctx, key, []byte("v"))
	assert.NoError(err)
	assert.True(betaCache2.LocalCache().Exists(key))
}
