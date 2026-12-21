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
	"net/http"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestCors_AllowedOrigin(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) {
		if origin == "https://allowed.example" {
			return origin, true, false
		}
		return "", false, true
	})

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://allowed.example")
	err := mw(func(w http.ResponseWriter, r *http.Request) error { return nil })(w, r)
	assert.NoError(err)
	assert.Equal("https://allowed.example", w.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal("true", w.Header().Get("Access-Control-Allow-Credentials"))
	assert.Contains(w.Header().Values("Vary"), "Origin")
}

func TestCors_WildcardOriginIsUncredentialed(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) {
		return "*", false, false
	})

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://anywhere.example")
	err := mw(func(w http.ResponseWriter, r *http.Request) error { return nil })(w, r)
	assert.NoError(err)
	assert.Equal("*", w.Header().Get("Access-Control-Allow-Origin"))
	_, hasCredentials := w.Header()["Access-Control-Allow-Credentials"]
	assert.False(hasCredentials)
	assert.Equal("*", w.Header().Get("Access-Control-Allow-Methods"))
	assert.Equal("*, Authorization", w.Header().Get("Access-Control-Allow-Headers"))
	assert.Equal("*", w.Header().Get("Access-Control-Expose-Headers"))
}

func TestCors_NamedUncredentialedOrigin(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) {
		return origin, false, false
	})

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://reader.example")
	err := mw(func(w http.ResponseWriter, r *http.Request) error { return nil })(w, r)
	assert.NoError(err)
	assert.Equal("https://reader.example", w.Header().Get("Access-Control-Allow-Origin"))
	_, hasCredentials := w.Header()["Access-Control-Allow-Credentials"]
	assert.False(hasCredentials)
	assert.Contains(w.Header().Values("Vary"), "Origin")
}

func TestCors_RejectedOrigin(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) { return "", false, true })

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://attacker.example")
	err := mw(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("downstream handler must not be called for a rejected origin")
		return nil
	})(w, r)
	assert.Error(err)
}

func TestCors_NoOriginPassesThrough(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) {
		t.Fatal("allowedOrigin must not be consulted when Origin is absent")
		return "", false, false
	})

	called := false
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	err := mw(func(w http.ResponseWriter, r *http.Request) error {
		called = true
		return nil
	})(w, r)
	assert.NoError(err)
	assert.True(called)
	assert.Equal("", w.Header().Get("Access-Control-Allow-Origin"))
	// A cache must not serve this response, which has no CORS headers, to a request with an Origin
	assert.Contains(w.Header().Values("Vary"), "Origin")
}

func TestCors_ReplacesHeadersOfResponse(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	respond := func(allowed string, credentialed bool) http.Header {
		mw := Cors(func(r *http.Request, origin string) (string, bool, bool) { return allowed, credentialed, false })
		w := httpx.NewResponseRecorder()
		r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
		r.Header.Set("Origin", "https://app.example")
		err := mw(func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Add("Access-Control-Allow-Origin", "https://app.example")
			w.Header().Add("Access-Control-Allow-Credentials", "true")
			w.Header().Add("Access-Control-Expose-Headers", "X-Custom")
			return nil
		})(w, r)
		assert.NoError(err)
		return w.Header()
	}

	// The policy of the middleware wins, so an uncredentialed origin does not gain credentials
	h := respond("*", false)
	assert.Equal([]string{"*"}, h.Values("Access-Control-Allow-Origin"))
	assert.Len(h.Values("Access-Control-Allow-Credentials"), 0)
	assert.Equal([]string{"*"}, h.Values("Access-Control-Expose-Headers"))
	h = respond("https://app.example", false)
	assert.Equal([]string{"https://app.example"}, h.Values("Access-Control-Allow-Origin"))
	assert.Len(h.Values("Access-Control-Allow-Credentials"), 0)

	// A credentialed origin keeps the list of exposed headers, which the middleware does not set
	h = respond("https://app.example", true)
	assert.Equal([]string{"https://app.example"}, h.Values("Access-Control-Allow-Origin"))
	assert.Equal([]string{"true"}, h.Values("Access-Control-Allow-Credentials"))
	assert.Equal([]string{"X-Custom"}, h.Values("Access-Control-Expose-Headers"))

	// With no policy for the origin, the headers of the response stand
	h = respond("", false)
	assert.Equal([]string{"https://app.example"}, h.Values("Access-Control-Allow-Origin"))
	assert.Equal([]string{"true"}, h.Values("Access-Control-Allow-Credentials"))
}

func TestCors_ErrorCarriesHeaders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) { return origin, true, false })
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("GET", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://app.example")
	err := ErrorPrinter(func() bool { return true })(mw(func(w http.ResponseWriter, r *http.Request) error {
		return errors.New("no such object", http.StatusNotFound)
	}))(w, r)
	assert.NoError(err)
	assert.Equal(http.StatusNotFound, w.StatusCode())
	assert.Equal("https://app.example", w.Header().Get("Access-Control-Allow-Origin"))
}

func TestCors_PassThroughWithoutHeaders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// An empty value that is not refused passes the request on with no CORS headers
	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) { return "", false, false })

	called := false
	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("POST", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://other.example")
	err := mw(func(w http.ResponseWriter, r *http.Request) error {
		called = true
		return nil
	})(w, r)
	assert.NoError(err)
	assert.True(called)
	assert.Len(w.Header().Values("Access-Control-Allow-Origin"), 0)
	assert.Len(w.Header().Values("Access-Control-Allow-Methods"), 0)
	assert.Contains(w.Header().Values("Vary"), "Origin")

	// A preflight is answered without CORS headers, so it fails in the browser
	w = httpx.NewResponseRecorder()
	r, _ = http.NewRequest("OPTIONS", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://other.example")
	r.Header.Set("Access-Control-Request-Method", "PUT")
	err = mw(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("preflight must not call the downstream handler")
		return nil
	})(w, r)
	assert.NoError(err)
	assert.Equal(http.StatusNoContent, w.Result().StatusCode)
	assert.Len(w.Header().Values("Access-Control-Allow-Origin"), 0)
}

func TestCors_OptionsWithoutRequestMethodIsNotAPreflight(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, allowed := range []string{"https://allowed.example", ""} {
		mw := Cors(func(r *http.Request, origin string) (string, bool, bool) { return allowed, false, false })
		called := false
		r, _ := http.NewRequest("OPTIONS", "http://ingress.example/x", nil)
		r.Header.Set("Origin", "https://allowed.example")
		err := mw(func(w http.ResponseWriter, r *http.Request) error {
			called = true
			return nil
		})(httpx.NewResponseRecorder(), r)
		assert.NoError(err)
		assert.True(called, allowed)
	}
}

func TestCors_PreflightShortCircuits(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	mw := Cors(func(r *http.Request, origin string) (string, bool, bool) { return origin, true, false })

	w := httpx.NewResponseRecorder()
	r, _ := http.NewRequest("OPTIONS", "http://ingress.example/x", nil)
	r.Header.Set("Origin", "https://allowed.example")
	r.Header.Set("Access-Control-Request-Method", "PUT")
	r.Header.Set("Access-Control-Request-Headers", "content-type, x-custom")
	err := mw(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("preflight must not call the downstream handler")
		return nil
	})(w, r)
	assert.NoError(err)
	assert.Equal(http.StatusNoContent, w.Result().StatusCode)
	// In credentialed mode wildcards are literal, so the preflight's method and headers are reflected
	assert.Equal("PUT", w.Header().Get("Access-Control-Allow-Methods"))
	assert.Equal("content-type, x-custom", w.Header().Get("Access-Control-Allow-Headers"))
	assert.Contains(w.Header().Values("Vary"), "Access-Control-Request-Method")
	assert.Contains(w.Header().Values("Vary"), "Access-Control-Request-Headers")
}

// TestCors_AuthorizationCookie checks that only the cookie of the login is taken from the request of an uncredentialed origin.
func TestCors_AuthorizationCookie(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, tc := range []struct {
		allowed      string
		credentialed bool
		sent         []string
		received     []string
	}{
		{"*", false, []string{"a=1; Authorization=x; b=\"2 3\""}, []string{"a=1; b=\"2 3\""}},
		{"https://other.example", false, []string{"Authorization=x"}, nil},
		{"*", false, []string{"a=1", "Authorization=x;Authorization = y ;c=3"}, []string{"a=1", "c=3"}},
		{"*", false, []string{"MyAuthorization=x; authorization=y"}, []string{"MyAuthorization=x; authorization=y"}},
		{"https://other.example", true, []string{"a=1; Authorization=x"}, []string{"a=1; Authorization=x"}},
		{"", false, []string{"a=1; Authorization=x"}, []string{"a=1; Authorization=x"}},
	} {
		mw := Cors(func(r *http.Request, origin string) (string, bool, bool) { return tc.allowed, tc.credentialed, false })
		r, _ := http.NewRequest("POST", "http://ingress.example/x", nil)
		r.Header.Set("Origin", "https://other.example")
		r.Header["Cookie"] = tc.sent
		err := mw(func(w http.ResponseWriter, r *http.Request) error {
			assert.Equal(tc.received, r.Header["Cookie"])
			return nil
		})(httpx.NewResponseRecorder(), r)
		assert.NoError(err)
	}
}
