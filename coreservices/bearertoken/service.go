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

package bearertoken

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/lru"

	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ bearertokenapi.Client
)

const (
	// keyActivationDelay is how long a primary key that changed at runtime is published in JWKS before it signs any
	// token, if there is an alternate key, which signs in its place.
	keyActivationDelay = 10 * time.Second
	// peerKeyRetention is how long a key of another replica is published after it was last collected, so that collections
	// that miss the replica do not withdraw its key. It is the same as that of the access token service.
	peerKeyRetention = 30 * time.Minute
)

// keyEntry holds a parsed Ed25519 key pair and its metadata.
type keyEntry struct {
	kid        string
	privateKey ed25519.PrivateKey
	publicKey  ed25519.PublicKey
}

// ClaimsTransformer adds, modifies or removes claims of a bearer token before it is signed, by changing the map in place.
// The claims are as decoded from JSON, so a number is a float64 and a list is an []any. The transformer cannot set iss,
// iat, exp or jti, which are set after it runs.
type ClaimsTransformer func(ctx context.Context, claims jwt.MapClaims) error

/*
Service implements the bearer.token.core microservice, which issues the long-lived JWTs with which users and other external
actors authenticate to the application. It signs them with the Ed25519 key of its PrivateKey config.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
	mu                 sync.RWMutex
	primary            *keyEntry
	alt                *keyEntry
	primaryRotatedAt   time.Time
	peerKeys           *lru.Cache[string, bearertokenapi.JWK] // By key ID
	issClaim           string
	claimsTransformers []ClaimsTransformer
}

/*
AddClaimsTransformer adds a function that changes the claims of each bearer token before it is signed. Transformers run in
the order that they were added. Add them before the microservice starts, such as in the callback of Init. Adding one to a
microservice that has started is an error.

Transformers run once for each token, normally when a user signs in, and the token keeps their claims until it expires. To
have a claim follow a change of the user, such as of their roles, set it in a claims transformer of the access token
microservice instead, which runs each time that a request exchanges the bearer token for an access token.

An error of a transformer fails the mint with the status of the error. A claim that holds a number of magnitude 2^53 or more
fails it with a 500: write such a number as a string.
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
	svc.issClaim = "https://" + svc.Hostname()
	primaryKey, err := svc.PrivateKey().Key()
	if err != nil {
		return errors.Trace(err)
	}
	altKey, err := svc.AltPrivateKey().Key()
	if err != nil {
		return errors.Trace(err)
	}
	// Auto-generate a key in LOCAL or TESTING if none is configured
	if primaryKey == nil && (svc.Deployment() == connector.LOCAL || svc.Deployment() == connector.TESTING) {
		_, primaryKey, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return errors.Trace(err)
		}
	}
	primary := newKeyEntry(primaryKey)
	alt := newKeyEntry(altKey)
	svc.mu.Lock()
	svc.primary = primary
	svc.alt = alt
	svc.mu.Unlock()
	svc.peerKeys = lru.New[string, bearertokenapi.JWK](math.MaxInt, peerKeyRetention) // Evicts by age only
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

// newKeyEntry returns the entry of an Ed25519 private key, with a kid derived from its public key, or nil if the key is
// nil.
func newKeyEntry(edKey ed25519.PrivateKey) *keyEntry {
	if edKey == nil {
		return nil
	}
	pubKey := edKey.Public().(ed25519.PublicKey)
	hash := sha256.Sum256(pubKey)
	return &keyEntry{
		kid:        base64.RawURLEncoding.EncodeToString(hash[:8]),
		privateKey: edKey,
		publicKey:  pubKey,
	}
}

/*
OnChangedPrivateKey is called when the PrivateKey config property changes.

PrivateKey is the Ed25519 private key that signs the tokens, in PKCS #8 format, either as PEM or as the base64 of the PEM
without its header and footer. If it is not set at startup, each replica generates a key of its own in the LOCAL and
TESTING deployments, and the tokens that it signed are no longer accepted after a restart. In other deployments, Mint
fails with a 503 without a key.
*/
func (svc *Service) OnChangedPrivateKey(ctx context.Context) (err error) { // MARKER: PrivateKey
	key, err := svc.PrivateKey().Key()
	if err != nil {
		return errors.Trace(err)
	}
	primary := newKeyEntry(key)

	// Mint reads the key and the time it changed together, so set them together
	svc.mu.Lock()
	svc.primary = primary
	svc.primaryRotatedAt = time.Now()
	svc.mu.Unlock()
	return nil
}

/*
OnChangedAltPrivateKey is called when the AltPrivateKey config property changes.

AltPrivateKey is another Ed25519 private key whose tokens are accepted, in the same format as PrivateKey. It is used to
rotate keys without signing out users. Set PrivateKey to the new key and AltPrivateKey to the old key together. A
running replica goes on signing with the old key for 10 seconds after it applies the change. Remove the old key once its
tokens expire, which is AuthTokenTTL and 10 minutes after the last replica applied the change.
*/
func (svc *Service) OnChangedAltPrivateKey(ctx context.Context) (err error) { // MARKER: AltPrivateKey
	key, err := svc.AltPrivateKey().Key()
	if err != nil {
		return errors.Trace(err)
	}
	alt := newKeyEntry(key)
	svc.mu.Lock()
	svc.alt = alt
	svc.mu.Unlock()
	return nil
}

/*
Mint signs a bearer token, a long-lived JWT with which a user or another external actor authenticates to the application,
with the claims that the caller gives it. Call it from the microservice that signs users in, once it has validated their
credentials, and return the token to the client. The client sends the token to the HTTP ingress in the header
Authorization: Bearer, or in a cookie named Authorization.

Mint does not check who the caller is or whether the claims are true: any microservice that can reach it on port :666
can sign in as any user with any role. The claims transformers of the application can change the claims before they are
signed. Mint then sets iss, iat, exp and jti, whatever the caller or a transformer set them to. The token is valid for
AuthTokenTTL, 30 days by default, and for 5 more minutes to allow for clock skew.

Claims that are not a JSON object are refused with a 400, and so is a claim that holds a number of magnitude 2^53 or
more, which a reader of the token would round. Write such a number as a string. Mint fails with a 503 if PrivateKey is
not set, or if it is known to be compromised.
*/
func (svc *Service) Mint(ctx context.Context, claims any) (token string, err error) { // MARKER: Mint
	now := time.Now().UTC()

	var jwtClaims jwt.MapClaims
	jwtClaims, err = utils.NormalizeClaims(claims)
	if err != nil {
		return "", errors.Trace(err)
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
	jwtClaims["iss"] = svc.issClaim
	jwtClaims["iat"] = now.Add(-5 * time.Minute).Unix()                   // 5 minutes in the past
	jwtClaims["exp"] = now.Add(svc.AuthTokenTTL() + 5*time.Minute).Unix() // 5 minutes of grace for clock skew
	jwtClaims["jti"] = utils.RandomIdentifier(24)

	// Choose the key last, since the keys can change while the transformers run
	svc.mu.RLock()
	key := svc.primary
	alt := svc.alt
	rotatedAt := svc.primaryRotatedAt
	svc.mu.RUnlock()
	if key == nil {
		return "", errors.New("no signing key configured", http.StatusServiceUnavailable)
	}
	// A primary key that changed recently may not be published by every replica yet
	if alt != nil && time.Since(rotatedAt) < keyActivationDelay && !svc.isCompromised(alt.kid) {
		key = alt
	}
	if svc.isCompromised(key.kid) {
		return "", errors.New("signing key is compromised", http.StatusServiceUnavailable)
	}

	t := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwtClaims)
	t.Header["kid"] = key.kid

	signed, err := t.SignedString(key.privateKey)
	if err != nil {
		return "", errors.Trace(err)
	}
	return signed, nil
}

/*
JWKS returns the public keys that bearer tokens are signed with, in JWKS format, and the number of seconds that a caller
may trust them. The HTTP ingress verifies the bearer tokens of requests by itself, so call JWKS only to verify a token in
your own code.

The replica that responds returns its own keys and those that it last collected from the others, which differ only while
a change of the keys rolls out. Name the key that you need, from the kid header of the token, and the replica collects
the keys again before it responds if it does not hold that one.

You may trust a key for the returned max age, counted from when you sent the request, and no longer unless a later
response returns the key again. Refuse a key that is marked as compromised at once and for that long, even if another
response returns the key without the mark.
*/
func (svc *Service) JWKS(ctx context.Context, kid string) (keys []bearertokenapi.JWK, maxAgeSeconds int, err error) { // MARKER: JWKS
	keys = svc.knownKeys()
	if kid != "" && !containsKey(keys, kid) {
		err = svc.SyncKeys(ctx)
		if err != nil {
			return nil, 0, errors.Trace(err)
		}
		keys = svc.knownKeys()
	}
	return keys, int(svc.JWKSMaxAge() / time.Second), nil
}

/*
LocalKeys returns the public keys of this replica alone, in JWKS format, and the key that its config declares compromised.
The replicas call it to share their keys, and no other microservice can: call JWKS instead.
*/
func (svc *Service) LocalKeys(ctx context.Context) (keys []bearertokenapi.JWK, err error) { // MARKER: LocalKeys
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	return svc.localKeysLocked(), nil
}

// localKeysLocked returns the keys of LocalKeys. The caller must hold the lock.
func (svc *Service) localKeysLocked() (keys []bearertokenapi.JWK) {
	keys = []bearertokenapi.JWK{}
	compromised := svc.compromisedKID()
	if compromised != "" {
		keys = append(keys, bearertokenapi.JWK{
			KTY:         "OKP",
			CRV:         "Ed25519",
			KID:         compromised,
			Compromised: true,
		})
	}
	for _, ke := range []*keyEntry{svc.primary, svc.alt} {
		if ke == nil || svc.isCompromised(ke.kid) {
			continue
		}
		keys = append(keys, bearertokenapi.JWK{
			KTY: "OKP",
			CRV: "Ed25519",
			X:   base64.RawURLEncoding.EncodeToString(ke.publicKey),
			KID: ke.kid,
			Use: "sig",
			ALG: "EdDSA",
		})
	}
	return keys
}

/*
SyncKeys collects the public keys of the other replicas, for JWKS to return along with the replica's own.
*/
func (svc *Service) SyncKeys(ctx context.Context) (err error) { // MARKER: SyncKeys
	for e := range bearertokenapi.NewMulticastClient(svc).LocalKeys(ctx) {
		keys, err := e.Get()
		if err != nil {
			svc.LogWarn(ctx, "Leaving out the keys of a replica", "error", err)
			continue
		}
		if frame.Of(e.HTTPResponse).FromID() == svc.ID() {
			continue
		}
		svc.mu.Lock()
		for _, key := range keys {
			if key.Compromised || !svc.isCompromised(key.KID) {
				svc.peerKeys.Store(key.KID, key)
			}
		}
		svc.mu.Unlock()
	}
	return nil
}

// compromisedKID returns the ID of the key that the config of this replica declares compromised, or an empty string.
func (svc *Service) compromisedKID() string {
	key, _ := svc.CompromisedPrivateKey().Key() // The config admits only a value that decodes
	if key == nil {
		return ""
	}
	return newKeyEntry(key).kid
}

// isCompromised tells whether the config of this replica, or of another, declares the key compromised.
func (svc *Service) isCompromised(kid string) bool {
	held, _ := svc.peerKeys.Load(kid)
	return held.Compromised || kid == svc.compromisedKID()
}

// knownKeys returns the public keys of this replica, and those it knows of the others.
func (svc *Service) knownKeys() (keys []bearertokenapi.JWK) {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	keys = svc.localKeysLocked()
	for kid := range svc.peerKeys.ToMap() {
		key, ok := svc.peerKeys.Load(kid) // Not if it expired
		if ok && !containsKey(keys, kid) {
			keys = append(keys, key)
		}
	}
	return keys
}

// containsKey tells whether one of the keys has the given ID.
func containsKey(keys []bearertokenapi.JWK, kid string) bool {
	return slices.ContainsFunc(keys, func(key bearertokenapi.JWK) bool {
		return key.KID == kid
	})
}
