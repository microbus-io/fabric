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
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
	"github.com/microbus-io/fabric/exampleservices/login/loginapi"
	"github.com/microbus-io/fabric/frame"
)

var (
	_ context.Context
	_ *http.Request
	_ time.Duration
	_ *errors.TracedError
	_ *loginapi.Client
)

const (
	authTokenCookieName = "Authorization"
)

/*
Service implements the login.example microservice.

The Login microservice demonstrates usage of authentication and authorization.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

/*
Login renders a simple login screen that authenticates a user.
Known users are hardcoded as "admin", "manager" and "user".
The password is "password".
*/
func (svc *Service) Login(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Login
	ctx := r.Context()

	// Read submitted values
	err = r.ParseForm()
	if err != nil {
		return errors.Trace(err)
	}
	u := r.FormValue("u")
	p := r.FormValue("p")
	src := r.FormValue("src")
	submitted := r.FormValue("l") != ""

	// Validate credentials (hardcoded)
	userRoles := map[string][]string{
		"admin@example.com":   {"a"},      // An admin is not a standard user
		"manager@example.com": {"m", "u"}, // A manager is a standard user too
		"user@example.com":    {"u"},      // An unprivileged standard user
	}
	ok := submitted && userRoles[u] != nil && p == "password"
	if ok {
		// Use the core issuer to create a JWT
		signedJWT, err := bearertokenapi.NewClient(svc).Mint(ctx, map[string]any{
			"sub":   u,
			"roles": userRoles[u],
		})
		if err != nil {
			return errors.Trace(err)
		}
		token, _ := jwt.Parse(signedJWT, nil)
		exp := time.Unix(int64(token.Claims.(jwt.MapClaims)["exp"].(float64)), 0)
		// Set it as a cookie
		cookie := svc.tokenCookie(signedJWT, int(time.Until(exp).Round(time.Second).Seconds()))
		http.SetCookie(w, cookie)
		// Redirect
		if isLocalPath(src) {
			// Redirect to the page where the user was denied
			http.Redirect(w, r, src, http.StatusSeeOther)
		} else {
			// Redirect to Welcome page by default
			http.Redirect(w, r, svc.ExternalizeURL(ctx, loginapi.Welcome.URL()), http.StatusSeeOther)
		}
		return nil
	}

	// Render the form
	data := struct {
		U      string
		Src    string
		Denied bool
	}{
		U:      u,
		Src:    src,
		Denied: submitted && !ok,
	}
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Content-Language", "en-US")
	err = svc.WriteResTemplate(w, "login.html", data)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// isLocalPath reports whether src is a path on this site that a browser cannot read as another site, as it does
// //host, /\host or /\t/host.
func isLocalPath(src string) bool {
	if !strings.HasPrefix(src, "/") || strings.HasPrefix(src, "//") {
		return false
	}
	return !strings.ContainsAny(src, "\\\t\n\r")
}

// tokenCookie returns the cookie that holds the bearer token of the user, or one that removes it if maxAge is negative.
func (svc *Service) tokenCookie(token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     authTokenCookieName,
		Value:    token,
		MaxAge:   maxAge,
		HttpOnly: true,
		// LAB and PROD are expected to be served over HTTPS, without which the browser drops the cookie and the login fails.
		// The request does not tell, since its TLS is nil once it has crossed the bus
		Secure:   svc.Deployment() == connector.LAB || svc.Deployment() == connector.PROD,
		SameSite: http.SameSiteLaxMode, // Not sent with a form that another site posts
		Path:     "/",
	}
}

/*
Logout renders a page that logs out the user.
*/
func (svc *Service) Logout(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Logout
	ctx := r.Context()
	// Clear the cookie
	cookie := svc.tokenCookie("", -1) // Expire
	w.Header().Add("Set-Cookie", cookie.String())

	// Redirect to Login page
	http.Redirect(w, r, svc.ExternalizeURL(ctx, loginapi.Login.URL()), http.StatusSeeOther)
	return nil
}

/*
Welcome renders a page that is shown to the user after a successful login.
Rendering is adjusted based on the user's roles.
*/
func (svc *Service) Welcome(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Welcome
	var actor Actor
	_, err = frame.Of(r).ParseActor(&actor)
	if err != nil {
		return errors.Trace(err)
	}
	data := struct {
		Actor Actor
		Raw   string
	}{
		Actor: actor,
		Raw:   r.Header.Get(frame.HeaderActor),
	}
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Content-Language", "en-US")
	err = svc.WriteResTemplate(w, "welcome.html", data)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
AdminOnly is only accessible by admins.
*/
func (svc *Service) AdminOnly(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: AdminOnly
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Content-Language", "en-US")
	err = svc.WriteResTemplate(w, "admin-only.html", nil)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
ManagerOnly is only accessible by managers.
*/
func (svc *Service) ManagerOnly(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: ManagerOnly
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Content-Language", "en-US")
	err = svc.WriteResTemplate(w, "manager-only.html", nil)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}
