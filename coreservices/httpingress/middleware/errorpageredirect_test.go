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
	"testing"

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

// TestErrorPageRedirect_ErrorPage checks that an error of the error page is not redirected to the page itself.
func TestErrorPageRedirect_ErrorPage(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for errorPagePath, url := range map[string]string{
		"/login":       "/login?src=%2Fpage",
		"login":        "/login",
		"/login?x=1":   "/login?x=1",
		"/host/log-in": "https://example.com/host/log-in",
	} {
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", url, nil)
		r.Header.Set("User-Agent", "Mozilla/5.0")
		mw := ErrorPageRedirect(http.StatusUnauthorized, errorPagePath)
		err := mw(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.WriteHeader(http.StatusUnauthorized)
			return nil
		})(w, r)
		assert.NoError(err)
		assert.Equal(http.StatusUnauthorized, w.StatusCode(), errorPagePath)
	}
}
