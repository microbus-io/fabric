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
	"crypto/tls"
	"net/http"
	"testing"

	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestSecureRedirect(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	serve := func(rawURL string, secure443 bool, viaTLS bool) *httpx.ResponseRecorder {
		w := httpx.NewResponseRecorder()
		r, err := http.NewRequest("GET", rawURL, nil)
		assert.NoError(err)
		if viaTLS {
			r.TLS = &tls.ConnectionState{}
		}
		mw := SecureRedirect(func() bool { return secure443 })
		err = mw(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.WriteHeader(http.StatusOK)
			return nil
		})(w, r)
		assert.NoError(err)
		return w
	}

	// Port 80, named, empty or left out, redirects to 443
	for u, location := range map[string]string{
		"http://www.example.com/path?q=1":    "https://www.example.com/path?q=1",
		"http://www.example.com:80/path?q=1": "https://www.example.com/path?q=1",
		"http://www.example.com:/path?q=1":   "https://www.example.com/path?q=1",
		"http://[::1]/path?q=1":              "https://[::1]/path?q=1",
		"http://[::1]:80/path?q=1":           "https://[::1]/path?q=1",
	} {
		w := serve(u, true, false)
		if assert.Equal(http.StatusTemporaryRedirect, w.StatusCode(), "%s", u) {
			assert.Equal(location, w.Header().Get("Location"), "%s", u)
		}
	}

	// Another port, a port 443 without TLS, and a request already over TLS are served
	assert.Equal(http.StatusOK, serve("http://www.example.com:8080/path", true, false).StatusCode())
	assert.Equal(http.StatusOK, serve("http://www.example.com/path", false, false).StatusCode())
	assert.Equal(http.StatusOK, serve("https://www.example.com/path", true, true).StatusCode())

	// A request without a Host, such as of a health check, names nothing to redirect to
	assert.Equal(http.StatusOK, serve("http:///path", true, false).StatusCode())
}
