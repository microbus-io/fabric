/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestErrorPageRedirect_Redirect(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/page", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	mw := ErrorPageRedirect(http.StatusUnauthorized, "/login")
	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil
	})(w, r)
	assert.NoError(err)
	assert.Equal(http.StatusTemporaryRedirect, w.StatusCode())
	assert.Equal(w.Header().Get("Location"), "/login")
}

func TestErrorPageRedirect_NoBrowserHeaders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/page", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0")
	mw := ErrorPageRedirect(http.StatusUnauthorized, "/login")
	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil
	})(w, r)
	assert.NoError(err)
	assert.Equal(http.StatusTemporaryRedirect, w.StatusCode())
}

func TestErrorPageRedirect_WrongErrorCode(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "/page", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	mw := ErrorPageRedirect(http.StatusUnauthorized, "/login")
	err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.WriteHeader(http.StatusBadRequest)
		return nil
	})(w, r)
	assert.NoError(err)
	assert.Equal(http.StatusBadRequest, w.StatusCode())
}

// TestErrorPageRedirect_ErrorPage checks that an error of the error page is not redirected to the page itself, however the
// page is written and the path of the request is rewritten.
func TestErrorPageRedirect_ErrorPage(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	lowercase := func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			r.URL.Path = strings.ToLower(r.URL.Path) // As the ingress does with the internal host
			return next(w, r)
		}
	}
	for _, errorPagePath := range []string{
		"/login", "login", "/login/", "/login?x=1", "/login#x", "/", "/?x=1", "/root", "/Host/login", "/host:443/login",
		"/host/log%20in", "/caf%C3%A9", "/host//login",
	} {
		mw := Group(lowercase, RootPath("/root"), ErrorPageRedirect(http.StatusUnauthorized, errorPagePath))(
			func(w http.ResponseWriter, r *http.Request) (err error) {
				w.WriteHeader(http.StatusUnauthorized)
				return nil
			},
		)
		location := "/page"
		redirects := 0
		for range 5 {
			w := httpx.NewResponseRecorder()
			r := httptest.NewRequest("GET", location, nil)
			r.Header.Set("User-Agent", "Mozilla/5.0")
			err := mw(w, r)
			assert.NoError(err)
			if w.StatusCode() != http.StatusTemporaryRedirect {
				assert.Equal(http.StatusUnauthorized, w.StatusCode(), errorPagePath)
				break
			}
			redirects++
			location, _, _ = strings.Cut(w.Header().Get("Location"), "#") // A browser does not send the fragment
		}
		assert.Equal(1, redirects, errorPagePath)
	}

	// A page that differs from the error page in its query is redirected
	w := httpx.NewResponseRecorder()
	r := httptest.NewRequest("GET", "/app", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0")
	err := ErrorPageRedirect(http.StatusUnauthorized, "/app?login=1")(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil
	})(w, r)
	assert.NoError(err)
	assert.Equal(http.StatusTemporaryRedirect, w.StatusCode())
}

// TestErrorPageRedirect_Location checks that the original page is an argument of the error page also when it has a query or
// a fragment.
func TestErrorPageRedirect_Location(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for errorPagePath, location := range map[string]string{
		"/login":       "/login?src=%2Fapp%2Fpage%3Fq%3D1",
		"/login?x=1":   "/login?x=1&src=%2Fapp%2Fpage%3Fq%3D1",
		"/login#f":     "/login?src=%2Fapp%2Fpage%3Fq%3D1#f",
		"/login?x=1#f": "/login?x=1&src=%2Fapp%2Fpage%3Fq%3D1#f",
	} {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", "http://ingress.example/app/page?q=1", nil)
		r.Header.Set("User-Agent", "Mozilla/5.0")
		err := ErrorPageRedirect(http.StatusUnauthorized, errorPagePath)(unauthorized)(w, r)
		assert.NoError(err)
		assert.Equal(location, w.Header().Get("Location"), errorPagePath)
	}
}

// TestErrorPageRedirect_Method checks that a browser does not send the body of a form to the error page.
func TestErrorPageRedirect_Method(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for method, statusCode := range map[string]int{
		"GET":  http.StatusTemporaryRedirect,
		"HEAD": http.StatusTemporaryRedirect,
		"POST": http.StatusSeeOther,
	} {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest(method, "http://ingress.example/app/page", nil)
		r.Header.Set("User-Agent", "Mozilla/5.0")
		err := ErrorPageRedirect(http.StatusUnauthorized, "/login")(unauthorized)(w, r)
		assert.NoError(err)
		assert.Equal(statusCode, w.StatusCode(), method)
	}
}

func unauthorized(w http.ResponseWriter, r *http.Request) (err error) {
	return errors.New("no actor", http.StatusUnauthorized)
}
