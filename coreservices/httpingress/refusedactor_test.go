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

package httpingress

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/accesstoken"
	"github.com/microbus-io/fabric/coreservices/bearertoken"
	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/coreservices/httpingress/middleware"
	"github.com/microbus-io/fabric/sub"
)

// TestHttpingress_RefusedActor checks that a browser whose user a claims transformer refuses is an anonymous one, which can
// open the public pages and the login page, wherever the redirect to the login page is in the chain.
func TestHttpingress_RefusedActor(t *testing.T) {
	// No t.Parallel: starting a web server
	const deleted, down = "deleted", "down"
	for i, tc := range []struct {
		status      int
		redirectPos string // Empty to append
	}{
		{http.StatusUnauthorized, ""},
		{http.StatusForbidden, ""},
		{http.StatusUnauthorized, Authorization},
		{http.StatusForbidden, Authorization},
	} {
		port := strconv.Itoa(22090 + i)
		t.Run(strconv.Itoa(tc.status)+"_"+tc.redirectPos, func(t *testing.T) {
			assert := testarossa.For(t)

			tokens := accesstoken.NewService().Init(func(svc *accesstoken.Service) error {
				return svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
					switch claims["sub"] {
					case deleted:
						return errors.New("user is deleted", tc.status)
					case down:
						return errors.New("database is down", http.StatusServiceUnavailable)
					}
					return nil
				})
			})
			svc := NewService()
			svc.SetPorts(httpingressapi.PortsStr(port))
			redirect := middleware.ErrorPageRedirect(http.StatusUnauthorized, "/login-page")
			if tc.redirectPos == "" {
				svc.Middleware().Append("Redirect", redirect)
			} else {
				svc.Middleware().InsertBefore(tc.redirectPos, "Redirect", redirect)
			}
			pages := connector.New("pages")
			page := func(body string) func(w http.ResponseWriter, r *http.Request) error {
				return func(w http.ResponseWriter, r *http.Request) error {
					_, err := w.Write([]byte(body))
					return errors.Trace(err)
				}
			}
			for _, err := range []error{
				pages.Subscribe("Public", page("Public"), sub.At("GET", "public"), sub.Web()),
				pages.Subscribe("Protected", page("Protected"), sub.At("GET", "protected"), sub.Web(), sub.RequiredClaims("sub")),
				pages.Subscribe("Login", page("Login"), sub.At("GET", "//login-page"), sub.Web()),
			} {
				assert.NoError(err)
			}
			tester := connector.New("tester.client")
			app := application.New()
			app.Add(tokens, bearertoken.NewService(), svc, pages, tester)
			app.RunInTest(t)

			client := http.Client{Timeout: 4 * time.Second}
			get := func(user string, path string) (statusCode int, body string) {
				token, err := bearertokenapi.NewClient(tester).Mint(t.Context(), map[string]any{"sub": user})
				assert.NoError(err)
				req, err := http.NewRequest("GET", "http://localhost:"+port+path, nil)
				assert.NoError(err)
				req.Header.Set("User-Agent", "Mozilla/5.0")
				req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
				res, err := client.Do(req)
				if !assert.NoError(err, user, path) {
					return 0, ""
				}
				defer res.Body.Close()
				b, err := io.ReadAll(res.Body)
				assert.NoError(err)
				return res.StatusCode, strings.TrimSpace(string(b))
			}
			for _, page := range []struct {
				user string
				path string
				body string
			}{
				{"someone", "/pages/protected", "Protected"},
				{deleted, "/pages/public", "Public"},
				{deleted, "/pages/protected", "Login"},
				{deleted, "/login-page", "Login"},
			} {
				statusCode, body := get(page.user, page.path)
				assert.Equal(http.StatusOK, statusCode, page.user, page.path)
				assert.Equal(page.body, body, page.user, page.path)
			}
			statusCode, _ := get(down, "/pages/public")
			assert.Equal(http.StatusServiceUnavailable, statusCode)

			// A client that sends the token in the header is told that it is refused, also by a public page
			token, err := bearertokenapi.NewClient(tester).Mint(t.Context(), map[string]any{"sub": deleted})
			assert.NoError(err)
			req, err := http.NewRequest("GET", "http://localhost:"+port+"/pages/public", nil)
			assert.NoError(err)
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := client.Do(req)
			if assert.NoError(err) {
				res.Body.Close()
				assert.Equal(http.StatusUnauthorized, res.StatusCode)
			}
		})
	}
}
