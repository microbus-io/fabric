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

package schema

import "strings"

// hexDigits is the lowercase hex alphabet used for percent-encoded bytes.
// Mirrors connector.subjectHexDigits.
const hexDigits = "0123456789abcdef"

// RoutingHost returns the hostname that the connector routes a request on: in lowercase, and without the leading segments
// that start with the reserved prefixes id-, loc- and ext-. Give it to [FlattenHostname] for the hostname of an ACL subject.
// It must match connector.routingHost and the lowercasing of connector.subjectOf. The id- or loc- slot that
// connector.routingHost also returns is left out, since ACL subjects have a wildcard for it.
func RoutingHost(hostname string) string {
	for {
		i := strings.IndexByte(hostname, '.')
		if i <= 0 {
			break
		}
		segment := strings.ToLower(hostname[:i])
		reserved := strings.HasPrefix(segment, "id-") ||
			strings.HasPrefix(segment, "loc-") ||
			strings.HasPrefix(segment, "ext-")
		if !reserved {
			break
		}
		hostname = hostname[i+1:]
	}
	return strings.ToLower(hostname)
}

// FlattenHostname encodes a hostname as a single segment of a NATS subject. A dot becomes an underscore, and any other
// byte that is not a letter, a digit or a hyphen, an underscore included, becomes %XX in lowercase hex. The case of the
// letters is kept, so change the hostname to lowercase first, as [RoutingHost] does. The output must be identical to that of
// connector.escapeHostname, so that the ACL subjects match those that the connector publishes to.
func FlattenHostname(hostname string) string {
	if !needsHostnameEscape(hostname) {
		return hostname
	}
	var b strings.Builder
	b.Grow(len(hostname) + 8)
	for i := 0; i < len(hostname); i++ {
		c := hostname[i]
		switch {
		case c == '.':
			b.WriteByte('_')
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0xF])
		}
	}
	return b.String()
}

// EncodePathSegment encodes a literal segment of a URL path as a segment of a NATS subject. Any byte that is not a letter, a
// digit or a hyphen becomes %XX in lowercase hex. The output must be identical to that of connector.escapePathPart. The
// caller handles path arguments, which are wildcards in the subject, and the empty segment, which is returned as it is.
func EncodePathSegment(segment string) string {
	if !needsPathEscape(segment) {
		return segment
	}
	var b strings.Builder
	b.Grow(len(segment) + 8)
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		switch {
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0xF])
		}
	}
	return b.String()
}

// ReverseHostname reverses the order of the segments of a hostname: www.example.com becomes com.example.www.
func ReverseHostname(hostname string) string {
	if !strings.ContainsRune(hostname, '.') {
		return hostname
	}
	parts := strings.Split(hostname, ".")
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, ".")
}

func needsHostnameEscape(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return true
	}
	return false
}

func needsPathEscape(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return true
	}
	return false
}
