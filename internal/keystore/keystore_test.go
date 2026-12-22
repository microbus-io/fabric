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
	"strconv"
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
	ephemeral     bool
	onlyIfNamed   string // The ID of a key that a fetch returns only if it names it
	err           error
	panic         bool
	block         chan struct{}
	fetches       int
	kid           string
	fetchCtx      context.Context
	fetchCtxErr   error
}

func (f *fakeIssuer) Fetch(ctx context.Context, issuer string, kid string) (
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, ephemeral bool, err error,
) {
	f.mu.Lock()
	f.fetches++
	f.kid = kid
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
	for id, key := range f.keys {
		if id != f.onlyIfNamed || id == kid {
			keys[id] = key
		}
	}
	return keys, f.maxAgeSeconds, f.ephemeral, nil
}

func (f *fakeIssuer) Fetches() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

// AskedFor returns the key ID that the latest fetch named.
func (f *fakeIssuer) AskedFor() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kid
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

	// An unknown key is fetched, and the fetch names it
	assert.Equal("k1", issuer.AskedFor())
	_, err = s.Key(ctx, "issuer", "k2")
	assert.True(errors.Is(err, ErrUnknownKey))
	assert.Equal(2, issuer.Fetches())
	assert.Equal("k2", issuer.AskedFor())

	// Within a second of a fetch that did not find its key, no unknown key is fetched
	clock.Advance(MinFetchInterval - 1)
	for _, kid := range []string{"k2", "k3"} {
		_, err = s.Key(ctx, "issuer", kid)
		assert.True(errors.Is(err, ErrUnknownKey))
	}
	assert.Equal(2, issuer.Fetches())
	clock.Advance(1)
	_, err = s.Key(ctx, "issuer", "k3")
	assert.True(errors.Is(err, ErrUnknownKey))
	assert.Equal(3, issuer.Fetches())

	// A refresh names the key that is refreshed
	clock.Advance(45 * time.Second)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
	waitIdle(s, "issuer")
	assert.Equal(4, issuer.Fetches())
	assert.Equal("k1", issuer.AskedFor())
}

// TestKeystore_FetchThatMissesAnotherKey checks that a key is found although a fetch for another key, which the issuer
// answers without it, has just completed or is in flight.
func TestKeystore_FetchThatMissesAnotherKey(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1, k2 := newPublicKey(t), newPublicKey(t)
	issuer := &fakeIssuer{
		keys:          map[string]ed25519.PublicKey{"k1": k1, "k2": k2},
		onlyIfNamed:   "k2",
		maxAgeSeconds: 60,
	}

	// Just completed
	s, _ := newStore(issuer)
	_, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
	key, err := s.Key(ctx, "issuer", "k2")
	assert.NoError(err)
	assert.Equal(k2, key)
	assert.Equal(2, issuer.Fetches())

	// In flight
	s, _ = newStore(issuer)
	release := issuer.Block()
	returned := make(chan error, 2)
	lookup := func(kid string) {
		_, err := s.Key(ctx, "issuer", kid)
		returned <- err
	}
	go lookup("k1")
	for issuer.Fetches() < 3 {
		time.Sleep(time.Millisecond)
	}
	go lookup("k2")
	time.Sleep(20 * time.Millisecond) // For the lookup to join the fetch
	release()
	assert.NoError(<-returned)
	assert.NoError(<-returned)
	assert.Equal(4, issuer.Fetches())
}

func TestKeystore_RefreshPoint(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": newPublicKey(t)}, maxAgeSeconds: 600}
	maxAge := 600 * time.Second
	for i := range 20 {
		// The extra life of an ephemeral key does not move its refresh point
		trusted := maxAge
		issuer.ephemeral = i%2 == 0
		if issuer.ephemeral {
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
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1}, maxAgeSeconds: 60}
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

func TestKeystore_OmittedKeyExpires(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		ephemeral bool
		trusted   time.Duration
	}{
		{"configured", false, time.Minute},
		{"ephemeral", true, time.Minute + MaxTokenLifetime}, // For the tokens of a replica that shut down
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			ctx := t.Context()

			k1, k2 := newPublicKey(t), newPublicKey(t)
			issuer := &fakeIssuer{
				keys:          map[string]ed25519.PublicKey{"k1": k1, "k2": k2},
				maxAgeSeconds: 60,
				ephemeral:     tc.ephemeral,
			}
			s, clock := newStore(issuer)
			_, err := s.Key(ctx, "issuer", "k1")
			assert.NoError(err)

			// A refresh that omits k1 does not evict it, whether it is for another key or for k1 itself
			issuer.Serve(map[string]ed25519.PublicKey{"k2": k2})
			clock.Advance(45 * time.Second)
			for _, kid := range []string{"k2", "k1", "k1"} {
				_, err = s.Key(ctx, "issuer", kid)
				assert.NoError(err)
				waitIdle(s, "issuer")
			}
			assert.Equal(3, issuer.Fetches())

			// It does not renew it either, as it does k2
			clock.Advance(tc.trusted - 45*time.Second - 1)
			_, err = s.Key(ctx, "issuer", "k1")
			assert.NoError(err)
			waitIdle(s, "issuer")
			clock.Advance(1)
			_, err = s.Key(ctx, "issuer", "k1")
			assert.True(errors.Is(err, ErrUnknownKey))
			_, err = s.Key(ctx, "issuer", "k2")
			assert.NoError(err)
		})
	}
}

func TestKeystore_CompromisedKey(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	k1, k2 := newPublicKey(t), newPublicKey(t)
	issuer := &fakeIssuer{keys: map[string]ed25519.PublicKey{"k1": k1}, maxAgeSeconds: 60}
	s, clock := newStore(issuer)
	_, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)

	// A fetch for another key that reports k1 ends the trust in it, and lookups of k1 do not fetch
	issuer.Serve(map[string]ed25519.PublicKey{"k1": nil, "k2": k2})
	_, err = s.Key(ctx, "issuer", "k2")
	assert.NoError(err)
	assert.Equal(2, issuer.Fetches())
	for range 10 {
		_, err = s.Key(ctx, "issuer", "k1")
		assert.True(errors.Is(err, ErrUnknownKey))
	}
	assert.Equal(2, issuer.Fetches())

	// A response of a replica that does not know that the key is compromised does not restore it, nor do lookups then
	// fetch without a pause
	issuer.Serve(map[string]ed25519.PublicKey{"k1": k1, "k2": k2})
	clock.Advance(45 * time.Second)
	for range 10 {
		_, err = s.Key(ctx, "issuer", "k1")
		assert.True(errors.Is(err, ErrUnknownKey))
		waitIdle(s, "issuer")
	}
	assert.Equal(3, issuer.Fetches())

	// Another report extends the time that the key is refused
	issuer.Serve(map[string]ed25519.PublicKey{"k1": nil, "k2": k2})
	clock.Advance(MinFetchInterval)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.True(errors.Is(err, ErrUnknownKey))
	waitIdle(s, "issuer")
	issuer.Serve(map[string]ed25519.PublicKey{"k1": k1, "k2": k2})
	clock.Advance(time.Minute - 1)
	_, err = s.Key(ctx, "issuer", "k1")
	assert.True(errors.Is(err, ErrUnknownKey))
	waitIdle(s, "issuer")

	// Once it passes without another, the issuer decides again
	clock.Advance(MinFetchInterval)
	key, err := s.Key(ctx, "issuer", "k1")
	assert.NoError(err)
	assert.Equal(k1, key)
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
	s, clock := newStore(issuer)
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

	// A flood of made-up key IDs makes one fetch a second, for the first of them
	for i := range 100 {
		_, err := s.Key(ctx, "issuer", "made-up-"+strconv.Itoa(i))
		assert.True(errors.Is(err, ErrUnknownKey))
	}
	assert.Equal(2, issuer.Fetches())

	// One at a time holds for lookups of different keys too, and those that wait for the same fetch do not each start one
	clock.Advance(MinFetchInterval)
	release = issuer.Block()
	for i := range 16 {
		wg.Go(func() {
			_, err := s.Key(ctx, "issuer", "made-up-"+strconv.Itoa(i))
			assert.True(errors.Is(err, ErrUnknownKey))
		})
	}
	time.Sleep(20 * time.Millisecond) // For the lookups to join the fetch
	release()
	wg.Wait()
	assert.Equal(3, issuer.Fetches())
}

// TestKeystore_SlowIssuer checks that a lookup makes a single fetch for its key, also when the fetch takes longer than the
// interval between fetches.
func TestKeystore_SlowIssuer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unknown_key", nil},
		{"failure", errors.New("issuer is down", http.StatusServiceUnavailable)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			issuer := &fakeIssuer{maxAgeSeconds: 60, err: tc.err}
			clock := &fakeClock{now: time.Now()}
			fetch := func(ctx context.Context, name string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
				clock.Advance(2 * MinFetchInterval)
				return issuer.Fetch(ctx, name, kid)
			}
			s := New(fetch, goLauncher, Clock(clock.Now))
			_, err := s.Key(ctx, "issuer", "made-up")
			assert.Error(err)
			assert.Equal(tc.err == nil, errors.Is(err, ErrUnknownKey))
			assert.Equal(1, issuer.Fetches())
		})
	}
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
