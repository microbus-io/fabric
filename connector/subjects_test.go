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

package connector

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

func TestConnector_EncodePathPart(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Path segments use 2-digit lowercase %xx per byte. Stricter than url.PathEscape:
	// '.', '_', and any URL-special char all get encoded so the segment is
	// unambiguous in a NATS subject.
	testCases := []string{
		"UPPERCASE", "UPPERCASE",
		"file.html", "file%2ehtml",
		"a_b_c", "a%5fb%5fc",
		"two-W0rds", "two-W0rds",
		"special!", "special%21",
		"asteri*", "asteri%2a",
		"", "",
	}
	for i := 0; i < len(testCases); i += 2 {
		var b strings.Builder
		escapePathPart(&b, testCases[i])
		assert.Equal(testCases[i+1], b.String())
	}
}

func TestConnector_SubjectOfSubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Argument order: (plane, port, hostname, position, method, path) - same as the on-wire order.
	// Hostname segments still flatten '.' to '_' (legacy form, preserves readability for
	// typical service identities). Path segments use 2-digit lowercase %xx for every byte
	// outside [A-Za-z0-9-], including '.'. Bare position (no id/locality) is `_`.
	assert.Equal("p0.safe.80.*.example_com._.GET.PATH.to.file%2ehtml", SubjectOfRequestSub("p0", "80", "EXAMPLE.com", "", "GET", "PATH/to/file.html"))
	assert.Equal("p0.safe.80.*.example_com._.GET.PATH._", SubjectOfRequestSub("p0", "80", "EXAMPLE.com", "", "GET", "PATH/"))
	assert.Equal("p0.safe.123.*.example_com._.POST.DIR.>", SubjectOfRequestSub("p0", "123", "example.com", "", "POST", "DIR/{...}"))
	assert.Equal("p0.safe.123.*.example_com._.PATCH.DIR.>", SubjectOfRequestSub("p0", "123", "example.com", "", "PATCH", "/DIR/{file...}"))
	assert.Equal("p0.safe.443.*.www_example_com._.DELETE.>", SubjectOfRequestSub("p0", "443", "www.example.com", "", "delete", "/{...}"))
	assert.Equal("p0.safe.443.*.www_example_com._.*._", SubjectOfRequestSub("p0", "443", "www.example.com", "", "ANY", ""))
	assert.Equal("p0.safe.*.*.example_com._.GET.PATH.to.file%2ehtml", SubjectOfRequestSub("p0", "0", "EXAMPLE.com", "", "GET", "PATH/to/file.html"))
	assert.Equal("p0.safe.443.*.example_com._.GET.foo.*.bar.*", SubjectOfRequestSub("p0", "443", "example.com", "", "GET", "/foo/{foo}/bar/{bar}"))
	assert.Equal("p0.safe.*.*.example_com._.*.foo.*.bar.*.>", SubjectOfRequestSub("p0", "0", "example.com", "", "ANY", "/foo/{foo}/bar/{bar}/{appendix...}"))
	assert.Equal("p0.safe.80.*.example_com._.GET.empty._._._", SubjectOfRequestSub("p0", "80", "EXAMPLE.com", "", "GET", "empty///"))
	// Trust-root :666 emits the danger segment.
	assert.Equal("p0.danger.666.*.example_com._.POST.mint", SubjectOfRequestSub("p0", "666", "example.com", "", "POST", "mint"))
	// Per-instance position
	assert.Equal("p0.safe.443.*.example_com.id-abcd1234.GET.path", SubjectOfRequestSub("p0", "443", "example.com", "id-abcd1234", "GET", "path"))
	// Per-locality position (single segment, hyphen-flattened)
	assert.Equal("p0.safe.443.*.example_com.loc-us-west.GET.path", SubjectOfRequestSub("p0", "443", "example.com", "loc-us-west", "GET", "path"))
	// Position is lowercased
	assert.Equal("p0.safe.443.*.example_com.id-abcd1234.GET.path", SubjectOfRequestSub("p0", "443", "example.com", "ID-ABCD1234", "GET", "path"))
	// URL-special character in hostname segment: '$' becomes %24, '.' stays '_'.
	assert.Equal("p0.safe.443.*.my%24_xml._.GET.path", SubjectOfRequestSub("p0", "443", "my$.xml", "", "GET", "path"))
	// A subscription on every host has any host for its destination, but only for the exact host *
	assert.Equal("p0.safe.435.*.*._.*.>", SubjectOfRequestSub("p0", "435", "*", "", "ANY", "/{path...}"))
	assert.Equal("p0.safe.435.*.*.id-abcd1234.POST.x", SubjectOfRequestSub("p0", "435", "*", "id-abcd1234", "POST", "/x"))
	assert.Equal("p0.safe.435.*.%2a_example._.GET.x", SubjectOfRequestSub("p0", "435", "*.example", "", "GET", "/x"))
}

func TestConnector_SubjectOfRequest(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Argument order: (plane, port, srcHostname, hostname, position, method, path) - same as the on-wire order.
	// Hostnames flatten '.' to '_'; '{' and '}' in published path segments become %7b/%7d.
	assert.Equal("p0.safe.80.by_com.example_com._.GET.PATH.to.file%2ehtml", SubjectOfRequest("p0", "80", "BY.com", "EXAMPLE.com", "", "GET", "PATH/to/file.html"))
	assert.Equal("p0.safe.80.by_com.example_com._.GET.PATH._", SubjectOfRequest("p0", "80", "BY.com", "EXAMPLE.com", "", "GET", "PATH/"))
	assert.Equal("p0.safe.123.by_com.example_com._.PATCH.DIR._", SubjectOfRequest("p0", "123", "by.com", "example.com", "", "PATCH", "/DIR/"))
	assert.Equal("p0.safe.443.by_com.www_example_com._.ANY.method", SubjectOfRequest("p0", "443", "by.com", "www.example.com", "", "ANY", "/method"))
	assert.Equal("p0.safe.443.by_com.www_example_com._.DELETE._", SubjectOfRequest("p0", "443", "by.com", "www.example.com", "", "delete", "/"))
	assert.Equal("p0.safe.443.by_com.www_example_com._.OPTIONS._", SubjectOfRequest("p0", "443", "by.com", "www.example.com", "", "OPTIONS", ""))
	assert.Equal("p0.safe.0.by_com.example_com._.GET.PATH.to.file%2ehtml", SubjectOfRequest("p0", "0", "BY.com", "EXAMPLE.com", "", "GET", "PATH/to/file.html"))
	assert.Equal("p0.safe.443.by_com.example_com._.GET.foo.%7bfoo%7d.bar.%7bbar%7d", SubjectOfRequest("p0", "443", "by.com", "example.com", "", "GET", "/foo/{foo}/bar/{bar}"))
	assert.Equal("p0.safe.80.by_com.example_com._.GET.empty._._._", SubjectOfRequest("p0", "80", "BY.com", "EXAMPLE.com", "", "GET", "empty///"))
	// Trust-root :666 emits the danger segment.
	assert.Equal("p0.danger.666.by_com.example_com._.POST.mint", SubjectOfRequest("p0", "666", "by.com", "example.com", "", "POST", "mint"))
	// Per-instance position
	assert.Equal("p0.safe.443.by_com.example_com.id-abcd1234.GET.path", SubjectOfRequest("p0", "443", "by.com", "example.com", "id-abcd1234", "GET", "path"))
	// Per-locality position
	assert.Equal("p0.safe.443.by_com.example_com.loc-us-west.GET.path", SubjectOfRequest("p0", "443", "by.com", "example.com", "loc-us-west", "GET", "path"))
	// The host * is escaped in a request, which Publish refuses to send
	assert.Equal("p0.safe.435.by_com.%2a._.GET.x", SubjectOfRequest("p0", "435", "by.com", "*", "", "GET", "x"))
}

// The receiver rebuilds the subject from the request it parses, and drops a request whose subject differs, so every
// request must survive its serialization with the subject it was published on.
func TestConnector_SubjectSurvivesSerialization(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	subjectOf := func(r *http.Request) string {
		host, idOrLocality := routingHost(r.URL.Hostname())
		return SubjectOfRequest("p0", httpx.EffectivePort(r.URL), "src.example", host, idOrLocality, r.Method, r.URL.Path)
	}

	hosts := []string{
		"x.example", "X.Example", "a-b.x.example", "id-abc123.x.example", "ID-ABC123.x.example", "loc-us-west.x.example",
		"ext-data.id-abc123.loc-us.x.example", "x.example:443", "x.example:444", "x.example:666", "x.example:1080",
	}
	paths := []string{
		"", "/", "//", "/a", "/a/", "/a//b", "///", "/A/b", "/a.b/c_d", "/a-b/c~d", "/a%20b", "/a+b", "/a%2Fb/c", "/a%2fb",
		"/%41", "/a%25b", "/a%3Fb", "/a%23b", "/a;b=c", "/a:b", "/a@b", "/a&b=c", "/a*b", "/*", "/%2A", "/a,b", "/(a)", "/a'b",
		"/%7Bid%7D", "/{id}", "/./a/../b", "/%2E%2E/a", "/\u00e9t\u00e9", "/%C3%A9", "/%FF", "/a?q=1", "/a?q=/x/y", "/a?", "?q=1",
		"/https://y.example/z", "/a%0Ab",
	}
	for _, scheme := range []string{"https", "http"} {
		for _, host := range hosts {
			for _, path := range paths {
				for _, method := range []string{"GET", "POST", "OPTIONS", "get"} {
					rawURL := scheme + "://" + host + path
					sent, err := http.NewRequest(method, rawURL, http.NoBody)
					if !assert.NoError(err, rawURL) {
						continue
					}
					var buf bytes.Buffer
					err = sent.WriteProxy(&buf)
					if !assert.NoError(err, rawURL) {
						continue
					}
					received, err := httpx.ReadRequest(buf.Bytes())
					if !assert.NoError(err, rawURL) {
						continue
					}
					assert.Equal(subjectOf(sent), subjectOf(received), rawURL)
				}
			}
		}
	}
}

func BenchmarkConnector_SubjectOfRequest(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		SubjectOfRequest("p0", "443", "storefront.example", "catalog.example", "", "GET", "/items/42")
	}
}

func TestConnector_ConfineAgreesWithSubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// pub.Confine admits a request exactly when its subject matches the subscription of the endpoint's route
	matches := func(pattern string, subject string) bool {
		p := strings.Split(pattern, ".")
		s := strings.Split(subject, ".")
		for i := range p {
			if p[i] == ">" {
				return len(s) > i
			}
			if i >= len(s) || (p[i] != "*" && p[i] != s[i]) {
				return false
			}
		}
		return len(s) == len(p)
	}
	check := func(routeMethod string, route string, method string, rawURL string) {
		endpoint, err := httpx.ParseURL(httpx.JoinHostAndPath("x.example", route))
		if !assert.NoError(err) {
			return
		}
		port := httpx.EffectivePort(endpoint)
		subscription := SubjectOfRequestSub("p0", port, endpoint.Hostname(), "", routeMethod, endpoint.Path)
		filled, err := httpx.FillPathArguments(rawURL)
		if !assert.NoError(err) {
			return
		}
		u, err := httpx.ParseURL(filled)
		if !assert.NoError(err) {
			return
		}
		subject := SubjectOfRequest("p0", httpx.EffectivePort(u), "src.example", u.Hostname(), "", method, u.Path)
		_, err = pub.NewRequest(
			pub.Method(method),
			pub.URL(rawURL),
			pub.Confine(routeMethod, "x.example", route),
		)
		assert.Equal(matches(subscription, subject), err == nil, "%s %s to %s %s", method, rawURL, routeMethod, route)
	}

	// Literal paths
	routes := []string{
		"", "/obj", "/obj/{id}", "/obj/{id}/edit", "/files/{path...}", "/{...}", "/UPPER.xml", "/a.b/c_d",
		":444/obj", ":0/obj", ":666/obj", "//y.example/obj",
	}
	bases := []string{
		"https://x.example", "https://x.example:444", "https://x.example:666", "https://x.example:0",
		"https://y.example",
	}
	paths := []string{
		"", "/", "//", "/obj", "/obj/", "/obj/5", "/obj/5/edit", "/obj//edit", "/obj/5/more", "/files", "/files/",
		"/files/a/b", "/other", "/OBJ", "/UPPER.xml", "/upper.xml", "/a.b/c_d", "/a%2Eb/c_d",
	}
	for _, route := range routes {
		for _, routeMethod := range []string{"GET", "ANY"} {
			for _, base := range bases {
				for _, path := range paths {
					for _, method := range []string{"GET", "POST"} {
						check(routeMethod, route, method, base+path)
					}
				}
			}
		}
	}

	// Path arguments filled from the query
	argRoutes := []string{"/obj/{id}", "/obj/{id}/edit", "/files/{path...}", "/{...}"}
	argPaths := append(argRoutes, "/obj/{path...}", "/obj/{x}/{y...}")
	values := []string{"5", "5/delete", "", "a b", "{x}", "..", "a%2Fb"}
	for _, route := range argRoutes {
		for _, path := range argPaths {
			for _, v := range values {
				query := url.Values{"id": {v}, "path": {v}, "path1": {v}, "x": {v}, "y": {v}}
				check("GET", route, "GET", "https://x.example"+path+"?"+query.Encode())
			}
		}
	}
}

func TestConnector_subjectOfResponseSub(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Reply subjects use `reply._` for trust+port; the trust segment alone
	// identifies the channel. Hostnames are flattened from '.' to '_'.
	assert.Equal("p0.reply._.*.example_com.id-1234", subjectOfResponseSub("p0", "example.com", "id-1234"))
	assert.Equal("p0.reply._.*.www_example_com.id-abcd1234", subjectOfResponseSub("p0", "www.example.com", "id-abcd1234"))
	assert.Equal("p0.reply._.*.www_example_com.id-abcd1234", subjectOfResponseSub("p0", "www.EXAMPLE.com", "ID-ABCD1234"))
}

func TestConnector_subjectOfResponse(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Argument order: (plane, srcHostname, hostname, id) - same as the on-wire order.
	assert.Equal("p0.reply._.by_com.example_com.id-1234", subjectOfResponse("p0", "by.com", "example.com", "id-1234"))
	assert.Equal("p0.reply._.by_com.www_example_com.id-abcd1234", subjectOfResponse("p0", "by.com", "www.example.com", "id-abcd1234"))
	assert.Equal("p0.reply._.by_com.www_example_com.id-abcd1234", subjectOfResponse("p0", "by.com", "www.EXAMPLE.com", "ID-ABCD1234"))
}

func TestConnector_EscapeHostname(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Multi-segment hostnames: every period becomes an underscore
	assert.Equal("www_sub_example_com", escapeHostname("www.sub.example.com"))
	assert.Equal("www_example_com", escapeHostname("www.example.com"))
	assert.Equal("example_com", escapeHostname("example.com"))

	// Single-segment hostnames: no periods to flatten, returned as-is
	assert.Equal("com", escapeHostname("com"))
	assert.Equal("hostname", escapeHostname("hostname"))
	assert.Equal("", escapeHostname(""))

	// Trailing/leading periods are flattened where they appear
	assert.Equal("example_", escapeHostname("example."))
	assert.Equal("_example", escapeHostname(".example"))
	assert.Equal("__", escapeHostname(".."))

	// An underscore in a route hostname is encoded, so that it is not taken for a period
	assert.Equal("a%5fb_c", escapeHostname("a_b.c"))
	assert.Equal("a_b_c", escapeHostname("a.b.c"))

	// URL-special characters in route hostnames are percent-encoded with lowercase hex.
	// '.' uses the '_' substitution; only the non-dot specials get %xx.
	assert.Equal("my%24_xml", escapeHostname("my$.xml"))
	assert.Equal("a%21b_c", escapeHostname("a!b.c"))
	assert.Equal("a%7eb_c", escapeHostname("a~b.c"))
}

func BenchmarkConnector_EscapeHostname(b *testing.B) {
	for b.Loop() {
		escapeHostname("www.sub.example.com")
	}
	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_EscapeHostname-10    	76115713	        15.66 ns/op	       0 B/op	       0 allocs/op
}

func TestConnector_UnescapeHostname(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Multi-segment flat forms: every underscore becomes a period
	assert.Equal("www.sub.example.com", unescapeHostname("www_sub_example_com"))
	assert.Equal("www.example.com", unescapeHostname("www_example_com"))
	assert.Equal("example.com", unescapeHostname("example_com"))

	// Single-segment inputs without underscores are returned as-is
	assert.Equal("com", unescapeHostname("com"))
	assert.Equal("hostname", unescapeHostname("hostname"))
	assert.Equal("", unescapeHostname(""))

	// Percent-encoded special chars are decoded back to their literal form.
	assert.Equal("my$.xml", unescapeHostname("my%24_xml"))
	assert.Equal("a!b.c", unescapeHostname("a%21b_c"))

	// Round-trip: flatten then unflatten recovers the original
	for _, host := range []string{
		"www.sub.example.com",
		"example.com",
		"com",
		"my-service.core",
		"my$.xml",
		"a!b.c",
		"my_file.txt",
		"_._",
	} {
		assert.Equal(host, unescapeHostname(escapeHostname(host)))
	}
}

func TestConnector_SplitSubject(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Request subject: 6 fixed segments + method + path. Source and destination
	// hostnames are returned unflattened (underscores to dots).
	plane, trust, port, src, dest, position := splitSubject("microbus.safe.443.payments_core.target_core._.GET.path.to.file_html")
	assert.Equal("microbus", plane)
	assert.Equal("safe", trust)
	assert.Equal("443", port)
	assert.Equal("payments.core", src)
	assert.Equal("target.core", dest)
	assert.Equal("_", position)

	// Per-instance position
	_, _, _, _, _, position = splitSubject("microbus.safe.443.payments_core.target_core.id-abc123.GET.path")
	assert.Equal("id-abc123", position)

	// Per-locality position
	_, _, _, _, _, position = splitSubject("microbus.safe.443.payments_core.target_core.loc-us-west.GET.path")
	assert.Equal("loc-us-west", position)

	// Reply subject: exactly 6 segments, position carries the recipient ID
	plane, trust, port, src, dest, position = splitSubject("microbus.reply._.payments_core.target_core.id-xyz")
	assert.Equal("microbus", plane)
	assert.Equal("reply", trust)
	assert.Equal("_", port)
	assert.Equal("payments.core", src)
	assert.Equal("target.core", dest)
	assert.Equal("id-xyz", position)

	// Wildcard source position is returned as-is (no underscores to unflatten)
	_, _, _, src, _, _ = splitSubject("microbus.safe.443.*.target_core._.GET.path")
	assert.Equal("*", src)

	// Single-segment hostnames round-trip without modification
	_, _, _, src, dest, _ = splitSubject("microbus.safe.443.foo.bar._.GET.path")
	assert.Equal("foo", src)
	assert.Equal("bar", dest)

	// Trust-root subjects carry the danger segment
	_, trust, port, _, _, _ = splitSubject("microbus.danger.666.payments_core.shell_core._.POST.execute")
	assert.Equal("danger", trust)
	assert.Equal("666", port)
}

func TestConnector_LocalitySlot(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Empty
	assert.Equal("", escapeLocality(""))
	// Single segment
	assert.Equal("loc-us", escapeLocality("us"))
	// Hyphen-form prefix maps directly into the slot
	assert.Equal("loc-us-west", escapeLocality("us-west"))
	assert.Equal("loc-us-west-b", escapeLocality("us-west-b"))
	assert.Equal("loc-us-west-b-1", escapeLocality("us-west-b-1"))
	// Mixed-case input is lowercased
	assert.Equal("loc-us-west", escapeLocality("US-WEST"))
}

func TestConnector_RoutingHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// No prefix
	host, slot := routingHost("example.com")
	assert.Equal("example.com", host)
	assert.Equal("", slot)

	// id- prefix
	host, slot = routingHost("id-abc123.example.com")
	assert.Equal("example.com", host)
	assert.Equal("id-abc123", slot)

	// loc- prefix
	host, slot = routingHost("loc-us-west.example.com")
	assert.Equal("example.com", host)
	assert.Equal("loc-us-west", slot)

	// Mixed-case prefix is lowercased on the slot
	host, slot = routingHost("ID-ABC123.example.com")
	assert.Equal("example.com", host)
	assert.Equal("id-abc123", slot)

	// Single-segment hostname has no detectable prefix slot
	host, slot = routingHost("singleton")
	assert.Equal("singleton", host)
	assert.Equal("", slot)

	// First segment without `id-` or `loc-` prefix is left intact
	host, slot = routingHost("other.example.com")
	assert.Equal("other.example.com", host)
	assert.Equal("", slot)

	// Leading ext- segments are dropped, in any case
	for _, hostname := range []string{
		"ext-conn1.example.com",
		"EXT-Conn1.example.com",
		"ext-conn1.ext-conn2.example.com",
	} {
		host, slot = routingHost(hostname)
		assert.Equal("example.com", host, hostname)
		assert.Equal("", slot, hostname)
	}

	// Reserved prefixes count only before the hostname: once it starts, its segments are kept
	for _, hostname := range []string{
		"my.ext-tag.example.com",
		"example.core.ext-123",
		"my.id-thing.example.com",
	} {
		host, slot = routingHost(hostname)
		assert.Equal(hostname, host, hostname)
		assert.Equal("", slot, hostname)
	}

	// ext- segments do not hide the slot, before or after it
	for _, hostname := range []string{
		"ext-conn1.id-abc123.example.com",
		"id-abc123.ext-conn1.example.com",
	} {
		host, slot = routingHost(hostname)
		assert.Equal("example.com", host, hostname)
		assert.Equal("id-abc123", slot, hostname)
	}

	// An id- segment takes precedence over a loc- segment, in either order
	for _, hostname := range []string{
		"loc-us-west.id-abc123.example.com",
		"id-abc123.loc-us-west.example.com",
		"loc-us-west.ext-conn1.id-abc123.example.com",
	} {
		host, slot = routingHost(hostname)
		assert.Equal("example.com", host, hostname)
		assert.Equal("id-abc123", slot, hostname)
	}

	// Of several loc- segments, the first is the slot
	host, slot = routingHost("loc-us-west.loc-us.example.com")
	assert.Equal("example.com", host)
	assert.Equal("loc-us-west", slot)

	// A segment that merely contains ext- is kept
	host, slot = routingHost("context-x.example.com")
	assert.Equal("context-x.example.com", host)
	assert.Equal("", slot)
}

func TestConnector_URLHostname(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal("example.com", urlHostname("https://example.com:443/path?q=1"))
	assert.Equal("example.com", urlHostname("https://example.com/path"))
	assert.Equal("example.com", urlHostname("https://example.com?q=1"))
	assert.Equal("ext-a.id-b.example.com", urlHostname("https://ext-a.id-b.example.com:435/x"))
	assert.Equal("example.com", urlHostname("https://user@example.com:443/"))
}

func TestConnector_ReservedHostnamePrefixRejected(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Service identities cannot start with the reserved id- or loc- prefixes.
	for _, name := range []string{
		idPrefix + "abc.example.com",
		idPrefix + "abc",
		localityPrefix + "us-west.example.com",
		localityPrefix + "us-west",
		"ID-ABC.example.com",
		"LOC-US-WEST.example.com",
	} {
		c := NewConnector()
		err := c.SetHostname(name)
		assert.Error(err, "expected SetHostname(%q) to fail", name)

		// New() also routes through SetHostname; the captured init error surfaces on Startup.
		c2 := New(name)
		err = c2.Startup(t.Context())
		assert.Error(err, "expected Startup with hostname %q to fail", name)
	}

	// Nor with ext-, which marks a segment that routing drops.
	for _, name := range []string{
		extensionPrefix + "abc.example.com",
		extensionPrefix + "abc",
	} {
		c := NewConnector()
		err := c.SetHostname(name)
		assert.Error(err, "expected SetHostname(%q) to fail", name)
	}

	// Hostnames that merely contain id-, loc- or ext- in a non-leading segment are fine.
	for _, name := range []string{
		"my.ext-thing.example.com",
		"ext.example.com",       // segment is "ext" but does not start with "ext-"
		"context-x.example.com", // segment contains "ext-" but does not start with it
		"my.id-thing.example.com",
		"foo.loc-bar.example.com",
		"identity.example.com", // segment starts with "id" but not "id-"
		"local.example.com",    // segment starts with "loc" but not "loc-"
	} {
		c := NewConnector()
		err := c.SetHostname(name)
		assert.NoError(err, "expected SetHostname(%q) to succeed", name)
	}

	// The literal "all" and any hostname ending in ".all" are reserved
	// for control-plane broadcast addressing.
	for _, name := range []string{
		"all",
		"foo.all",
		"my.service.all",
		"ALL",
		"My.Service.ALL",
	} {
		c := NewConnector()
		err := c.SetHostname(name)
		assert.Error(err, "expected SetHostname(%q) to fail", name)
	}
}

func TestConnector_ReservedRoutePrefixRejected(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("reserved.route.test.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	noop := func(w http.ResponseWriter, r *http.Request) error { return nil }

	// Absolute subscription routes (//host/path) cannot use the reserved id- or
	// loc- prefixes in the host position.
	for _, route := range []string{
		"//id-abc/path",
		"//id-abc.example.com/path",
		"//loc-us-west/path",
		"//loc-us-west.example.com/path",
	} {
		err := con.Subscribe("X"+utils.RandomIdentifier(12), noop, sub.At("GET", route), sub.Web())
		assert.Error(err, "expected Subscribe with route %q to fail", route)
	}

	// Absolute routes with non-reserved hostnames register normally.
	for _, route := range []string{
		"//other.example.com/path",
		"//id.example.com/path",  // no trailing hyphen on segment
		"//loc.example.com/path", // no trailing hyphen on segment
	} {
		err := con.Subscribe("X"+utils.RandomIdentifier(12), noop, sub.At("GET", route), sub.Web())
		assert.NoError(err, "expected Subscribe with route %q to succeed", route)
	}
}

func TestConnector_UppercaseHostnameAndLocalityRejected(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// SetHostname and SetLocality enforce a canonical-form contract: lowercase letters,
	// digits, dot separators, and hyphens. Uppercase or whitespace input is rejected
	// rather than silently coerced. Callers are responsible for normalization.
	server := New("UPPER.HOST.CONNECTOR")
	assert.NotEqual("UPPER.HOST.CONNECTOR", server.Hostname()) // captureInitErr stashed the error, hostname is empty

	server2 := New("upper.host.connector")
	err := server2.SetLocality("WEST.US")
	assert.Error(err)
}

func BenchmarkConnector_RoutingHost(b *testing.B) {
	for _, hostname := range []string{
		"example.com",
		"id-abc123.example.com",
		"ext-conn1.id-abc123.http.ingress.core",
		"ID-ABC123.Example.com",
	} {
		b.Run(hostname, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				routingHost(hostname)
			}
		})
	}
	b.Run("urlHostname", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			urlHostname("https://ext-conn1.id-abc123.http.ingress.core:435/path?q=1")
		}
	})
}

func TestConnector_SubjectMatches(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	subject := SubjectOfRequest("p", "443", "src.example", "dest.example", "", "GET", "/a/b")
	testCases := []struct {
		pattern string
		match   bool
	}{
		{SubjectOfRequestSub("p", "443", "dest.example", "", "GET", "/a/b"), true},
		{SubjectOfRequestSub("p", "0", "dest.example", "", "ANY", "/a/b"), true},
		{SubjectOfRequestSub("p", "443", "dest.example", "", "GET", "/a/{x}"), true},
		{SubjectOfRequestSub("p", "443", "dest.example", "", "GET", "/{rest...}"), true},
		{SubjectOfRequestSub("p", "443", "dest.example", "", "GET", "/a/b/{rest...}"), false},
		{SubjectOfRequestSub("p", "443", "dest.example", "", "GET", "/a"), false},
		{SubjectOfRequestSub("p", "443", "dest.example", "", "GET", "/a/b/c"), false},
		{SubjectOfRequestSub("p", "444", "dest.example", "", "GET", "/a/b"), false},
		{SubjectOfRequestSub("p", "443", "other.example", "", "GET", "/a/b"), false},
		{SubjectOfRequestSub("p", "443", "dest.example", "", "POST", "/a/b"), false},
		{SubjectOfRequestSub("p", "443", "dest.example", "id123", "GET", "/a/b"), false},
	}
	for _, tc := range testCases {
		assert.Equal(tc.match, subjectMatches(strings.Split(tc.pattern, "."), strings.Split(subject, ".")), "%s", tc.pattern)
	}
}

func TestConnector_SubjectsOverlap(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	testCases := []struct {
		a       string
		b       string
		overlap bool
	}{
		{"a.b", "a.b", true},
		{"a.b", "a.c", false},
		{"a.b", "a.b.c", false},
		{"a.*", "a.b", true},
		{"a.*.x", "a.y.*", true},
		{"a.*.x", "a.y.z", false},
		{"a.>", "a.b.c", true},
		{"a.>", "a", false},
		{"a.>", "a.b.>", true},
		{"a.>", "b.>", false},
		{"a.*", "a.b.>", false},
		{"a.*.*", "a.b.>", true},
	}
	for _, tc := range testCases {
		a, b := strings.Split(tc.a, "."), strings.Split(tc.b, ".")
		assert.Equal(tc.overlap, subjectsOverlap(a, b), "%s %s", tc.a, tc.b)
		assert.Equal(tc.overlap, subjectsOverlap(b, a), "%s %s", tc.b, tc.a)
	}
}

// TestConnector_UnderscoreInRouteHostname verifies that a hostname with an underscore and one with a period in its
// place are different hostnames.
func TestConnector_UnderscoreInRouteHostname(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("underscore.in.route.hostname.connector")
	for name, route := range map[string]string{
		"Underscore": "//under_score.in.route.hostname.connector/x",
		"Period":     "//peri.od.in.route.hostname.connector/x",
		"Both1":      "//bo_th.in.route.hostname.connector/x",
		"Both2":      "//bo.th.in.route.hostname.connector/x",
	} {
		err := con.Subscribe(name, func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte(name))
			return nil
		}, sub.At("GET", route), sub.Web())
		assert.NoError(err)
	}
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	for host, name := range map[string]string{
		"under_score": "Underscore",
		"under.score": "",
		"peri.od":     "Period",
		"peri_od":     "",
		"bo_th":       "Both1",
		"bo.th":       "Both2",
	} {
		res, err := con.GET(ctx, "https://"+host+".in.route.hostname.connector/x")
		if name == "" {
			assert.Equal(http.StatusNotFound, errors.StatusCode(err), host)
			continue
		}
		if assert.NoError(err, host) {
			body, _ := io.ReadAll(res.Body)
			assert.Equal(name, string(body), host)
		}
	}
}
