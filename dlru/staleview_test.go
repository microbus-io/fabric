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
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
)

// resetAttempt prompts a replica to reset its current attempt, as a peer would, and returns its new attempt.
func resetAttempt(t *testing.T, from, to *connector.Connector, c *dlru.Cache) uint64 {
	t.Helper()
	attempt := c.Attempt()
	u := "https://" + to.ID() + "." + to.Hostname() + ":888/dcache/testcache/one?do=reset&ver=2&to=" + strconv.FormatUint(attempt, 10)
	res, err := from.Request(t.Context(), pub.POST(u))
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("reset not confirmed: %v", err)
	}
	if c.Attempt() == attempt {
		t.Fatal("no new attempt")
	}
	return c.Attempt()
}

// refusedResetTransport loses the answer to the next store, and answers a reset with a status of its own.
type refusedResetTransport struct {
	*connector.Connector
	status atomic.Int32
}

func (s *refusedResetTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err == nil && s.status.Load() != 0 {
		switch u.Query().Get("do") {
		case "store":
			return nil, errors.New("lost answer")
		case "reset":
			return &http.Response{StatusCode: int(s.status.Load()), Header: http.Header{}, Body: http.NoBody}, nil
		}
	}
	return s.Connector.Request(ctx, opts...)
}

// TestDLRU_RefusedResetDoesNotFence checks that a write whose outcome is unknown fails if its owner answers the prompt
// to reset without confirming it, such as with the 501 of a replica that does not know the version of the prompt.
func TestDLRU_RefusedResetDoesNotFence(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	const host = "refused-reset.dlru"
	alpha := &refusedResetTransport{Connector: startConn(t, ctx, host)}
	defer alpha.Shutdown(context.Background())
	a := newProtocolTestCache(t, alpha)
	beta := startConn(t, ctx, host)
	defer beta.Shutdown(context.Background())
	b := newProtocolTestCache(t, beta)
	converge(t, a, b)
	key := keyOwnedBy(a, "key", beta.ID())

	alpha.status.Store(http.StatusNotImplemented)
	err := a.Store(ctx, key, []byte("v"))
	if assert.Error(err) {
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	}
	alpha.status.Store(http.StatusOK)
	err = a.Store(ctx, key, []byte("v"))
	assert.NoError(err)
	alpha.status.Store(0)
}

// TestDLRU_ReplacedJoinLeavesTheViewAlone checks that a join does not drop a member that left it unanswered from the
// view of an attempt that has since replaced its own.
func TestDLRU_ReplacedJoinLeavesTheViewAlone(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	const host = "replaced-join.dlru"
	alpha := startConn(t, ctx, host)
	defer alpha.Shutdown(context.Background())
	a := newProtocolTestCache(t, alpha)
	a.SetTiming(100*time.Millisecond, 0, 0)
	silent := startConn(t, ctx, host) // Announces itself, and runs no cache to answer with
	defer silent.Shutdown(context.Background())

	seams := a.Seams()
	holdAt := func(visits int) {
		t.Helper()
		for {
			if !seams.WaitTimeout(ctx, dlru.CheckpointBeforeTally, 4*time.Second) {
				t.Fatal("the join did not reach its tally")
			}
			if seams.Visits(dlru.CheckpointBeforeTally) >= visits {
				return
			}
			seams.Resume(dlru.CheckpointBeforeTally)
			seams.Break(dlru.CheckpointBeforeTally)
		}
	}
	base := seams.Visits(dlru.CheckpointBeforeTally)
	seams.Break(dlru.CheckpointBeforeTally)
	resetAttempt(t, silent, alpha, a)
	holdAt(base + 1)
	err := sendTestAnnounce(ctx, silent, alpha, 5)
	assert.NoError(err)
	assert.Equal(uint64(5), a.AttemptOf(silent.ID()))
	holdAt(base + 3) // The third announce that the silent member leaves unanswered, for which the join drops it

	a.SetTiming(time.Minute, 0, 0) // The next attempt announces twice, and then waits
	attempt := resetAttempt(t, silent, alpha, a)
	if !eventually(4*time.Second, func() bool { return seams.Visits(dlru.CheckpointBeforeTally) >= base+4 }) {
		t.Fatal("the new attempt did not announce")
	}
	err = sendTestAnnounce(ctx, silent, alpha, 6)
	assert.NoError(err)
	seams.Resume(dlru.CheckpointBeforeTally)

	time.Sleep(300 * time.Millisecond)
	assert.Equal(attempt, a.Attempt())
	assert.Equal(uint64(6), a.AttemptOf(silent.ID()))
	assert.Equal(dlru.StatePending, a.State())
}

// TestDLRU_JoinKeepsAMemberThatAnnouncedDuringItsBroadcast checks that a join does not drop, at the tally that first
// finds it in the view, a member whose announce arrived while the join's latest broadcast was out, and which therefore
// had no chance to answer that broadcast. Dropping it would let the joiner activate beside a live replica that it
// does not list.
func TestDLRU_JoinKeepsAMemberThatAnnouncedDuringItsBroadcast(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	const host = "announced-during-broadcast.dlru"
	alpha := startConn(t, ctx, host)
	defer alpha.Shutdown(context.Background())
	a := newProtocolTestCache(t, alpha)
	a.SetTiming(100*time.Millisecond, 0, 0)
	silent := startConn(t, ctx, host) // Announces itself, and runs no cache to answer with
	defer silent.Shutdown(context.Background())
	late := startConn(t, ctx, host) // Announces itself while the join's third broadcast is out
	defer late.Shutdown(context.Background())

	seams := a.Seams()
	holdAt := func(visits int) bool {
		t.Helper()
		for {
			if !seams.WaitTimeout(ctx, dlru.CheckpointBeforeTally, 2*time.Second) {
				return false
			}
			if seams.Visits(dlru.CheckpointBeforeTally) >= visits {
				return true
			}
			seams.Resume(dlru.CheckpointBeforeTally)
			seams.Break(dlru.CheckpointBeforeTally)
		}
	}
	base := seams.Visits(dlru.CheckpointBeforeTally)
	seams.Break(dlru.CheckpointBeforeTally)
	defer seams.Resume(dlru.CheckpointBeforeTally)
	resetAttempt(t, silent, alpha, a)
	if !holdAt(base + 1) {
		t.Fatal("the join did not reach its first tally")
	}
	// A silent member keeps the join pending until its third broadcast
	err := sendTestAnnounce(ctx, silent, alpha, 5)
	assert.NoError(err)
	if !holdAt(base + 3) {
		t.Fatal("the join did not reach its third tally")
	}
	err = sendTestAnnounce(ctx, late, alpha, 5)
	assert.NoError(err)
	assert.Equal(uint64(5), a.AttemptOf(late.ID()))

	// The tally drops the silent member, and keeps the late one, which has yet to leave a broadcast unanswered
	assert.True(holdAt(base+4), "the join activated after its third tally")
	assert.Equal(dlru.StatePending, a.State())
	assert.Zero(a.AttemptOf(silent.ID()))
	assert.Equal(uint64(5), a.AttemptOf(late.ID()))
}

// heldPingTransport holds the next ping once, before or after its answers are in, and counts the prompts to rejoin.
type heldPingTransport struct {
	*connector.Connector
	armed   atomic.Bool
	held    chan struct{}
	release chan struct{}
	rejoins atomic.Int32
}

func (s *heldPingTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err == nil && u.Query().Get("do") == "ping" && s.armed.Swap(false) {
		close(s.held)
		<-s.release
	}
	return s.Connector.Publish(ctx, opts...)
}

func (s *heldPingTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err == nil && u.Query().Get("do") == "reset" && u.Query().Get("rejoin") == "true" {
		s.rejoins.Add(1)
	}
	return s.Connector.Request(ctx, opts...)
}

// TestDLRU_RejoinDuringPingDoesNotClear checks that a rediscovery does not clear the cache because a peer, or this
// replica itself, has reset and rejoined while its ping was in flight.
func TestDLRU_RejoinDuringPingDoesNotClear(t *testing.T) {
	t.Parallel()

	for name, resetsSelf := range map[string]bool{"peer": false, "self": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			ctx := t.Context()
			host := "rejoin-during-ping-" + name + ".dlru"
			alpha := &heldPingTransport{
				Connector: startConn(t, ctx, host),
				held:      make(chan struct{}),
				release:   make(chan struct{}),
			}
			defer alpha.Shutdown(context.Background())
			a := newProtocolTestCache(t, alpha)
			beta := startConn(t, ctx, host)
			defer beta.Shutdown(context.Background())
			b := newProtocolTestCache(t, beta)
			converge(t, a, b)

			alpha.armed.Store(true)
			a.TriggerDiscover()
			<-alpha.held
			if resetsSelf {
				resetAttempt(t, beta, alpha.Connector, a)
			} else {
				resetAttempt(t, alpha.Connector, beta, b)
			}
			agreed := func() bool {
				return a.State() == dlru.StateActive && b.State() == dlru.StateActive &&
					a.AttemptOf(beta.ID()) == b.Attempt() && b.AttemptOf(alpha.ID()) == a.Attempt()
			}
			if !eventually(4*time.Second, agreed) {
				t.Fatal("the replicas did not agree after the reset")
			}
			attemptA, attemptB := a.Attempt(), b.Attempt()
			keys := []string{keyOwnedBy(a, "key", alpha.ID()), keyOwnedBy(a, "key", beta.ID())}
			for _, key := range keys {
				err := a.Store(ctx, key, []byte("v"))
				assert.NoError(err)
			}

			close(alpha.release)
			time.Sleep(300 * time.Millisecond)
			assert.Zero(alpha.rejoins.Load())
			assert.Equal(attemptA, a.Attempt())
			assert.Equal(attemptB, b.Attempt())
			for _, key := range keys {
				_, ok, err := a.Load(ctx, key)
				assert.NoError(err)
				assert.True(ok)
			}
		})
	}
}

// TestDLRU_CloseBesideStalledPeer checks that a peer that acks a goodbye and does not answer it does not hold up Close.
func TestDLRU_CloseBesideStalledPeer(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	a, b, _, _ := pairOfCaches(t, "close-stalled-peer.dlru")
	b.Seams().Break(dlru.CheckpointGoodbyeReceived)
	defer b.Seams().Resume(dlru.CheckpointGoodbyeReceived)

	start := time.Now()
	err := a.Close(context.Background())
	assert.NoError(err)
	assert.True(time.Since(start) < 4*time.Second, "close took %v", time.Since(start))
	assert.Equal(dlru.StateClosed, a.State())
}

// TestDLRU_ReplacedJoinDoesNotReset checks that a join whose announce is refused does not reset the attempt that has
// since replaced its own.
func TestDLRU_ReplacedJoinDoesNotReset(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	a, b, alpha, beta := pairOfCaches(t, "replaced-join-reset.dlru")
	a.SetTiming(100*time.Millisecond, 0, 0)
	silent := startConn(t, ctx, "replaced-join-reset.dlru") // Keeps the join going by not answering it
	defer silent.Shutdown(context.Background())

	seams := a.Seams()
	base := seams.Visits(dlru.CheckpointBeforeTally)
	seams.Break(dlru.CheckpointBeforeTally)
	resetAttempt(t, beta, alpha.Connector, a)
	if !seams.WaitTimeout(ctx, dlru.CheckpointBeforeTally, 4*time.Second) {
		t.Fatal("the join did not hear its answers")
	}
	err := sendTestAnnounce(ctx, silent, alpha.Connector, 5)
	assert.NoError(err)
	assert.True(b.RemoveAsProbed(alpha.ID())) // So that the other replica refuses the next announce of the attempt
	seams.Resume(dlru.CheckpointBeforeTally)
	seams.Break(dlru.CheckpointBeforeTally)
	if !eventually(4*time.Second, func() bool { return seams.Visits(dlru.CheckpointBeforeTally) >= base+2 }) {
		t.Fatal("the join did not announce again")
	}

	a.Reset(ctx, true)
	replacement := a.Attempt()
	if !eventually(4*time.Second, func() bool { return seams.Visits(dlru.CheckpointBeforeTally) >= base+3 }) {
		t.Fatal("the new attempt did not announce")
	}
	seams.Resume(dlru.CheckpointBeforeTally)
	time.Sleep(300 * time.Millisecond)
	assert.Equal(replacement, a.Attempt())
}
