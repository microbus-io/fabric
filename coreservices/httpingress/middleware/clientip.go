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
	"net/netip"
	"strings"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/trc"
	"go.opentelemetry.io/otel/trace"
)

/*
ClientIP returns a middleware that resolves the IP address of the client of the request and records it in the
request's Microbus-Client-Ip header, where microservices read it with [frame.Frame.ClientIP], and as the client address
of the request's trace span. It leaves r.RemoteAddr alone. Place it after [InternalHeaders], which removes a
Microbus-Client-Ip header that the client sent.

The client is the peer of the connection, unless the peer is one of the proxies trustedProxies returns. Then it is
the first address in X-Forwarded-For, read from the right, that is not one of them. When no such address can be
found, because every address is a trusted proxy, an entry is not an IP address, or there is no X-Forwarded-For, the
client is unknown and nothing is recorded. Each trusted proxy must append the address it observed to
X-Forwarded-For.
*/
func ClientIP(trustedProxies func() []netip.Prefix) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			client := resolveClientIP(r, trustedProxies())
			if client.IsValid() {
				ip := client.String()
				frame.Of(r).SetClientIP(ip)
				trc.NewSpan(trace.SpanFromContext(r.Context())).SetClientIP(ip)
			}
			return next(w, r) // No trace
		}
	}
}

// resolveClientIP returns the IP address of the client of the request, or an invalid address if it is unknown.
func resolveClientIP(r *http.Request, trustedProxies []netip.Prefix) netip.Addr {
	peer, ok := parsePeer(r.RemoteAddr)
	if !ok {
		return netip.Addr{}
	}
	if !isTrusted(peer, trustedProxies) {
		return peer
	}
	entries := forwardedForEntries(r.Header)
	for i := len(entries) - 1; i >= 0; i-- {
		addr, ok := parseIP(entries[i])
		if !ok {
			return netip.Addr{}
		}
		if !isTrusted(addr, trustedProxies) {
			return addr
		}
	}
	return netip.Addr{}
}

// isTrusted reports whether the address is in any of the prefixes.
func isTrusted(addr netip.Addr, trustedProxies []netip.Prefix) bool {
	for _, p := range trustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// parsePeer parses the address of the connection's peer, as Go writes it in r.RemoteAddr, such as 192.0.2.1:52345 or
// [2001:db8::1]:52345. The zone of a link-local IPv6 address is dropped. An IPv4 address mapped to IPv6 is returned as
// IPv4.
func parsePeer(remoteAddr string) (addr netip.Addr, ok bool) {
	addrPort, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return parseIP(remoteAddr)
	}
	return addrPort.Addr().WithZone("").Unmap(), true
}

// parseIP parses an IP address in X-Forwarded-For, with an optional port, such as 192.0.2.1, 192.0.2.1:80,
// 2001:db8::1, [2001:db8::1] or [2001:db8::1]:80. Brackets must be paired and enclose an IPv6 address, a port must be a
// number from 0 to 65535, and an IPv6 zone fails the parse. An IPv4 address mapped to IPv6 is returned as IPv4.
func parseIP(s string) (addr netip.Addr, ok bool) {
	addrPort, err := netip.ParseAddrPort(s)
	switch {
	case err == nil:
		addr = addrPort.Addr()
	case strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]"):
		addr, err = netip.ParseAddr(s[1 : len(s)-1])
		if err != nil || !addr.Is6() {
			return netip.Addr{}, false
		}
	default:
		addr, err = netip.ParseAddr(s)
		if err != nil {
			return netip.Addr{}, false
		}
	}
	if addr.Zone() != "" {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// forwardedForEntries collects the comma-separated entries across all values of X-Forwarded-For, in order. An empty
// entry between commas is kept, so the walk treats it as malformed. A value that is blank as a whole adds nothing.
func forwardedForEntries(h http.Header) []string {
	var entries []string
	for _, v := range h.Values("X-Forwarded-For") {
		if strings.TrimSpace(v) == "" {
			continue
		}
		for entry := range strings.SplitSeq(v, ",") {
			entries = append(entries, strings.TrimSpace(entry))
		}
	}
	return entries
}
