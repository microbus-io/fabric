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

package login

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/accesstoken"
	"github.com/microbus-io/fabric/coreservices/accesstoken/accesstokenapi"
	"github.com/microbus-io/fabric/coreservices/bearertoken"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/exampleservices/login/loginapi"
)

func TestLogin_Login(t *testing.T) { // MARKER: Login
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := loginapi.NewClient(tester)

	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("login_form_displayed", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.Login(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				// Check basic HTML structure
				assert.HTMLMatch(body, "HTML", "")
				assert.HTMLMatch(body, "HEAD", "")
				assert.HTMLMatch(body, "BODY", "")
				assert.HTMLMatch(body, "TITLE", "Login")

				// Check form structure
				assert.HTMLMatch(body, "FORM", "")
				assert.HTMLMatch(body, `FORM[method="POST"]`, "")

				// Check input elements
				assert.HTMLMatch(body, `INPUT[type="text"][name="u"]`, "")
				assert.HTMLMatch(body, `INPUT[type="password"][name="p"]`, "")
				assert.HTMLMatch(body, `INPUT[type="submit"][name="l"]`, "")
				assert.HTMLMatch(body, `INPUT[type="hidden"][name="src"]`, "")

				// Check labels
				assert.HTMLMatch(body, "BODY", "Username")
				assert.HTMLMatch(body, "BODY", "Password")
			}
		}
	})

	t.Run("successful_login", func(t *testing.T) {
		assert := testarossa.For(t)

		for user, roles := range map[string][]string{
			"admin@example.com":   {"a"},
			"manager@example.com": {"m", "u"},
			"user@example.com":    {"u"},
		} {
			formData := url.Values{
				"u": {user},
				"p": {"password"},
				"l": {"Login"},
			}
			res, err := client.Login(ctx, "POST", "", formData)
			if !assert.NoError(err) || !assert.Expect(res.StatusCode, http.StatusSeeOther) || !assert.Len(res.Cookies(), 1) {
				continue
			}
			// The cookie holds a token of the user, with the user's own roles, for as long as the token is valid
			cookie := res.Cookies()[0]
			var claims struct {
				jwt.RegisteredClaims
				Roles []string `json:"roles"`
			}
			_, _, err = jwt.NewParser().ParseUnverified(cookie.Value, &claims)
			assert.Expect(
				err, nil,
				claims.Subject, user,
				claims.Roles, roles,
				cookie.Name, "Authorization",
				cookie.HttpOnly, true,
				cookie.SameSite, http.SameSiteLaxMode,
			)
			if assert.NotNil(claims.ExpiresAt) {
				ttl := time.Until(claims.ExpiresAt.Time)
				assert.True(ttl > 0 && (ttl-time.Duration(cookie.MaxAge)*time.Second).Abs() < time.Minute)
			}
		}
	})

	t.Run("form_is_submitted_by_post", func(t *testing.T) {
		assert := testarossa.For(t)

		query := "?u=manager@example.com&p=password&l=Login"
		for _, method := range []string{"GET", "POST"} {
			res, err := client.Login(ctx, method, query, nil)
			if assert.NoError(err) {
				assert.Expect(
					res.StatusCode, http.StatusOK,
					len(res.Cookies()), 0,
				)
			}
		}
	})

	t.Run("malformed_form", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.Login(ctx, "GET", "?src=%zz", nil)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})

	t.Run("denied_login", func(t *testing.T) {
		assert := testarossa.For(t)

		formData := url.Values{
			"u":   {"manager@example.com"},
			"p":   {"wr0ng-passw0rd"},
			"l":   {"Login"},
			"src": {"/login.example/manager-only"},
		}
		res, err := client.Login(ctx, "POST", "", formData)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			assert.Equal("", res.Header.Get("Set-Cookie"))
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.HTMLMatch(body, "DIV.denied", "Access Denied")
			// The form keeps what was typed, other than the password
			assert.HTMLMatch(body, `INPUT[name="u"][value="manager@example.com"]`, "")
			assert.HTMLMatch(body, `INPUT[name="src"][value="/login.example/manager-only"]`, "")
			assert.NotContains(string(body), "wr0ng-passw0rd")
		}
	})

	t.Run("form_is_not_sent_to_next_page", func(t *testing.T) {
		assert := testarossa.For(t)

		// Log in as a browser does, and follow the redirect
		followed := []*http.Request{}
		browser := http.Client{
			Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				followed = append(followed, r)
				return tester.Request(r.Context(), pub.Method(r.Method), pub.URL("https:/"+r.URL.RequestURI()), pub.CopyHeaders(r.Header), pub.Body(r.Body))
			}),
		}
		formData := url.Values{
			"u":   {"manager@example.com"},
			"p":   {"password"},
			"l":   {"Login"},
			"src": {"/login.example/next"},
		}
		_, err := browser.PostForm("https://ingress.example/login.example/login", formData)
		assert.Error(err) // There is no such page
		if assert.Len(followed, 2) {
			assert.Equal("/login.example/next", followed[1].URL.Path)
			assert.Equal("GET", followed[1].Method)
			assert.Nil(followed[1].Body)
		}
	})

	t.Run("redirect_to_local_src_only", func(t *testing.T) {
		assert := testarossa.For(t)

		login := func(src string) (location string) {
			formData := url.Values{
				"u":   {"manager@example.com"},
				"p":   {"password"},
				"l":   {"Login"},
				"src": {src},
			}
			res, err := client.Login(ctx, "POST", "", formData)
			if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusSeeOther) {
				return res.Header.Get("Location")
			}
			return ""
		}
		assert.Equal("/login.example/manager-only?x=1", login("/login.example/manager-only?x=1"))
		for _, src := range []string{
			"",
			"https://evil.example/x",
			"//evil.example/x",
			"/\\evil.example/x",
			"\\\\evil.example/x",
			"/\t/evil.example/x",
			"/\n/evil.example/x",
			"evil.example/x",
		} {
			location := login(src)
			assert.True(strings.HasSuffix(location, "/welcome"), "%q redirected to %q", src, location)
		}
	})
}

// TestLogin_TokenCookie checks that the cookie is kept to HTTPS in the deployments that are served over it.
func TestLogin_TokenCookie(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for deployment, secure := range map[string]bool{
		connector.LOCAL:   false,
		connector.TESTING: false,
		connector.LAB:     true,
		connector.PROD:    true,
	} {
		svc := NewService()
		err := svc.SetDeployment(deployment)
		assert.NoError(err)
		cookie := svc.tokenCookie("token", 60)
		assert.Expect(
			cookie.Secure, secure,
			cookie.HttpOnly, true,
			cookie.SameSite, http.SameSiteLaxMode,
		)
	}
}

// transportFunc is a function that makes the requests of an HTTP client.
type transportFunc func(r *http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestLogin_Logout(t *testing.T) { // MARKER: Logout
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := loginapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("logout_clears_cookie", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set the actor
		actor := Actor{
			Subject: "someone@example.com",
			Roles:   []string{"m", "u"},
		}
		actorJWT, err := accesstokenapi.NewClient(tester).Mint(ctx, actor)
		assert.NoError(err)
		res, err := client.WithOptions(pub.Token(actorJWT)).Logout(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusSeeOther) {
			// Check that the Authorization cookie is cleared
			cookies := res.Header.Values("Set-Cookie")
			found := slices.ContainsFunc(cookies, func(cookie string) bool {
				return strings.Contains(cookie, "Authorization=; Path=/; Max-Age=0;")
			})
			assert.True(found, "Expected Authorization cookie to be cleared")
		}
	})
}

func TestLogin_Welcome(t *testing.T) { // MARKER: Welcome
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := loginapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("no_role_denied", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.Welcome(ctx, "GET", "", nil)
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))

		actorJWT, err := accesstokenapi.NewClient(tester).Mint(ctx, Actor{Subject: "someone@example.com"})
		assert.NoError(err)
		_, err = client.WithOptions(pub.Token(actorJWT)).Welcome(ctx, "GET", "", nil)
		assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	})

	t.Run("manager_and_user_welcome", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set actor with manager and user roles
		actor := Actor{
			Subject: "someone@example.com",
			Roles:   []string{"m", "u"},
		}
		actorJWT, err := accesstokenapi.NewClient(tester).Mint(ctx, actor)
		assert.NoError(err)
		res, err := client.WithOptions(pub.Token(actorJWT)).Welcome(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "YES, you rule")
				assert.HTMLMatch(body, "TD PRE", `"sub": "someone@example.com"`)
				assert.NotContains(body, actorJWT)
			}
		}
	})

	t.Run("admin_welcome", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set actor with admin role
		actor := Actor{
			Subject: "someone@example.com",
			Roles:   []string{"a"},
		}
		actorJWT, err := accesstokenapi.NewClient(tester).Mint(ctx, actor)
		assert.NoError(err)
		res, err := client.WithOptions(pub.Token(actorJWT)).Welcome(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "YES, you're all powerful")
			}
		}
	})
}

func TestLogin_AdminOnly(t *testing.T) { // MARKER: AdminOnly
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := loginapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("no_actor_denied", func(t *testing.T) {
		assert := testarossa.For(t)

		// No actor set - should be denied
		_, err := client.AdminOnly(ctx, "")
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	})

	t.Run("manager_and_user_denied", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set actor with manager and user roles - should be denied
		actor := Actor{
			Subject: "someone@example.com",
			Roles:   []string{"m", "u"},
		}
		actorJWT, err := accesstokenapi.NewClient(tester).Mint(ctx, actor)
		assert.NoError(err)
		_, err = client.WithOptions(pub.Token(actorJWT)).AdminOnly(ctx, "")
		assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	})

	t.Run("admin_allowed", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set actor with admin role - should be allowed
		actor := Actor{
			Subject: "someone@example.com",
			Roles:   []string{"a"},
		}
		actorJWT, err := accesstokenapi.NewClient(tester).Mint(ctx, actor)
		assert.NoError(err)
		_, err = client.WithOptions(pub.Token(actorJWT)).AdminOnly(ctx, "")
		assert.NoError(err)
	})
}

func TestLogin_ManagerOnly(t *testing.T) { // MARKER: ManagerOnly
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := loginapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("no_actor_denied", func(t *testing.T) {
		assert := testarossa.For(t)

		// No actor set - should be denied
		_, err := client.ManagerOnly(ctx, "")
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	})

	t.Run("admin_denied", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set actor with admin role - should be denied (admin is not a manager)
		actor := Actor{
			Subject: "someone@example.com",
			Roles:   []string{"a"},
		}
		actorJWT, err := accesstokenapi.NewClient(tester).Mint(ctx, actor)
		assert.NoError(err)
		_, err = client.WithOptions(pub.Token(actorJWT)).ManagerOnly(ctx, "")
		assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	})

	t.Run("manager_allowed", func(t *testing.T) {
		assert := testarossa.For(t)

		// Set actor with manager role - should be allowed
		actor := Actor{
			Subject: "someone@example.com",
			Roles:   []string{"m"},
		}
		actorJWT, err := accesstokenapi.NewClient(tester).Mint(ctx, actor)
		assert.NoError(err)
		_, err = client.WithOptions(pub.Token(actorJWT)).ManagerOnly(ctx, "")
		assert.NoError(err)
	})
}
