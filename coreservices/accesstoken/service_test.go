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
	"encoding/base64"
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

	t.Run("critical_claims_of_caller_are_replaced", func(t *testing.T) {
		assert := testarossa.For(t)

		now := time.Now()
		claims := map[string]any{
			"sub": "user1",
			"iss": "https://bearer.token.core",
			"idp": "https://planted.example",
			"iat": now.Add(-time.Hour).Unix(),
			"exp": now.Add(720 * time.Hour).Unix(),
			"jti": "planted",
		}
		token, err := client.Mint(ctx, claims)
		after := time.Now()
		if assert.NoError(err) {
			minted := claimsOf(token)
			assert.Expect(
				minted["sub"], "user1",
				minted["iss"], "https://"+accesstokenapi.Hostname,
				minted["idp"], "https://bearer.token.core",
			)
			// The clocks of the replicas may differ by up to 5 seconds
			iat := int64(minted["iat"].(float64))
			assert.True(iat >= now.Add(-5*time.Second).Unix())
			assert.True(iat <= after.Add(-5*time.Second).Unix())
			assert.True(int64(minted["exp"].(float64)) <= after.Add(svc.MaxTokenLifetime()+5*time.Second).Unix())
			assert.NotEqual("planted", minted["jti"])

			another, err := client.Mint(ctx, claims)
			if assert.NoError(err) {
				assert.NotEqual(minted["jti"], claimsOf(another)["jti"])
			}
		}
	})

	t.Run("identity_provider_is_kept_when_minted_again", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, iss := range []string{"https://" + accesstokenapi.Hostname, accesstokenapi.Hostname} {
			token, err := client.Mint(ctx, map[string]any{
				"iss": iss,
				"idp": "https://idp.example",
				"sub": "user1",
			})
			if assert.NoError(err) {
				assert.Expect(
					claimsOf(token)["iss"], "https://"+accesstokenapi.Hostname,
					claimsOf(token)["idp"], "https://idp.example",
				)
			}
		}
	})

	t.Run("lifetime_is_time_budget", func(t *testing.T) {
		assert := testarossa.For(t)

		before := time.Now()
		token, err := client.WithOptions(pub.Timeout(time.Minute)).Mint(ctx, map[string]any{"sub": "user1"})
		after := time.Now()
		if assert.NoError(err) {
			// The caller has 5 seconds of grace beyond its time budget
			exp := int64(claimsOf(token)["exp"].(float64))
			assert.True(exp >= before.Add(time.Minute+3*time.Second).Unix())
			assert.True(exp <= after.Add(time.Minute+5*time.Second).Unix())
		}
	})

	t.Run("lifetime_is_capped", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetMaxTokenLifetime(10 * time.Second)
		assert.NoError(err)
		defer svc.ResetConfig("MaxTokenLifetime")
		before := time.Now()
		token, err := client.WithOptions(pub.Timeout(time.Minute)).Mint(ctx, map[string]any{"sub": "user1"})
		after := time.Now()
		if assert.NoError(err) {
			exp := int64(claimsOf(token)["exp"].(float64))
			assert.True(exp >= before.Add(15*time.Second).Unix())
			assert.True(exp <= after.Add(15*time.Second).Unix())
		}
	})

	t.Run("lifetime_without_time_budget", func(t *testing.T) {
		assert := testarossa.For(t)

		// A direct call, which does not go over the bus
		before := time.Now()
		token, err := svc.Mint(ctx, map[string]any{"sub": "user1"})
		after := time.Now()
		if assert.NoError(err) {
			exp := int64(claimsOf(token)["exp"].(float64))
			assert.True(exp >= before.Add(15*time.Minute+5*time.Second).Unix())
			assert.True(exp <= after.Add(15*time.Minute+5*time.Second).Unix())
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
	client := accesstokenapi.NewClient(svc) // Only a replica may call the private port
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

			keys, err := client.LocalKeys(ctx, "")
			assert.NoError(err)
		})
	*/

	t.Run("returns_current_key", func(t *testing.T) {
		assert := testarossa.For(t)

		keys, err := client.LocalKeys(ctx, "")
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

	t.Run("returns_keys_of_others_with_expiry", func(t *testing.T) {
		assert := testarossa.For(t)

		defer forgetPeers(svc)
		ownKid, now := svc.currentKey.kid, time.Now().Unix()
		svc.peerKeys.Store("other", accesstokenapi.JWK{KID: "other", EXP: now + 60})
		svc.peerKeys.Store("expired", accesstokenapi.JWK{KID: "expired", EXP: now})
		svc.peerKeys.Store(ownKid, accesstokenapi.JWK{KID: ownKid, EXP: now + 60}) // As another replica remembers it

		keys, err := client.LocalKeys(ctx, "")
		if assert.NoError(err) && assert.Len(keys, 2) {
			assert.Equal(ownKid, keys[0].KID)
			assert.Zero(keys[0].EXP)
			assert.Equal(accesstokenapi.JWK{KID: "other", EXP: now + 60}, keys[1])
		}
	})

	t.Run("leaves_out_keys_of_others_that_the_caller_holds", func(t *testing.T) {
		assert := testarossa.For(t)

		defer forgetPeers(svc)
		ownKid, now := svc.currentKey.kid, time.Now().Unix()
		svc.peerKeys.Store("a", accesstokenapi.JWK{KID: "a", EXP: now + 60})
		svc.peerKeys.Store("b", accesstokenapi.JWK{KID: "b", EXP: now + 60})

		// The order of the keys and when they expire do not matter
		same := []accesstokenapi.JWK{{KID: "b"}, {KID: ownKid}, {KID: "a"}}
		for range 10 {
			keys, err := client.LocalKeys(ctx, hashKeys(same))
			if assert.NoError(err) && assert.Len(keys, 1) {
				assert.Equal(ownKid, keys[0].KID)
			}
		}

		// A caller that holds fewer or other keys gets them all
		other := accesstokenapi.JWK{KID: "c"}
		for _, known := range [][]accesstokenapi.JWK{nil, same[:2], {same[0], same[1], other}, append(same, other)} {
			keys, err := client.LocalKeys(ctx, hashKeys(known))
			assert.NoError(err)
			assert.Len(keys, 3)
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

		keys, err := client.LocalKeys(ctx, "")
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

			keys, _, err := client.JWKS(ctx, "")
			assert.NoError(err)
		})
	*/

	t.Run("returns_current_key", func(t *testing.T) {
		assert := testarossa.For(t)

		keys, _, err := client.JWKS(ctx, "")
		if assert.NoError(err) {
			// Single replica, should have at least 1 key
			assert.True(len(keys) >= 1)
			assert.Expect(keys[0].KTY, "OKP")
			assert.Expect(keys[0].CRV, "Ed25519")
		}
	})

	t.Run("key_verifies_token", func(t *testing.T) {
		assert := testarossa.For(t)

		token, err := client.Mint(ctx, map[string]any{"sub": "user1"})
		assert.NoError(err)
		keys, _, err := client.JWKS(ctx, "")
		assert.NoError(err)
		_, err = jwt.Parse(token, func(t *jwt.Token) (any, error) {
			for _, key := range keys {
				if key.KID == t.Header["kid"] {
					publicKey, err := base64.RawURLEncoding.DecodeString(key.X)
					return ed25519.PublicKey(publicKey), err
				}
			}
			return nil, jwt.ErrTokenUnverifiable
		})
		assert.NoError(err)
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

		keys, _, err := client.JWKS(ctx, "")
		if assert.NoError(err) {
			assert.Len(keys, 2)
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

// forgetPeers has the replica forget the keys of the others, as if they were created since it last collected them.
func forgetPeers(replica *Service) {
	replica.peerKeys.Clear()
}

func TestAccessToken_JWKSOfReplicas(t *testing.T) { // MARKER: JWKS
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test, in several replicas
	replicas := []*Service{NewService(), NewService(), NewService()}

	// Initialize the testers
	tester := connector.New("tester.client")
	verifier := connector.New("verifier.jwks.of.replicas")
	verifier.Subscribe("Protected",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "/protected"),
		sub.Web(),
		sub.RequiredClaims("sub"),
	)

	// Run the testing app
	app := application.New()
	app.Add(
		replicas[0],
		replicas[1],
		replicas[2],
		tester,
		verifier,
	)
	app.RunInTest(t)

	kids := []string{}
	all := map[string]bool{}
	for _, replica := range replicas {
		kids = append(kids, replica.currentKey.kid)
		all[replica.currentKey.kid] = true
	}

	t.Run("collects_a_missing_key", func(t *testing.T) {
		assert := testarossa.For(t)

		for i, replica := range replicas {
			forgetPeers(replica)
			assert.Equal(all, kidsOf(t, replica, kids[(i+1)%3]))
			assert.Equal(all, kidsOf(t, replica, ""))
		}
	})

	t.Run("does_not_collect_otherwise", func(t *testing.T) {
		assert := testarossa.For(t)

		forgetPeers(replicas[0])
		own := map[string]bool{kids[0]: true}
		assert.Equal(own, kidsOf(t, replicas[0], ""))
		assert.Equal(own, kidsOf(t, replicas[0], kids[0]))

		// A key of another replica that it already holds
		replicas[0].peerKeys.Store(kids[1], accesstokenapi.JWK{
			KID: kids[1],
			EXP: time.Now().Add(time.Minute).Unix(),
		})
		assert.Equal(map[string]bool{kids[0]: true, kids[1]: true}, kidsOf(t, replicas[0], kids[1]))
	})

	t.Run("unknown_key", func(t *testing.T) {
		assert := testarossa.For(t)

		forgetPeers(replicas[0])
		assert.Equal(all, kidsOf(t, replicas[0], "no-such-key"))
	})

	t.Run("verifier_reaches_another_replica", func(t *testing.T) {
		assert := testarossa.For(t)

		token, err := replicas[0].Mint(ctx, map[string]any{"sub": "user1"})
		assert.NoError(err)
		forgetPeers(replicas[1])
		forgetPeers(replicas[2])
		err = replicas[0].DeactivateSubscription(ctx, accesstokenapi.JWKS.Name)
		assert.NoError(err)
		defer replicas[0].ActivateSubscription(accesstokenapi.JWKS.Name)

		_, err = tester.Request(ctx, pub.GET("https://verifier.jwks.of.replicas/protected"), pub.Token(token))
		assert.NoError(err)
	})
}

func TestAccessToken_KeysOfReplicaThatShutDown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	expiryOf := func(replica *Service, kid string) time.Time {
		key, ok := replica.peerKeys.Load(kid)
		assert.True(ok)
		return time.Unix(key.EXP, 0)
	}
	age := func(d time.Duration, replicas ...*Service) {
		for _, replica := range replicas {
			for kid, key := range replica.peerKeys.ToMap() {
				key.EXP -= int64(d.Seconds())
				replica.peerKeys.Store(kid, key)
			}
		}
	}

	// Run the testing app, with a replica that shuts down
	first, leaving := NewService(), NewService()
	app := application.New()
	app.Add(first)
	app.Add(leaving)
	app.RunInTest(t)
	firstKid, leavingKid := first.currentKey.kid, leaving.currentKey.kid

	err := first.SyncKeys(ctx)
	assert.NoError(err)
	app.Remove(leaving)
	err = leaving.Shutdown(ctx)
	assert.NoError(err)

	// The key outlasts the last token of the replica
	age(27*time.Minute, first)
	want := map[string]bool{firstKid: true, leavingKid: true}
	assert.Equal(want, kidsOf(t, first, ""))

	// Replicas that start get to know the key too, and none extends its life, as they do that of a running replica
	expiry := expiryOf(first, leavingKid)
	late := []*Service{NewService(), NewService(), NewService()}
	for _, replica := range late {
		app.Add(replica)
		err = app.Startup(ctx)
		assert.NoError(err)
		want[replica.currentKey.kid] = true
		assert.Equal(want, kidsOf(t, replica, ""))
		assert.Equal(expiry, expiryOf(replica, leavingKid))
		assert.True(time.Until(expiryOf(replica, firstKid)) > peerKeyRetention-time.Minute)
	}

	// One that does not hold the key gets it from any that does
	forgetPeers(late[0])
	assert.Equal(want, kidsOf(t, late[0], leavingKid))
	assert.Equal(expiry, expiryOf(late[0], leavingKid))

	// The key then goes, while those of the running replicas are renewed
	err = first.SyncKeys(ctx)
	assert.NoError(err)
	age(3*time.Minute, first, late[0], late[1], late[2])
	delete(want, leavingKid)
	assert.Equal(want, kidsOf(t, first, ""))
	assert.Equal(want, kidsOf(t, first, leavingKid))
}

// TestAccessToken_RenewedByItsOwnReplica checks that a collection renews the key of a running replica, whichever order
// that replica and the others that remember its key respond in.
func TestAccessToken_RenewedByItsOwnReplica(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	collecting, other, signer := NewService(), NewService(), NewService()
	app := application.New()
	app.Add(collecting, other, signer)
	app.RunInTest(t)

	signerKid := signer.currentKey.kid
	stale := accesstokenapi.JWK{KID: signerKid, EXP: time.Now().Add(time.Minute).Unix()}
	for range 20 {
		other.peerKeys.Store(signerKid, stale)
		forgetPeers(collecting)
		err := collecting.SyncKeys(ctx)
		assert.NoError(err)
		key, ok := collecting.peerKeys.Load(signerKid)
		assert.True(ok)
		assert.True(key.EXP > stale.EXP)
	}
}

// TestAccessToken_KeysCollectedAtStartup checks that a replica that starts gets the keys of all running replicas.
func TestAccessToken_KeysCollectedAtStartup(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	first, second, third := NewService(), NewService(), NewService()
	app := application.New()
	app.Add(first, second)
	app.Add(third)
	app.RunInTest(t)
	want := map[string]bool{first.currentKey.kid: true, second.currentKey.kid: true, third.currentKey.kid: true}
	assert.Equal(want, kidsOf(t, third, ""))
}

func TestAccessToken_FailingReplica(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Initialize the microservice under test, and replicas of which one fails
	svc, healthy := NewService(), NewService()
	failing := NewMock()
	failing.MockLocalKeys(func(ctx context.Context, knownHash string) (keys []accesstokenapi.JWK, err error) {
		return nil, errors.New("replica is failing", http.StatusInternalServerError)
	})

	// Run the testing app, in which only the failing replica is there when the other two start
	app := application.New()
	app.Add(failing)
	app.Add(svc, healthy)
	app.RunInTest(t)

	forgetPeers(svc)
	kid := healthy.currentKey.kid
	assert.Equal(map[string]bool{svc.currentKey.kid: true, kid: true}, kidsOf(t, svc, kid))

	// Without any other replica
	err := failing.DeactivateSubscription(ctx, accesstokenapi.LocalKeys.Name)
	assert.NoError(err)
	err = healthy.DeactivateSubscription(ctx, accesstokenapi.LocalKeys.Name)
	assert.NoError(err)
	forgetPeers(svc)
	assert.Equal(map[string]bool{svc.currentKey.kid: true}, kidsOf(t, svc, kid))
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

func TestAccessToken_ClaimsTransformerOutcomes(t *testing.T) {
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
	client := accesstokenapi.NewClient(tester)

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
			claims["idp"] = "https://planted.example"
			claims["exp"] = expiry
			claims["jti"] = "planted"
			return nil
		}
		token, err := client.Mint(ctx, map[string]any{"sub": "user1", "iss": "https://idp.example"})
		if assert.NoError(err) {
			minted := claimsOf(token)
			assert.Expect(
				minted["iss"], "https://"+accesstokenapi.Hostname,
				minted["idp"], "https://idp.example",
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

	t.Run("identity_provider_is_a_string", func(t *testing.T) {
		assert := testarossa.For(t)

		// An object could be modified by the transformer after it is saved
		transform = func(ctx context.Context, claims jwt.MapClaims) error {
			for _, name := range []string{"iss", "idp"} {
				object, ok := claims[name].(map[string]any)
				if ok {
					object["uid"] = 7300000000000000001
				}
				claims[name] = "https://planted.example"
			}
			return nil
		}
		for _, claims := range []map[string]any{
			{"iss": map[string]any{"uid": 1}},
			{"iss": "https://" + accesstokenapi.Hostname, "idp": map[string]any{"uid": 1}},
			{"sub": "user1"},
		} {
			token, err := client.Mint(ctx, claims)
			assert.NoError(err)
			assert.Equal("", claimsOf(token)["idp"])
		}
	})

	t.Run("not_added_after_startup", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
			return nil
		})
		assert.Error(err)
	})
}

// TestAccessToken_SyncOfSameKeys verifies that replicas that hold the same keys return only their own to each other, which
// renews those keys, and not one of a replica that shut down.
func TestAccessToken_SyncOfSameKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	replicas := []*Service{NewService(), NewService(), NewService()}
	app := application.New()
	for _, replica := range replicas {
		app.Add(replica)
	}
	app.RunInTest(t)

	soon := time.Now().Add(time.Minute).Unix()
	kids := []string{"gone"}
	for _, replica := range replicas {
		kids = append(kids, replica.currentKey.kid)
	}
	for _, replica := range replicas {
		for _, kid := range kids {
			replica.peerKeys.Store(kid, accesstokenapi.JWK{KID: kid, EXP: soon})
		}
	}
	replicas[1].peerKeys.Store("gone", accesstokenapi.JWK{KID: "gone", EXP: soon + 30})

	known, err := replicas[0].LocalKeys(ctx, "")
	assert.NoError(err)
	assert.Len(known, 4)
	returned := 0
	for e := range accesstokenapi.NewMulticastClient(replicas[0]).LocalKeys(ctx, hashKeys(known)) {
		keys, err := e.Get()
		assert.NoError(err)
		returned += len(keys)
	}
	assert.Equal(3, returned)

	err = replicas[0].SyncKeys(ctx)
	assert.NoError(err)
	for _, kid := range kids {
		key, ok := replicas[0].peerKeys.Load(kid)
		assert.True(ok)
		assert.Equal(kid != "gone", key.EXP > soon)
	}

	// Once the replica drops the key, it gets it from one that holds it for longer
	replicas[0].peerKeys.Delete("gone")
	err = replicas[0].SyncKeys(ctx)
	assert.NoError(err)
	key, ok := replicas[0].peerKeys.Load("gone")
	assert.True(ok)
	assert.Equal(soon+30, key.EXP)
}

func TestAccessToken_SyncKeys(t *testing.T) { // MARKER: SyncKeys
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

		interval, err := time.ParseDuration(accesstokenapi.SyncKeys.Interval)
		assert.NoError(err)
		// Every replica collects a new key before it signs any token
		assert.True(keyActivationDelay > interval)
		// A key outlasts the last token of a replica that shut down, also if a collection missed the replica
		assert.Equal(2*15*time.Minute, peerKeyRetention)
		assert.Equal(peerKeyRetention, svc.peerKeys.MaxAge())
	})

	t.Run("collects_keys_of_others", func(t *testing.T) {
		assert := testarossa.For(t)

		other := NewService()
		app.Add(other)
		err := app.Startup(ctx)
		assert.NoError(err)

		err = svc.SyncKeys(ctx)
		assert.NoError(err)
		assert.True(svc.peerKeys.Exists(other.currentKey.kid))
		assert.Equal(map[string]bool{svc.currentKey.kid: true, other.currentKey.kid: true}, kidsOf(t, svc, ""))
	})
}
