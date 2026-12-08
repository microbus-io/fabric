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
	"io"
	"net/http"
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

	"github.com/microbus-io/fabric/coreservices/accesstoken/accesstokenapi"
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
	_ accesstokenapi.Client
)

// MARKER: Mint

// MARKER: JWKS

// MARKER: LocalKeys

// MARKER: RotateKey

func TestAccessToken_RotateKey(t *testing.T) { // MARKER: RotateKey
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
		HINT: Use the following pattern for each test case

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.RotateKey(ctx)
			assert.NoError(err)
		})
	*/

	t.Run("initial_key", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.mu.RLock()
		current := svc.currentKey
		previous := svc.previousKey
		svc.mu.RUnlock()
		assert.NotNil(current)
		assert.Nil(previous)
		assert.NotZero(current.kid)
		assert.NotNil(current.privateKey)
		assert.NotNil(current.publicKey)
	})

	t.Run("no_rotate_before_interval", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.mu.RLock()
		kidBefore := svc.currentKey.kid
		svc.mu.RUnlock()

		err := svc.RotateKey(ctx)
		assert.NoError(err)

		svc.mu.RLock()
		kidAfter := svc.currentKey.kid
		svc.mu.RUnlock()
		assert.Expect(kidAfter, kidBefore)
	})

	t.Run("rotate_after_interval", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set a short rotation interval for testing
		err := svc.SetKeyRotationInterval(2 * time.Hour)
		assert.NoError(err)

		svc.mu.RLock()
		kidBefore := svc.currentKey.kid
		svc.mu.RUnlock()

		// Backdate the key to simulate time passing
		svc.mu.Lock()
		svc.currentKey.createdAt = svc.currentKey.createdAt.Add(-3 * time.Hour)
		svc.mu.Unlock()

		err = svc.RotateKey(ctx)
		assert.NoError(err)

		svc.mu.RLock()
		kidAfter := svc.currentKey.kid
		previousKid := svc.previousKey.kid
		svc.mu.RUnlock()
		assert.NotEqual(kidAfter, kidBefore)
		assert.Expect(previousKid, kidBefore)
	})
}

func TestAccessToken_Mint(t *testing.T) { // MARKER: Mint
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := accesstokenapi.NewClient(tester)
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
			parsed, err := jwt.Parse(token, func(t *jwt.Token) (any, error) {
				svc.mu.RLock()
				defer svc.mu.RUnlock()
				return svc.currentKey.publicKey, nil
			})
			if assert.NoError(err) {
				assert.True(parsed.Valid)
				mapClaims := parsed.Claims.(jwt.MapClaims)
				assert.Expect(mapClaims["sub"], "user123")
				assert.Expect(mapClaims["tenant"], "acme")
				assert.Expect(mapClaims["iss"], "https://"+accesstokenapi.Hostname)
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
				assert.Expect(kid, svc.currentKey.kid)
				svc.mu.RUnlock()
			}
		}
	})
}

func TestAccessToken_DelayedKeyActivation(t *testing.T) { // MARKER: Mint
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := accesstokenapi.NewClient(tester)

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

	// Rotate, leaving a fresh current key and the initial key as previous.
	err := svc.generateKey(ctx)
	testarossa.For(t).NoError(err)

	svc.mu.RLock()
	currentKid := svc.currentKey.kid
	previousKid := svc.previousKey.kid
	svc.mu.RUnlock()

	t.Run("signs_with_previous_during_activation_delay", func(t *testing.T) {
		assert := testarossa.For(t)
		token, err := client.Mint(ctx, map[string]any{"sub": "u"})
		if assert.NoError(err) {
			assert.Expect(kidOf(token), previousKid)
		}
	})

	t.Run("signs_with_current_after_activation_delay", func(t *testing.T) {
		assert := testarossa.For(t)
		svc.mu.Lock()
		svc.currentKey.createdAt = svc.currentKey.createdAt.Add(-2 * keyActivationDelay)
		svc.mu.Unlock()
		token, err := client.Mint(ctx, map[string]any{"sub": "u"})
		if assert.NoError(err) {
			assert.Expect(kidOf(token), currentKid)
		}
	})
}

func TestAccessToken_LocalKeys(t *testing.T) { // MARKER: LocalKeys
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := accesstokenapi.NewClient(tester)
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
		HINT: Use the following pattern for each test case

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			keys, err := client.LocalKeys(ctx)
			assert.NoError(err)
		})
	*/

	t.Run("returns_current_key", func(t *testing.T) {
		assert := testarossa.For(t)

		keys, err := client.LocalKeys(ctx)
		if assert.NoError(err) {
			// Only current key, no previous yet
			assert.Len(keys, 1)
			assert.Expect(keys[0].KTY, "OKP")
			assert.Expect(keys[0].CRV, "Ed25519")
			assert.Expect(keys[0].ALG, "EdDSA")
			assert.Expect(keys[0].Use, "sig")
			assert.NotZero(keys[0].X)
			assert.NotZero(keys[0].KID)
		}
	})

	t.Run("returns_both_keys_after_rotation", func(t *testing.T) {
		assert := testarossa.For(t)

		// Force rotation by backdating
		err := svc.SetKeyRotationInterval(2 * time.Hour)
		assert.NoError(err)
		svc.mu.Lock()
		svc.currentKey.createdAt = svc.currentKey.createdAt.Add(-3 * time.Hour)
		svc.mu.Unlock()
		err = svc.RotateKey(ctx)
		assert.NoError(err)

		keys, err := client.LocalKeys(ctx)
		if assert.NoError(err) {
			assert.Len(keys, 2)
			// Both should have different KIDs
			assert.NotEqual(keys[0].KID, keys[1].KID)
		}
	})
}

func TestAccessToken_JWKS(t *testing.T) { // MARKER: JWKS
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := accesstokenapi.NewClient(tester)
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
		HINT: Use the following pattern for each test case

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			keys, _, err := client.JWKS(ctx)
			assert.NoError(err)
		})
	*/

	t.Run("aggregates_keys", func(t *testing.T) {
		assert := testarossa.For(t)

		keys, _, err := client.JWKS(ctx)
		if assert.NoError(err) {
			// Single replica, should have at least 1 key
			assert.True(len(keys) >= 1)
			assert.Expect(keys[0].KTY, "OKP")
			assert.Expect(keys[0].CRV, "Ed25519")
		}
	})

	t.Run("includes_rotated_keys", func(t *testing.T) {
		assert := testarossa.For(t)

		// Force rotation
		err := svc.SetKeyRotationInterval(2 * time.Hour)
		assert.NoError(err)
		svc.mu.Lock()
		svc.currentKey.createdAt = svc.currentKey.createdAt.Add(-3 * time.Hour)
		svc.mu.Unlock()
		err = svc.RotateKey(ctx)
		assert.NoError(err)

		keys, _, err := client.JWKS(ctx)
		if assert.NoError(err) {
			assert.Len(keys, 2)
		}
	})
	t.Run("max_age", func(t *testing.T) {
		assert := testarossa.For(t)

		_, maxAgeSeconds, err := client.JWKS(ctx)
		if assert.NoError(err) {
			assert.Equal(int((15 * time.Minute).Seconds()), maxAgeSeconds)
		}

		err = svc.SetJWKSMaxAge(5 * time.Minute)
		assert.NoError(err)
		defer svc.ResetConfig("JWKSMaxAge")
		_, maxAgeSeconds, err = client.JWKS(ctx)
		if assert.NoError(err) {
			assert.Equal(int((5 * time.Minute).Seconds()), maxAgeSeconds)
		}
	})
}

func TestAccessToken_JWKSPartial(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test, and a second replica whose LocalKeys fails
	svc := NewService()
	failing := NewMock()
	failing.MockLocalKeys(func(ctx context.Context) (keys []accesstokenapi.JWK, err error) {
		return nil, errors.New("replica is failing", http.StatusInternalServerError)
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		failing,
	)
	app.RunInTest(t)

	t.Run("leaves_out_failing_replica", func(t *testing.T) {
		assert := testarossa.For(t)

		keys, maxAgeSeconds, err := svc.JWKS(ctx)
		if assert.NoError(err) {
			assert.Len(keys, 1)
			assert.NotZero(maxAgeSeconds)
		}
	})

	t.Run("fails_when_no_replica_returns_keys", func(t *testing.T) {
		assert := testarossa.For(t)

		// Only the failing replica answers
		err := svc.DeactivateSubscription(ctx, accesstokenapi.LocalKeys.Name)
		assert.NoError(err)
		_, _, err = svc.JWKS(ctx)
		assert.Error(err)

		// No replica answers
		err = failing.DeactivateSubscription(ctx, accesstokenapi.LocalKeys.Name)
		assert.NoError(err)
		_, _, err = svc.JWKS(ctx)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))

		err = svc.ActivateSubscription(accesstokenapi.LocalKeys.Name)
		assert.NoError(err)
		keys, _, err := svc.JWKS(ctx)
		if assert.NoError(err) {
			assert.Len(keys, 1)
		}
	})
}

func TestAccessToken_AddClaimsTransformer(t *testing.T) {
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
	client := accesstokenapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	t.Run("enriches_claims", func(t *testing.T) {
		assert := testarossa.For(t)

		claims := map[string]any{"sub": "user123"}
		token, err := client.Mint(ctx, claims)
		if assert.NoError(err) {
			parsed, err := jwt.Parse(token, func(t *jwt.Token) (any, error) {
				svc.mu.RLock()
				defer svc.mu.RUnlock()
				return svc.currentKey.publicKey, nil
			})
			if assert.NoError(err) {
				mapClaims := parsed.Claims.(jwt.MapClaims)
				assert.Expect(mapClaims["role"], "admin")
				assert.Expect(mapClaims["greeting"], "hello user123")
			}
		}
	})
}
