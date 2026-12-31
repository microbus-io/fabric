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

package accesstoken

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/lru"

	"github.com/microbus-io/fabric/coreservices/accesstoken/accesstokenapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ accesstokenapi.Client
)

const (
	// keyActivationDelay is how long a new key is published before it signs any token, for the other replicas to collect it.
	keyActivationDelay = 2 * time.Minute
	// peerKeyRetention is how long a key of another replica is published after that replica last returned it. It is twice
	// the longest that a token can live, to outlast the tokens of a replica that shut down.
	peerKeyRetention = 30 * time.Minute
)

// keyPair holds an Ed25519 key pair and its metadata.
type keyPair struct {
	kid        string
	privateKey ed25519.PrivateKey
	publicKey  ed25519.PublicKey
	createdAt  time.Time
}

// ClaimsTransformer adds, modifies or removes claims of an access token before it is signed, by changing the map in place.
// The claims are as decoded from JSON, so a number is a float64 and a list is an []any. The transformer cannot set iss, idp,
// iat, exp or jti, which are set after it runs.
type ClaimsTransformer func(ctx context.Context, claims jwt.MapClaims) error

/*
Service implements the access.token.core microservice, which issues the short-lived JWTs that carry the actor of a request
between microservices. It signs them with Ed25519 keys that each replica generates for itself and keeps only in memory.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
	mu                 sync.RWMutex
	currentKey         *keyPair
	previousKey        *keyPair
	peerKeys           *lru.Cache[string, accesstokenapi.JWK] // By key ID
	claimsTransformers []ClaimsTransformer
}

/*
AddClaimsTransformer adds a function that changes the claims of each access token before it is signed, such as to add the
roles of the user. Transformers run in the order that they were added. Add them before the microservice starts, such as in
the callback of Init. Adding one to a microservice that has started is an error.

Transformers run at every mint, which includes one for each step of a workflow that has an actor, from the claims that they
produced when the workflow started. So a transformer should set or delete every claim that it manages, rather than only add
those that apply, or else a claim outlives its reason.

A transformer often runs without an actor, so an endpoint that it calls must not require claims. It must not mint an access
token itself, which would run the transformers again, without end.

An error of a transformer fails the mint. An error with status 401 or 403 refuses the actor: a request that has its bearer
token in the Authorization header then fails with a 401, while a request that has it in a cookie, or a step of a workflow,
goes on without an actor. So if something that the transformer calls fails, return an error with another status, such as
503. A claim that holds a number of magnitude 2^53 or more fails the mint with a 500: write such a number as a string.
*/
func (svc *Service) AddClaimsTransformer(transformer ClaimsTransformer) error {
	if svc.IsStarted() {
		return errors.New("claims transformer must be added before the service starts")
	}
	svc.claimsTransformers = append(svc.claimsTransformers, transformer)
	return nil
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	err = svc.generateKey(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	svc.peerKeys = lru.New[string, accesstokenapi.JWK](math.MaxInt, peerKeyRetention) // Evicts by age only
	err = svc.SyncKeys(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

// generateKey creates a new Ed25519 key pair and rotates the current key to previous.
func (svc *Service) generateKey(ctx context.Context) (err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return errors.Trace(err)
	}
	kid := utils.RandomIdentifier(16)
	now := time.Now().UTC()

	svc.mu.Lock()
	svc.previousKey = svc.currentKey
	svc.currentKey = &keyPair{
		kid:        kid,
		privateKey: priv,
		publicKey:  pub,
		createdAt:  now,
	}
	svc.mu.Unlock()
	return nil
}

/*
RotateKey generates a new signing key for this replica once the current one is older than KeyRotationInterval. The
previous key goes on signing for 2 more minutes, in which the other replicas collect the new one.
*/
func (svc *Service) RotateKey(ctx context.Context) (err error) { // MARKER: RotateKey
	svc.mu.RLock()
	current := svc.currentKey
	svc.mu.RUnlock()
	if current == nil {
		err = svc.generateKey(ctx)
		return errors.Trace(err)
	}
	if time.Since(current.createdAt) < svc.KeyRotationInterval() {
		return nil
	}
	err = svc.generateKey(ctx)
	return errors.Trace(err)
}

/*
Mint signs an access token, a short-lived JWT that carries the actor of a request between microservices, with the claims
that the caller gives it. The HTTP ingress mints one for a request that arrives with a valid bearer token, and the token
follows the request from there. So call Mint only to call a microservice as another actor or with other claims, and mint
a token for each request rather than keep one.

Mint does not check who the caller is or whether the claims are true: any microservice that can reach it on port :666
can take on any identity and role. The claims transformers of the application can change the claims before they are
signed. Mint then sets iss, idp, iat, exp and jti, whatever the caller or a transformer set them to. The idp is the iss
of the claims that the caller gave, or their idp if they come from an access token, so that a token minted from the
claims of the current actor keeps its identity provider.

The token expires after the time budget of the call to Mint or MaxTokenLifetime, whichever is shorter, plus five seconds
for clock skew. The time budget is the time left until the deadline of the caller's context, or 15 minutes if it has
none.

Claims that are not a JSON object are refused with a 400, and so is a claim that holds a number of magnitude 2^53 or
more, which a reader of the token would round. Write such a number as a string.
*/
func (svc *Service) Mint(ctx context.Context, claims any) (token string, err error) { // MARKER: Mint
	svc.mu.RLock()
	current := svc.currentKey
	previous := svc.previousKey
	svc.mu.RUnlock()
	if current == nil {
		return "", errors.New("no signing key available", http.StatusServiceUnavailable)
	}

	// Sign with the previous key until the current key has been published for keyActivationDelay.
	signingKey := current
	if previous != nil && time.Since(current.createdAt) < keyActivationDelay {
		signingKey = previous
	}

	// Every request on the bus has a time budget, but not a direct call
	lifetime := svc.MaxTokenLifetime()
	budget := frame.Of(ctx).TimeBudget()
	if budget > 0 {
		lifetime = min(lifetime, budget)
	}
	now := time.Now().UTC()
	exp := now.Add(lifetime)

	var jwtClaims jwt.MapClaims
	jwtClaims, err = utils.NormalizeClaims(claims)
	if err != nil {
		return "", errors.Trace(err)
	}

	// Save the original identity provider before transformers run. A token that is minted again keeps the one it has
	idp, _ := jwtClaims["iss"].(string)
	if strings.TrimPrefix(idp, "https://") == accesstokenapi.Hostname {
		idp, _ = jwtClaims["idp"].(string)
	}
	// Run claims transformers
	for _, transformer := range svc.claimsTransformers {
		if err := transformer(ctx, jwtClaims); err != nil {
			return "", errors.Trace(err)
		}
	}
	// Transformers may have added claims of any type, and what they add is not the caller's mistake
	jwtClaims, err = utils.NormalizeClaims(jwtClaims)
	if err != nil {
		return "", errors.Trace(err, http.StatusInternalServerError)
	}
	// Set critical claims last so they cannot be overridden by transformers
	jwtClaims["idp"] = idp
	jwtClaims["iss"] = "https://" + accesstokenapi.Hostname
	jwtClaims["iat"] = now.Add(-5 * time.Second).Unix() // 5 seconds in the past to account for clock skew
	jwtClaims["exp"] = exp.Add(5 * time.Second).Unix()  // 5 seconds of grace for clock skew
	jwtClaims["jti"] = utils.RandomIdentifier(16)

	t := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwtClaims)
	t.Header["kid"] = signingKey.kid

	signed, err := t.SignedString(signingKey.privateKey)
	if err != nil {
		return "", errors.Trace(err)
	}
	return signed, nil
}

/*
LocalKeys returns the public keys that this replica holds, in JWKS format: its own, and those that it collected from the
others, each with the time that it expires. It returns only its own if the caller already holds the same keys. The
replicas call it to share their keys, and no other microservice can: call JWKS instead.
*/
func (svc *Service) LocalKeys(ctx context.Context, knownHash string) (keys []accesstokenapi.JWK, err error) { // MARKER: LocalKeys
	svc.mu.RLock()
	current := svc.currentKey
	previous := svc.previousKey
	svc.mu.RUnlock()

	for _, kp := range []*keyPair{current, previous} {
		if kp == nil {
			continue
		}
		keys = append(keys, accesstokenapi.JWK{
			KTY: "OKP",
			CRV: "Ed25519",
			X:   base64.RawURLEncoding.EncodeToString(kp.publicKey),
			KID: kp.kid,
			Use: "sig",
			ALG: "EdDSA",
		})
	}
	own := len(keys)
	now := time.Now().Unix()
	for kid, key := range svc.peerKeys.ToMap() {
		// The others return this replica's own keys too
		if now < key.EXP && !containsKey(keys, kid) {
			keys = append(keys, key)
		}
	}
	if knownHash == hashKeys(keys) {
		return keys[:own], nil
	}
	return keys, nil
}

/*
JWKS returns the public keys that access tokens are signed with, in JWKS format, and the number of seconds that a caller
may trust them. Microbus verifies the actor of each request by itself, so call JWKS only to verify a token in your own
code.

Each replica signs with a key of its own. The replica that responds returns its own keys and those that it last
collected from the others, which can miss a new key. Name the key that you need, from the kid header of the token, and
the replica collects the keys again before it responds if it does not hold that one.

You may trust a key for the returned max age, counted from when you sent the request. Fetch the keys again within that
time. If no later response returns the key, you may trust it for another 15 minutes and no longer, since the replica
that signed with it may have shut down while its last tokens are still in use.
*/
func (svc *Service) JWKS(ctx context.Context, kid string) (keys []accesstokenapi.JWK, maxAgeSeconds int, err error) { // MARKER: JWKS
	keys, err = svc.LocalKeys(ctx, "")
	if err != nil {
		return nil, 0, errors.Trace(err)
	}
	if kid != "" && !containsKey(keys, kid) {
		err = svc.SyncKeys(ctx)
		if err != nil {
			return nil, 0, errors.Trace(err)
		}
		keys, err = svc.LocalKeys(ctx, "")
		if err != nil {
			return nil, 0, errors.Trace(err)
		}
	}
	return keys, int(svc.JWKSMaxAge() / time.Second), nil
}

/*
SyncKeys collects the public keys that the other replicas hold, for JWKS to return along with the replica's own.
*/
func (svc *Service) SyncKeys(ctx context.Context) (err error) { // MARKER: SyncKeys
	known, err := svc.LocalKeys(ctx, "")
	if err != nil {
		return errors.Trace(err)
	}
	for e := range accesstokenapi.NewMulticastClient(svc).LocalKeys(ctx, hashKeys(known)) {
		keys, err := e.Get()
		if err != nil {
			svc.LogWarn(ctx, "Leaving out the keys of a replica", "error", err)
			continue
		}
		svc.mu.Lock()
		for _, key := range keys {
			if key.EXP == 0 { // The replica's own
				key.EXP = time.Now().Add(peerKeyRetention).Unix()
			}
			held, ok := svc.peerKeys.Load(key.KID)
			if !ok || held.EXP < key.EXP {
				svc.peerKeys.Store(key.KID, key)
			}
		}
		svc.mu.Unlock()
	}
	return nil
}

// hashKeys returns a hash of the IDs of the keys, whatever their order.
func hashKeys(keys []accesstokenapi.JWK) string {
	kids := make([]string, 0, len(keys))
	for _, key := range keys {
		kids = append(kids, key.KID)
	}
	slices.Sort(kids)
	hash := sha256.Sum256([]byte(strings.Join(kids, " ")))
	return hex.EncodeToString(hash[:])
}

// containsKey tells whether one of the keys has the given ID.
func containsKey(keys []accesstokenapi.JWK, kid string) bool {
	return slices.ContainsFunc(keys, func(key accesstokenapi.JWK) bool {
		return key.KID == kid
	})
}
