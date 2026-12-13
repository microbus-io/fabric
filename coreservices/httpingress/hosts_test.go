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
	"crypto/tls"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/testarossa"
)

func TestHttpingress_ParseAllowedHosts(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Empty serves localhost and *.localhost in LOCAL
	policy, skipped, err := parseAllowedHosts("", connector.LOCAL)
	assert.NoError(err)
	assert.Len(skipped, 0)
	assert.True(policy.allows("localhost"))
	assert.True(policy.allows("app.localhost"))
	assert.False(policy.allows("evil.example"))
	assert.False(policy.allows("localhost.evil.example"))

	// Empty serves any hostname in TESTING
	policy, skipped, err = parseAllowedHosts(" , ", connector.TESTING)
	assert.Len(skipped, 0)
	assert.True(policy.allows("localhost"))
	assert.True(policy.allows("evil.example"))

	// Empty serves no hostname in LAB and PROD, where the value is required
	for _, deployment := range []string{connector.LAB, connector.PROD} {
		policy, skipped, err = parseAllowedHosts(" , ", deployment)
		assert.Error(err, deployment)
		assert.Len(skipped, 0, deployment)
		assert.False(policy.allows("localhost"), deployment)
		assert.False(policy.allows("app.example"), deployment)
	}

	// Named, wildcard and IP entries
	policy, skipped, err = parseAllowedHosts("App.Example., *.tenants.example, 10.0.0.5, [::1], ::2", connector.PROD)
	assert.NoError(err)
	assert.Len(skipped, 0)
	assert.True(policy.allows("app.example"))
	assert.True(policy.allows("a.tenants.example"))
	assert.True(policy.allows("a.b.tenants.example"))
	assert.False(policy.allows("tenants.example"))
	assert.False(policy.allows("eviltenants.example"))
	assert.False(policy.allows("evil.example"))

	// The * entry alongside names
	policy, skipped, err = parseAllowedHosts("app.example, *", connector.PROD)
	assert.Len(skipped, 0)
	assert.True(policy.allows("app.example"))
	assert.True(policy.allows("evil.example"))

	// A scheme, port or path is ignored
	policy, skipped, err = parseAllowedHosts(
		"https://app.example, one.example:443, two.example/path, HTTP://Three.Example:8080/x?y=1, "+
			"https://*.w.example:443",
		connector.PROD,
	)
	assert.Len(skipped, 0)
	for _, hostname := range []string{"app.example", "one.example", "two.example", "three.example", "a.w.example"} {
		assert.True(policy.allows(hostname), hostname)
	}

	// Entries that name no hostname are skipped, and the rest apply
	bad := []string{
		"a*b.example", "*.", "*.*.example", "app..example", ".app.example", "user@app.example",
		"https://user:pass@app.example", "user:pass@app.example:443", "[*]", "[*]:443", "[app.example]",
	}
	policy, skipped, err = parseAllowedHosts("app.example, "+strings.Join(bad, ", "), connector.PROD)
	assert.Equal(bad, skipped)
	assert.True(policy.allows("app.example"))
	assert.False(policy.allows("evil.example"))

	// A :// that does not follow a scheme is part of the path, not a scheme separator
	policy, skipped, err = parseAllowedHosts("two.example/x?to=https://evil.example", connector.PROD)
	assert.Len(skipped, 0)
	assert.True(policy.allows("two.example"))
	assert.False(policy.allows("evil.example"))

	// Entries separated by whitespace, as a list pasted one per line
	policy, skipped, err = parseAllowedHosts("app.example\n*.tenants.example\tthree.example", connector.PROD)
	assert.Len(skipped, 0)
	assert.True(policy.allows("app.example"))
	assert.True(policy.allows("a.tenants.example"))
	assert.True(policy.allows("three.example"))

	// A value whose every entry is skipped allows no hostname
	policy, skipped, err = parseAllowedHosts("a*b.example", connector.PROD)
	assert.Error(err)
	assert.Equal([]string{"a*b.example"}, skipped)
	assert.False(policy.allows("a*b.example"))
	assert.False(policy.allows("evil.example"))

	// IP addresses are allowed whatever the list
	svc := NewService()
	policy, _, _ = parseAllowedHosts("app.example", connector.PROD)
	svc.allowedHosts.Store(policy)
	assert.True(svc.hostAllowed("10.0.0.5:8080"))
	assert.True(svc.hostAllowed("[::1]:8080"))
	assert.True(svc.hostAllowed("APP.example:8080"))
	assert.False(svc.hostAllowed("evil.example"))

	// A request with no Host, which no browser sends, is served
	assert.True(svc.hostAllowed(""))

	// An empty value applied by a live change in PROD serves no hostname, only IP addresses
	prod := NewService()
	err = prod.SetDeployment(connector.PROD)
	assert.NoError(err)
	err = prod.OnChangedAllowedHosts(t.Context())
	assert.NoError(err)
	assert.False(prod.hostAllowed("app.example"))
	assert.True(prod.hostAllowed("10.0.0.5"))
}

func TestHttpingress_RequireAllowedHosts(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	requireAllowedHosts := func(value string, deployment string) error {
		_, _, err := parseAllowedHosts(value, deployment)
		return err
	}

	// Not required in LOCAL and TESTING
	assert.NoError(requireAllowedHosts("", connector.LOCAL))
	assert.NoError(requireAllowedHosts("", connector.TESTING))

	// Required in LAB and PROD: an entry that names a hostname, a wildcard, *, or an IP address
	for _, deployment := range []string{connector.LAB, connector.PROD} {
		assert.Error(requireAllowedHosts("", deployment), deployment)
		assert.Error(requireAllowedHosts(" , ", deployment), deployment)
		assert.Error(requireAllowedHosts("a*b.example, *.", deployment), deployment)
		assert.NoError(requireAllowedHosts("app.example", deployment), deployment)
		assert.NoError(requireAllowedHosts("a*b.example, *.app.example", deployment), deployment)
		assert.NoError(requireAllowedHosts("*", deployment), deployment)
		assert.NoError(requireAllowedHosts("10.0.0.5", deployment), deployment)
	}
}

func TestHttpingress_StartupRequiresAllowedHostsInProd(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	err := svc.SetDeployment(connector.PROD)
	assert.NoError(err)
	err = svc.OnStartup(t.Context())
	if assert.Error(err) {
		assert.Contains(err.Error(), "AllowedHosts must list the hostnames")
	}
}

func TestHttpingress_ParseTrustedProxies(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	prefixes, skipped := parseTrustedProxies("")
	assert.Len(prefixes, 0)
	assert.Len(skipped, 0)

	prefixes, skipped = parseTrustedProxies(
		" 203.0.113.7, 10.0.0.0/24 ,2001:db8::/32, [2001:db8:1::5], ::ffff:192.0.2.0/120, 10.0.0.9/16, " +
			"nope, 1.2.3/8, fe80::1%en0, fe80::%en0/64",
	)
	assert.Equal([]string{"nope", "1.2.3/8", "fe80::1%en0", "fe80::%en0/64"}, skipped)
	assert.Equal([]netip.Prefix{
		netip.MustParsePrefix("203.0.113.7/32"),
		netip.MustParsePrefix("10.0.0.0/24"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2001:db8:1::5/128"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("10.0.0.0/16"),
	}, prefixes)

	// A list pasted one entry per line
	prefixes, skipped = parseTrustedProxies("173.245.48.0/20\n103.21.244.0/22\r\n2400:cb00::/32\n")
	assert.Len(skipped, 0)
	assert.Equal([]netip.Prefix{
		netip.MustParsePrefix("173.245.48.0/20"),
		netip.MustParsePrefix("103.21.244.0/22"),
		netip.MustParsePrefix("2400:cb00::/32"),
	}, prefixes)
}

func TestHttpingress_SameOrigin(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	request := func(host string, remoteAddr string, overTLS bool, headers ...string) *http.Request {
		r, _ := http.NewRequest("POST", "http://"+host+"/svc/path", nil)
		r.Host = host
		r.RemoteAddr = remoteAddr
		if overTLS {
			r.TLS = &tls.ConnectionState{}
		}
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		return r
	}
	remote := "198.51.100.1:52345"
	loopback := "127.0.0.1:52345"

	testingSvc := NewService()
	localSvc := NewService()
	localSvc.SetDeployment(connector.LOCAL)

	// Sec-Fetch-Site decides when present, whatever Origin and Host say
	r := request("app.example", remote, false, "Sec-Fetch-Site", "same-origin")
	assert.True(testingSvc.sameOrigin(r, "https://app.example"))
	r = request("app.example", remote, false, "Sec-Fetch-Site", "cross-site")
	assert.False(testingSvc.sameOrigin(r, "https://app.example"))
	r = request("localhost:8080", loopback, false, "Sec-Fetch-Site", "same-site")
	assert.False(localSvc.sameOrigin(r, "http://localhost:8080"))

	// Without it, an https origin naming the host
	r = request("app.example", remote, false)
	assert.True(testingSvc.sameOrigin(r, "https://app.example"))
	assert.True(testingSvc.sameOrigin(r, "HTTPS://App.Example:443"))
	assert.False(testingSvc.sameOrigin(r, "https://evil.example"))
	r = request("app.example:8443", remote, false)
	assert.True(testingSvc.sameOrigin(r, "https://app.example:8443"))
	assert.False(testingSvc.sameOrigin(r, "https://app.example"))

	// Without it, an http origin only in LOCAL, over plain HTTP, from loopback, to a loopback host
	r = request("localhost:8080", loopback, false)
	assert.True(localSvc.sameOrigin(r, "http://localhost:8080"))
	assert.False(testingSvc.sameOrigin(r, "http://localhost:8080"))
	assert.False(localSvc.sameOrigin(r, "http://localhost:9090"))
	r = request("app.localhost:8080", "[::1]:52345", false)
	assert.True(localSvc.sameOrigin(r, "http://app.localhost:8080"))
	r = request("127.0.0.1:8080", loopback, false)
	assert.True(localSvc.sameOrigin(r, "http://127.0.0.1:8080"))
	r = request("localhost:8080", loopback, true)
	assert.False(localSvc.sameOrigin(r, "http://localhost:8080"))
	r = request("localhost:8080", "192.168.1.20:52345", false)
	assert.False(localSvc.sameOrigin(r, "http://localhost:8080"))
	r = request("192.168.1.10:8080", loopback, false)
	assert.False(localSvc.sameOrigin(r, "http://192.168.1.10:8080"))
	r = request("evil.example:8080", loopback, false)
	assert.False(localSvc.sameOrigin(r, "http://evil.example:8080"))

	// Anything else
	r = request("app.example", remote, false)
	assert.False(testingSvc.sameOrigin(r, "null"))
	assert.False(testingSvc.sameOrigin(r, "ftp://app.example"))
}

func TestHttpingress_BareHostname(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal("app.example", bareHostname("App.Example:8080"))
	assert.Equal("app.example", bareHostname("app.example."))
	assert.Equal("app.example", bareHostname("app.example.:8080"))
	assert.Equal("10.0.0.5", bareHostname("10.0.0.5:8080"))
	assert.Equal("::1", bareHostname("[::1]:8080"))
	assert.Equal("::1", bareHostname("[::1]"))
	assert.Equal("::1", bareHostname("::1"))
	assert.Equal("", bareHostname(""))
}

func TestHttpingress_ValidHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, host := range []string{
		"",
		"app.example",
		"app.example:1",
		"app.example:443",
		"app.example:65535",
		"app.example:",
		"10.0.0.5",
		"10.0.0.5:8080",
		"[::1]",
		"[::1]:8080",
		"[fe80::1%25en0]:8080",
		"app.example.",
		"app.example.:8080",
		"a!b.example",
	} {
		assert.True(validHost(host), host)
	}
	for _, host := range []string{
		"app.example:0",
		"app.example:65536",
		"app.example:99999999",
		"app.example:0443",
		"app.example:000000000000443",
		"app.example:+443",
		"app.example:-1",
		"app.example:abc",
		"app.example:443:443",
		"::1",
		"[::1",
		"[::1]:0",
		"[::1]x",
		"[app.example]",
		"[app.example]:443",
		"[10.0.0.5]",
		":443",
		":",
		"[]:443",
		"app%.example",
		"app%2eexample",
		"app%zz.example:443",
		"[fe80::1%en0]",
		"x..y",
		".x.y",
		"x.y..",
		"x..y:443",
		"1..2.3",
		".",
		"..",
		".:443",
		"a!b..example",
		".a!b.example",
		"evil.example/b.app.example",
		"evil.example?b.app.example",
		"evil.example#b.app.example",
		"user@app.example",
	} {
		assert.False(validHost(host), host)
	}
}

func BenchmarkHttpingress_ValidHost(b *testing.B) {
	for _, host := range []string{"app.example:8080", "10.0.0.5", "[::1]:8080"} {
		b.Run(host, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				validHost(host)
			}
		})
	}
}

func TestHttpingress_PlainHostIsWellFormed(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// The fast path accepts only what the full check accepts, over the bytes Go's server allows in Host
	for _, host := range []string{"app.example", "APP.example:1", "a_b.example:65535", "10.0.0.5", "a.", "a.:1"} {
		assert.True(isPlainHost(host), host)
		assert.True(isWellFormedHost(host), host)
	}
	alphabet := []string{"a", "Z", "0", "1", "6", "9", ".", "-", "_", ":", "[", "]", "%", "2", "e", "!", "*", "+", "~"}
	r := rand.New(rand.NewPCG(1, 2))
	for range 50000 {
		var sb strings.Builder
		for range r.IntN(12) + 1 {
			sb.WriteString(alphabet[r.IntN(len(alphabet))])
		}
		host := sb.String()
		if isPlainHost(host) {
			assert.True(isWellFormedHost(host), host)
		}
	}
}
