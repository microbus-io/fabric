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
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
)

// authorizationCookie is the name of the cookie in which a browser sends the bearer token.
const authorizationCookie = "Authorization"

/*
Authorization returns a middleware that authenticates the request by a bearer token of the bearer token service, which it looks for
in the "Authorization: Bearer" header and in the "Authorization" cookie. The header takes precedence.

The exchange callback returns a signed internal access token JWT to set as the actor in place of the bearer token, or none if the
bearer token is refused, such as for having expired. A request with a refused token in the header fails with a 401. One with a refused
token in the cookie goes on without an actor.

Bearer tokens of the bearer token service are always removed from the request. All other credentials are left in it, such as the token of
another issuer, for a microservice to authenticate.
*/
func Authorization(exchange func(ctx context.Context, bearerToken string) (accessToken string, err error)) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			headerToken := takeHeaderToken(r)
			cookieToken := takeCookieToken(r)
			bearerToken := cmp.Or(headerToken, cookieToken)
			if bearerToken != "" {
				// Validate the token and mint an internal JWT
				accessToken, err := exchange(r.Context(), bearerToken) // Callback
				if err != nil {
					return errors.Trace(err)
				}
				if accessToken == "" && headerToken != "" {
					w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
					return errors.New("invalid bearer token", http.StatusUnauthorized)
				}
				// Set the actor header
				if accessToken != "" {
					err = frame.Of(r).SetToken(accessToken)
					if err != nil {
						return errors.Trace(err)
					}
				}
			}

			err = next(w, r)
			return err // No trace
		}
	}
}

// isOwnToken indicates if a token claims to be of the bearer token service.
func isOwnToken(token string) bool {
	return utils.TokenIssuer(token) == bearertokenapi.Hostname
}

// takeHeaderToken removes the tokens of the bearer token service from the Authorization header, and returns the first one, if any.
func takeHeaderToken(r *http.Request) (token string) {
	var kept []string
	for _, value := range r.Header.Values("Authorization") {
		scheme, credentials := value, ""
		if i := strings.IndexAny(value, " \t"); i >= 0 {
			scheme, credentials = value[:i], strings.TrimSpace(value[i:])
		}
		if strings.EqualFold(scheme, "Bearer") && isOwnToken(credentials) {
			token = cmp.Or(token, credentials)
		} else {
			kept = append(kept, value)
		}
	}
	if token != "" {
		r.Header.Del("Authorization")
		for _, value := range kept {
			r.Header.Add("Authorization", value)
		}
	}
	return token
}

// takeCookieToken removes the authorization cookies that hold a token of the bearer token service, and returns the first token, if any.
func takeCookieToken(r *http.Request) (token string) {
	dropAuthorizationCookie(r, func(value string) bool {
		if !isOwnToken(value) {
			return false
		}
		token = cmp.Or(token, value)
		return true
	})
	return token
}

// dropAuthorizationCookie removes the authorization cookies whose value matches from the request, and leaves the others as they are.
func dropAuthorizationCookie(r *http.Request, matches func(value string) bool) {
	var keptLines []string
	dropped := false
	for _, line := range r.Header["Cookie"] {
		var kept []string
		for cookie := range strings.SplitSeq(line, ";") {
			cookie = strings.TrimSpace(cookie)
			name, value, _ := strings.Cut(cookie, "=")
			if strings.TrimSpace(name) == authorizationCookie && matches(strings.Trim(value, `" `)) {
				dropped = true
			} else if cookie != "" {
				kept = append(kept, cookie)
			}
		}
		if len(kept) > 0 {
			keptLines = append(keptLines, strings.Join(kept, "; "))
		}
	}
	if !dropped {
		return
	}
	r.Header.Del("Cookie")
	for _, line := range keptLines {
		r.Header.Add("Cookie", line)
	}
}
