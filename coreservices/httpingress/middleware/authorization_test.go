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

package middleware

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

var (
	bearerTokenSigKey = strings.Repeat("0123456789abcdef", 4)
	accessTokenSigKey = strings.Repeat("0011223344556677", 4)
)

func TestAuthorization_Validation(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := Authorization(exchange)

	// Valid token
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/page", nil)
	r.Header.Set("Authorization", "Bearer "+mintBearerToken(jwt.MapClaims{"sub": "foo@example.com", "ok": true}))

	received := false
	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		var actor struct {
			Sub string `json:"sub"`
		}
		_, _ = frame.Of(r).ParseActor(&actor)
		received = actor.Sub == "foo@example.com"
		return nil
	})(w, r)
	if assert.NoError(err) {
		assert.True(received)
	}

	// The name of the scheme is not case-sensitive
	w = httpx.NewResponseRecorder()
	r, _ = http.NewRequest("GET", "/page", nil)
	r.Header.Set("Authorization", "bearer "+mintBearerToken(jwt.MapClaims{"sub": "foo@example.com", "ok": true}))

	received = false
	err = mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		var actor struct {
			Sub string `json:"sub"`
		}
		_, _ = frame.Of(r).ParseActor(&actor)
		received = actor.Sub == "foo@example.com"
		return nil
	})(w, r)
	if assert.NoError(err) {
		assert.True(received)
	}

	// Refused token
	w = httpx.NewResponseRecorder()
	r, _ = http.NewRequest("GET", "/page", nil)
	r.Header.Set("Authorization", "Bearer "+mintBearerToken(jwt.MapClaims{"sub": "foo@example.com", "ok": false}))

	received = true
	err = mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		received = r.Header.Get(frame.HeaderActor) != ""
		return nil
	})(w, r)
	if assert.Error(err) {
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
		assert.True(received, "The handler must not run")
	}
}

func TestAuthorization_IncorrectSignature(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"iss": bearertokenapi.Hostname, "sub": "foo@example.com", "ok": true})
	incorrectlySignedToken, _ := token.SignedString([]byte("incorrect-signature"))

	mw := Authorization(exchange)

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/page", nil)
	r.Header.Set("Authorization", "Bearer "+incorrectlySignedToken)

	received := true
	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		received = r.Header.Get(frame.HeaderActor) != ""
		return nil
	})(w, r)
	if assert.Error(err) {
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
		assert.True(received, "The handler must not run")
	}
}

func TestAuthorization_Order(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	actor := struct {
		Sub string `json:"sub"`
		By  string `json:"by"`
	}{}

	mw := Authorization(exchange)

	// Authorization cookie
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/page", nil)
	cookie := &http.Cookie{
		Name:     "Authorization",
		Value:    mintBearerToken(jwt.MapClaims{"sub": "foo@example.com", "by": "cookie", "ok": true}),
		MaxAge:   60,
		HttpOnly: true,
		Secure:   false,
		Path:     "/",
	}
	r.AddCookie(cookie)

	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		frame.Of(r).ParseActor(&actor)
		return nil
	})(w, r)
	if assert.NoError(err) {
		assert.Equal("cookie", actor.By)
	}

	// Authorization: Bearer
	w = httpx.NewResponseRecorder()
	r.Header.Set("Authorization", "Bearer "+mintBearerToken(jwt.MapClaims{"sub": "foo@example.com", "by": "header", "ok": true}))
	r.AddCookie(cookie) // Overridden by the header
	err = mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		frame.Of(r).ParseActor(&actor)
		return nil
	})(w, r)
	if assert.NoError(err) {
		assert.Equal("header", actor.By)
	}
}

func TestAuthorization_MalformedJWT(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	validatorCalled := false
	mw := Authorization(func(ctx context.Context, token string) (actorJWT string, err error) {
		validatorCalled = true
		return "", nil
	})

	// AuthToken header
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/page", nil)
	r.Header.Set("Authorization", "Bearer This-is-not-a-JWT")

	received := true
	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		received = r.Header.Get(frame.HeaderActor) != ""
		return nil
	})(w, r)
	if assert.NoError(err) {
		assert.False(validatorCalled)
		assert.False(received)
	}
}

func TestAuthorization_NoJWT(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	validatorCalled := false
	mw := Authorization(func(ctx context.Context, token string) (actorJWT string, err error) {
		validatorCalled = true
		return "", nil
	})

	// AuthToken header
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/page", nil)

	received := true
	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		received = r.Header.Get(frame.HeaderActor) != ""
		return nil
	})(w, r)
	if assert.NoError(err) {
		assert.False(received)
		assert.False(validatorCalled)
	}
}

// mintBearerToken signs a token as the bearer token service, unless the claims name another issuer.
func mintBearerToken(claims jwt.MapClaims) string {
	if claims["iss"] == nil {
		claims["iss"] = "https://" + bearertokenapi.Hostname
	}
	x := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, _ := x.SignedString([]byte(bearerTokenSigKey))
	return s
}

func mintAccessToken(claims jwt.MapClaims) string {
	x := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, _ := x.SignedString([]byte(accessTokenSigKey))
	return s
}

func exchange(ctx context.Context, bearerToken string) (accessToken string, err error) {
	parsedToken, _ := jwt.Parse(bearerToken, func(t *jwt.Token) (any, error) {
		return []byte(bearerTokenSigKey), nil
	})
	if parsedToken == nil || !parsedToken.Valid {
		return "", nil
	}
	claims, ok := parsedToken.Claims.(jwt.MapClaims)
	if !ok {
		return "", nil
	}
	if okVal, exists := claims["ok"]; !exists || !okVal.(bool) {
		return "", nil
	}
	return mintAccessToken(claims), nil
}

// TestAuthorization_OwnTokenRemoved checks that a token of the bearer token service never goes past the middleware, whether it is accepted or
// not, and that all other credentials do.
func TestAuthorization_OwnTokenRemoved(t *testing.T) {
	t.Parallel()

	good := mintBearerToken(jwt.MapClaims{"sub": "foo@example.com", "ok": true})
	refused := mintBearerToken(jwt.MapClaims{"sub": "foo@example.com", "ok": false})
	foreign := mintBearerToken(jwt.MapClaims{"sub": "foo@example.com", "ok": true, "iss": "https://idp.example"})

	mw := Authorization(exchange)
	const accepted, anonymous, unauthorized = "accepted", "anonymous", "unauthorized"
	for _, tc := range []struct {
		name       string
		header     []string
		cookie     string
		want       string
		wantHeader []string
		wantCookie string
	}{
		{"header", []string{"Bearer " + good}, "a=1", accepted, nil, "a=1"},
		{"header_any_case", []string{"bearer  " + good}, "", accepted, nil, ""},
		{"header_tab", []string{"Bearer\t" + good}, "", accepted, nil, ""},
		{"refused_header_tab", []string{"Bearer \t" + refused}, "", unauthorized, nil, ""},
		{"cookie", nil, "a=1; Authorization=" + good + "; b=2", accepted, nil, "a=1; b=2"},
		{"quoted_cookie", nil, `Authorization="` + good + `"`, accepted, nil, ""},
		{"repeated_cookie", nil, "Authorization=" + good + "; Authorization=" + refused, accepted, nil, ""},
		{"header_over_cookie", []string{"Bearer " + good}, "a=1; Authorization=" + refused, accepted, nil, "a=1"},
		{"refused_header", []string{"Bearer " + refused}, "", unauthorized, nil, ""},
		{"refused_header_over_cookie", []string{"Bearer " + refused}, "Authorization=" + good, unauthorized, nil, ""},
		{"refused_cookie", nil, "a=1; Authorization=" + refused, anonymous, nil, "a=1"},
		{"basic", []string{"Basic dTpw"}, "a=1;b=2", anonymous, []string{"Basic dTpw"}, "a=1;b=2"},
		{"basic_beside_cookie", []string{"Basic dTpw"}, "Authorization=" + good, accepted, []string{"Basic dTpw"}, ""},
		{"secret_key", []string{"Bearer secret"}, "", anonymous, []string{"Bearer secret"}, ""},
		{"foreign_header", []string{"Bearer " + foreign}, "", anonymous, []string{"Bearer " + foreign}, ""},
		{"foreign_header_beside_cookie", []string{"Bearer " + foreign}, "Authorization=" + good, accepted, []string{"Bearer " + foreign}, ""},
		{"foreign_header_beside_header", []string{"Bearer " + foreign, "Bearer " + good}, "", accepted, []string{"Bearer " + foreign}, ""},
		{"foreign_cookie", nil, "Authorization=" + foreign, anonymous, nil, "Authorization=" + foreign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			r, _ := http.NewRequest("GET", "/", nil)
			for _, value := range tc.header {
				r.Header.Add("Authorization", value)
			}
			if tc.cookie != "" {
				r.Header.Set("Cookie", tc.cookie)
			}
			w := httpx.NewResponseRecorder()
			got := unauthorized
			err := mw(func(w http.ResponseWriter, r *http.Request) error {
				got = anonymous
				if r.Header.Get(frame.HeaderActor) != "" {
					got = accepted
				}
				assert.Equal(tc.wantHeader, r.Header["Authorization"])
				assert.Equal(tc.wantCookie, r.Header.Get("Cookie"))
				return nil
			})(w, r)
			assert.Equal(tc.want, got)
			if tc.want == unauthorized {
				assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
				assert.Equal(`Bearer error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
			} else {
				assert.NoError(err)
			}
		})
	}
}
