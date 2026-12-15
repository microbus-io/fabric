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
	"errors"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
)

const protocolTestCacheName = "testcache"

// protocolTestTransport can omit replicas from a join's first multicast while leaving the addressed paths intact.
type protocolTestTransport struct {
	*connector.Connector
	announceTo     string
	beforeAnnounce func(context.Context) error
	omittedOnJoin  atomic.Bool
	dropReset      atomic.Bool
	storeHandled   chan struct{}
}

func (s *protocolTestTransport) Deployment() string {
	if s.announceTo != "" {
		// Exercise the production settlement path while injecting delivery faults on the in-process transport.
		return connector.LOCAL
	}
	return s.Connector.Deployment()
}

func (s *protocolTestTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err != nil {
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	isAnnounce := u.Path == "/dcache/testcache/all" && u.Query().Get("do") == "announce"
	if s.announceTo == "" || !isAnnounce || s.omittedOnJoin.Swap(true) {
		return s.Connector.Publish(ctx, opts...)
	}
	if s.beforeAnnounce != nil {
		err = s.beforeAnnounce(ctx)
		if err != nil {
			return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
		}
	}
	u.Host = s.announceTo + "." + u.Host
	u.Path = "/dcache/testcache/one"
	res, err := s.Connector.Request(ctx, pub.POST(u.String()))
	if err != nil {
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	return pub.NewSoloResponseQueue(pub.NewHTTPResponse(res))
}

func (s *protocolTestTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err != nil {
		return nil, err
	}
	if u.Path == "/dcache/testcache/one" && u.Query().Get("do") == "reset" && s.dropReset.Swap(false) {
		return nil, errors.New("lost reset request")
	}
	return s.Connector.Request(ctx, opts...)
}

func (s *protocolTestTransport) Subscribe(name string, handler sub.HTTPHandler, opts ...sub.Option) error {
	if s.storeHandled == nil {
		return s.Connector.Subscribe(name, handler, opts...)
	}
	return s.Connector.Subscribe(name, func(w http.ResponseWriter, r *http.Request) error {
		err := handler(w, r)
		if r.URL.Path == "/dcache/testcache/one" && r.URL.Query().Get("do") == "store" {
			select {
			case s.storeHandled <- struct{}{}:
			default:
			}
		}
		return err
	}, opts...)
}

func protocolRequestURL(opts []pub.Option) (*url.URL, error) {
	req, err := pub.NewRequest(opts...)
	if err != nil {
		return nil, err
	}
	return url.Parse(req.URL)
}

func newProtocolTestCache(t *testing.T, svc dlru.Service) *dlru.Cache {
	t.Helper()
	c, err := dlru.NewCache(t.Context(), svc, protocolTestCacheName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

func sendTestAnnounce(ctx context.Context, from, to *connector.Connector, attempt uint64) error {
	u := url.URL{
		Scheme: "https",
		Host:   to.ID() + "." + to.Hostname() + ":888",
		Path:   "/dcache/testcache/one",
		RawQuery: url.Values{
			"do":  {"announce"},
			"st":  {"pending"},
			"att": {strconv.FormatUint(attempt, 10)},
			"ver": {"2"},
		}.Encode(),
	}
	_, err := from.Request(ctx, pub.POST(u.String()))
	return err
}

func TestDLRU_LostWriteResetEventuallyFencesLateStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "lost-reset-regression.cache.dlru"
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	sender := &protocolTestTransport{Connector: alpha}
	a := newProtocolTestCache(t, sender)

	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	receiver := &protocolTestTransport{Connector: beta, storeHandled: make(chan struct{}, 1)}
	b := newProtocolTestCache(t, receiver)
	converge(t, a, b)
	if err := b.SetPingInterval(50 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	key := keyOwnedBy(a, "key", beta.ID())

	sender.dropReset.Store(true)
	b.Seams().Break(dlru.CheckpointWriteReceived)
	defer b.Seams().Resume(dlru.CheckpointWriteReceived)
	_ = a.Store(ctx, key, []byte("v1"))
	if sender.dropReset.Load() {
		t.Fatal("the test did not lose the first reset request")
	}
	if !b.Seams().WaitTimeout(ctx, dlru.CheckpointWriteReceived, time.Second) {
		t.Fatal("the original store did not reach the owner")
	}
	if err := b.Store(ctx, key, []byte("v2")); err != nil {
		t.Fatal(err)
	}
	b.Seams().Resume(dlru.CheckpointWriteReceived)
	select {
	case <-receiver.storeHandled:
	case <-time.After(time.Second):
		t.Fatal("the late store handler did not finish")
	}
	if !eventually(5*time.Second, func() bool {
		value, ok, err := b.Load(ctx, key, dlru.NoBump())
		return err == nil && (!ok || string(value) == "v2")
	}) {
		t.Fatal("the late store still serves v1 after v2 completed and the owner rediscovered its peers")
	}
}

func TestDLRU_DeleteAfterConfirmedGoodbyeInvalidates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cons, caches := startCluster(t, ctx, "goodbye-write-regression.cache.dlru", 2)
	a, b := caches[0], caches[1]
	key := keyOwnedBy(a, "key", cons[1].ID())

	a.Seams().Break(dlru.CheckpointBeforeSend)
	defer a.Seams().Resume(dlru.CheckpointBeforeSend)
	result := make(chan error, 1)
	go func() { result <- a.Delete(ctx, key) }()
	if !a.Seams().WaitTimeout(ctx, dlru.CheckpointBeforeSend, time.Second) {
		t.Fatal("the delete did not select the old owner")
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if owner := a.OwnerOf(key); owner != cons[0].ID() {
		t.Fatalf("the goodbye did not transfer ownership, owner=%q", owner)
	}
	if err := a.Store(ctx, key, []byte("fresh")); err != nil {
		t.Fatal(err)
	}
	a.Seams().Resume(dlru.CheckpointBeforeSend)
	select {
	case err := <-result:
		if err != nil {
			t.Errorf("delete after a confirmed goodbye: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the delete did not finish")
	}
	if _, ok, err := a.Load(ctx, key); err != nil || ok {
		t.Fatalf("load after invalidation: hit=%v err=%v", ok, err)
	}
}

func TestDLRU_DelayedAnnounceCannotRestoreDepartedAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cons, caches := startCluster(t, ctx, "late-announce-regression.cache.dlru", 2)
	a, b := caches[0], caches[1]
	if err := a.SetPingInterval(time.Minute); err != nil {
		t.Fatal(err)
	}
	oldAttempt := b.Attempt()

	a.Seams().Break(dlru.CheckpointAnnounceReceived)
	defer a.Seams().Resume(dlru.CheckpointAnnounceReceived)
	result := make(chan error, 1)
	go func() { result <- sendTestAnnounce(ctx, cons[1], cons[0], oldAttempt) }()
	if !a.Seams().WaitTimeout(ctx, dlru.CheckpointAnnounceReceived, time.Second) {
		t.Fatal("the earlier announce did not reach the recipient")
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := a.AttemptOf(cons[1].ID()); got != 0 {
		t.Fatalf("the goodbye did not remove the leaver, attempt=%d", got)
	}
	a.Seams().Resume(dlru.CheckpointAnnounceReceived)
	select {
	case <-result:
	case <-time.After(2 * time.Second):
		t.Fatal("the delayed announce did not finish")
	}
	if got := a.AttemptOf(cons[1].ID()); got != 0 {
		t.Errorf("the delayed announce restored the departed attempt %d", got)
	}
}

func TestDLRU_IncomingAnnounceDoesNotConfirmReciprocalJoin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "reciprocal-announce-regression.cache.dlru"
	cons, caches := startCluster(t, ctx, host, 3)
	for _, cache := range caches {
		if err := cache.SetPingInterval(time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	incumbent := cons[1]
	newcomer := startConn(t, ctx, host)
	t.Cleanup(func() { newcomer.Shutdown(context.Background()) })
	key := keyMovingToNewcomer(t, incumbent.ID(), newcomer.ID(), memberIDs(cons...), memberIDs(append(cons, newcomer)...))

	transport := &protocolTestTransport{
		Connector:  newcomer,
		announceTo: cons[0].ID(),
		beforeAnnounce: func(ctx context.Context) error {
			// Deliver an announce the incumbent sent while pending, after it has already activated.
			return sendTestAnnounce(ctx, incumbent, newcomer, caches[1].Attempt())
		},
	}
	joiner := newProtocolTestCache(t, transport)
	if !eventually(5*time.Second, func() bool { return joiner.State() == dlru.StateActive }) {
		t.Fatal("the join did not activate with all addressed routes available")
	}
	if joiner.OwnerOf(key) == newcomer.ID() && caches[1].OwnerOf(key) == incumbent.ID() {
		t.Errorf("both replicas own %q after activation, joiner=%v incumbent=%v",
			key, joiner.Members(), caches[1].Members())
	}
}

func keyMovingToNewcomer(t *testing.T, incumbent, newcomer string, oldMembers, newMembers []string) string {
	t.Helper()
	for i := range 2_000 {
		key := "key" + strconv.Itoa(i)
		if dlru.OwnerOfIn(key, oldMembers) == incumbent && dlru.OwnerOfIn(key, newMembers) == newcomer {
			return key
		}
	}
	t.Fatal("could not find a key moving from the incumbent to the newcomer")
	return ""
}

type fallbackFailureTransport struct {
	*protocolTestTransport
	failInvalidation atomic.Bool
}

func (s *fallbackFailureTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err != nil {
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	if s.failInvalidation.Load() && u.Query().Get("do") == "invalidate" {
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, errors.New("injected missed invalidation")))
	}
	return s.protocolTestTransport.Publish(ctx, opts...)
}

func (s *fallbackFailureTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err != nil {
		return nil, err
	}
	if s.failInvalidation.Load() && u.Query().Get("do") == "invalidate" {
		return nil, errors.New("injected addressed invalidation error")
	}
	return s.protocolTestTransport.Request(ctx, opts...)
}

func TestDLRU_FailedInvalidationFencesLateStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "failed-invalidation-followup.cache.dlru"
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	sender := &fallbackFailureTransport{
		protocolTestTransport: &protocolTestTransport{Connector: alpha},
	}
	sender.failInvalidation.Store(true)
	a := newProtocolTestCache(t, sender)

	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	receiver := &protocolTestTransport{Connector: beta, storeHandled: make(chan struct{}, 1)}
	b := newProtocolTestCache(t, receiver)
	converge(t, a, b)
	if err := a.SetPingInterval(100 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := b.SetPingInterval(50 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	key := keyOwnedBy(a, "key", beta.ID())

	sender.dropReset.Store(true)
	b.Seams().Break(dlru.CheckpointWriteReceived)
	defer b.Seams().Resume(dlru.CheckpointWriteReceived)
	if err := a.Store(ctx, key, []byte("v1")); err == nil {
		t.Fatal("wanted the invalidation to report its injected failure")
	}
	sender.failInvalidation.Store(false)
	if sender.dropReset.Load() {
		t.Fatal("the test did not lose the first reset request")
	}
	if !b.Seams().WaitTimeout(ctx, dlru.CheckpointWriteReceived, time.Second) {
		t.Fatal("the original store did not reach the owner")
	}
	if err := b.Store(ctx, key, []byte("v2")); err != nil {
		t.Fatal(err)
	}
	b.Seams().Resume(dlru.CheckpointWriteReceived)
	select {
	case <-receiver.storeHandled:
	case <-time.After(time.Second):
		t.Fatal("the late store handler did not finish")
	}
	if !eventually(2*time.Second, func() bool {
		value, ok, err := b.Load(ctx, key, dlru.NoBump())
		return err == nil && (!ok || string(value) == "v2")
	}) {
		t.Fatal("the late store still serves v1 after v2 completed and the owner rediscovered its peers")
	}
}

func TestDLRU_MatchingDigestStillConfirmsKnownMembers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "matching-digest-followup.cache.dlru"
	cons, caches := startCluster(t, ctx, host, 2)
	for _, cache := range caches {
		if err := cache.SetPingInterval(time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	incumbent := cons[1]
	newcomer := startConn(t, ctx, host)
	t.Cleanup(func() { newcomer.Shutdown(context.Background()) })
	key := keyMovingToNewcomer(t, incumbent.ID(), newcomer.ID(), memberIDs(cons...), memberIDs(append(cons, newcomer)...))

	transport := &protocolTestTransport{
		Connector:  newcomer,
		announceTo: cons[0].ID(),
		beforeAnnounce: func(ctx context.Context) error {
			// Deliver an announce the incumbent sent while pending, after it has already activated.
			return sendTestAnnounce(ctx, incumbent, newcomer, caches[1].Attempt())
		},
	}
	joiner := newProtocolTestCache(t, transport)
	if !eventually(5*time.Second, func() bool { return joiner.State() == dlru.StateActive }) {
		t.Fatal("the join did not activate with all addressed routes available")
	}
	if joiner.OwnerOf(key) == newcomer.ID() && caches[1].OwnerOf(key) == incumbent.ID() {
		t.Errorf("both replicas own %q after activation, joiner=%v incumbent=%v",
			key, joiner.Members(), caches[1].Members())
	}
}

type probeFailureTransport struct {
	*protocolTestTransport
	owner     string
	hideOwner atomic.Bool
}

func (s *probeFailureTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	seq := s.protocolTestTransport.Publish(ctx, opts...)
	u, err := protocolRequestURL(opts)
	if err != nil || !s.hideOwner.Load() || u.Query().Get("do") != "ping" {
		return seq
	}
	return func(yield func(*pub.Response) bool) {
		for r := range seq {
			res, err := r.Get()
			if err == nil && frame.Of(res).FromID() == s.owner {
				continue
			}
			if !yield(r) {
				return
			}
		}
	}
}

func (s *probeFailureTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err != nil {
		return nil, err
	}
	action := u.Query().Get("do")
	if s.hideOwner.Load() && (action == "ping" || action == "reset") && strings.HasPrefix(u.Host, s.owner+".") {
		return nil, errors.New("lost addressed probe or reset")
	}
	return s.protocolTestTransport.Request(ctx, opts...)
}

func TestDLRU_ProbeRemovalDoesNotFenceAnUnansweredWrite(t *testing.T) {
	ctx := t.Context()
	const host = "live-removal-verify.cache.dlru"
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	receiver := &protocolTestTransport{Connector: beta, storeHandled: make(chan struct{}, 1)}
	b := newProtocolTestCache(t, receiver)

	gamma := startConn(t, ctx, host)
	t.Cleanup(func() { gamma.Shutdown(context.Background()) })
	g := newProtocolTestCache(t, gamma)

	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	sender := &probeFailureTransport{protocolTestTransport: &protocolTestTransport{Connector: alpha}, owner: beta.ID()}
	a := newProtocolTestCache(t, sender)
	converge(t, a, b, g)
	a.SetTiming(0, 20*time.Millisecond, 0)
	key := keyOwnedBy(a, "key", beta.ID())
	ownerAttempt := b.Attempt()

	b.Seams().Break(dlru.CheckpointWriteReceived)
	defer b.Seams().Resume(dlru.CheckpointWriteReceived)
	result := make(chan error, 1)
	go func() { result <- a.Store(ctx, key, []byte("v1")) }()
	if !b.Seams().WaitTimeout(ctx, dlru.CheckpointWriteReceived, time.Second) {
		t.Fatal("the original write did not reach the owner")
	}

	// Drop only probes and reset requests. The owner remains active and applies the invalidation.
	sender.hideOwner.Store(true)
	a.TriggerDiscover()
	if !eventually(700*time.Millisecond, func() bool { return a.AttemptOf(beta.ID()) == 0 }) {
		t.Fatal("the lost probes did not remove the live owner")
	}
	select {
	case err := <-result:
		if err == nil {
			t.Error("write returned success without fencing the live owner's attempt")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("write did not resolve")
	}

	if b.Attempt() != ownerAttempt || b.State() != dlru.StateActive {
		t.Fatalf("owner stopped serving the original attempt: attempt=%d state=%s", b.Attempt(), b.State())
	}
	if err := b.Store(ctx, key, []byte("v2")); err != nil {
		t.Fatal(err)
	}
	b.Seams().Resume(dlru.CheckpointWriteReceived)
	select {
	case <-receiver.storeHandled:
	case <-time.After(time.Second):
		t.Fatal("the original store did not finish")
	}

	// The failed write may take effect, even over v2, since no reset prompt reaches the owner. The owner heals once
	// its own rediscovery finds that the sender no longer lists it, and rejoins, which clears every shard.
	if err := b.SetPingInterval(50 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// A pending owner misses on every key, so wait for the rejoin to complete before checking the value
	if !eventually(3*time.Second, func() bool {
		return b.State() == dlru.StateActive && b.Attempt() > ownerAttempt
	}) {
		t.Fatal("the owner did not rejoin on a newer attempt")
	}
	value, ok, err := b.Load(ctx, key, dlru.NoBump())
	if err != nil || (ok && string(value) != "v2") {
		t.Errorf("the unfenced write still serves v1 after the owner rejoined: value=%q hit=%v err=%v", value, ok, err)
	}
}

// holdAnnounceTransport holds a joiner's announce broadcasts until released, reporting each one's attempt.
type holdAnnounceTransport struct {
	*connector.Connector
	ready   chan uint64
	release chan struct{}
}

func (s *holdAnnounceTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err == nil && u.Path == "/dcache/testcache/all" && u.Query().Get("do") == "announce" {
		attempt, _ := strconv.ParseUint(u.Query().Get("att"), 10, 64)
		s.ready <- attempt
		<-s.release
	}
	return s.Connector.Publish(ctx, opts...)
}

// TestDLRU_RejectedAnnounceCannotConfirmOwnership checks that a joiner whose attempt an incumbent has removed does not
// count the incumbent's refusal of that attempt as an answer, and activates only on a new attempt the incumbent
// accepted.
func TestDLRU_RejectedAnnounceCannotConfirmOwnership(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "rejected-announce-regression.cache.dlru"
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	sender := &probeFailureTransport{protocolTestTransport: &protocolTestTransport{Connector: alpha}, owner: beta.ID()}
	a := newProtocolTestCache(t, sender)
	a.SetTiming(0, 20*time.Millisecond, 0)
	joining := &holdAnnounceTransport{Connector: beta, ready: make(chan uint64, 4), release: make(chan struct{})}
	released := false
	release := func() {
		if !released {
			released = true
			close(joining.release)
		}
	}
	defer release()
	type joinResult struct {
		cache *dlru.Cache
		err   error
	}
	result := make(chan joinResult, 1)
	go func() {
		b, err := dlru.NewCache(ctx, joining, protocolTestCacheName)
		result <- joinResult{b, err}
	}()
	var attempt uint64
	select {
	case attempt = <-joining.ready:
	case <-time.After(time.Second):
		t.Fatal("did not receive the pending joiner's announce")
	}

	// The incumbent learns of the joiner's attempt, then removes it after its probes fail
	err := sendTestAnnounce(ctx, beta, alpha, attempt)
	if err != nil {
		t.Fatal(err)
	}
	if a.AttemptOf(beta.ID()) != attempt {
		t.Fatal("the incumbent did not initially know the joiner")
	}
	sender.hideOwner.Store(true)
	a.TriggerDiscover()
	if !eventually(700*time.Millisecond, func() bool { return a.AttemptOf(beta.ID()) == 0 }) {
		t.Fatal("the incumbent did not remove the pending joiner")
	}
	sender.hideOwner.Store(false)

	// The joiner's broadcast of the removed attempt is refused, so it must announce a new attempt
	release()
	var b *dlru.Cache
	select {
	case joined := <-result:
		if joined.err != nil {
			t.Fatal(joined.err)
		}
		b = joined.cache
		t.Cleanup(func() { b.Close(context.Background()) })
	case <-time.After(3 * time.Second):
		t.Fatal("new cache did not finish")
	}
	if !eventually(3*time.Second, func() bool { return b.State() == dlru.StateActive }) {
		t.Fatal("the joiner did not activate")
	}
	if b.Attempt() == attempt || a.AttemptOf(beta.ID()) != b.Attempt() {
		t.Fatalf("the joiner activated on attempt %d, removed attempt %d, incumbent knows %d",
			b.Attempt(), attempt, a.AttemptOf(beta.ID()))
	}
	key := keyOwnedBy(b, "key", beta.ID())
	err = a.Store(ctx, key, []byte("v1"))
	if err != nil {
		t.Fatal(err)
	}
	err = b.Store(ctx, key, []byte("v2"))
	if err != nil {
		t.Fatal(err)
	}
	value, ok, err := a.Load(ctx, key)
	if err != nil || (ok && string(value) != "v2") {
		t.Errorf("the incumbent serves %q after the joiner stored v2, hit=%v err=%v", value, ok, err)
	}
}

// holdJoinReplyTransport holds a joiner's announce broadcast at the answer from one peer until released.
type holdJoinReplyTransport struct {
	*connector.Connector
	peer    string
	ready   chan struct{}
	release chan struct{}
}

func (s *holdJoinReplyTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	seq := s.Connector.Publish(ctx, opts...)
	u, err := protocolRequestURL(opts)
	if err != nil || u.Path != "/dcache/testcache/all" || u.Query().Get("do") != "announce" {
		return seq
	}
	return func(yield func(*pub.Response) bool) {
		for r := range seq {
			res, err := r.Get()
			if err == nil && frame.Of(res).FromID() == s.peer {
				select {
				case <-s.ready:
				default:
					close(s.ready)
				}
				<-s.release
			}
			if !yield(r) {
				return
			}
		}
	}
}

// TestDLRU_AnnounceAnswerCannotResurrectAConfirmedLeaver checks that an answer to a joiner's announce, delivered after
// its sender's goodbye, does not put the departed sender back in the joiner's view.
func TestDLRU_AnnounceAnswerCannotResurrectAConfirmedLeaver(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "join-answer-regression.cache.dlru"
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	a := newProtocolTestCache(t, alpha)
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	receiver := &holdJoinReplyTransport{
		Connector: beta, peer: alpha.ID(), ready: make(chan struct{}), release: make(chan struct{}),
	}
	released := false
	release := func() {
		if !released {
			released = true
			close(receiver.release)
		}
	}
	defer release()
	type joinResult struct {
		cache *dlru.Cache
		err   error
	}
	result := make(chan joinResult, 1)
	go func() {
		b, err := dlru.NewCache(ctx, receiver, protocolTestCacheName)
		result <- joinResult{cache: b, err: err}
	}()
	select {
	case <-receiver.ready:
	case <-time.After(time.Second):
		t.Fatal("announce reply did not reach the joiner")
	}
	err := a.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	select {
	case joined := <-result:
		if joined.err != nil {
			t.Fatal(joined.err)
		}
		b := joined.cache
		t.Cleanup(func() { b.Close(context.Background()) })
		if !eventually(3*time.Second, func() bool { return b.State() == dlru.StateActive }) {
			t.Fatal("the joiner did not activate")
		}
		if attempt := b.AttemptOf(alpha.ID()); attempt != 0 {
			t.Errorf("the delayed answer re-added a replica whose goodbye had completed, attempt=%d", attempt)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("new cache did not finish")
	}
}

// TestDLRU_JoinHearsPeerRemovedForFailedProbes checks that a replica that removed a live peer for failing its probes,
// and then reset, counts that peer's answers to its new announce. Ignoring them left the joiner short of the view that
// every other answer reported, so it never activated.
func TestDLRU_JoinHearsPeerRemovedForFailedProbes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "probe-removed-join-regression.cache.dlru"
	var caches []*dlru.Cache
	var ids []string
	for range 3 {
		con := startConn(t, ctx, host)
		t.Cleanup(func() { con.Shutdown(context.Background()) })
		caches = append(caches, newProtocolTestCache(t, con))
		ids = append(ids, con.ID())
	}
	converge(t, caches...)
	joiner, probed := caches[0], ids[1]
	attempt := caches[1].Attempt()
	if !joiner.RemoveAsProbed(probed) {
		t.Fatal("the peer was not removed")
	}
	joiner.Reset(ctx, false)
	slices.Sort(ids)
	activated := eventually(5*time.Second, func() bool {
		return joiner.State() == dlru.StateActive && slices.Equal(joiner.Members(), ids)
	})
	if !activated {
		t.Fatalf("the joiner did not activate with every replica, state=%s members=%v", joiner.State(), joiner.Members())
	}
	got := joiner.AttemptOf(probed)
	if got != attempt {
		t.Errorf("the probed peer is known at attempt %d, want %d", got, attempt)
	}
}

// cutOffTransport can cut its replica off from its peers, as a disconnected NATS client is: its requests fail and
// its broadcasts get no answers, and its subscriptions are taken off the bus.
type cutOffTransport struct {
	*connector.Connector
	cut atomic.Bool
}

func (s *cutOffTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	if s.cut.Load() {
		return func(func(*pub.Response) bool) {}
	}
	return s.Connector.Publish(ctx, opts...)
}

func (s *cutOffTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	if s.cut.Load() {
		return nil, errors.New("cut off")
	}
	return s.Connector.Request(ctx, opts...)
}

// setCutOff cuts the replica off, or reconnects it.
func (s *cutOffTransport) setCutOff(t *testing.T, cut bool) {
	if cut {
		s.cut.Store(true)
	}
	for _, name := range []string{"DcacheTestcacheAll", "DcacheTestcacheOne"} {
		var err error
		if cut {
			err = s.DeactivateSubscription(t.Context(), name)
		} else {
			err = s.ActivateSubscription(name)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !cut {
		s.cut.Store(false)
	}
}

// TestDLRU_PromptedResetAfterCutOffClearsTheCache checks that a replica that was cut off, removed its peers and
// accepted their keys, and is then prompted to reset the attempt of a write it left unanswered, clears the whole
// cache, also long after. A reset that cleared only its own shard dropped the writes it accepted, and the values they
// superseded at their owners came back. Every rediscovery is held, except where the test runs one, so that only the
// prompt can reset the cut-off replica.
func TestDLRU_PromptedResetAfterCutOffClearsTheCache(t *testing.T) {
	t.Parallel()
	for _, expire := range []bool{false, true} {
		name := "fresh"
		if expire {
			name = "expired"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			host := "cutoff-prompt-" + name + "-regression.cache.dlru"
			var caches []*dlru.Cache
			var transports []*cutOffTransport
			for range 3 {
				con := startConn(t, ctx, host)
				t.Cleanup(func() { con.Shutdown(context.Background()) })
				transport := &cutOffTransport{Connector: con}
				c := newProtocolTestCache(t, transport)
				err := c.SetPingInterval(time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				caches = append(caches, c)
				transports = append(transports, transport)
			}
			converge(t, caches...)
			for _, c := range caches {
				c.Seams().Break(dlru.CheckpointBeforeDiscover)
				defer c.Seams().Resume(dlru.CheckpointBeforeDiscover)
			}
			alpha, beta, cut := caches[0], caches[1], caches[2]
			alphaID, betaID, cutID := transports[0].ID(), transports[1].ID(), transports[2].ID()
			alphaKey := keyOwnedBy(alpha, "alpha", alphaID)
			cutKey := keyOwnedBy(alpha, "cut", cutID)
			err := alpha.Store(ctx, alphaKey, []byte("v1"))
			if err != nil {
				t.Fatal(err)
			}

			// alpha's write to the cut-off replica goes unanswered. Each side then drops the other, as their failed
			// probes would.
			transports[2].setCutOff(t, true)
			err = alpha.Store(ctx, cutKey, []byte("unanswered"))
			if err == nil {
				t.Fatal("wanted an unknown outcome")
			}
			alpha.RemoveAsProbed(cutID)
			cut.RemoveAsProbed(alphaID)
			cut.RemoveAsProbed(betaID)

			// Alone, the cut-off replica owns alpha's key and accepts a newer value
			err = cut.Store(ctx, alphaKey, []byte("v2"))
			if err != nil {
				t.Fatal(err)
			}
			if expire {
				// The cut-off replica rediscovers alone for longer than the records of goodbyes are kept
				err = cut.SetPingInterval(10 * time.Millisecond)
				if err != nil {
					t.Fatal(err)
				}
				visits := cut.Seams().Visits(dlru.CheckpointBeforeDiscover)
				cut.Seams().Resume(dlru.CheckpointBeforeDiscover)
				if !eventually(3*time.Second, func() bool {
					return cut.Seams().Visits(dlru.CheckpointBeforeDiscover) >= visits+10
				}) {
					t.Fatal("the cut-off replica did not rediscover")
				}
				cut.Seams().Break(dlru.CheckpointBeforeDiscover)
				if !cut.Seams().WaitTimeout(ctx, dlru.CheckpointBeforeDiscover, time.Second) {
					t.Fatal("the cut-off replica did not stop rediscovering")
				}
			}

			// Once reconnected, only alpha's prompt can reset it
			transports[2].setCutOff(t, false)
			attempt := cut.Attempt()
			alpha.PromptReset(ctx, cut)
			if !eventually(3*time.Second, func() bool { return cut.Attempt() != attempt }) {
				t.Fatal("the prompt did not reach the cut-off replica")
			}
			converged := eventually(5*time.Second, func() bool {
				for _, c := range caches {
					if c.State() != dlru.StateActive || len(c.Members()) != 3 {
						return false
					}
				}
				return true
			})
			if !converged {
				t.Fatal("the replicas did not converge")
			}

			// v2 was stored after v1, so v1 must not be served
			value, ok, err := beta.Load(ctx, alphaKey, dlru.NoBump())
			if err != nil {
				t.Fatal(err)
			}
			if ok && string(value) != "v2" {
				t.Errorf("a value superseded during the cut-off came back: %q", value)
			}
		})
	}
}

// TestDLRU_ResolvedSplitDoesNotClearAgain checks that once a rejoin has cleared the cache, the members its replica
// left out before no longer count against it, so a later reset of that replica clears only its own shard.
func TestDLRU_ResolvedSplitDoesNotClearAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "resolved-split-regression.cache.dlru"
	var caches []*dlru.Cache
	var ids []string
	for range 3 {
		con := startConn(t, ctx, host)
		t.Cleanup(func() { con.Shutdown(context.Background()) })
		c := newProtocolTestCache(t, con)
		caches = append(caches, c)
		ids = append(ids, con.ID())
	}
	converge(t, caches...)
	for _, c := range caches {
		c.Seams().Break(dlru.CheckpointBeforeDiscover)
		defer c.Seams().Resume(dlru.CheckpointBeforeDiscover)
	}
	replica, healthy := caches[0], caches[2]
	sorted := slices.Sorted(slices.Values(ids))
	agreed := func() bool {
		for _, c := range caches {
			if c.State() != dlru.StateActive || !slices.Equal(c.Members(), sorted) {
				return false
			}
		}
		return true
	}

	// The replica leaves a live member out, and a rejoin resolves it by clearing the cache
	replica.RemoveAsProbed(ids[1])
	replica.Reset(ctx, true)
	if !eventually(5*time.Second, agreed) {
		t.Fatal("the rejoin did not converge")
	}

	// A later reset of the replica must not clear the healthy member's keys
	key := keyOwnedBy(healthy, "healthy", ids[2])
	err := healthy.Store(ctx, key, []byte("keep"))
	if err != nil {
		t.Fatal(err)
	}
	replica.Reset(ctx, false)
	if !eventually(5*time.Second, agreed) {
		t.Fatal("the reset did not converge")
	}
	value, ok, err := healthy.Load(ctx, key, dlru.NoBump())
	if err != nil || !ok || string(value) != "keep" {
		t.Errorf("the reset cleared a healthy member's key: value=%q hit=%v err=%v", value, ok, err)
	}
}

// TestDLRU_UnreachableOwnerKeepsRecoveryRecord checks recovery when the omitted replica can still hold an old value.
// The reachable replicas can agree without it, and a clearing announce can miss it.
func TestDLRU_UnreachableOwnerKeepsRecoveryRecord(t *testing.T) {
	t.Parallel()
	for _, afterClear := range []bool{false, true} {
		name := "rediscovery"
		if afterClear {
			name = "clearing-rejoin"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			host := "unreachable-owner-" + name + ".cache.dlru"
			alphaConn := startConn(t, ctx, host)
			t.Cleanup(func() { alphaConn.Shutdown(context.Background()) })
			alpha := newProtocolTestCache(t, alphaConn)
			betaConn := startConn(t, ctx, host)
			t.Cleanup(func() { betaConn.Shutdown(context.Background()) })
			beta := newProtocolTestCache(t, betaConn)
			ownerConn := startConn(t, ctx, host)
			t.Cleanup(func() { ownerConn.Shutdown(context.Background()) })
			transport := &cutOffTransport{Connector: ownerConn}
			owner := newProtocolTestCache(t, transport)
			converge(t, alpha, beta, owner)
			for _, c := range []*dlru.Cache{alpha, beta, owner} {
				c.Seams().Break(dlru.CheckpointBeforeDiscover)
				defer c.Seams().Resume(dlru.CheckpointBeforeDiscover)
			}

			alphaID, betaID, ownerID := alphaConn.ID(), betaConn.ID(), ownerConn.ID()
			var key string
			for i := 0; ; i++ {
				key = "superseded" + strconv.Itoa(i)
				if owner.OwnerOf(key) == ownerID && dlru.OwnerOfIn(key, []string{alphaID, betaID}) == alphaID {
					break
				}
			}
			if err := owner.Store(ctx, key, []byte("v1")); err != nil {
				t.Fatal(err)
			}

			transport.setCutOff(t, true)
			if !alpha.RemoveAsProbed(ownerID) || !beta.RemoveAsProbed(ownerID) {
				t.Fatal("the reachable replicas did not remove the owner")
			}
			if err := alpha.Store(ctx, key, []byte("v2")); err != nil {
				t.Fatal(err)
			}

			if afterClear {
				alpha.Reset(ctx, true)
				if !eventually(3*time.Second, func() bool {
					return alpha.State() == dlru.StateActive && len(alpha.Members()) == 2
				}) {
					t.Fatal("alpha did not rejoin the reachable replica")
				}
			} else {
				alpha.Seams().Resume(dlru.CheckpointBeforeDiscover)
				alpha.Discover(ctx)
				alpha.Seams().Break(dlru.CheckpointBeforeDiscover)
			}

			// Beta leaves after the owner can hear its goodbye. Alpha resets before either replica rediscovers
			// the differing views.
			transport.setCutOff(t, false)
			if err := beta.Close(ctx); err != nil {
				t.Fatal(err)
			}
			attempt := alpha.Attempt()
			if afterClear {
				alpha.Reset(ctx, false)
			} else {
				owner.PromptReset(ctx, alpha) // It still lists alpha
			}
			if !eventually(3*time.Second, func() bool {
				return alpha.Attempt() != attempt && alpha.State() == dlru.StateActive && len(alpha.Members()) == 2
			}) {
				t.Fatal("alpha did not reset and converge")
			}

			value, ok, err := alpha.Load(ctx, key, dlru.NoBump())
			if err != nil {
				t.Fatal(err)
			}
			if ok && string(value) != "v2" {
				t.Errorf("a superseded value came back: %q", value)
			}
		})
	}
}

// TestDLRU_ExpiredBulkDeletesDoNotMutate checks that Clear and the predicate deletes send nothing for a context that
// is already done.
func TestDLRU_ExpiredBulkDeletesDoNotMutate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	con := startConn(t, ctx, "expired-clear-regression.cache.dlru")
	t.Cleanup(func() { con.Shutdown(context.Background()) })
	c := newProtocolTestCache(t, con)
	for _, tc := range []struct {
		name   string
		delete func(context.Context) error
	}{
		{"clear", c.Clear},
		{"prefix", func(ctx context.Context) error { return c.DeletePrefix(ctx, "keep") }},
		{"contains", func(ctx context.Context) error { return c.DeleteContains(ctx, "keep") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := c.Store(ctx, "keep", []byte("value"))
			if err != nil {
				t.Fatal(err)
			}
			expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
			defer cancel()
			err = tc.delete(expired)
			if err == nil {
				t.Error("bulk delete with an expired context reported success")
			}
			if !c.LocalCache().Exists("keep") {
				t.Error("bulk delete with an expired context erased the key")
			}
		})
	}
}

// loseClearTransport delivers a Clear only to its own replica, as if every peer were gone.
type loseClearTransport struct {
	*connector.Connector
}

func (s *loseClearTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err != nil || u.Path != "/dcache/testcache/all" || u.Query().Get("do") != "clear" {
		return s.Connector.Publish(ctx, opts...)
	}
	u.Host = s.ID() + "." + u.Host
	u.Path = "/dcache/testcache/one"
	res, err := s.Connector.Request(ctx, pub.DELETE(u.String()))
	if err != nil {
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	return pub.NewSoloResponseQueue(pub.NewHTTPResponse(res))
}

// TestDLRU_ClearTakesSilentPeersToBeGone checks that a Clear that its peers do not answer succeeds, taking them to be
// gone, and sends no follow-up to them.
func TestDLRU_ClearTakesSilentPeersToBeGone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "silent-peers-regression.cache.dlru"
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	b := newProtocolTestCache(t, beta)
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	a := newProtocolTestCache(t, &loseClearTransport{Connector: alpha})
	converge(t, a, b)
	key := keyOwnedBy(a, "key", beta.ID())
	err := b.Store(ctx, key, []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	err = a.Clear(ctx)
	if err != nil {
		t.Errorf("clear with a silent peer failed: %v", err)
	}
	if !b.LocalCache().Exists(key) {
		t.Error("the silent peer was reached after all, so the test checked nothing")
	}
}

// loseResetTransport fails every reset prompt its replica sends.
type loseResetTransport struct {
	*connector.Connector
}

func (s *loseResetTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err != nil {
		return nil, err
	}
	if u.Path == "/dcache/testcache/one" && u.Query().Get("do") == "reset" {
		return nil, errors.New("reset undelivered before the sender crashed")
	}
	return s.Connector.Request(ctx, opts...)
}

// TestDLRU_LateWriteOfACrashedSenderIsRefused checks that a write its owner reaches only after the sender stopped
// waiting is refused, even when the sender's reset prompt never arrived and the sender crashed, so no reset fences it.
func TestDLRU_LateWriteOfACrashedSenderIsRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "crashed-sender-regression.cache.dlru"
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	receiver := &protocolTestTransport{Connector: beta, storeHandled: make(chan struct{}, 1)}
	b := newProtocolTestCache(t, receiver)
	gamma := startConn(t, ctx, host)
	t.Cleanup(func() { gamma.Shutdown(context.Background()) })
	g := newProtocolTestCache(t, gamma)
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	a := newProtocolTestCache(t, &loseResetTransport{alpha})
	converge(t, a, b, g)
	key := keyOwnedBy(a, "key", beta.ID())

	// v1 reaches its owner but is held there past the sender's deadline, and its reset prompt is lost
	b.Seams().Break(dlru.CheckpointWriteReceived)
	defer b.Seams().Resume(dlru.CheckpointWriteReceived)
	err := a.Store(ctx, key, []byte("v1"))
	if err == nil {
		t.Fatal("wanted an unknown outcome")
	}
	if !b.Seams().WaitTimeout(ctx, dlru.CheckpointWriteReceived, time.Second) {
		t.Fatal("v1 never reached the owner")
	}

	// The sender crashes, v2 is stored, and only then does v1 proceed
	a.Seams().Inject(dlru.FaultSkipGoodbye)
	err = a.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Without the goodbye, the owner still lists the sender, so only v1's deadline can refuse it
	if a.Seams().Trips(dlru.FaultSkipGoodbye) != 1 {
		t.Fatal("the sender said goodbye")
	}
	err = b.Store(ctx, key, []byte("v2"))
	if err != nil {
		t.Fatal(err)
	}
	b.Seams().Resume(dlru.CheckpointWriteReceived)
	select {
	case <-receiver.storeHandled:
	case <-time.After(time.Second):
		t.Fatal("v1 did not finish")
	}
	value, ok, err := b.Load(ctx, key, dlru.NoBump())
	if err != nil || !ok || string(value) != "v2" {
		t.Errorf("the late v1 of a crashed sender replaced v2: value=%q hit=%v err=%v", value, ok, err)
	}
}

// holdAnnounceBroadcastsTransport drops its replica's first announce broadcast, so that the replica activates alone
// and its peers learn of it only from announces the test sends later, as when their handlers run late.
type holdAnnounceBroadcastsTransport struct {
	*connector.Connector
	dropped atomic.Bool
}

func (s *holdAnnounceBroadcastsTransport) Deployment() string { return connector.LOCAL }

func (s *holdAnnounceBroadcastsTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err == nil && u.Path == "/dcache/testcache/all" && u.Query().Get("do") == "announce" && !s.dropped.Swap(true) {
		return func(func(*pub.Response) bool) {}
	}
	return s.Connector.Publish(ctx, opts...)
}

// TestDLRU_LateAnnouncesAfterSoloActivationsClear checks that two replicas that each activated alone, and wrote the
// same key, clear the cache once their late announces make their views agree, rather than keep the older value at
// the key's owner.
func TestDLRU_LateAnnouncesAfterSoloActivationsClear(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "solo-activations-regression.cache.dlru"
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	a := newProtocolTestCache(t, &holdAnnounceBroadcastsTransport{Connector: alpha})
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	b := newProtocolTestCache(t, &holdAnnounceBroadcastsTransport{Connector: beta})
	if len(a.Members()) != 1 || len(b.Members()) != 1 {
		t.Fatalf("both replicas should have activated alone, a=%v b=%v", a.Members(), b.Members())
	}
	key := keyMovingToNewcomer(t, beta.ID(), alpha.ID(), []string{beta.ID()}, []string{alpha.ID(), beta.ID()})
	err := a.Store(ctx, key, []byte("v1"))
	if err != nil {
		t.Fatal(err)
	}
	err = b.Store(ctx, key, []byte("v2"))
	if err != nil {
		t.Fatal(err)
	}

	// The late announces make the views agree, which leaves no disagreement for rediscovery to find
	attemptA, attemptB := a.Attempt(), b.Attempt()
	err = sendTestAnnounce(ctx, alpha, beta, attemptA)
	if err != nil {
		t.Fatal(err)
	}
	err = sendTestAnnounce(ctx, beta, alpha, attemptB)
	if err != nil {
		t.Fatal(err)
	}
	if !eventually(4*time.Second, func() bool {
		return a.Attempt() > attemptA && a.State() == dlru.StateActive && b.State() == dlru.StateActive &&
			len(a.Members()) == 2 && len(b.Members()) == 2
	}) {
		t.Fatalf("the replicas did not rejoin and converge, a=%v b=%v", a.Members(), b.Members())
	}
	value, ok, err := a.Load(ctx, key, dlru.NoBump())
	if err != nil || (ok && string(value) != "v2") {
		t.Errorf("v1 survived late announces and agreement: value=%q hit=%v err=%v", value, ok, err)
	}
}

// incumbentsOnlyTransport holds its replica's first announce until released, and delivers every announce only to
// the incumbents, so that two such joiners never hear each other while the incumbents hear both.
type incumbentsOnlyTransport struct {
	*connector.Connector
	incumbents []*connector.Connector
	started    chan uint64
	release    chan struct{}
	first      atomic.Bool
}

func (s *incumbentsOnlyTransport) Deployment() string { return connector.LOCAL }

func (s *incumbentsOnlyTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err != nil || u.Path != "/dcache/testcache/all" || u.Query().Get("do") != "announce" {
		return s.Connector.Publish(ctx, opts...)
	}
	if !s.first.Swap(true) {
		attempt, _ := strconv.ParseUint(u.Query().Get("att"), 10, 64)
		s.started <- attempt
		<-s.release
	}
	return func(yield func(*pub.Response) bool) {
		for _, incumbent := range s.incumbents {
			target := *u
			target.Host = incumbent.ID() + "." + u.Host
			target.Path = "/dcache/testcache/one"
			res, err := s.Connector.Request(ctx, pub.POST(target.String()))
			if err != nil {
				if !yield(pub.NewErrorResponse(nil, err)) {
					return
				}
			} else if !yield(pub.NewHTTPResponse(res)) {
				return
			}
		}
	}
}

// TestDLRU_ConflictingViewsKeepJoinersPending checks that two joiners that each hear the incumbents but never each
// other never both activate. One may activate while the incumbents' views still lack the other, but the other then
// hears views that list a joiner it does not know, and stays pending however long its repeats go on.
func TestDLRU_ConflictingViewsKeepJoinersPending(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "conflicting-joins-regression.cache.dlru"
	incumbents, incumbentCaches := startCluster(t, ctx, host, 2)
	for _, cache := range incumbentCaches {
		err := cache.SetPingInterval(time.Minute)
		if err != nil {
			t.Fatal(err)
		}
	}
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	type joinResult struct {
		cache *dlru.Cache
		err   error
	}
	start := func() (chan uint64, chan joinResult) {
		con := startConn(t, ctx, host)
		t.Cleanup(func() { con.Shutdown(context.Background()) })
		svc := &incumbentsOnlyTransport{
			Connector: con, incumbents: incumbents, started: make(chan uint64, 1), release: release,
		}
		result := make(chan joinResult, 1)
		go func() {
			cache, err := dlru.NewCache(ctx, svc, protocolTestCacheName)
			result <- joinResult{cache, err}
		}()
		return svc.started, result
	}
	aStarted, aResult := start()
	bStarted, bResult := start()
	for _, started := range []chan uint64{aStarted, bStarted} {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("a joiner did not announce")
		}
	}
	close(release)
	var joiners []*dlru.Cache
	for _, result := range []chan joinResult{aResult, bResult} {
		select {
		case v := <-result:
			if v.err != nil {
				t.Fatal(v.err)
			}
			t.Cleanup(func() { v.cache.Close(context.Background()) })
			v.cache.SetTiming(100*time.Millisecond, 0, 0)
			joiners = append(joiners, v.cache)
		case <-time.After(3 * time.Second):
			t.Fatal("a joiner's cache did not start")
		}
	}
	if !eventually(3*time.Second, func() bool {
		return len(incumbentCaches[0].Members()) == 4 && len(incumbentCaches[1].Members()) == 4
	}) {
		t.Fatalf("the incumbents did not learn of both joiners: %v", incumbentCaches[0].Members())
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if joiners[0].State() == dlru.StateActive && joiners[1].State() == dlru.StateActive {
			t.Fatalf("both joiners activated without hearing each other: %v and %v",
				joiners[0].Members(), joiners[1].Members())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// holdAfterGoodbyeTransport holds a closing cache after its goodbye has been sent, before it unsubscribes.
type holdAfterGoodbyeTransport struct {
	*connector.Connector
	sent    chan struct{}
	release chan struct{}
}

func (s *holdAfterGoodbyeTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err != nil || u.Query().Get("do") != "goodbye" {
		return s.Connector.Publish(ctx, opts...)
	}
	var responses []*pub.Response
	for r := range s.Connector.Publish(ctx, opts...) {
		responses = append(responses, r)
	}
	close(s.sent)
	<-s.release
	return func(yield func(*pub.Response) bool) {
		for _, r := range responses {
			if !yield(r) {
				return
			}
		}
	}
}

// TestDLRU_LeavingReplicaRefusesAnnounce checks that a replica that has said goodbye, and is still subscribed, refuses
// the announce of a joiner that subscribed too late to hear the goodbye, so that the joiner does not take the leaver
// into its view.
func TestDLRU_LeavingReplicaRefusesAnnounce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "leaving-refuses-announce.cache.dlru"
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	leaver := &holdAfterGoodbyeTransport{Connector: alpha, sent: make(chan struct{}), release: make(chan struct{})}
	a := newProtocolTestCache(t, leaver)
	if !eventually(3*time.Second, func() bool { return a.State() == dlru.StateActive }) {
		t.Fatal("the leaver did not activate")
	}

	// The leaver says goodbye to no one, and is held subscribed
	closed := make(chan error, 1)
	go func() { closed <- a.Close(ctx) }()
	released := false
	release := func() {
		if !released {
			released = true
			close(leaver.release)
		}
	}
	defer release()
	select {
	case <-leaver.sent:
	case <-time.After(3 * time.Second):
		t.Fatal("the goodbye was not sent")
	}

	// A joiner that missed the goodbye announces while the leaver is still subscribed
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	b := newProtocolTestCache(t, beta)
	if !eventually(3*time.Second, func() bool { return b.State() == dlru.StateActive }) {
		t.Fatal("the joiner did not activate")
	}
	if attempt := b.AttemptOf(alpha.ID()); attempt != 0 {
		t.Errorf("the joiner took a leaving replica into its view, attempt=%d", attempt)
	}
	release()
	err := <-closed
	if err != nil {
		t.Fatal(err)
	}
}

// unknownActionTransport sends its next store under an action the owner does not know.
type unknownActionTransport struct {
	*connector.Connector
	mangle atomic.Bool
}

func (s *unknownActionTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err == nil && u.Query().Get("do") == "store" && s.mangle.Swap(false) {
		q := u.Query()
		q.Set("do", "unknown")
		u.RawQuery = q.Encode()
		opts = append(opts, pub.URL(u.String()))
	}
	return s.Connector.Request(ctx, opts...)
}

// TestDLRU_WriteAppliedOnlyOnOK checks that a store the owner answers with a status other than 200, such as the 501 of
// an action it does not know, counts as not applied, so that the value it was to replace is invalidated rather than
// left to be read.
func TestDLRU_WriteAppliedOnlyOnOK(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "write-applied-only-on-ok.cache.dlru"
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	sender := &unknownActionTransport{Connector: alpha}
	a := newProtocolTestCache(t, sender)
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	b := newProtocolTestCache(t, beta)
	if !eventually(3*time.Second, func() bool {
		return a.State() == dlru.StateActive && b.State() == dlru.StateActive && len(a.Members()) == 2
	}) {
		t.Fatal("the replicas did not form one cache")
	}

	// A key that the other replica owns
	key := ""
	for i := 0; key == ""; i++ {
		if k := "k" + strconv.Itoa(i); a.OwnerOf(k) == beta.ID() {
			key = k
		}
	}
	err := a.Store(ctx, key, []byte("v1"))
	if err != nil {
		t.Fatal(err)
	}
	sender.mangle.Store(true)
	err = a.Store(ctx, key, []byte("v2"))
	if err != nil {
		t.Fatal(err)
	}
	value, ok, err := a.Load(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Errorf("a store that was not applied left %q to be read", value)
	}
}

// TestDLRU_LateClearingAnnounceOfDroppedAttempt checks that a clearing announce that is delivered late, after its
// sender was dropped at that very attempt, does not bring the sender back: it has not cleared its shard since, so it
// may hold what was superseded in the meantime.
func TestDLRU_LateClearingAnnounceOfDroppedAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a, b, alpha, beta := pairOfCaches(t, "late-clearing-announce.cache.dlru")
	for _, c := range []*dlru.Cache{a, b} {
		c.Seams().Break(dlru.CheckpointBeforeDiscover)
		defer c.Seams().Resume(dlru.CheckpointBeforeDiscover)
	}
	b.Reset(ctx, true)
	if !eventually(4*time.Second, func() bool {
		return b.State() == dlru.StateActive && a.AttemptOf(beta.ID()) == b.Attempt()
	}) {
		t.Fatal("the rejoin did not converge")
	}
	key := keyOwnedBy(a, "key", beta.ID())
	if err := a.Store(ctx, key, []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if !a.RemoveAsProbed(beta.ID()) {
		t.Fatal("the peer was not dropped")
	}
	if err := a.Store(ctx, key, []byte("v2")); err != nil {
		t.Fatal(err)
	}

	u := "https://" + alpha.ID() + "." + alpha.Hostname() + ":888/dcache/testcache/one?do=announce&st=pending&clear=true&ver=2"
	_, err := beta.Request(ctx, pub.POST(u+"&att="+strconv.FormatUint(b.Attempt(), 10)))
	if err != nil {
		t.Fatal(err)
	}
	if a.AttemptOf(beta.ID()) != 0 {
		t.Error("the late announce brought the dropped peer back")
	}
	value, ok, err := a.Load(ctx, key, dlru.NoBump())
	if err != nil || (ok && string(value) != "v2") {
		t.Errorf("a superseded value came back: value=%q hit=%v err=%v", value, ok, err)
	}
}

// TestDLRU_CutOffWhileJoiningClearsTheCache checks that a replica that is cut off before its join is over, activates
// alone and accepts writes, clears the cache when it comes back, also if it comes back with a reset that it was
// prompted to, which clears only its own shard otherwise.
func TestDLRU_CutOffWhileJoiningClearsTheCache(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "cut-off-while-joining.cache.dlru"
	var caches []*dlru.Cache
	var transports []*cutOffTransport
	for range 3 {
		con := startConn(t, ctx, host)
		t.Cleanup(func() { con.Shutdown(context.Background()) })
		transport := &cutOffTransport{Connector: con}
		transports = append(transports, transport)
		caches = append(caches, newProtocolTestCache(t, transport))
	}
	converge(t, caches...)
	for _, c := range caches {
		c.Seams().Break(dlru.CheckpointBeforeDiscover)
		defer c.Seams().Resume(dlru.CheckpointBeforeDiscover)
	}
	owner, cut := caches[0], caches[2]
	key := keyOwnedBy(owner, "key", transports[0].ID())
	if err := owner.Store(ctx, key, []byte("v1")); err != nil {
		t.Fatal(err)
	}

	transports[2].setCutOff(t, true)
	cut.Reset(ctx, true)
	if !eventually(4*time.Second, func() bool { return cut.State() == dlru.StateActive }) {
		t.Fatal("the cut-off replica did not activate alone")
	}
	if err := cut.Store(ctx, key, []byte("v2")); err != nil {
		t.Fatal(err)
	}
	transports[2].setCutOff(t, false)
	attempt := cut.Attempt()
	owner.PromptReset(ctx, cut)
	if !eventually(5*time.Second, func() bool {
		for _, c := range caches {
			if c.State() != dlru.StateActive || len(c.Members()) != 3 {
				return false
			}
		}
		return cut.Attempt() != attempt
	}) {
		t.Fatal("the replicas did not converge")
	}
	value, ok, err := owner.Load(ctx, key, dlru.NoBump())
	if err != nil || (ok && string(value) != "v2") {
		t.Errorf("a value superseded during the cut-off came back: value=%q hit=%v err=%v", value, ok, err)
	}
}

// cancelProbeTransport loses the pings its replica broadcasts, and cancels its context when it probes a member.
type cancelProbeTransport struct {
	*connector.Connector
	enabled atomic.Bool
	cancel  context.CancelFunc
}

func (s *cancelProbeTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	u, err := protocolRequestURL(opts)
	if err == nil && s.enabled.Load() && u.Query().Get("do") == "ping" {
		return func(yield func(*pub.Response) bool) {}
	}
	return s.Connector.Publish(ctx, opts...)
}

func (s *cancelProbeTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	u, err := protocolRequestURL(opts)
	if err == nil && s.enabled.Load() && u.Query().Get("do") == "ping" {
		s.cancel()
	}
	return s.Connector.Request(ctx, opts...)
}

// TestDLRU_CancelledProbeKeepsTheMember checks that a probe that is cancelled, as when the cache closes, does not pass
// for a member that failed to answer.
func TestDLRU_CancelledProbeKeepsTheMember(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "cancelled-probe-regression.cache.dlru"
	beta := startConn(t, ctx, host)
	t.Cleanup(func() { beta.Shutdown(context.Background()) })
	b := newProtocolTestCache(t, beta)
	alpha := startConn(t, ctx, host)
	t.Cleanup(func() { alpha.Shutdown(context.Background()) })
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	transport := &cancelProbeTransport{Connector: alpha, cancel: cancel}
	a := newProtocolTestCache(t, transport)
	converge(t, a, b)

	transport.enabled.Store(true)
	a.Discover(probeCtx)
	transport.enabled.Store(false)
	if probeCtx.Err() == nil {
		t.Error("the member was not probed, so the test checked nothing")
	}
	if !slices.Contains(a.Members(), beta.ID()) {
		t.Error("a cancelled probe dropped the member")
	}
}
