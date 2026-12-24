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

package sub

import (
	"net/http"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
)

var noopHandler HTTPHandler = func(w http.ResponseWriter, r *http.Request) error { return nil }

func TestSub_NewSubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type testCase struct {
		spec          string
		expectedHost  string
		expectedPort  string
		expectedRoute string
	}
	testCases := []testCase{
		// An empty Route is filled in with the per-feature default (:443/<kebab-name> for Web)
		// by NewSubscription, so we don't test it here - see Route option godoc for default behavior.
		{"/", "www.example.com", "443", "/"},
		{":555", "www.example.com", "555", ""},
		{":555/", "www.example.com", "555", "/"},
		{":0/", "www.example.com", "0", "/"},
		{":65535/", "www.example.com", "65535", "/"},
		{"/path/with/slash", "www.example.com", "443", "/path/with/slash"},
		{"path/with/no/slash", "www.example.com", "443", "/path/with/no/slash"},
		{"https://good.example.com", "good.example.com", "443", ""},
		{"https://good.example.com/", "good.example.com", "443", "/"},
		{"https://good.example.com:555", "good.example.com", "555", ""},
		{"https://good.example.com:555/", "good.example.com", "555", "/"},
		{"https://good.example.com:555/path", "good.example.com", "555", "/path"},
	}

	for _, tc := range testCases {
		s, err := NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(tc.spec), Web())
		assert.NoError(err)
		assert.Equal(tc.expectedHost, s.Host)
		assert.Equal(tc.expectedPort, s.Port)
		assert.Equal(tc.expectedRoute, s.Path)
	}
}

func TestSub_InvalidPort(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	badSpecs := []string{
		":x/path",
		":-5/path",
	}
	for _, s := range badSpecs {
		_, err := NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(s), Web())
		assert.Error(err)
	}
}

func TestSub_Method(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	badSpecs := []string{
		"123",
		"A B",
		"ABC123",
		"!",
		"*",
		"POSTT",    // typo of POST
		"ANYTHING", // not a known HTTP method
		"FOO",
		"CONNECT",
		"connect",
		"",
	}
	for _, s := range badSpecs {
		_, err := NewSubscription("Test", "www.example.com", noopHandler, Method(s), Route("/"), Web())
		assert.Error(err)
	}

	okSpecs := []string{
		"GET", "GET",
		"POST", "POST",
		"post", "POST",
		"PaTcH", "PATCH",
		"ANY", "ANY",
		"any", "ANY",
	}
	for i := 0; i < len(okSpecs); i += 2 {
		s, err := NewSubscription("Test", "www.example.com", noopHandler, Method(okSpecs[i]), Route("/"), Web())
		if assert.NoError(err) {
			assert.Equal(okSpecs[i+1], s.Method)
		}
	}
}

func TestSub_Apply(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	s, err := NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route("/path"), Web())
	assert.NoError(err)
	assert.Equal("www.example.com", s.Queue)
	assert.Equal("GET", s.Method)

	s.Apply(NoQueue())
	assert.Equal("", s.Queue)
	s.Apply(Queue("foo"))
	assert.Equal("foo", s.Queue)
	s.Apply(DefaultQueue())
	assert.Equal("www.example.com", s.Queue)
	s.Apply(NoQueue())
	assert.Equal("", s.Queue)
	s.Apply(DefaultQueue())
	assert.Equal("www.example.com", s.Queue)

	err = s.Apply(Queue(strings.Repeat("q", 1024)))
	assert.NoError(err)
	err = s.Apply(Queue(strings.Repeat("q", 1025)))
	assert.Contains(err, "too long")
	assert.Len(s.Queue, 1024)
	err = s.Apply(Queue("$$$"))
	assert.Error(err)
}

func TestSub_Canonical(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	s, err := NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path"), Web())
	assert.NoError(err)
	assert.Equal("www.example.com:567/path", s.Canonical())

	s, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route("/path"), Web())
	assert.NoError(err)
	assert.Equal("www.example.com:443/path", s.Canonical()) // default port 443

	s, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route("http://zzz.example.com/path"), Web()) // http
	assert.NoError(err)
	assert.Equal("zzz.example.com:80/path", s.Canonical()) // default port 80 for http
}

func TestSub_PathArguments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	_, err := NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{named}/{suffix...}"), Web())
	assert.NoError(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{named}"), Web())
	assert.NoError(err)

	for _, route := range []string{":567/path/{}", ":567/path/{...}", ":567/path/{}/{named}", "/{}", "//other.host/{...}"} {
		_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(route), Web())
		if assert.Error(err, route) {
			assert.Contains(err.Error(), "must have a name", route)
		}
	}
	for _, route := range []string{"/path?x=1", "/path?", "?x=1", "/path/{named}?x={y}", "/path#top", "//other.host/path?x=1"} {
		_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(route), Web())
		if assert.Error(err, route) {
			assert.Contains(err.Error(), "must not have a query or a fragment", route)
		}
	}

	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/x{x}x"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{x}x"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/x{x}"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/x{...}"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/}/x"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/x}/x"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{/x"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{x/x"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/}{/x"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{{}/x"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{%!@}"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{%!@...}"), Web())
	assert.Error(err)
	_, err = NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(":567/path/{...}/{}"), Web())
	assert.Error(err)
}

func TestSub_PortRange(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for route, ok := range map[string]bool{
		":0/path":                  true, // Any port
		":1/path":                  true,
		":65535/path":              true,
		":65536/path":              false,
		":99999999999999999999":    false,
		":-1/path":                 false,
		"//other.host:65536/path":  false,
		"https://other.host:0/any": true,
	} {
		_, err := NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(route), Web())
		if ok {
			assert.NoError(err, route)
		} else {
			assert.Error(err, route)
		}
	}
}

func TestSub_RepeatedPathArguments(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		route string
		name  string // The repeated name, or empty if none
	}{
		{"/compare/{name}/with/{name}", "name"},
		{"/compare/{name}/{name...}", "name"},
		{"/compare/{name}/with/{other}", ""},
		{"/compare/{name}/with/{names}", ""},
		{"/compare/{path1}/{path2}/{rest...}", ""},
		{"/name/{name}/name", ""},
	}
	for _, tc := range testCases {
		t.Run(tc.route, func(t *testing.T) {
			assert := testarossa.For(t)
			_, err := NewSubscription("Test", "www.example.com", noopHandler, Method("GET"), Route(tc.route), Web())
			if tc.name == "" {
				assert.NoError(err)
			} else if assert.Error(err) {
				assert.Contains(err.Error(), "path argument '"+tc.name+"' is repeated")
			}
		})
	}
}

func TestSub_EveryHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	noop := func(w http.ResponseWriter, r *http.Request) error { return nil }

	// A route on every host keeps * as its host
	for route, port := range map[string]string{
		"//*:435/{path...}": "435",
		"//*:436":           "436",
		"//*:1080/x":        "1080",
	} {
		s, err := NewSubscription("X", "www.example.com", noop, At("ANY", route), Web())
		if assert.NoError(err, route) {
			assert.Equal("*", s.Host, route)
			assert.Equal(port, s.Port, route)
			assert.NoError(s.RefreshHostname("other.example.com"), route)
			assert.Equal("*", s.Host, route)
		}
	}

	// A path that starts with two slashes is not taken for a host
	s, err := NewSubscription("X", "www.example.com", noop, At("GET", "//*:435//tail.example.com/x"), Web())
	if assert.NoError(err) {
		assert.Equal("*:435//tail.example.com/x", s.Canonical())
	}

	// Only the exact host * is every host
	s, err = NewSubscription("X", "www.example.com", noop, At("GET", "//*.example.com:435/x"), Web())
	if assert.NoError(err) {
		assert.Equal("*.example.com", s.Host)
	}
	_, err = NewSubscription("X", "www.example.com", noop, At("GET", "https://*:435/x"), Web())
	assert.Error(err)

	// A route is not refused by its host and port
	for _, route := range []string{
		"//*/x", "//*:443/x", "//*:0/x", "//*:666/x", "//*:888/x",
		"//other.example.com:666/x", "//other.example.com:888/x", "//other.example.com:0/x",
	} {
		_, err := NewSubscription("X", "www.example.com", noop, At("GET", route), Web())
		assert.NoError(err, route)
	}
}
