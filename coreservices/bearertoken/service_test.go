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
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
)

var (
	_ context.Context
	_ io.Reader
	_ *http.Request
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ pub.Option
	_ sub.Option
	_ testarossa.Asserter
	_ bearertokenapi.Client
)

// generateTestPEM creates a new Ed25519 private key and returns it as PEM-encoded string.
func generateTestPEM() string {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	block := &pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	}
	return string(pem.EncodeToMemory(block))
}

// claimsOf returns the claims of a token without verifying it.
func claimsOf(token string) jwt.MapClaims {
	claims := jwt.MapClaims{}
	_, _, err := jwt.NewParser().ParseUnverified(token, claims)
	if err != nil {
		return nil
	}
	return claims
}

// MARKER: Mint

// MARKER: JWKS

// MARKER: PrivateKey

// MARKER: AltPrivateKey

func TestBearerToken_Mint(t *testing.T) { // MARKER: Mint
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := bearertokenapi.NewClient(tester)
	_ = client

	// Configure a test key
	testPEM := generateTestPEM()
	svc.Init(func(svc *Service) (err error) {
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(testPEM))
	})

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Use the following pattern for each test case

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			token, err := client.Mint(ctx, claims)
			assert.Expect(
				token, expectedToken,
				err, nil,
			)
		})
	*/

	t.Run("basic_mint", func(t *testing.T) {
		assert := testarossa.For(t)

		claims := map[string]any{
			"sub":    "user123",
			"tenant": "acme",
		}
		token, err := client.Mint(ctx, claims)
		if assert.NoError(err) {
			assert.NotZero(token)

			// Parse and verify the token
			svc.mu.RLock()
			pubKey := svc.primary.publicKey
			svc.mu.RUnlock()
			parsed, err := jwt.Parse(token, func(t *jwt.Token) (any, error) {
				return pubKey, nil
			})
			if assert.NoError(err) {
				assert.True(parsed.Valid)
				mapClaims := parsed.Claims.(jwt.MapClaims)
				assert.Expect(mapClaims["sub"], "user123")
				assert.Expect(mapClaims["tenant"], "acme")
				assert.Expect(mapClaims["iss"], "https://"+bearertokenapi.Hostname)
				assert.NotZero(mapClaims["jti"])
				assert.NotZero(mapClaims["iat"])
				assert.NotZero(mapClaims["exp"])
			}
		}
	})

	t.Run("kid_in_header", func(t *testing.T) {
		assert := testarossa.For(t)

		claims := map[string]any{"sub": "user1"}
		token, err := client.Mint(ctx, claims)
		if assert.NoError(err) {
			parser := jwt.NewParser()
			parsed, _, err := parser.ParseUnverified(token, jwt.MapClaims{})
			if assert.NoError(err) {
				kid, ok := parsed.Header["kid"].(string)
				assert.True(ok)
				svc.mu.RLock()
				assert.Expect(kid, svc.primary.kid)
				svc.mu.RUnlock()
			}
		}
	})

	t.Run("critical_claims_of_caller_are_replaced", func(t *testing.T) {
		assert := testarossa.For(t)

		now := time.Now()
		claims := map[string]any{
			"sub": "user1",
			"iss": "https://planted.example",
			"iat": now.Add(-time.Hour).Unix(),
			"exp": now.Add(100 * 365 * 24 * time.Hour).Unix(),
			"jti": "planted",
		}
		token, err := client.Mint(ctx, claims)
		after := time.Now()
		if assert.NoError(err) {
			minted := claimsOf(token)
			assert.Expect(
				minted["sub"], "user1",
				minted["iss"], "https://"+bearertokenapi.Hostname,
			)
			// The clocks of the replicas may differ by up to 5 minutes
			iat := int64(minted["iat"].(float64))
			assert.True(iat >= now.Add(-5*time.Minute).Unix())
			assert.True(iat <= after.Add(-5*time.Minute).Unix())
			exp := int64(minted["exp"].(float64))
			assert.True(exp >= now.Add(720*time.Hour+5*time.Minute).Unix())
			assert.True(exp <= after.Add(720*time.Hour+5*time.Minute).Unix())
			assert.NotEqual("planted", minted["jti"])

			another, err := client.Mint(ctx, claims)
			if assert.NoError(err) {
				assert.NotEqual(minted["jti"], claimsOf(another)["jti"])
			}
		}
	})

	t.Run("lifetime_is_auth_token_ttl", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAuthTokenTTL(time.Hour)
		assert.NoError(err)
		defer svc.ResetConfig("AuthTokenTTL")
		before := time.Now()
		token, err := client.Mint(ctx, map[string]any{"sub": "user1"})
		after := time.Now()
		if assert.NoError(err) {
			exp := int64(claimsOf(token)["exp"].(float64))
			assert.True(exp >= before.Add(time.Hour+5*time.Minute).Unix())
			assert.True(exp <= after.Add(time.Hour+5*time.Minute).Unix())
		}
	})

	t.Run("large_integer_is_refused", func(t *testing.T) {
		assert := testarossa.For(t)

		token, err := client.Mint(ctx, map[string]any{"uid": 1<<53 - 1, "tid": "7300000000000000001"})
		if assert.NoError(err) {
			assert.Expect(
				claimsOf(token)["uid"], float64(1<<53-1),
				claimsOf(token)["tid"], "7300000000000000001",
			)
		}

		_, err = client.Mint(ctx, map[string]any{"sub": "user1", "uid": 7300000000000000001})
		assert.Contains(err, "uid")
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})

	t.Run("claims_must_be_an_object", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, claims := range []any{"user1", 5, []string{"user1"}} {
			_, err := client.Mint(ctx, claims)
			assert.Error(err)
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		}
		for _, claims := range []any{nil, map[string]any{}} {
			_, err := client.Mint(ctx, claims)
			assert.NoError(err)
		}
	})

	t.Run("raw_base64_key", func(t *testing.T) {
		assert := testarossa.For(t)

		// Strip PEM header/footer to get raw base64
		block, _ := pem.Decode([]byte(testPEM))
		rawBase64 := base64.StdEncoding.EncodeToString(block.Bytes)

		// Load the raw base64 key
		key, err := bearertokenapi.PrivateKeyStr(rawBase64).Key()
		assert.NoError(err)
		svc.mu.Lock()
		svc.primary = newKeyEntry(key)
		svc.mu.Unlock()

		// Mint a token with the raw key
		claims := map[string]any{"sub": "raw-key-user"}
		token, err := client.Mint(ctx, claims)
		if assert.NoError(err) {
			assert.NotZero(token)

			// Verify the token is valid
			svc.mu.RLock()
			pubKey := svc.primary.publicKey
			svc.mu.RUnlock()
			parsed, err := jwt.Parse(token, func(t *jwt.Token) (any, error) {
				return pubKey, nil
			})
			if assert.NoError(err) {
				assert.Equal("raw-key-user", parsed.Claims.(jwt.MapClaims)["sub"])
			}
		}

		// Restore the original PEM key
		key, err = bearertokenapi.PrivateKeyStr(testPEM).Key()
		assert.NoError(err)
		svc.mu.Lock()
		svc.primary = newKeyEntry(key)
		svc.mu.Unlock()
	})

	t.Run("no_key_configured", func(t *testing.T) {
		assert := testarossa.For(t)

		// Clear the key
		svc.mu.Lock()
		savedKey := svc.primary
		svc.primary = nil
		svc.mu.Unlock()
		defer func() {
			svc.mu.Lock()
			svc.primary = savedKey
			svc.mu.Unlock()
		}()

		_, err := client.Mint(ctx, map[string]any{"sub": "x"})
		assert.Error(err)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	})
}

func TestBearerToken_DelayedKeyActivation(t *testing.T) { // MARKER: Mint
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := bearertokenapi.NewClient(tester)

	// Configure the initial (outgoing) key
	oldPEM := generateTestPEM()
	newPEM := generateTestPEM()
	svc.Init(func(svc *Service) (err error) {
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(oldPEM))
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		tester,
	)
	app.RunInTest(t)

	kidOf := func(token string) string {
		parsed, _, _ := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{})
		kid, _ := parsed.Header["kid"].(string)
		return kid
	}

	svc.mu.RLock()
	oldKid := svc.primary.kid
	svc.mu.RUnlock()

	// Rotate: the outgoing key moves to the alternate slot, a new key becomes primary.
	assert := testarossa.For(t)
	assert.NoError(svc.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(oldPEM)))
	assert.NoError(svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(newPEM)))

	svc.mu.RLock()
	newKid := svc.primary.kid
	svc.mu.RUnlock()
	assert.NotEqual(newKid, oldKid)

	t.Run("signs_with_alt_during_activation_delay", func(t *testing.T) {
		assert := testarossa.For(t)
		token, err := client.Mint(ctx, map[string]any{"sub": "u"})
		if assert.NoError(err) {
			assert.Expect(kidOf(token), oldKid)
		}
	})

	t.Run("signs_with_primary_after_activation_delay", func(t *testing.T) {
		assert := testarossa.For(t)
		svc.mu.Lock()
		svc.primaryRotatedAt = svc.primaryRotatedAt.Add(-2 * keyActivationDelay)
		svc.mu.Unlock()
		token, err := client.Mint(ctx, map[string]any{"sub": "u"})
		if assert.NoError(err) {
			assert.Expect(kidOf(token), newKid)
		}
	})

	t.Run("alt_set_after_primary", func(t *testing.T) {
		assert := testarossa.For(t)
		// The alternate key signs during the delay, whichever of the two was set first
		assert.NoError(svc.SetAltPrivateKey(""))
		assert.NoError(svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(oldPEM)))
		assert.NoError(svc.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(newPEM)))
		token, err := client.Mint(ctx, map[string]any{"sub": "u"})
		if assert.NoError(err) {
			assert.Expect(kidOf(token), newKid)
		}
	})

	t.Run("signs_with_primary_without_alt", func(t *testing.T) {
		assert := testarossa.For(t)
		// Without an alternate key, as when a compromised key is replaced, the new primary key signs at once
		assert.NoError(svc.SetAltPrivateKey(""))
		assert.NoError(svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(newPEM)))
		token, err := client.Mint(ctx, map[string]any{"sub": "u"})
		if assert.NoError(err) {
			assert.Expect(kidOf(token), newKid)
		}
	})
}

func TestBearerToken_JWKS(t *testing.T) { // MARKER: JWKS
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := bearertokenapi.NewClient(tester)
	_ = client

	// Configure test keys
	testPEM := generateTestPEM()
	altPEM := generateTestPEM()
	svc.Init(func(svc *Service) (err error) {
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(testPEM))
	})

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Use the following pattern for each test case

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			keys, _, err := client.JWKS(ctx, "")
			assert.NoError(err)
		})
	*/

	t.Run("returns_primary_key", func(t *testing.T) {
		assert := testarossa.For(t)

		keys, _, err := client.JWKS(ctx, "")
		if assert.NoError(err) {
			assert.Len(keys, 1)
			assert.Expect(keys[0].KTY, "OKP")
			assert.Expect(keys[0].CRV, "Ed25519")
			assert.Expect(keys[0].ALG, "EdDSA")
			assert.Expect(keys[0].Use, "sig")
			assert.NotZero(keys[0].X)
			assert.NotZero(keys[0].KID)
		}
	})

	t.Run("returns_both_keys", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set alt key
		err := svc.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(altPEM))
		assert.NoError(err)
		defer svc.SetAltPrivateKey("")

		keys, _, err := client.JWKS(ctx, "")
		if assert.NoError(err) {
			assert.Len(keys, 2)
			assert.NotEqual(keys[0].KID, keys[1].KID)
		}
	})

	t.Run("verify_token_with_jwks", func(t *testing.T) {
		assert := testarossa.For(t)

		// Mint a token
		token, err := client.Mint(ctx, map[string]any{"sub": "test"})
		assert.NoError(err)

		// Get JWKS
		jwks, _, err := client.JWKS(ctx, "")
		assert.NoError(err)

		// Parse unverified to get kid
		parser := jwt.NewParser()
		parsed, _, err := parser.ParseUnverified(token, jwt.MapClaims{})
		assert.NoError(err)
		kid := parsed.Header["kid"].(string)

		// Find matching key in JWKS
		var pubKeyBytes []byte
		for _, jwk := range jwks {
			if jwk.KID == kid {
				pubKeyBytes, err = base64.RawURLEncoding.DecodeString(jwk.X)
				assert.NoError(err)
				break
			}
		}
		assert.NotNil(pubKeyBytes)

		// Verify the token
		pubKey := ed25519.PublicKey(pubKeyBytes)
		verified, err := jwt.Parse(token, func(t *jwt.Token) (any, error) {
			return pubKey, nil
		})
		if assert.NoError(err) {
			assert.True(verified.Valid)
		}
	})
	t.Run("max_age", func(t *testing.T) {
		assert := testarossa.For(t)

		_, maxAgeSeconds, err := client.JWKS(ctx, "")
		if assert.NoError(err) {
			assert.Equal(int((15 * time.Minute).Seconds()), maxAgeSeconds)
		}

		err = svc.SetJWKSMaxAge(5 * time.Minute)
		assert.NoError(err)
		defer svc.ResetConfig("JWKSMaxAge")
		_, maxAgeSeconds, err = client.JWKS(ctx, "")
		if assert.NoError(err) {
			assert.Equal(int((5 * time.Minute).Seconds()), maxAgeSeconds)
		}

		err = svc.SetJWKSMaxAge(time.Second)
		assert.Error(err)
	})

	t.Run("keys_always_present", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.mu.Lock()
		primary, alt := svc.primary, svc.alt
		svc.primary, svc.alt = nil, nil
		svc.mu.Unlock()
		defer func() {
			svc.mu.Lock()
			svc.primary, svc.alt = primary, alt
			svc.mu.Unlock()
		}()

		res, err := tester.Request(ctx, pub.GET("https://"+Hostname+":888/jwks"))
		if assert.NoError(err) {
			var body map[string]any
			err = json.UnmarshalRead(res.Body, &body)
			assert.NoError(err)
			keys, ok := body["keys"].([]any)
			assert.True(ok, "%v", body)
			assert.Len(keys, 0)
		}
	})
}

// kidsOf returns the IDs of the keys that the replica returns when asked for the given one.
func kidsOf(t *testing.T, replica *Service, kid string) map[string]bool {
	keys, maxAgeSeconds, err := replica.JWKS(t.Context(), kid)
	testarossa.For(t).NoError(err)
	testarossa.For(t).NotZero(maxAgeSeconds)
	kids := map[string]bool{}
	for _, key := range keys {
		testarossa.For(t).False(kids[key.KID], "key is returned twice")
		kids[key.KID] = true
	}
	return kids
}

func TestBearerToken_KeyRollout(t *testing.T) { // MARKER: JWKS
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// A replica on the outgoing key, and one that starts with the incoming key
	outgoingPEM, incomingPEM := generateTestPEM(), generateTestPEM()
	before, after := NewService(), NewService()
	before.Init(func(svc *Service) (err error) {
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(outgoingPEM))
	})
	after.Init(func(svc *Service) (err error) {
		err = svc.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(outgoingPEM))
		if err != nil {
			return err
		}
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(incomingPEM))
	})

	// Run the testing app
	app := application.New()
	app.Add(before)
	app.Add(after)
	app.RunInTest(t)
	outgoing, incoming := before.primary.kid, after.primary.kid
	both := map[string]bool{outgoing: true, incoming: true}

	// The outgoing replica collects the incoming key only when it is asked for it
	assert.Equal(map[string]bool{outgoing: true}, kidsOf(t, before, ""))
	assert.Equal(map[string]bool{outgoing: true}, kidsOf(t, before, outgoing))
	assert.Equal(both, kidsOf(t, before, incoming))
	assert.Equal(both, kidsOf(t, before, ""))
	assert.Equal(both, kidsOf(t, after, ""))

	// The outgoing replica applies the change too
	err := before.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(outgoingPEM))
	assert.NoError(err)
	err = before.SetPrivateKey(bearertokenapi.PrivateKeyStr(incomingPEM))
	assert.NoError(err)
	assert.Equal(both, kidsOf(t, before, ""))

	// Once every replica drops the outgoing key, it is published only for as long as one remembers it of the others
	err = after.SetAltPrivateKey("")
	assert.NoError(err)
	err = after.SyncKeys(ctx)
	assert.NoError(err)
	assert.Equal(both, kidsOf(t, after, ""))
	err = before.SetAltPrivateKey("")
	assert.NoError(err)
	err = after.SyncKeys(ctx)
	assert.NoError(err)
	assert.Equal(both, kidsOf(t, after, ""))
	after.peerKeys.SetMaxAge(10 * time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	assert.Equal(map[string]bool{incoming: true}, kidsOf(t, after, ""))
	after.peerKeys.SetMaxAge(peerKeyRetention)
	assert.Equal(map[string]bool{incoming: true}, kidsOf(t, after, outgoing))
	assert.Equal(1, after.peerKeys.Len())
}

func TestBearerToken_CompromisedPrivateKey(t *testing.T) { // MARKER: CompromisedPrivateKey
	t.Parallel()

	// marksOf tells for each key that the replica returns whether it is marked as compromised
	marksOf := func(t *testing.T, keys []bearertokenapi.JWK) map[string]bool {
		assert := testarossa.For(t)
		marks := map[string]bool{}
		for _, key := range keys {
			_, ok := marks[key.KID]
			assert.False(ok, "key is returned twice")
			marks[key.KID] = key.Compromised
			assert.Equal(key.Compromised, key.X == "")
		}
		return marks
	}
	published := func(t *testing.T, svc *Service, kid string) map[string]bool {
		keys, _, err := svc.JWKS(t.Context(), kid)
		testarossa.For(t).NoError(err)
		return marksOf(t, keys)
	}
	kidOf := func(value string) string {
		key, _ := bearertokenapi.PrivateKeyStr(value).Key()
		return newKeyEntry(key).kid
	}
	signerOf := func(t *testing.T, svc *Service) (kid string, err error) {
		signed, err := svc.Mint(t.Context(), map[string]any{"sub": "user1"})
		if err != nil {
			return "", err
		}
		token, _, err := jwt.NewParser().ParseUnverified(signed, jwt.MapClaims{})
		testarossa.For(t).NoError(err)
		return token.Header["kid"].(string), nil
	}

	t.Run("keys_of_the_replica", func(t *testing.T) {
		assert := testarossa.For(t)

		leaked, other := generateTestPEM(), generateTestPEM()
		svc := NewService()
		svc.Init(func(svc *Service) (err error) {
			return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
		})
		app := application.New()
		app.Add(svc)
		app.RunInTest(t)
		err := svc.SetCompromisedPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
		assert.NoError(err)

		// As the only key, no token can be signed
		assert.Equal(map[string]bool{kidOf(leaked): true}, published(t, svc, ""))
		_, err = signerOf(t, svc)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))

		// As the alternate key, which would sign for a while after the primary changed
		err = svc.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
		assert.NoError(err)
		err = svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(other))
		assert.NoError(err)
		assert.Equal(map[string]bool{kidOf(leaked): true, kidOf(other): false}, published(t, svc, ""))
		kid, err := signerOf(t, svc)
		assert.NoError(err)
		assert.Equal(kidOf(other), kid)

		// No longer declared compromised
		err = svc.SetCompromisedPrivateKey("")
		assert.NoError(err)
		assert.Equal(map[string]bool{kidOf(leaked): false, kidOf(other): false}, published(t, svc, ""))
	})

	t.Run("rollout", func(t *testing.T) {
		assert := testarossa.For(t)
		ctx := t.Context()

		leaked, replacement := generateTestPEM(), generateTestPEM()
		leakedKID, replacementKID := kidOf(leaked), kidOf(replacement)
		before, after := NewService(), NewService()
		before.Init(func(svc *Service) (err error) {
			return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
		})
		after.Init(func(svc *Service) (err error) {
			err = svc.SetCompromisedPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
			if err != nil {
				return err
			}
			return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(replacement))
		})
		app := application.New()
		app.Add(before)
		app.Add(after)
		app.RunInTest(t)
		want := map[string]bool{leakedKID: true, replacementKID: false}

		// The replica with the new config never returns the key of the other one
		assert.Equal(want, published(t, after, ""))
		err := after.SyncKeys(ctx)
		assert.NoError(err)
		assert.Equal(want, published(t, after, ""))

		// The other one learns of the compromised key along with the new one
		assert.Equal(map[string]bool{leakedKID: false}, published(t, before, ""))
		assert.Equal(want, published(t, before, replacementKID))
		assert.Equal(want, published(t, before, leakedKID))
		_, err = signerOf(t, before)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))

		// It does not pass on what it learned, which would outlast the config
		keys, err := before.LocalKeys(ctx)
		assert.NoError(err)
		assert.Len(keys, 0)

		// A response with the key alone, of a replica that did not collect the mark, does not undo it
		late := NewService()
		late.Init(func(svc *Service) (err error) {
			return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
		})
		app.Add(late)
		err = app.Startup(ctx)
		assert.NoError(err)
		late.peerKeys.Clear()
		keys, err = late.LocalKeys(ctx)
		assert.NoError(err)
		assert.Equal(map[string]bool{leakedKID: false}, marksOf(t, keys))
		err = after.DeactivateSubscription(ctx, bearertokenapi.LocalKeys.Name)
		assert.NoError(err)
		err = before.SyncKeys(ctx)
		assert.NoError(err)
		assert.Equal(want, published(t, before, ""))
	})
}

// TestBearerToken_CompromisedDuringMint verifies that a token is not signed with a key that is replaced as compromised while
// a claims transformer runs.
func TestBearerToken_CompromisedDuringMint(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	leaked, replacement := generateTestPEM(), generateTestPEM()
	svc := NewService()
	svc.Init(func(svc *Service) (err error) {
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
	})
	err := svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
		err := svc.SetCompromisedPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
		if err != nil {
			return err
		}
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(replacement))
	})
	assert.NoError(err)
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	signed, err := svc.Mint(t.Context(), map[string]any{"sub": "user1"})
	assert.NoError(err)
	token, _, err := jwt.NewParser().ParseUnverified(signed, jwt.MapClaims{})
	assert.NoError(err)
	key, err := bearertokenapi.PrivateKeyStr(replacement).Key()
	assert.NoError(err)
	assert.Equal(newKeyEntry(key).kid, token.Header["kid"])
}

// TestBearerToken_CompromisedDuringSync verifies that a replica that collects the key that replaces a compromised one never
// returns it along with the compromised key without its mark, from which a verifier would go on trusting that key.
func TestBearerToken_CompromisedDuringSync(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	leaked, replacement := generateTestPEM(), generateTestPEM()
	before, after := NewService(), NewService()
	before.Init(func(svc *Service) (err error) {
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
	})
	after.Init(func(svc *Service) (err error) {
		err = svc.SetCompromisedPrivateKey(bearertokenapi.PrivateKeyStr(leaked))
		if err != nil {
			return err
		}
		return svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(replacement))
	})
	app := application.New()
	app.Add(before)
	app.Add(after)
	app.RunInTest(t)
	leakedKID, replacementKID := before.primary.kid, after.primary.kid

	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				keys := before.knownKeys()
				unmarked := slices.ContainsFunc(keys, func(key bearertokenapi.JWK) bool {
					return key.KID == leakedKID && !key.Compromised
				})
				if unmarked && !assert.False(containsKey(keys, replacementKID)) {
					return
				}
			}
		})
	}
	for start := time.Now(); time.Since(start) < 500*time.Millisecond; {
		before.mu.Lock()
		before.peerKeys.Clear()
		before.mu.Unlock()
		err := before.SyncKeys(ctx)
		assert.NoError(err)
	}
	close(done)
	wg.Wait()
	assert.True(containsKey(before.knownKeys(), replacementKID))
}

func TestBearerToken_KeysCollectedAtStartup(t *testing.T) {
	t.Parallel()

	// Run the testing app, with a replica that starts after another
	first, second := NewService(), NewService()
	app := application.New()
	app.Add(first)
	app.Add(second)
	app.RunInTest(t)

	assert := testarossa.For(t)
	assert.Equal(map[string]bool{first.primary.kid: true, second.primary.kid: true}, kidsOf(t, second, ""))
}

func TestBearerToken_WithdrawnKeyOfOnlyReplica(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	// The replica does not remember its own key as one of another
	err := svc.SyncKeys(ctx)
	assert.NoError(err)
	err = svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(generateTestPEM()))
	assert.NoError(err)
	assert.Equal(map[string]bool{svc.primary.kid: true}, kidsOf(t, svc, ""))
}

func TestBearerToken_AddClaimsTransformer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Initialize the microservice with claims transformers
	svc := NewService()
	err := svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
		claims["role"] = "admin"
		return nil
	})
	assert.NoError(err)
	err = svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
		if sub, ok := claims["sub"].(string); ok {
			claims["greeting"] = "hello " + sub
		}
		return nil
	})
	assert.NoError(err)

	// Initialize the testers
	tester := connector.New("tester.client")
	client := bearertokenapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	t.Run("enriches_claims", func(t *testing.T) {
		assert := testarossa.For(t)

		claims := map[string]any{"sub": "user123"}
		token, err := client.Mint(ctx, claims)
		if assert.NoError(err) {
			svc.mu.RLock()
			pubKey := svc.primary.publicKey
			svc.mu.RUnlock()
			parsed, err := jwt.Parse(token, func(t *jwt.Token) (any, error) {
				return pubKey, nil
			})
			if assert.NoError(err) {
				mapClaims := parsed.Claims.(jwt.MapClaims)
				assert.Expect(mapClaims["role"], "admin")
				assert.Expect(mapClaims["greeting"], "hello user123")
			}
		}
	})
}

func TestBearerToken_KeysAtStartup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("both_keys_are_published", func(t *testing.T) {
		assert := testarossa.For(t)

		svc := NewService()
		assert.NoError(svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(generateTestPEM())))
		assert.NoError(svc.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(generateTestPEM())))
		app := application.New()
		app.Add(svc)
		app.RunInTest(t)

		keys, _, err := svc.JWKS(ctx, "")
		assert.NoError(err)
		assert.Len(keys, 2)
	})

	t.Run("no_key_is_generated_in_deployed_modes", func(t *testing.T) {
		assert := testarossa.For(t)

		// With a key of its own, each replica would refuse the tokens of the others
		for _, deployment := range []string{connector.LAB, connector.PROD} {
			svc := NewService()
			assert.NoError(svc.SetDeployment(deployment))
			assert.NoError(svc.OnStartup(ctx))
			_, err := svc.Mint(ctx, map[string]any{"sub": "user1"})
			assert.Error(err)
			assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
		}
	})
}

func TestBearerToken_OnChangedPrivateKey(t *testing.T) { // MARKER: PrivateKey
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	t.Run("invalid_key_is_rejected", func(t *testing.T) {
		assert := testarossa.For(t)

		// The value is a secret, so the connector redacts its validator's message
		for _, value := range []string{"not a key", "Zm9v"} {
			err := svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(value))
			if assert.Error(err) {
				assert.Contains(err.Error(), "rejected by its custom validator")
			}
			err = svc.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(value))
			assert.Error(err)
		}
		assert.Expect(
			svc.PrivateKey().String(), "",
			svc.AltPrivateKey().String(), "",
		)
	})

	t.Run("invalid_key_fails_startup", func(t *testing.T) {
		assert := testarossa.For(t)

		other := NewService()
		other.SetPrivateKey("not a key")
		err := other.Startup(ctx)
		if assert.Error(err) {
			assert.Contains(err.Error(), "rejected by its custom validator")
			return
		}
		other.Shutdown(ctx)
	})

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.SetPrivateKey(bearertokenapi.PrivateKeyStr(value))
			assert.NoError(err)
		})
	*/
}

func TestBearerToken_OnChangedAltPrivateKey(t *testing.T) { // MARKER: AltPrivateKey
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.SetAltPrivateKey(bearertokenapi.PrivateKeyStr(value))
			assert.NoError(err)
		})
	*/
}

func TestBearerToken_ClaimsTransformerOutcomes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice with a claims transformer that each test case replaces
	var transform ClaimsTransformer
	svc := NewService()
	err := svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
		return transform(ctx, claims)
	})
	testarossa.For(t).NoError(err)

	// Initialize the testers
	tester := connector.New("tester.client")
	client := bearertokenapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	t.Run("error_keeps_its_status", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
			transform = func(ctx context.Context, claims jwt.MapClaims) error {
				return errors.New("no such user", status)
			}
			token, err := client.Mint(ctx, map[string]any{"sub": "user1"})
			assert.Error(err)
			assert.Expect(
				token, "",
				errors.StatusCode(err), status,
			)
		}
	})

	t.Run("critical_claims_are_replaced", func(t *testing.T) {
		assert := testarossa.For(t)

		expiry := time.Now().Add(100 * 365 * 24 * time.Hour).Unix()
		transform = func(ctx context.Context, claims jwt.MapClaims) error {
			claims["iss"] = "https://planted.example"
			claims["exp"] = expiry
			claims["jti"] = "planted"
			return nil
		}
		token, err := client.Mint(ctx, map[string]any{"sub": "user1", "iss": "https://idp.example"})
		if assert.NoError(err) {
			minted := claimsOf(token)
			assert.Expect(
				minted["sub"], "user1",
				minted["iss"], "https://"+bearertokenapi.Hostname,
			)
			assert.NotEqual(float64(expiry), minted["exp"])
			assert.NotEqual("planted", minted["jti"])
		}
	})

	t.Run("large_integer_is_refused", func(t *testing.T) {
		assert := testarossa.For(t)

		transform = func(ctx context.Context, claims jwt.MapClaims) error {
			claims["tid"] = int64(7300000000000000001)
			return nil
		}
		_, err := client.Mint(ctx, map[string]any{"sub": "user1"})
		// The mistake is not the caller's
		assert.Contains(err, "tid")
		assert.Equal(http.StatusInternalServerError, errors.StatusCode(err))
	})

	t.Run("large_integer_of_caller_does_not_reach_transformer", func(t *testing.T) {
		assert := testarossa.For(t)

		called := false
		transform = func(ctx context.Context, claims jwt.MapClaims) error {
			called = true
			delete(claims, "profile")
			return nil
		}
		_, err := client.Mint(ctx, map[string]any{"profile": map[string]any{"uid": 7300000000000000001}})
		assert.Contains(err, "profile")
		assert.Expect(
			errors.StatusCode(err), http.StatusBadRequest,
			called, false,
		)
	})

	t.Run("not_added_after_startup", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
			return nil
		})
		assert.Error(err)
	})
}

func TestBearerToken_LocalKeys(t *testing.T) { // MARKER: LocalKeys
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := bearertokenapi.NewClient(svc) // Only a replica may call the private port
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			keys, err := client.LocalKeys(ctx)
			assert.Expect(
				keys, expectedKeys,
				err, nil,
			)
		})
	*/

	t.Run("leaves_out_keys_of_others", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.peerKeys.Store("other", bearertokenapi.JWK{KID: "other"})
		keys, err := client.LocalKeys(ctx)
		if assert.NoError(err) && assert.Len(keys, 1) {
			assert.Equal(svc.primary.kid, keys[0].KID)
		}
	})
}

func TestBearerToken_SyncKeys(t *testing.T) { // MARKER: SyncKeys
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.SyncKeys(ctx)
			assert.NoError(err)
		})
	*/

	t.Run("runs_often_enough", func(t *testing.T) {
		assert := testarossa.For(t)

		interval, err := time.ParseDuration(bearertokenapi.SyncKeys.Interval)
		assert.NoError(err)
		// Collections that miss a replica do not withdraw its key
		assert.True(peerKeyRetention >= 8*interval)
		assert.Equal(peerKeyRetention, svc.peerKeys.MaxAge())
	})

	t.Run("collects_keys_of_others_only", func(t *testing.T) {
		assert := testarossa.For(t)

		other := NewService()
		app.Add(other)
		err := app.Startup(ctx)
		assert.NoError(err)

		err = svc.SyncKeys(ctx)
		assert.NoError(err)
		assert.Equal(1, svc.peerKeys.Len())
		assert.True(svc.peerKeys.Exists(other.primary.kid))
		assert.Equal(map[string]bool{svc.primary.kid: true, other.primary.kid: true}, kidsOf(t, svc, ""))
	})
}
