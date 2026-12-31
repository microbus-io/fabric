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

package pub

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestPub_MethodAndURL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// GET
	req, err := NewRequest([]Option{
		GET("https://www.example.com"),
	}...)
	assert.NoError(err)
	httpReq, err := toHTTP(req)
	assert.NoError(err)
	assert.Equal("GET", httpReq.Method)
	assert.Equal("www.example.com", httpReq.URL.Hostname())

	// POST
	req, err = NewRequest([]Option{
		POST("https://www.example.com/path"),
	}...)
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	assert.Equal("POST", httpReq.Method)
	assert.Equal("www.example.com", httpReq.URL.Hostname())
	assert.Equal("/path", httpReq.URL.Path)

	// Any method
	req, err = NewRequest([]Option{
		Method("Delete"), // Mixed case
		URL("https://www.example.com"),
	}...)
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	assert.Equal("DELETE", httpReq.Method)
	assert.Equal("www.example.com", httpReq.URL.Hostname())
}

func TestPub_Header(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := NewRequest([]Option{
		GET("https://www.example.com"),
		Header("Content-Type", "text/html"),
		Header("X-SOMETHING", "Else"), // Uppercase
	}...)
	assert.NoError(err)
	httpReq, err := toHTTP(req)
	assert.NoError(err)
	assert.Equal("text/html", httpReq.Header.Get("Content-Type"))
	assert.Equal("Else", httpReq.Header.Get("X-Something"))
}

func TestPub_CopyHeadersCanonical(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := NewRequest(
		GET("https://www.example.com"),
		CopyHeaders(http.Header{
			"host":     {"elsewhere.example"},
			"x-custom": {"a"},
			"X-Custom": {"b"},
		}),
	)
	assert.NoError(err)
	// Two spellings of one name become one header with both values
	assert.Len(req.Header, 2)
	assert.Equal([]string{"elsewhere.example"}, req.Header["Host"])
	values := slices.Sorted(slices.Values(req.Header["X-Custom"]))
	assert.Equal([]string{"a", "b"}, values)
}

func TestPub_Body(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// String
	req, err := NewRequest([]Option{
		GET("https://www.example.com"),
		Body("Hello World"),
	}...)
	assert.NoError(err)
	httpReq, err := toHTTP(req)
	assert.NoError(err)
	body, err := io.ReadAll(httpReq.Body)
	assert.NoError(err)
	assert.Equal("Hello World", string(body))

	// []byte
	req, err = NewRequest([]Option{
		GET("https://www.example.com"),
		Body([]byte("Hello World")),
	}...)
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	body, err = io.ReadAll(httpReq.Body)
	assert.NoError(err)
	assert.Equal("Hello World", string(body))

	// io.Reader
	req, err = NewRequest([]Option{
		GET("https://www.example.com"),
		Body(bytes.NewReader([]byte("Hello World"))),
	}...)
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	body, err = io.ReadAll(httpReq.Body)
	assert.NoError(err)
	assert.Equal("Hello World", string(body))

	// JSON
	j := struct {
		S string `json:"s"`
		I int    `json:"i"`
	}{"ABC", 123}
	req, err = NewRequest([]Option{
		GET("https://www.example.com"),
		Body(j),
	}...)
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	body, err = io.ReadAll(httpReq.Body)
	assert.NoError(err)
	assert.Equal(`{"s":"ABC","i":123}`, string(body))

	// nil
	req, err = NewRequest([]Option{
		POST("https://www.example.com"),
		Body(nil),
	}...)
	assert.NoError(err)
	assert.Equal(http.NoBody, req.Body)
	assert.Zero(req.ContentLength)
	_, hasContentLength := req.Header["Content-Length"]
	assert.False(hasContentLength)
	_, hasContentType := req.Header["Content-Type"]
	assert.False(hasContentType)
}

func toHTTP(req *Request) (*http.Request, error) {
	httpReq, err := http.NewRequest(req.Method, req.URL, req.Body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	for name, value := range req.Header {
		httpReq.Header[name] = value
	}
	return httpReq, nil
}

func TestPub_Canonical(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r, err := NewRequest(GET("https://www.example.com:567/path?a=5&b=6")) // https
	assert.NoError(err)
	assert.Equal("https://www.example.com:567/path", r.Canonical())

	r, err = NewRequest(POST("http://www.example.com/path")) // http
	assert.NoError(err)
	assert.Equal("http://www.example.com/path", r.Canonical())

	r, err = NewRequest(PATCH("//www.example.com/path")) // no scheme
	assert.NoError(err)
	assert.Equal("https://www.example.com/path", r.Canonical())
}

func TestPub_Apply(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r, err := NewRequest()
	assert.NoError(err)

	r.Apply(URL("https://www.example.com/delete"), Method("DELETE"))
	assert.Equal("DELETE", r.Method)
	assert.Equal("https://www.example.com/delete", r.Canonical())

	r.Apply(GET("https://www.example.com/get"))
	assert.Equal("GET", r.Method)
	assert.Equal("https://www.example.com/get", r.Canonical())

	r.Apply(POST("https://www.example.com/post"))
	assert.Equal("POST", r.Method)
	assert.Equal("https://www.example.com/post", r.Canonical())

	r.Apply(Multicast())
	assert.Equal(true, r.Multicast)

	r.Apply(Unicast())
	assert.Equal(false, r.Multicast)

	r.Apply(Body("lorem ipsum"))
	body, err := io.ReadAll(r.Body)
	assert.NoError(err)
	assert.Equal("lorem ipsum", string(body))

	r.Apply(Header("Foo", "Bar"))
	assert.Equal("Bar", r.Header.Get("Foo"))

	actorJWT := signTestJWT(t, jwt.MapClaims{
		"sub":   "foo@example.com",
		"roles": []string{"a", "b", "c"},
	})
	r.Apply(Token(actorJWT))
	assert.Equal(actorJWT, r.Header.Get(frame.HeaderActor))
}

func TestPub_QueryArgs(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := NewRequest(GET("https://www.example.com:443/path?a=1"))
	assert.NoError(err)
	httpReq, err := toHTTP(req)
	assert.NoError(err)
	assert.Equal("https://www.example.com/path?a=1", httpReq.URL.String())

	err = req.Apply(QueryArg("b", "2"))
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	assert.Equal("https://www.example.com/path?a=1&b=2", httpReq.URL.String())

	err = req.Apply(QueryArg("a", "3"))
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	assert.Equal("https://www.example.com/path?a=1&b=2&a=3", httpReq.URL.String())

	err = req.Apply(URL("https://zzz.example.com:123/newpath"))
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	assert.Equal("https://zzz.example.com:123/newpath?b=2&a=3", httpReq.URL.String())

	err = req.Apply(QueryString("m=5&n=6"))
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	assert.Equal("https://zzz.example.com:123/newpath?b=2&a=3&m=5&n=6", httpReq.URL.String())

	err = req.Apply(Query(url.Values{
		"x": []string{"33"},
		"y": []string{"66"},
	}))
	assert.NoError(err)
	httpReq, err = toHTTP(req)
	assert.NoError(err)
	assert.Equal("https://zzz.example.com:123/newpath?b=2&a=3&m=5&n=6&x=33&y=66", httpReq.URL.String())
}

// Whitespace in the query of a URL would break the request line over NATS, so it is refused whichever transport the
// request takes. In a path it is escaped.
func TestPub_QueryArgsBeforeURL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	u := "https://my.host/path"
	for _, tc := range []struct {
		options  []Option
		expected string
	}{
		{[]Option{QueryArg("b", 2), GET(u + "?a=1")}, u + "?a=1&b=2"},
		{[]Option{QueryString("b=2&c=3"), GET(u + "?a=1")}, u + "?a=1&b=2&c=3"},
		{[]Option{Query(url.Values{"b": {"2"}}), URL(u + "?a=1")}, u + "?a=1&b=2"},
		{[]Option{QueryArg("b", 2), GET(u + "?a=1"), QueryArg("c", 3)}, u + "?a=1&b=2&c=3"},
		{[]Option{GET(u + "?a=1"), QueryArg("b", 2), URL(u + "?z=9")}, u + "?z=9&b=2"},
		{[]Option{QueryArg("b", 2), GET(u)}, u + "?b=2"},
		{[]Option{GET(u + "?a=1")}, u + "?a=1"},
		{[]Option{GET(u)}, u},
		{[]Option{QueryArg("id", 5), GET(u + "/{id}?a=1")}, u + "/5?a=1"},
	} {
		req, err := NewRequest(tc.options...)
		if assert.NoError(err) {
			assert.Equal(tc.expected, req.URL)
		}
	}
}

func TestPub_WhitespaceInURL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	const u = "https://x.example/search"
	for name, options := range map[string][]Option{
		"URL":                    {GET(u + "?q=red shoes")},
		"QueryString":            {GET(u), QueryString("q=red shoes")},
		"QueryString before URL": {QueryString("q=red shoes"), GET(u)},
		"RelativeURL":            {GET(u), RelativeURL("?q=red shoes")},
		"tab":                    {GET(u), QueryString("q=red\tshoes")},
		"line break":             {GET(u), QueryString("q=red\r\nshoes")},
		"hand-written option":    {func(req *Request) error { req.URL = u + "?q=red shoes"; return nil }},
	} {
		_, err := NewRequest(options...)
		if assert.Error(err, name) {
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err), name)
			assert.Contains(err.Error(), "whitespace", name)
		}
	}
	for want, options := range map[string][]Option{
		u + "?q=red%20shoes":              {GET(u + "?q=red%20shoes")},
		u + "?q=red+shoes":                {GET(u), QueryArg("q", "red shoes")},
		u + "/red%20shoes":                {GET(u + "/red shoes")},
		u + "/red%20shoes/":               {GET(u + "/{q}/"), QueryArg("q", "red shoes")},
		u + "/red%20shoes?size=a%20b":     {GET(u), RelativeURL("/search/red shoes?size=a%20b")},
		u + "?redirect=https%3A%2F%2Fa+b": {GET(u), QueryArg("redirect", "https://a b")},
	} {
		req, err := NewRequest(options...)
		if assert.NoError(err, want) {
			assert.Equal(want, req.URL)
		}
	}
}

func TestPub_RelativeURL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := NewRequest([]Option{
		GET("https://www.example.com/path/to/file"),
		RelativeURL("../another-file"),
	}...)
	assert.NoError(err)
	httpReq, err := toHTTP(req)
	assert.NoError(err)
	assert.Equal("GET", httpReq.Method)
	assert.Equal("/path/another-file", httpReq.URL.Path)

	base := "https://www.example.com:444/path/to/file"
	allowed := map[string]string{
		"":              "https://www.example.com:444/path/to/file",
		"?a=1":          "https://www.example.com:444/path/to/file?a=1",
		"#frag":         "https://www.example.com:444/path/to/file#frag",
		"another-file":  "https://www.example.com:444/path/to/another-file",
		"/root?a=1":     "https://www.example.com:444/root?a=1",
		"../../../../x": "https://www.example.com:444/x",
		"///x":          "https://www.example.com:444///x",
	}
	for relative, expected := range allowed {
		req, err := NewRequest(GET(base), RelativeURL(relative))
		if assert.NoError(err, "%q", relative) {
			assert.Equal(expected, req.URL, "%q", relative)
		}
	}
	refused := []string{
		"https://other.example/x",
		"http://www.example.com:444/path",
		"//other.example/x",
		"//other.example:666/x",
		"//www.example.com:666/path/to/file",
		"//:666/x",
		"//user@/x",
		"mailto:someone",
	}
	for _, relative := range refused {
		_, err := NewRequest(GET(base), RelativeURL(relative))
		assert.Error(err, "%q", relative)
	}
}

func TestPub_Confine(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	cases := []struct {
		name    string
		method  string
		host    string
		route   string
		options []Option
		ok      bool
	}{
		{"endpoint", "GET", "x.example", "/obj", nil, true},
		{"query and fragment", "GET", "x.example", "/obj", []Option{RelativeURL("?a=1#frag")}, true},
		{"path argument filled later", "GET", "x.example", "/obj/{id}", []Option{QueryArg("id", 5)}, true},
		{"path argument value", "GET", "x.example", "/obj/{id}", []Option{RelativeURL("5")}, true},
		{"path argument empty", "GET", "x.example", "/obj/{id}", []Option{RelativeURL("/obj/")}, true},
		{"greedy argument", "GET", "x.example", "/files/{path...}", []Option{RelativeURL("/files/a/b/c")}, true},
		{"greedy argument empty", "GET", "x.example", "/files/{path...}", []Option{RelativeURL("/files/")}, true},
		{"greedy argument missing", "GET", "x.example", "/files/{path...}", []Option{RelativeURL("/files")}, false},
		{"greedy argument filled later", "GET", "x.example", "/files/{path...}", []Option{
			QueryArg("path", "a/b"),
		}, true},
		{"slash in path argument", "GET", "x.example", "/obj/{id}", []Option{QueryArg("id", "5/delete")}, false},
		{"slash in path argument value", "GET", "x.example", "/obj/{id}", []Option{RelativeURL("5%2Fdelete")}, false},
		{"argument placed in path", "GET", "x.example", "/obj/{id}", []Option{
			RelativeURL("/obj/{x...}"),
			QueryArg("x", "5/delete"),
		}, false},
		{"another path", "GET", "x.example", "/obj", []Option{RelativeURL("/other")}, false},
		{"longer path", "GET", "x.example", "/obj", []Option{RelativeURL("/obj/more")}, false},
		{"trailing slash", "GET", "x.example", "/obj", []Option{RelativeURL("/obj/")}, false},
		{"path case", "GET", "x.example", "/obj", []Option{RelativeURL("/OBJ")}, false},
		{"root", "GET", "x.example", "", []Option{RelativeURL("/")}, true},
		{"off root", "GET", "x.example", "", []Option{RelativeURL("/x")}, false},
		{"URL of endpoint", "GET", "x.example", "/obj", []Option{URL("https://x.example:443/obj?a=1")}, true},
		{"URL to another host", "GET", "x.example", "/obj", []Option{URL("https://y.example/obj")}, false},
		{"URL to another port", "GET", "x.example", "/obj", []Option{URL("https://x.example:444/obj")}, false},
		{"URL over http", "GET", "x.example", "/obj", []Option{URL("http://x.example/obj")}, false},
		{"GET to another host", "GET", "x.example", "/obj", []Option{GET("https://y.example/obj")}, false},
		{"hand-written option", "GET", "x.example", "/obj", []Option{func(req *Request) error {
			req.URL = "https://y.example/obj"
			return nil
		}}, false},
		{"nested options", "GET", "x.example", "/obj", []Option{Options(URL("https://y.example/obj"))}, false},
		{"host with port", "GET", "x.example:443", "/obj", nil, false},
		{"host with path", "GET", "x.example/admin", "/obj", nil, false},
		{"host with query", "GET", "x.example/secret?", ":888/obj", nil, false},
		{"host with fragment", "GET", "x.example#", "/obj", nil, false},
		{"host with user", "GET", "user@x.example", "/obj", nil, false},
		{"instance host", "GET", "id-abc123.x.example", "/obj", nil, true},
		{"host with port of route", "GET", "x.example:444", ":444/obj", nil, false},
		{"host case", "GET", "X.Example", "/obj", nil, true},
		{"URL host case", "GET", "x.example", "/obj", []Option{URL("https://X.EXAMPLE/obj")}, true},
		{"URL host that folds but does not lower", "GET", "s.example", "/obj", []Option{
			URL("https://\u017f.example/obj"),
		}, false},
		{"route port", "GET", "x.example", ":444/obj", nil, true},
		{"route host", "GET", "x.example", "//y.example/obj", nil, true},
		{"route host left", "GET", "x.example", "//y.example/obj", []Option{URL("https://x.example/obj")}, false},
		{"any port", "GET", "x.example", ":0/obj", []Option{URL("https://x.example:444/obj")}, true},
		{"any port but 666", "GET", "x.example", ":0/obj", []Option{URL("https://x.example:666/obj")}, false},
		{"another method", "GET", "x.example", "/obj", []Option{Method("DELETE")}, false},
		{"method case", "get", "x.example", "/obj", nil, true},
		{"any method", "ANY", "x.example", "/obj", []Option{Method("DELETE")}, true},
		{"no method", "", "x.example", "/obj", []Option{Method("DELETE")}, true},
	}
	for _, tc := range cases {
		opts := []Option{
			Method("GET"),
			URL(httpx.JoinHostAndPath(tc.host, tc.route)),
		}
		opts = append(opts, tc.options...)
		opts = append(opts, Confine(tc.method, tc.host, tc.route))
		_, err := NewRequest(opts...)
		if tc.ok {
			assert.NoError(err, tc.name)
		} else {
			assert.Error(err, tc.name)
		}
	}

	// The host is refused for itself, whatever the URL
	badHosts := []string{"x.example:443", "x.example/obj", "x.example?", "x.example#", "user@x.example", "x example"}
	for _, host := range badHosts {
		_, err := NewRequest(GET("https://x.example/obj"), Confine("GET", host, "/obj"))
		if assert.Error(err, "%q", host) {
			assert.Contains(err.Error(), "host '", "%q", host)
		}
	}

	// The endpoint is named as its route is written
	_, err := NewRequest(GET("https://x.example/other"), Confine("GET", "x.example", "/obj/{id}"))
	if assert.Error(err) {
		assert.Contains(err.Error(), "'https://x.example/obj/{id}'")
	}
}

func TestPub_FillPathArguments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := NewRequest([]Option{
		GET("https://www.example.com/user/{id}/details?id=5"),
	}...)
	assert.NoError(err)
	httpReq, err := toHTTP(req)
	assert.NoError(err)
	assert.Equal("GET", httpReq.Method)
	assert.Equal("/user/5/details", httpReq.URL.Path)
}

// TestPub_QueryAsWritten checks that a query is sent as it is written, whichever option sets it, when the URL has no path
// arguments to fill from it.
func TestPub_QueryAsWritten(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	query := "z=%7Bx%7D&a=1,2&b={y}"
	url := "https://my.host/a%7Bb%7D"
	for name, options := range map[string][]Option{
		"URL":                {GET(url + "?" + query)},
		"RelativeURL":        {GET(url), RelativeURL("?" + query)},
		"QueryString_after":  {GET(url), QueryString(query)},
		"QueryString_before": {QueryString(query), GET(url)},
	} {
		req, err := NewRequest(options...)
		if assert.NoError(err, name) {
			assert.Equal("https://my.host/a{b}?"+query, req.URL, name)
		}
	}
	for _, options := range [][]Option{
		{GET(url), QueryArg("q", "{x}"), QueryArg("a", 1)},
		{QueryArg("q", "{x}"), QueryArg("a", 1), GET(url)},
	} {
		req, err := NewRequest(options...)
		if assert.NoError(err) {
			assert.Equal("https://my.host/a{b}?q=%7Bx%7D&a=1", req.URL)
		}
	}
}

func signTestJWT(t *testing.T, claims jwt.MapClaims) string {
	assert := testarossa.For(t)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	signed, err := token.SignedString(priv)
	assert.NoError(err)
	return signed
}

// TestPub_PathArgumentsInAnyOrder checks that a path argument is filled whether its value is set before or after the
// URL, with every option that sets the URL.
func TestPub_PathArgumentsInAnyOrder(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for name, withURL := range map[string]func(url string) Option{
		"URL": URL, "GET": GET, "DELETE": DELETE, "HEAD": HEAD, "POST": POST, "PUT": PUT, "PATCH": PATCH,
	} {
		url := withURL("https://my.host/items/{id}/{path...}")
		id, path, q := QueryArg("id", "a b"), QueryArg("path", "x/y"), QueryArg("q", 1)
		for _, options := range [][]Option{
			{url, id, path, q},
			{id, path, q, url},
			{id, url, path, q},
			{Options(url, id), Options(path, q)},
		} {
			req, err := NewRequest(options...)
			if assert.NoError(err, name) {
				assert.Equal("https://my.host/items/a%20b/x/y?q=1", req.URL, name)
			}
		}
	}
}

func TestPub_Grant(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	cases := []struct {
		name    string
		options []Option
		ok      bool
	}{
		{"exact", []Option{GET("https://x.example/obj"), GrantURL("GET https://x.example/obj")}, true},
		{"without the scheme", []Option{GET("https://x.example/obj"), GrantURL("GET x.example/obj")}, true},
		{"grant before the URL", []Option{GrantURL("GET x.example/obj"), GET("https://x.example/obj")}, true},
		{"another path", []Option{GET("https://x.example/other"), GrantURL("GET x.example/obj")}, false},
		{"another method", []Option{POST("https://x.example/obj"), GrantURL("GET x.example/obj")}, false},
		{"any method", []Option{POST("https://x.example/obj"), GrantURL("ANY x.example/obj")}, true},
		{"another host", []Option{GET("https://y.example/obj"), GrantURL("GET x.example/obj")}, false},
		{"any host", []Option{GET("https://y.example/obj"), GrantURL("GET *:443/obj")}, true},
		{"host in upper case", []Option{GET("https://X.Example/obj"), GrantURL("GET x.example/obj")}, true},
		{"instance ID", []Option{GET("https://id-abc.x.example/obj"), GrantURL("GET x.example/obj")}, true},
		{"locality and extension", []Option{GET("https://ext-1.loc-us.x.example/obj"), GrantURL("GET x.example/obj")}, true},
		{"another port", []Option{GET("https://x.example:444/obj"), GrantURL("GET x.example/obj")}, false},
		{"port", []Option{GET("https://x.example:444/obj"), GrantURL("GET x.example:444/obj")}, true},
		{"any port", []Option{GET("https://x.example:444/obj"), GrantURL("GET x.example:0/obj")}, true},
		{"any port but 666", []Option{GET("https://x.example:666/obj"), GrantURL("GET x.example:0/obj")}, false},
		{"trust root port", []Option{GET("https://x.example:666/obj"), GrantURL("GET x.example:666/obj")}, true},
		{"path argument", []Option{GET("https://x.example/obj/5"), GrantURL("GET x.example/obj/{id}")}, true},
		{"path argument filled", []Option{GET("https://x.example/obj/{id}"), QueryArg("id", 5), GrantURL("GET x.example/obj/{id}")}, true},
		{"path argument of two segments", []Option{GET("https://x.example/obj/5/6"), GrantURL("GET x.example/obj/{id}")}, false},
		{"greedy", []Option{GET("https://x.example/files/a/b"), GrantURL("GET x.example/files/{path...}")}, true},
		{"greedy without a segment", []Option{GET("https://x.example/files"), GrantURL("GET x.example/files/{path...}")}, false},
		{"anything", []Option{PUT("https://y.example:417/a/b"), GrantURL("ANY *:0/{path...}")}, true},
		{"one of several", []Option{GET("https://y.example/b"), GrantURL("GET x.example/a", "GET y.example/b")}, true},
		{"each of several options", []Option{GET("https://y.example/b"), GrantURL("GET *:443/b"), GrantURL("GET y.example/{p}")}, true},
		{"not each of several options", []Option{GET("https://y.example/b"), GrantURL("GET *:443/b"), GrantURL("GET x.example/{p}")}, false},
		{"nested options", []Option{GET("https://y.example/b"), Options(GrantURL("GET x.example/b"))}, false},
		{"no endpoint", []Option{GET("https://y.example/b"), GrantURL()}, false},
		{"query of the request", []Option{GET("https://x.example/obj?a=1"), GrantURL("GET x.example/obj")}, true},
		{"root", []Option{GET("https://x.example"), GrantURL("GET x.example")}, true},
	}
	for _, tc := range cases {
		_, err := NewRequest(tc.options...)
		if tc.ok {
			assert.NoError(err, tc.name)
		} else {
			assert.Error(err, tc.name)
		}
	}

	// The definition of an endpoint
	_, err := NewRequest(GET("https://x.example/obj/5"), Grant(endpoint("GET https://x.example/obj/{id}")))
	assert.NoError(err)
	_, err = NewRequest(GET("https://x.example/obj/5/6"), Grant(endpoint("GET https://x.example/obj/{id}")))
	assert.Error(err)

	// Grants that do not parse
	for _, g := range []string{
		"x.example/obj", "GET", "FETCH x.example/obj", "GET x.example/obj?a=1", "GET x.example/obj#f",
		"GET x.example/{p...}/x", "GET x.example/{p...}/", "GET x.example/a{b}", "GET x.example/{}", "GET x.example/{a{b}}",
	} {
		_, err := NewRequest(GET("https://x.example/obj"), GrantURL(g))
		assert.Error(err, g)
	}
}

// endpoint is the definition of an endpoint, by its method and URL.
type endpoint string

func (e endpoint) MethodURL() string { return string(e) }

// TestPub_Actor checks that the claims of an actor must be an object without a number that a reader would round.
func TestPub_Actor(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r, err := NewRequest(GET("https://example.com/"), Actor(map[string]any{"sub": "harry", "level": 9007199254740991}))
	if assert.NoError(err) {
		assert.True(r.Header.Get(frame.HeaderActor) != "")
	}
	for _, claims := range []any{
		map[string]any{"id": int64(856049323422744577)},
		map[string]any{"ids": []any{1, uint64(1) << 53}},
		[]string{"not", "an", "object"},
		"sub",
	} {
		_, err = NewRequest(GET("https://example.com/"), Actor(claims))
		assert.Error(err, claims)
	}
	r, err = NewRequest(GET("https://example.com/"), Actor(map[string]any{"sub": "harry"}), Actor(nil))
	if assert.NoError(err) {
		assert.Equal("", r.Header.Get(frame.HeaderActor))
	}
}
