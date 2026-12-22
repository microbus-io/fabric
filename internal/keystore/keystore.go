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
	// MinFetchInterval is the least time from the end of a fetch of an issuer's keys that failed, or that did not return
	// the key it named, to the start of the next.
	MinFetchInterval = time.Second
	// DefaultFetchTimeout bounds a fetch unless the [FetchTimeout] option says otherwise.
	DefaultFetchTimeout = 2 * time.Second
)

// ErrUnknownKey is returned when the latest fetch of the issuer's keys succeeded but no valid key has the requested ID, and
// when the issuer reports the key as compromised.
var ErrUnknownKey = errors.New("unknown key ID")

// Fetcher fetches the current public keys of an issuer by key ID, and the number of seconds they may be trusted.
// The kid is the ID of the key whose lookup started the fetch. The issuer may have to look for it among its replicas.
// The keys are ephemeral if each replica of the issuer signs with a key of its own that goes when it shuts down. Such a key
// is trusted for [MaxTokenLifetime] past its max age.
// A nil key is one that the issuer reports as compromised. It is not trusted until the max age of the latest report passes,
// also if a later fetch returns the key.
// It must return once ctx is done, since the issuer's next fetch waits for it.
type Fetcher func(ctx context.Context, issuer string, kid string) (
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, ephemeral bool, err error,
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
Store caches the public keys of token issuers.

Each key is trusted until the max age after the request of the latest fetch that returned it, and for
[MaxTokenLifetime] more if it is ephemeral. A lookup of a valid key returns at once, and starts a fetch if the key is
past its refresh point. A lookup with no valid key waits for a fetch, no longer than its context allows. At most one
fetch per issuer is in flight, and none starts within [MinFetchInterval] of one that failed or did not find its key.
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
and no longer than ctx allows. Any fetch it starts runs on ctx without its cancellation and with an empty frame.

It returns [ErrUnknownKey] if the latest fetch succeeded but no valid key has the ID, or if the issuer reports the key as
compromised, the error of the latest fetch if it failed, or the error of ctx if it ends first: a 408 marked time_budget
for a deadline that passed.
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
			return nil, errors.Trace(ctx.Err(), http.StatusRequestTimeout, "[time_budget]")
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
