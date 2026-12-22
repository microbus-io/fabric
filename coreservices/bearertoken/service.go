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
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/internal/utils"

	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ bearertokenapi.Client
)

// keyActivationDelay is how long a primary key that changed at runtime is published in JWKS before it signs any token,
// if there is an alternate key, which signs in its place.
const keyActivationDelay = 10 * time.Second

// keyEntry holds a parsed Ed25519 key pair and its metadata.
type keyEntry struct {
	kid        string
	privateKey ed25519.PrivateKey
	publicKey  ed25519.PublicKey
}

// ClaimsTransformer is a function that transforms JWT claims in place before token signing.
// Transformers are called in the order they were added and may add, modify, or remove claims.
type ClaimsTransformer func(ctx context.Context, claims jwt.MapClaims) error

/*
Service implements the external token issuer which signs long-lived JWTs
with Ed25519 keys for external actor authentication.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
	mu                 sync.RWMutex
	primary            *keyEntry
	alt                *keyEntry
	primaryRotatedAt   time.Time
	issClaim           string
	claimsTransformers []ClaimsTransformer
}

// AddClaimsTransformer registers a function that transforms JWT claims before token signing.
// Transformers are called in the order they were added. Must be called during initialization,
// before the service starts.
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

PrivateKey is the Ed25519 private key used to sign JWTs, in PEM or raw base64 format.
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

AltPrivateKey is an alternative Ed25519 private key used during key rotation, in PEM or raw base64 format.
JWKS publishes it beside PrivateKey. To rotate keys, set it to the new key, then swap it with PrivateKey,
then remove it once the tokens of the old key expire, each step on every replica before the next.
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
Mint signs a JWT with the given claims.
Claims with a number of 2^53 or more are refused with a 400, since a reader of the token would round it: use a string.
*/
func (svc *Service) Mint(ctx context.Context, claims any) (token string, err error) { // MARKER: Mint
	svc.mu.RLock()
	key := svc.primary
	alt := svc.alt
	rotatedAt := svc.primaryRotatedAt
	svc.mu.RUnlock()

	if key == nil {
		return "", errors.New("no signing key configured", http.StatusServiceUnavailable)
	}

	// A primary key that changed recently may not be published by every replica yet
	if alt != nil && time.Since(rotatedAt) < keyActivationDelay {
		key = alt
	}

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

	t := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwtClaims)
	t.Header["kid"] = key.kid

	signed, err := t.SignedString(key.privateKey)
	if err != nil {
		return "", errors.Trace(err)
	}
	return signed, nil
}

/*
JWKS returns the public keys of the token issuer in JWKS format, and the number of seconds a caller may trust them.
The response holds the replica's complete key set. A caller may trust each key for the returned max age after it
sent the request, and must not trust it longer unless a later response renews it.
*/
func (svc *Service) JWKS(ctx context.Context) (keys []bearertokenapi.JWK, maxAgeSeconds int, err error) { // MARKER: JWKS
	svc.mu.RLock()
	primary := svc.primary
	alt := svc.alt
	svc.mu.RUnlock()

	result := []bearertokenapi.JWK{}
	for _, ke := range []*keyEntry{primary, alt} {
		if ke == nil {
			continue
		}
		jwk := bearertokenapi.JWK{
			KTY: "OKP",
			CRV: "Ed25519",
			X:   base64.RawURLEncoding.EncodeToString(ke.publicKey),
			KID: ke.kid,
			Use: "sig",
			ALG: "EdDSA",
		}
		result = append(result, jwk)
	}
	return result, int(svc.JWKSMaxAge() / time.Second), nil
}
