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

package httpegress

import (
	"cmp"
	"context"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/microbus-io/errors"
	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/idna"
)

// maxResponseHeaderBytes limits the headers of a response.
const maxResponseHeaderBytes = 32 << 10 // Same for all ingress and egress microservices

/*
newEgressTransport creates the transport of an egress client, which sends each request through the proxy that the
proxy config selects for it, if any.

A guarded transport refuses non-public destinations. It checks the IP of every connection it dials directly, and
the host in the URL of every request it sends through a proxy, which then resolves and connects to the
destination and is trusted to enforce the rest of the policy. It also refuses a direct request to a proxy itself.
*/
func newEgressTransport(guarded bool, proxy *httpproxy.Config) *http.Transport {
	transport := defaultTransport()
	transport.DialTLS = nil // Either would be used in place of DialContext for a direct https request
	transport.DialTLSContext = nil
	transport.MaxIdleConnsPerHost = cmp.Or(transport.MaxIdleConns, math.MaxInt) // Zero is no limit in all, but 2 per host
	transport.MaxResponseHeaderBytes = maxResponseHeaderBytes
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	selectProxy := proxy.ProxyFunc()
	if !guarded {
		transport.Proxy = func(req *http.Request) (*url.URL, error) {
			return selectProxy(req.URL)
		}
		transport.DialContext = dialer.DialContext
		return transport
	}

	proxyAddrs := map[string]bool{}
	for _, p := range []string{proxy.HTTPProxy, proxy.HTTPSProxy} {
		u := parseProxyURL(p)
		if u != nil {
			proxyAddrs[dialAddr(u)] = true
		}
	}
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		proxyURL, err := selectProxy(req.URL)
		if err != nil {
			return nil, errors.Trace(err)
		}
		if proxyURL != nil {
			err = checkProxiedHost(req.URL.Hostname())
			if err != nil {
				return nil, errors.Trace(err)
			}
			// A proxy receives the Host header of an http request
			if host := hostOf(req.Host); req.URL.Scheme == "http" && host != "" && host != req.URL.Hostname() {
				err = checkProxiedHost(host)
				if err != nil {
					return nil, errors.Trace(err)
				}
			}
		} else if proxyAddrs[dialAddr(req.URL)] {
			return nil, errors.New("egress to the proxy itself is blocked", "address", dialAddr(req.URL), http.StatusForbidden)
		}
		return proxyURL, nil
	}
	guardedDialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errors.Trace(err)
			}
			ip := net.ParseIP(host)
			if ip == nil || isBlockedIP(ip) {
				return errors.New("egress to non-public address is blocked", "address", address, http.StatusForbidden)
			}
			return nil
		},
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if proxyAddrs[strings.ToLower(address)] {
			return dialer.DialContext(ctx, network, address)
		}
		return guardedDialer.DialContext(ctx, network, address)
	}
	return transport
}

// defaultTransport returns a copy of Go's default transport, or one with its settings if the application replaced it
// with a round tripper of another type.
func defaultTransport() *http.Transport {
	transport, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		return transport.Clone()
	}
	return &http.Transport{
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}

// defaultHasTLSDialer reports whether Go's default transport has a TLS dialer, which the transport of the egress ignores.
func defaultHasTLSDialer() bool {
	transport, ok := http.DefaultTransport.(*http.Transport)
	return ok && (transport.DialTLS != nil || transport.DialTLSContext != nil)
}

// parseProxyURL parses a proxy address the way the proxy config does, assuming the http scheme when it has none. It
// returns nil for an empty or invalid address.
func parseProxyURL(proxy string) *url.URL {
	if proxy == "" {
		return nil
	}
	u, err := url.Parse(proxy)
	if err != nil || u.Scheme == "" || u.Host == "" {
		u, err = url.Parse("http://" + proxy)
		if err != nil {
			return nil
		}
	}
	return u
}

// dialAddr returns the host:port that the transport dials to reach u, lowercased: the host in its ASCII form, with
// a non-ASCII host converted by IDNA as the transport converts it, and the default port of the scheme if u has none.
func dialAddr(u *url.URL) string {
	host := u.Hostname()
	if !isASCII(host) {
		ascii, err := idna.Lookup.ToASCII(host)
		if err == nil {
			host = ascii
		}
	}
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return strings.ToLower(net.JoinHostPort(host, port))
}

// isASCII reports whether s holds only ASCII characters.
func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// checkProxyConfig returns an error if the proxy config names a proxy address that cannot be parsed, which the config
// would otherwise ignore, sending requests directly. The error names the setting but not its value, which can carry
// credentials.
func checkProxyConfig(proxy *httpproxy.Config) error {
	settings := []struct{ name, value string }{
		{"HTTP_PROXY", proxy.HTTPProxy},
		{"HTTPS_PROXY", proxy.HTTPSProxy},
	}
	for _, setting := range settings {
		if setting.value == "" {
			continue
		}
		u := parseProxyURL(setting.value)
		if u == nil || u.Hostname() == "" {
			return errors.New("invalid proxy address in %s", setting.name)
		}
	}
	return nil
}

// proxyHosts returns the hosts of the proxies that the proxy config names, without any credentials.
func proxyHosts(proxy *httpproxy.Config) (hosts []string) {
	for _, p := range []string{proxy.HTTPProxy, proxy.HTTPSProxy} {
		u := parseProxyURL(p)
		if u != nil && (len(hosts) == 0 || hosts[0] != u.Host) {
			hosts = append(hosts, u.Host)
		}
	}
	return hosts
}

// hostOf returns the host of a Host header, without its port or the brackets of an IPv6 address.
func hostOf(hostHeader string) string {
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
}

// checkProxiedHost refuses the host of a request sent through a proxy if it is a non-public IP address, localhost or
// a name under it, or anything other than a standard IP address or hostname, such as a decimal, octal or
// hexadecimal spelling of an IPv4 address.
func checkProxiedHost(host string) error {
	ip := net.ParseIP(host)
	if ip != nil {
		if isBlockedIP(ip) {
			return errors.New("egress to non-public address is blocked", "host", host, http.StatusForbidden)
		}
		return nil
	}
	name, err := idna.Lookup.ToASCII(strings.TrimSuffix(host, "."))
	name = strings.ToLower(name)
	if err != nil || !isStandardHostname(name) {
		return errors.New("egress to non-standard host is blocked", "host", host, http.StatusForbidden)
	}
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return errors.New("egress to non-public address is blocked", "host", host, http.StatusForbidden)
	}
	return nil
}

// isStandardHostname reports whether name is a lowercase DNS hostname: dot-separated labels of up to 63 letters,
// digits and hyphens that neither start nor end with a hyphen, at most 253 characters in all. Its last label must not
// be numeric, because a URL parser reads such a host as an IPv4 address.
func isStandardHostname(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return !isNumericLabel(labels[len(labels)-1])
}

// isNumericLabel reports whether label is a decimal or 0x-prefixed hexadecimal number, which makes the host it ends
// an IPv4 address to a URL parser.
func isNumericLabel(label string) bool {
	digits := "0123456789"
	if strings.HasPrefix(label, "0x") {
		label = label[2:]
		digits = "0123456789abcdef"
	} else if label == "" {
		return false
	}
	for _, r := range label {
		if !strings.ContainsRune(digits, r) {
			return false
		}
	}
	return true
}

// blockedPrefixes are the IP ranges to refuse that the net.IP predicates do not cover.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),        // This network
	netip.MustParsePrefix("100.64.0.0/10"),    // Shared address space (carrier-grade NAT)
	netip.MustParsePrefix("168.63.129.16/32"), // Azure's platform endpoint
	netip.MustParsePrefix("192.0.0.0/24"),     // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),    // Benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),      // Reserved, including the limited broadcast address
	netip.MustParsePrefix("fec0::/10"),        // Site-local (deprecated)
	netip.MustParsePrefix("64:ff9b:1::/48"),   // Local-use NAT64, whose IPv4 embedding the operator chooses
}

// Prefixes of IPv6 addresses that embed an IPv4 address.
var (
	nat64Prefix          = netip.MustParsePrefix("64:ff9b::/96")
	sixToFourPrefix      = netip.MustParsePrefix("2002::/16")
	ipv4CompatiblePrefix = netip.MustParsePrefix("::/96")
)

// isBlockedIP reports whether ip is a non-public destination the egress proxy must refuse to reach: loopback,
// link-local unicast (which includes the 169.254.169.254 cloud-metadata endpoint) and multicast, private and
// unique-local ranges, the unspecified address, multicast, and the reserved and shared ranges of blockedPrefixes. An
// IPv6 address that embeds an IPv4 address (NAT64, 6to4 or IPv4-compatible) is blocked if the IPv4 address is.
// IPv4-mapped IPv6 addresses are normalized, so e.g. ::ffff:127.0.0.1 is caught as loopback.
func isBlockedIP(ip net.IP) bool {
	if ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsPrivate() ||
		ip.IsUnspecified() {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	embedded, ok := embeddedIPv4(addr)
	if ok {
		return isBlockedIP(net.IP(embedded.AsSlice()))
	}
	return false
}

// embeddedIPv4 returns the IPv4 address that an IPv6 address carries, if any: in the last 32 bits under the NAT64
// prefix 64:ff9b::/96, in bits 16 to 47 under the 6to4 prefix 2002::/16, or in the last 32 bits of an
// IPv4-compatible address (::a.b.c.d).
func embeddedIPv4(addr netip.Addr) (netip.Addr, bool) {
	if !addr.Is6() {
		return netip.Addr{}, false
	}
	b := addr.As16()
	switch {
	case nat64Prefix.Contains(addr), ipv4CompatiblePrefix.Contains(addr):
		return netip.AddrFrom4([4]byte(b[12:16])), true
	case sixToFourPrefix.Contains(addr):
		return netip.AddrFrom4([4]byte(b[2:6])), true
	}
	return netip.Addr{}, false
}
