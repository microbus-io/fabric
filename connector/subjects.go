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
	"net/url"
	"strings"

	"github.com/microbus-io/fabric/internal/utils"
)

const (
	idPrefix        = "id-"
	localityPrefix  = "loc-"
	extensionPrefix = "ext-"
)

// maxSubjectLength caps the length of a request's NATS subject. NATS recommends keeping subjects
// short (well under 256 characters); the cap is generous to accommodate long hostname+path
// combinations while still bounding attacker-lengthened URLs before they reach the bus.
const maxSubjectLength = 1024

// subjectHexDigits supplies the lowercase hex alphabet used for percent-encoded
// bytes in NATS subject segments. Lowercase blends with the lowercase hostname
// segments and the rest of the subject; url.PathUnescape accepts both cases on
// the decode path so this is a producer-side aesthetic choice, not a contract
// constraint.
const subjectHexDigits = "0123456789abcdef"

/*
escapeHostname encodes a hostname for placement in a single NATS subject segment.

Encoding rules:
  - '.' becomes '_' (keeps typical microservice identities like "payments.core"
    readable).
  - '_' and the URL-special characters that the route validator allows (e.g. '$',
    '!', '~') are percent-encoded as %xx with lowercase hex digits.
  - The canonical alphanumerics + '-' pass through unchanged.

Different lowercase hostnames have different encodings.
*/
func escapeHostname(hostname string) string {
	if !needsHostnameEscape(hostname) {
		return hostname
	}
	var sb strings.Builder
	sb.Grow(len(hostname) + 8)
	appendHostnameEscaped(&sb, hostname)
	return sb.String()
}

// unescapeHostname is the inverse of escapeHostname. It first reverses the
// '_' to '.' substitution, then percent-decodes any %xx sequences. Returns the
// input as-is on a malformed escape - the framework only consumes its own
// output, so failure indicates a non-framework subject.
func unescapeHostname(escaped string) string {
	if strings.IndexByte(escaped, '_') < 0 && strings.IndexByte(escaped, '%') < 0 {
		return escaped
	}
	s := strings.ReplaceAll(escaped, "_", ".")
	decoded, err := url.PathUnescape(s)
	if err != nil {
		return s
	}
	return decoded
}

// subjectDestSegment returns the destination hostname segment of a NATS subject as encoded, without decoding it.
// A malformed subject produces an empty string.
func subjectDestSegment(subject string) string {
	s := subject
	for range 4 {
		i := strings.IndexByte(s, '.')
		if i < 0 {
			return ""
		}
		s = s[i+1:]
	}
	if i := strings.IndexByte(s, '.'); i >= 0 {
		return s[:i]
	}
	return s
}

// splitSubject parses a NATS subject into its first six segments. srcHostname
// and hostname are returned percent-decoded; the other strings are sub-slices
// of subject. A malformed subject (fewer than six segments) produces zero
// values for the missing fields.
func splitSubject(subject string) (plane, trust, port, srcHostname, hostname, idOrLocality string) {
	s := subject
	var i int
	if i = strings.IndexByte(s, '.'); i < 0 {
		return
	}
	plane, s = s[:i], s[i+1:]
	if i = strings.IndexByte(s, '.'); i < 0 {
		return
	}
	trust, s = s[:i], s[i+1:]
	if i = strings.IndexByte(s, '.'); i < 0 {
		return
	}
	port, s = s[:i], s[i+1:]
	if i = strings.IndexByte(s, '.'); i < 0 {
		return
	}
	srcHostname, s = unescapeHostname(s[:i]), s[i+1:]
	if i = strings.IndexByte(s, '.'); i < 0 {
		return
	}
	hostname, s = unescapeHostname(s[:i]), s[i+1:]
	if i = strings.IndexByte(s, '.'); i < 0 {
		idOrLocality = s
	} else {
		idOrLocality = s[:i]
	}
	return
}

// routingHost returns the hostname that a request is routed on, and its slot. The hostname may be preceded by
// segments with the reserved prefixes, in any order: ext- segments carry data for the handler and are dropped, and
// id- and loc- segments form the slot, an id- segment taking precedence over a loc- one. The first segment without a
// reserved prefix starts the hostname.
func routingHost(hostname string) (host, idOrLocality string) {
	for {
		i := strings.IndexByte(hostname, '.')
		if i <= 0 {
			return hostname, idOrLocality
		}
		segment := hostname[:i]
		switch {
		case hasPrefixFold(segment, extensionPrefix):
		case hasPrefixFold(segment, idPrefix):
			if !strings.HasPrefix(idOrLocality, idPrefix) {
				idOrLocality = strings.ToLower(segment)
			}
		case hasPrefixFold(segment, localityPrefix):
			if idOrLocality == "" {
				idOrLocality = strings.ToLower(segment)
			}
		default:
			return hostname, idOrLocality
		}
		hostname = hostname[i+1:]
	}
}

// hasPrefixFold reports whether s begins with prefix, ignoring ASCII case.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// urlHostname returns the hostname of a URL, without its port.
func urlHostname(rawURL string) string {
	_, rest, _ := strings.Cut(rawURL, "://")
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		rest = rest[i+1:]
	}
	hostname, _, _ := strings.Cut(rest, ":")
	return hostname
}

// escapeLocality wraps a hyphen-form locality prefix (e.g. "us-west") in its
// slot form (e.g. "loc-us-west"). Returns an empty string for an empty input.
func escapeLocality(locality string) string {
	if locality == "" {
		return ""
	}
	return localityPrefix + strings.ToLower(locality)
}

// subjectOfResponseSub is the subject a microservice subscribes to in order to
// receive responses to its outgoing requests. Source is wildcarded.
func subjectOfResponseSub(plane string, hostname string, id string) string {
	flatHost := escapeHostname(strings.ToLower(hostname))
	lowID := strings.ToLower(id)
	var sb strings.Builder
	sb.Grow(len(plane) + len(flatHost) + len(lowID) + 12)
	sb.WriteString(plane)
	sb.WriteString(".reply._.*.")
	sb.WriteString(flatHost)
	sb.WriteRune('.')
	sb.WriteString(lowID)
	return sb.String()
}

// subjectOfResponse is the subject a microservice publishes a response to.
// Argument order mirrors the on-wire segment order.
func subjectOfResponse(plane, srcHostname, hostname, id string) string {
	flatSrc := escapeHostname(strings.ToLower(srcHostname))
	flatHost := escapeHostname(strings.ToLower(hostname))
	lowID := strings.ToLower(id)
	var sb strings.Builder
	sb.Grow(len(plane) + len(flatSrc) + len(flatHost) + len(lowID) + 12)
	sb.WriteString(plane)
	sb.WriteString(".reply._.")
	sb.WriteString(flatSrc)
	sb.WriteRune('.')
	sb.WriteString(flatHost)
	sb.WriteRune('.')
	sb.WriteString(lowID)
	return sb.String()
}

/*
SubjectOfRequestSub returns the NATS subject that a microservice subscribes to in order to receive the requests to a
given route, from any microservice. Port 0, method "ANY", hostname "*" and the path arguments become wildcards. It is
meant for tools that work with NATS subjects, such as to verify permissions.

The idOrLocality is empty for the requests to the hostname itself. Otherwise, it is the ID of a replica, or a locality
prefixed by loc-, such as loc-us-west.
*/
func SubjectOfRequestSub(plane, port, hostname, idOrLocality, method, path string) string {
	return subjectOf(true, plane, port, "", hostname, idOrLocality, method, path)
}

/*
SubjectOfRequest returns the NATS subject that a microservice publishes an outgoing request to. It is meant for tools
that work with NATS subjects, such as to verify permissions. The arguments are in the order of the segments of the
subject.

The idOrLocality is empty for a request to the hostname itself. Otherwise, it is the ID of a replica, or a locality
prefixed by loc-, such as loc-us-west.
*/
func SubjectOfRequest(plane, port, srcHostname, hostname, idOrLocality, method, path string) string {
	return subjectOf(false, plane, port, srcHostname, hostname, idOrLocality, method, path)
}

// subjectOf composes the NATS subject of subscriptions and requests. Argument
// order mirrors the on-wire segment order. The wildcards flag selects between
// the subscription and publish forms (subscriptions wildcard source, port 0,
// and method ANY).
func subjectOf(wildcards bool, plane, port, srcHostname, hostname, idOrLocality, method, path string) string {
	var sb strings.Builder
	sb.Grow(len(plane) + len(port) + len(srcHostname) + len(hostname) + len(idOrLocality) + len(method) + len(path) + 24)
	sb.WriteString(plane)
	sb.WriteRune('.')
	sb.WriteString(utils.TrustOfPort(port))
	sb.WriteRune('.')
	if wildcards && port == "0" {
		sb.WriteRune('*') // Any port
	} else {
		sb.WriteString(port)
	}
	sb.WriteRune('.')
	if wildcards {
		sb.WriteRune('*') // Any source
	} else if srcHostname != "" {
		appendHostnameEscaped(&sb, strings.ToLower(srcHostname))
	} else {
		sb.WriteRune('_')
	}
	sb.WriteRune('.')
	if wildcards && hostname == "*" {
		sb.WriteRune('*') // Any host, of a subscription on every host
	} else {
		appendHostnameEscaped(&sb, strings.ToLower(hostname))
	}
	sb.WriteRune('.')
	if idOrLocality == "" {
		sb.WriteRune('_')
	} else {
		sb.WriteString(strings.ToLower(idOrLocality))
	}
	sb.WriteRune('.')
	method = strings.ToUpper(method)
	if wildcards && method == "ANY" {
		sb.WriteRune('*') // Any method
	} else {
		sb.WriteString(method)
	}
	sb.WriteRune('.')
	path = strings.TrimPrefix(path, "/")
	if path == "" {
		// Exactly the root path, which could come with or without a slash
		sb.WriteRune('_')
		return sb.String()
	}
	parts := strings.Split(path, "/")
	for i := range parts {
		if i > 0 {
			sb.WriteRune('.')
		}
		if wildcards && strings.HasPrefix(parts[i], "{") && strings.HasSuffix(parts[i], "}") {
			if i == len(parts)-1 && strings.HasSuffix(parts[i], "...}") {
				// Greedy
				sb.WriteRune('>')
			} else {
				sb.WriteRune('*')
			}
			continue
		}
		if wildcards && parts[i] == "*" {
			sb.WriteRune('*')
			continue
		}
		if parts[i] == "" {
			sb.WriteRune('_')
		} else {
			escapePathPart(&sb, parts[i])
		}
	}
	return sb.String()
}

// escapePathPart percent-encodes a single path segment for inclusion in a NATS
// subject. Every byte outside [A-Za-z0-9-] becomes %xx with lowercase hex
// digits, including '.', '_', and any URL-special character. Path segments are
// case-sensitive: uppercase letters pass through unchanged.
//
// Empty segments and wildcards (`{name}`, `{name...}`, bare `*`) are handled
// by the caller, not here.
func escapePathPart(b *strings.Builder, part string) {
	for i := 0; i < len(part); i++ {
		c := part[i]
		switch {
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(subjectHexDigits[c>>4])
			b.WriteByte(subjectHexDigits[c&0xF])
		}
	}
}

// needsHostnameEscape reports whether the hostname requires escaping for use
// as a NATS subject segment (i.e., contains any byte outside [A-Za-z0-9-]).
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

// appendHostnameEscaped writes the hostname-encoded form of s to b.
func appendHostnameEscaped(b *strings.Builder, s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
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
			b.WriteByte(subjectHexDigits[c>>4])
			b.WriteByte(subjectHexDigits[c&0xF])
		}
	}
}

// subjectMatches reports whether the segments of a subject match those of a subscription subject, in which a `*`
// segment matches any one segment and a trailing `>` matches one or more.
func subjectMatches(pattern []string, subject []string) bool {
	for i, p := range pattern {
		if p == ">" {
			return len(subject) > i
		}
		if i >= len(subject) || (p != "*" && p != subject[i]) {
			return false
		}
	}
	return len(pattern) == len(subject)
}

// subjectsOverlap reports whether some subject matches both subscription subjects, given by their segments.
func subjectsOverlap(a []string, b []string) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] == ">" || b[i] == ">" {
			return true
		}
		if a[i] != b[i] && a[i] != "*" && b[i] != "*" {
			return false
		}
	}
	return len(a) == len(b)
}
