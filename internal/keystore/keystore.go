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
Package keystore caches the public keys that token issuers publish in JWKS format, and decides when to fetch them.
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
	// DefaultMaxAge is how long a key may be trusted when its fetch declares no valid max age.
	DefaultMaxAge = 15 * time.Minute
	// MinMaxAge is the shortest max age that a fetch can declare. A shorter one is raised to it.
	MinMaxAge = time.Minute
	// MaxMaxAge is the longest max age that a fetch can declare. A longer one is lowered to it.
	MaxMaxAge = 24 * time.Hour
	// MaxTokenLifetime is the longest that a token of an issuer with a key per replica can live.
	MaxTokenLifetime = 15 * time.Minute
	// MinFetchInterval is the least time between the starts of two fetches of an issuer's keys, whatever their outcome.
	MinFetchInterval = time.Second
	// DefaultFetchTimeout bounds a fetch unless the [FetchTimeout] option says otherwise.
	DefaultFetchTimeout = 2 * time.Second
)

// ErrUnknownKey is returned when the latest fetch of the issuer's keys succeeded but no valid key has the requested ID.
var ErrUnknownKey = errors.New("unknown key ID")

// Fetcher fetches the current public keys of an issuer by key ID, and the number of seconds they may be trusted.
// A complete result holds every key of the issuer, so the cached keys it omits are dropped. Any other is of an issuer
// whose replicas each have a key of their own, which is trusted for [MaxTokenLifetime] past its max age.
// It must return once ctx is done, since the issuer's next fetch waits for it.
type Fetcher func(ctx context.Context, issuer string) (
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, complete bool, err error,
)

// Launcher runs f on a goroutine whose lifetime the caller tracks, such as the Go method of a connector.
type Launcher func(ctx context.Context, f func(ctx context.Context) (err error)) (err error)

// Option customizes a [Store].
type Option func(s *Store)

// FetchTimeout sets the timeout of each fetch. The function is called when a fetch starts.
func FetchTimeout(timeout func() time.Duration) Option {
	return func(s *Store) {
		s.fetchTimeout = timeout
	}
}

// Clock sets the source of the current time.
func Clock(now func() time.Time) Option {
	return func(s *Store) {
		s.now = now
	}
}

// cachedKey is a public key and the times it must be refreshed by and stops being trusted.
type cachedKey struct {
	key       ed25519.PublicKey
	refreshAt time.Time
	expires   time.Time
}

// issuerState is what the store knows of one issuer.
type issuerState struct {
	keys      map[string]cachedKey
	fetched   bool // Whether a fetch was started, at lastStart
	lastStart time.Time
	lastErr   error
	inFlight  chan struct{}
}

// Store caches the public keys of token issuers.
//
// Each key is trusted until the max age after the request of the latest fetch that returned it, and for
// [MaxTokenLifetime] more if the fetch was not complete. A lookup of a valid key returns at once, and starts a fetch if
// the key is past its refresh point. A lookup with no valid key waits for a fetch, no longer than its context allows. At
// most one fetch per issuer is in flight, and at most one starts per [MinFetchInterval].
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

// Key returns the issuer's valid public key with the given key ID. It waits for a fetch only when it has no valid key,
// and no longer than ctx allows. Any fetch it starts runs on ctx without its cancellation and with an empty frame.
//
// It returns [ErrUnknownKey] if the latest fetch succeeded but no valid key has the ID, the error of the latest fetch
// if it failed, or the error of ctx if it ends first: a 408 marked time_budget for a deadline that passed.
func (s *Store) Key(ctx context.Context, issuer string, kid string) (key ed25519.PublicKey, err error) {
	s.mu.Lock()
	state := s.issuerLocked(issuer)
	now := s.now()
	if cached, ok := state.keys[kid]; ok && now.Before(cached.expires) {
		var start func()
		if !now.Before(cached.refreshAt) {
			start = s.claimFetchLocked(ctx, issuer, state, now)
		}
		s.mu.Unlock()
		if start != nil {
			start()
		}
		return cached.key, nil
	}
	start := s.claimFetchLocked(ctx, issuer, state, now)
	done := state.inFlight
	s.mu.Unlock()
	if start != nil {
		start()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
		// Both may be ready at once, and the context takes precedence
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.Trace(ctx.Err(), http.StatusRequestTimeout, "[time_budget]")
		}
		if ctx.Err() != nil {
			return nil, errors.Trace(ctx.Err())
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if cached, ok := state.keys[kid]; ok && s.now().Before(cached.expires) {
		return cached.key, nil
	}
	if state.lastErr != nil {
		return nil, errors.Trace(state.lastErr)
	}
	return nil, errors.Trace(ErrUnknownKey)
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

// claimFetchLocked claims the issuer's next fetch, unless one is in flight or one started within [MinFetchInterval].
// It returns a function that launches the claimed fetch once the lock is released, or nil if it claimed none.
func (s *Store) claimFetchLocked(ctx context.Context, issuer string, state *issuerState, now time.Time) (start func()) {
	if state.inFlight != nil {
		return nil
	}
	if state.fetched && now.Sub(state.lastStart) < MinFetchInterval {
		return nil
	}
	state.fetched = true
	state.lastStart = now
	done := make(chan struct{})
	state.inFlight = done
	fetchCtx := context.WithoutCancel(frame.ContextWithFrameOf(ctx, http.Header{}))
	return func() {
		err := s.launch(fetchCtx, func(ctx context.Context) error {
			return s.runFetch(ctx, issuer, state, done, now)
		})
		if err != nil {
			s.completeFetch(state, done, now, nil, 0, false, errors.Trace(err))
		}
	}
}

// runFetch fetches the issuer's keys and stores the outcome, also when the fetcher panics.
func (s *Store) runFetch(
	ctx context.Context, issuer string, state *issuerState, done chan struct{}, sent time.Time,
) (err error) {
	completed := false
	defer func() {
		if !completed {
			err = errors.New("fetching the keys of '%s' panicked: %v", issuer, recover())
			s.completeFetch(state, done, sent, nil, 0, false, err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, s.fetchTimeout())
	defer cancel()
	keys, maxAgeSeconds, complete, err := s.fetch(ctx, issuer)
	completed = true
	s.completeFetch(state, done, sent, keys, maxAgeSeconds, complete, errors.Trace(err))
	return nil
}

// completeFetch stores the outcome of a fetch that was sent at the given time, and releases its waiters.
func (s *Store) completeFetch(state *issuerState, done chan struct{}, sent time.Time,
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, complete bool, err error) {

	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		maxAge := maxAgeOf(maxAgeSeconds)
		refreshAt := sent.Add(maxAge/2 + rand.N(maxAge/4))
		expires := sent.Add(maxAge)
		if complete {
			for kid := range state.keys {
				if _, ok := keys[kid]; !ok {
					delete(state.keys, kid)
				}
			}
		} else {
			expires = expires.Add(MaxTokenLifetime) // For the tokens of a replica that shut down since
		}
		for kid, key := range keys {
			state.keys[kid] = cachedKey{
				key:       key,
				refreshAt: refreshAt,
				expires:   expires,
			}
		}
	}
	now := s.now()
	for kid, cached := range state.keys {
		if !now.Before(cached.expires) {
			delete(state.keys, kid)
		}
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
