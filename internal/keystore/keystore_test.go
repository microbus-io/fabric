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

package keystore

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"math"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/frame"
)

// fakeClock is a clock that moves only when told to.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeIssuer serves a configurable key set and counts the fetches it receives.
type fakeIssuer struct {
	mu            sync.Mutex
	keys          map[string]ed25519.PublicKey
	maxAgeSeconds int
	complete      bool
	err           error
	panic         bool
	block         chan struct{}
	fetches       int
	fetchCtx      context.Context
	fetchCtxErr   error
}

func (f *fakeIssuer) Fetch(ctx context.Context, issuer string) (
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, complete bool, err error,
) {
	f.mu.Lock()
	f.fetches++
	f.fetchCtx = ctx
	block := f.block
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetchCtxErr = ctx.Err()
	if f.panic {
		panic("fetcher panicked")
	}
	if f.err != nil {
		return nil, 0, false, f.err
	}
	keys = map[string]ed25519.PublicKey{}
	for kid, key := range f.keys {
		keys[kid] = key
	}
	return keys, f.maxAgeSeconds, f.complete, nil
}

func (f *fakeIssuer) Fetches() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

func (f *fakeIssuer) Serve(keys map[string]ed25519.PublicKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = keys
}

func (f *fakeIssuer) Fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeIssuer) Block() (release func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan struct{})
	f.block = ch
	return func() {
		f.mu.Lock()
		f.block = nil
		f.mu.Unlock()
		close(ch)
	}
}

// goLauncher runs f on a plain goroutine.
func goLauncher(ctx context.Context, f func(ctx context.Context) error) error {
	go f(ctx)
	return nil
}

func newPublicKey(t *testing.T) ed25519.PublicKey {
	assert := testarossa.For(t)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	return pub
}

// newStore returns a store over the issuer with a fake clock.
func newStore(issuer *fakeIssuer, options ...Option) (*Store, *fakeClock) {
	clock := &fakeClock{now: time.Now()}
	options = append([]Option{Clock(clock.Now)}, options...)
	return New(issuer.Fetch, goLauncher, options...), clock
}

// waitIdle waits for the fetch in flight for the issuer, if any.
func waitIdle(s *Store, issuer string) {
	s.mu.Lock()
	var done chan struct{}
	if state := s.issuers[issuer]; state != nil {
		done = state.inFlight
	}
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

func TestKeystore_FetchOnMiss(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1 := newPublicKey(t)
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1}, maxAgeSeconds: 60}
	s, clock := newStore(issuer)

	key, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
	assert.Equal(k1, key)
	assert.Equal(1, issuer.Fetches())

	// A valid key is served from the cache
	key, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
	assert.Equal(k1, key)
	assert.Equal(1, issuer.Fetches())

	// An unknown key within a second of the last fetch is not fetched
	_, err = s.Key(ctx, "issuer", "k2")
	assert.True(errors.Is(err, ErrUnknownKey))
	assert.Equal(1, issuer.Fetches())

	// A second later it is
	clock.Advance(MinFetchInterval)
	_, err = s.Key(ctx, "issuer", "k2")
	assert.True(errors.Is(err, ErrUnknownKey))
	assert.Equal(2, issuer.Fetches())
}

func TestKeystore_RefreshPoint(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": newPublicKey(t)}, maxAgeSeconds: 600}
	maxAge := 600 * time.Second
	for i := range 20 {
		// The extra life of the keys of an incomplete fetch does not move their refresh point
		trusted := maxAge
		issuer.complete = i%2 == 0
		if !issuer.complete {
			trusted += MaxTokenLifetime
		}
		s, clock := newStore(issuer)
		sent := clock.Now()
		_, err := s.Key(ctx, "issuer", "k1")
		assert.NoError(err)
		cached := s.issuers["issuer"].keys["k1"]
		assert.Equal(sent.Add(trusted), cached.expires)
		assert.False(cached.refreshAt.Before(sent.Add(maxAge/2)), "%v", cached.refreshAt.Sub(sent))
		assert.True(cached.refreshAt.Before(sent.Add(maxAge*3/4)), "%v", cached.refreshAt.Sub(sent))
	}
}

func TestKeystore_RefreshDoesNotWait(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1 := newPublicKey(t)
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1}, maxAgeSeconds: 60}
	s, clock := newStore(issuer)
	_, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)

	// Past the refresh point, a lookup returns the cached key while the refresh is held up
	release := issuer.Block()
	clock.Advance(45 * time.Second)
	returned := make(chan error, 1)
	go func() {
		_, err := s.Key(ctx, "issuer", "k1")
		returned <- err
	}()
	select {
	case err := <-returned:
		assert.NoError(err)
	case <-time.After(5 * time.Second):
		t.Error("lookup waited for the refresh")
	}
	release()
	waitIdle(s, "issuer")
	assert.Equal(2, issuer.Fetches())

	// The refresh renewed the key
	clock.Advance(30 * time.Second)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
}

func TestKeystore_ExpiryDuringOutage(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1 := newPublicKey(t)
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1}, maxAgeSeconds: 60, complete: true}
	s, clock := newStore(issuer)
	_, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)

	// A failed refresh keeps the cached key
	issuer.Fail(errors.New("issuer is down", http.StatusServiceUnavailable))
	clock.Advance(45 * time.Second)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
	waitIdle(s, "issuer")
	assert.Equal(2, issuer.Fetches())
	_, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)

	// At the max age the key is not trusted, and the failure is reported as such
	clock.Advance(15 * time.Second)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	assert.False(errors.Is(err, ErrUnknownKey))
	assert.Equal(3, issuer.Fetches())

	// Within a second of the failure, a lookup fails without fetching
	_, err = s.Key(ctx, "issuer", "k1")
	assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	assert.Equal(3, issuer.Fetches())

	// Once the second ends, a lookup fetches and recovers
	issuer.Fail(nil)
	clock.Advance(MinFetchInterval)
	key, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
	assert.Equal(k1, key)
	assert.Equal(4, issuer.Fetches())
}

func TestKeystore_PartialRefreshKeepsKeys(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1, k2 := newPublicKey(t), newPublicKey(t)
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1, "k2": k2}, maxAgeSeconds: 60}
	s, clock := newStore(issuer)
	_, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)

	// A refresh that misses k1 does not evict it
	issuer.Serve(map[string]ed25519.PublicKey{"k2": k2})
	clock.Advance(45 * time.Second)
	_, err = s.Key(ctx, "issuer", "k2")
	assert.NoError(err)
	waitIdle(s, "issuer")
	_, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)

	// At its max age, k1 is still trusted for the tokens that its replica signed before it shut down
	clock.Advance(15 * time.Second)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
	waitIdle(s, "issuer")

	// It expires once the last of them has, while k2 was renewed
	clock.Advance(MaxTokenLifetime)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.True(errors.Is(err, ErrUnknownKey))
	_, err = s.Key(ctx, "issuer", "k2")
	assert.NoError(err)
}

func TestKeystore_CompleteRefreshEvicts(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1, k2 := newPublicKey(t), newPublicKey(t)
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1, "k2": k2}, maxAgeSeconds: 60, complete: true}
	s, clock := newStore(issuer)
	_, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)

	// A complete refresh that omits k1 evicts it at once
	issuer.Serve(map[string]ed25519.PublicKey{"k2": k2})
	clock.Advance(45 * time.Second)
	_, err = s.Key(ctx, "issuer", "k2")
	assert.NoError(err)
	waitIdle(s, "issuer")
	_, err = s.Key(ctx, "issuer", "k1")
	assert.True(errors.Is(err, ErrUnknownKey))
}

func TestKeystore_WaiterDeadline(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1 := newPublicKey(t)
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1}, maxAgeSeconds: 60}
	s, _ := newStore(issuer)
	release := issuer.Block()

	// The request that starts the fetch gives up at its own deadline
	shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	_, err := s.Key(shortCtx, "issuer", "k1")
	cancel()
	assert.Equal(http.StatusRequestTimeout, errors.StatusCode(err))

	// Another request keeps waiting for the same fetch, which the first request's exit did not end
	returned := make(chan error, 1)
	go func() {
		_, err := s.Key(ctx, "issuer", "k1")
		returned <- err
	}()
	release()
	assert.NoError(<-returned)
	assert.Equal(1, issuer.Fetches())
}

func TestKeystore_OneFetchAtATime(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1 := newPublicKey(t)
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1}, maxAgeSeconds: 60}
	s, _ := newStore(issuer)
	release := issuer.Block()

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			_, err := s.Key(ctx, "issuer", "k1")
			errs <- err
		})
	}
	release()
	wg.Wait()
	close(errs)
	for err := range errs {
		assert.NoError(err)
	}
	assert.Equal(1, issuer.Fetches())

	// A flood of unknown keys within the interval makes no fetch
	for range 100 {
		_, err := s.Key(ctx, "issuer", "made-up")
		assert.True(errors.Is(err, ErrUnknownKey))
	}
	assert.Equal(1, issuer.Fetches())
}

func TestKeystore_FetchContext(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": newPublicKey(t)}, maxAgeSeconds: 60}
	s, _ := newStore(issuer, FetchTimeout(func() time.Duration { return 3 * time.Second }))

	// The caller's context carries an actor, and is cancelled before the fetch runs
	callerCtx, cancel := context.WithCancel(t.Context())
	callerCtx = frame.ContextWithFrame(callerCtx)
	frame.Of(callerCtx).Set(frame.HeaderActor, "the.actor.token")
	release := issuer.Block()
	done := make(chan struct{})
	go func() {
		s.Key(callerCtx, "issuer", "k1")
		close(done)
	}()
	for issuer.Fetches() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	release()
	waitIdle(s, "issuer")

	issuer.mu.Lock()
	fetchCtx, fetchCtxErr := issuer.fetchCtx, issuer.fetchCtxErr
	issuer.mu.Unlock()
	assert.Zero(frame.Of(fetchCtx).Get(frame.HeaderActor))
	assert.NoError(fetchCtxErr)
	deadline, ok := fetchCtx.Deadline()
	if assert.True(ok) {
		assert.True(time.Until(deadline) <= 3*time.Second)
	}
}

func TestKeystore_FetchPanicsOrCannotLaunch(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	// A panic in the fetcher fails the lookup rather than leaving it waiting
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": newPublicKey(t)}, maxAgeSeconds: 60, panic: true}
	s, clock := newStore(issuer)
	_, err := s.Key(ctx, "issuer", "k1")
	assert.Error(err)
	assert.False(errors.Is(err, ErrUnknownKey))
	issuer.mu.Lock()
	issuer.panic = false
	issuer.mu.Unlock()
	clock.Advance(MinFetchInterval)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)

	// A launch that is refused fails the lookup, and the next fetch can still start
	refuse := true
	var mu sync.Mutex
	launcher := func(ctx context.Context, f func(ctx context.Context) error) error {
		mu.Lock()
		defer mu.Unlock()
		if refuse {
			return errors.New("not started")
		}
		go f(ctx)
		return nil
	}
	clock = &fakeClock{now: time.Now()}
	s = New(issuer.Fetch, launcher, Clock(clock.Now))
	_, err = s.Key(ctx, "issuer", "k1")
	assert.Error(err)
	mu.Lock()
	refuse = false
	mu.Unlock()
	clock.Advance(MinFetchInterval)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
}

func TestKeystore_MaxAge(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal(DefaultMaxAge, maxAgeOf(0))
	assert.Equal(DefaultMaxAge, maxAgeOf(-5))
	assert.Equal(MinMaxAge, maxAgeOf(1))
	assert.Equal(2*time.Minute, maxAgeOf(120))
	assert.Equal(MaxMaxAge, maxAgeOf(int(MaxMaxAge/time.Second)))
	assert.Equal(MaxMaxAge, maxAgeOf(math.MaxInt))
}

func TestKeystore_EndedContextTakesPrecedence(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": newPublicKey(t)}, maxAgeSeconds: 60}
	inlineLauncher := func(ctx context.Context, f func(ctx context.Context) error) error {
		return f(ctx)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()

	// The fetch completes before the lookup waits on it, so both the fetch and the ended context are ready
	for range 100 {
		s := New(issuer.Fetch, inlineLauncher)
		_, err := s.Key(cancelled, "issuer", "k1")
		assert.True(errors.Is(err, context.Canceled))
		assert.Equal("", errors.FaultCode(err))

		s = New(issuer.Fetch, inlineLauncher)
		_, err = s.Key(expired, "issuer", "k1")
		assert.Equal(http.StatusRequestTimeout, errors.StatusCode(err))
		assert.Equal("time_budget", errors.FaultCode(err))
	}
}
