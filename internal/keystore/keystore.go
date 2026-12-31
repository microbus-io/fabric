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

/*
Package keystore caches the Ed25519 public keys that token issuers publish, and decides when to fetch them. The connector
uses it to verify actor tokens, and the HTTP ingress to verify bearer tokens. Each creates a [Store] with a [Fetcher]
that requests the keys of an issuer, and looks up the key of each token with [Store.Key].
*/
package keystore

import (
	"context"
	"crypto/ed25519"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/frame"
)

const (
	// DefaultMaxAge is the max age of the keys of a fetch that declares a max age of zero or less.
	DefaultMaxAge = 15 * time.Minute
	// MinMaxAge is the shortest max age that a fetch can declare. A shorter one is raised to it.
	MinMaxAge = time.Minute
	// MaxMaxAge is the longest max age that a fetch can declare. A longer one is lowered to it.
	MaxMaxAge = 24 * time.Hour
	// MaxTokenLifetime is how long an ephemeral key is trusted past its max age, for the last tokens that it signed. It is the
	// longest lifetime that access.token.core can be configured to give a token.
	MaxTokenLifetime = 15 * time.Minute
	// MinFetchInterval is the pause after a fetch of an issuer's keys that failed or did not return the key it named. The
	// next fetch of the issuer's keys starts no sooner than that after the end of such a fetch.
	MinFetchInterval = time.Second
	// DefaultFetchTimeout bounds a fetch unless the [FetchTimeout] option says otherwise.
	DefaultFetchTimeout = 2 * time.Second
)

// ErrUnknownKey is returned by [Store.Key] when the latest fetch of the issuer's keys succeeded but no valid key has the
// requested ID, and when the issuer reports the key as compromised. Check for it with errors.Is.
var ErrUnknownKey = errors.New("unknown key ID")

/*
Fetcher fetches the current public keys of an issuer by key ID, and their max age, which is the number of seconds that
they may be trusted. The kid is the ID of the key whose lookup started the fetch. Pass it on to the issuer, which may have
to look for the key among its replicas.

A max age of zero or less stands for [DefaultMaxAge], and any other is brought within [MinMaxAge] and [MaxMaxAge]. Return
ephemeral as true if each replica of the issuer signs with a key of its own that goes when the replica shuts down. The
store then trusts the keys for [MaxTokenLifetime] past their max age.

Return a nil key for one that the issuer reports as compromised. The store refuses that key for as long as it would
trust a key of the same fetch, even if a later fetch returns the key, and starts over if a later fetch reports it again.
Leave out any other key that is not [ed25519.PublicKeySize] bytes long, since the store does not check.

The fetcher must return once ctx is done, because the next fetch of the issuer's keys waits for it. If it panics, the
fetch fails with an error. It may run on several goroutines at once, for different issuers, and must not modify the
keys after it returns them.
*/
type Fetcher func(ctx context.Context, issuer string, kid string) (
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, ephemeral bool, err error,
)

// Launcher runs f on a goroutine whose lifetime the caller tracks, such as the Go method of a connector. It must either
// run f and return nil, or return an error without ever running f, which fails the fetch. It should cancel the context
// that it passes to f when the microservice shuts down, since the context that it is given is never canceled.
type Launcher func(ctx context.Context, f func(ctx context.Context) (err error)) (err error)

// Option customizes a [Store] that [New] creates.
type Option func(s *Store)

// FetchTimeout sets the timeout of each fetch, which is [DefaultFetchTimeout] by default. The function is called at the
// start of each fetch, possibly on several goroutines at once.
func FetchTimeout(timeout func() time.Duration) Option {
	return func(s *Store) {
		s.fetchTimeout = timeout
	}
}

// Clock sets the function that returns the current time, which is [time.Now] by default. The function must not call the
// store, whose lock is held during the call.
func Clock(now func() time.Time) Option {
	return func(s *Store) {
		s.now = now
	}
}

// cachedKey is a public key and the times it must be refreshed by and stops being trusted, or the report that it is
// compromised.
type cachedKey struct {
	key       ed25519.PublicKey // Nil if compromised
	refreshAt time.Time
	expires   time.Time
}

// issuerState is what the store knows of one issuer.
type issuerState struct {
	keys      map[string]cachedKey
	nextFetch time.Time // The earliest that the next fetch may start
	lastErr   error
	inFlight  chan struct{}
}

/*
Store caches the public keys of token issuers. Create one with [New]. It is safe for concurrent use, and needs no closing.

Each key is trusted until its max age passes, and for [MaxTokenLifetime] more if it is ephemeral. The max age runs from
the start of the latest fetch that returned the key. A fetch that leaves out a key does not withdraw it.

A lookup of a valid key returns at once. If the key is past its refresh point, which is a random time between half and
three quarters of its max age, the lookup also starts a fetch in the background. A fetch renews every key that it
returns, but only a lookup starts one, so the keys of an issuer expire if none is looked up. A lookup with no valid key
waits for a fetch, no longer than its context allows. At most one fetch per issuer is in flight, and none starts within
[MinFetchInterval] of the end of one that failed or did not find its key.

The store never forgets an issuer, so look up only the keys of issuers that you know, and never of one that a token
merely names.
*/
type Store struct {
	fetch        Fetcher
	launch       Launcher
	fetchTimeout func() time.Duration
	now          func() time.Time

	mu      sync.Mutex
	issuers map[string]*issuerState
}

// New creates a store that fetches keys with fetch, on goroutines started by launch.
func New(fetch Fetcher, launch Launcher, options ...Option) *Store {
	s := &Store{
		fetch:        fetch,
		launch:       launch,
		fetchTimeout: func() time.Duration { return DefaultFetchTimeout },
		now:          time.Now,
		issuers:      map[string]*issuerState{},
	}
	for _, opt := range options {
		opt(s)
	}
	return s
}

/*
Key returns the issuer's valid public key with the given key ID. It waits for a fetch only when it has no valid key,
and no longer than ctx allows. A fetch that it starts can outlast ctx: it runs with the values of ctx but without its
cancellation and deadline, and with an empty frame. The key is shared with other callers, so do not modify it.

When it has no valid key, Key returns one of these errors:
  - [ErrUnknownKey] if the latest fetch succeeded but did not return the key, or if the issuer reports the key as
    compromised.
  - The error of the latest fetch if that fetch failed.
  - The error of ctx if ctx ends during the wait, with status 504 if its deadline passed.

Within [MinFetchInterval] of a fetch that failed or did not find its key, Key returns one of the first two errors without
a new fetch, even if the issuer has the key by then.
*/
func (s *Store) Key(ctx context.Context, issuer string, kid string) (key ed25519.PublicKey, err error) {
	for {
		s.mu.Lock()
		state := s.issuerLocked(issuer)
		now := s.now()
		cached, ok := state.keys[kid]
		valid := ok && now.Before(cached.expires)
		var start func()
		if !valid || !now.Before(cached.refreshAt) {
			start = s.claimFetchLocked(ctx, issuer, kid, state, now)
		}
		done, lastErr := state.inFlight, state.lastErr
		s.mu.Unlock()
		if start != nil {
			start()
		}
		if valid && cached.key == nil {
			return nil, errors.Trace(ErrUnknownKey)
		}
		if valid {
			return cached.key, nil
		}
		if done == nil {
			if lastErr != nil {
				return nil, errors.Trace(lastErr)
			}
			return nil, errors.Trace(ErrUnknownKey)
		}

		// If the fetch was for another key and misses this one, the next round fetches this one
		select {
		case <-done:
		case <-ctx.Done():
		}
		// Both may be ready at once, and the context takes precedence
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.Trace(ctx.Err(), http.StatusGatewayTimeout)
		}
		if ctx.Err() != nil {
			return nil, errors.Trace(ctx.Err())
		}
	}
}

// issuerLocked returns the state of the issuer, creating it if needed.
func (s *Store) issuerLocked(issuer string) *issuerState {
	state := s.issuers[issuer]
	if state == nil {
		state = &issuerState{
			keys: map[string]cachedKey{},
		}
		s.issuers[issuer] = state
	}
	return state
}

// claimFetchLocked claims the issuer's next fetch, for the key with the given ID, unless one is in flight or it is too
// soon after the last one.
// It returns a function that launches the claimed fetch once the lock is released, or nil if it claimed none.
func (s *Store) claimFetchLocked(
	ctx context.Context, issuer string, kid string, state *issuerState, now time.Time,
) (start func()) {
	if state.inFlight != nil || now.Before(state.nextFetch) {
		return nil
	}
	done := make(chan struct{})
	state.inFlight = done
	fetchCtx := context.WithoutCancel(frame.ContextWithFrameOf(ctx, http.Header{}))
	return func() {
		err := s.launch(fetchCtx, func(ctx context.Context) error {
			return s.runFetch(ctx, issuer, kid, state, done, now)
		})
		if err != nil {
			s.completeFetch(state, done, now, kid, nil, 0, false, errors.Trace(err))
		}
	}
}

// runFetch fetches the issuer's keys and stores the outcome, also when the fetcher panics.
func (s *Store) runFetch(
	ctx context.Context, issuer string, kid string, state *issuerState, done chan struct{}, sent time.Time,
) (err error) {
	completed := false
	defer func() {
		if !completed {
			err = errors.New("fetching the keys of '%s' panicked: %v", issuer, recover())
			s.completeFetch(state, done, sent, kid, nil, 0, false, err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, s.fetchTimeout())
	defer cancel()
	keys, maxAgeSeconds, ephemeral, err := s.fetch(ctx, issuer, kid)
	completed = true
	s.completeFetch(state, done, sent, kid, keys, maxAgeSeconds, ephemeral, errors.Trace(err))
	return nil
}

// completeFetch stores the outcome of a fetch for the key with the given ID that was sent at the given time, and
// releases its waiters.
func (s *Store) completeFetch(state *issuerState, done chan struct{}, sent time.Time, kid string,
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, ephemeral bool, err error) {

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	found := false
	if err == nil {
		maxAge := maxAgeOf(maxAgeSeconds)
		refreshAt := sent.Add(maxAge/2 + rand.N(maxAge/4))
		expires := sent.Add(maxAge)
		if ephemeral {
			expires = expires.Add(MaxTokenLifetime) // For the tokens of a replica that shut down since
		}
		for id, key := range keys {
			held, ok := state.keys[id]
			if ok && held.key == nil && key != nil && now.Before(held.expires) {
				continue // The issuer's replica that responded does not know yet that the key is compromised
			}
			state.keys[id] = cachedKey{
				key:       key,
				refreshAt: refreshAt,
				expires:   expires,
			}
			found = found || id == kid
		}
	}
	for kid, cached := range state.keys {
		if !now.Before(cached.expires) {
			delete(state.keys, kid)
		}
	}
	if !found {
		state.nextFetch = now.Add(MinFetchInterval)
	}
	state.lastErr = err
	state.inFlight = nil
	close(done)
}

// maxAgeOf converts the max age that a fetch declares to a duration, applying the default and the bounds.
func maxAgeOf(seconds int) time.Duration {
	if seconds <= 0 {
		return DefaultMaxAge
	}
	if seconds >= int(MaxMaxAge/time.Second) {
		return MaxMaxAge
	}
	return max(time.Duration(seconds)*time.Second, MinMaxAge)
}
