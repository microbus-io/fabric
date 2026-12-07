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
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
)

// hostPolicy is the parsed AllowedHosts config.
type hostPolicy struct {
	anyHost  bool            // Any hostname is allowed
	names    map[string]bool // Hostnames allowed by name
	suffixes []string        // The suffix .example.com of each *.example.com entry
}

// allows reports whether the hostname is allowed.
func (p *hostPolicy) allows(hostname string) bool {
	if p.anyHost || p.names[hostname] {
		return true
	}
	for _, suffix := range p.suffixes {
		if strings.HasSuffix(hostname, suffix) {
			return true
		}
	}
	return false
}

// parseAllowedHosts parses the AllowedHosts config, and returns the entries it skipped because they name no
// hostname. A scheme, port or path in an entry is ignored. A value with no entries allows localhost and *.localhost in
// the LOCAL deployment, any hostname in TESTING, and no hostname in LAB and PROD, where the value is required.
func parseAllowedHosts(value string, deployment string) (policy *hostPolicy, skipped []string) {
	entries := allowedHostsEntries(value)
	if len(entries) == 0 {
		switch deployment {
		case connector.LOCAL:
			entries = []string{"localhost", "*.localhost"}
		case connector.TESTING:
			entries = []string{"*"}
		}
	}
	policy = &hostPolicy{
		names: map[string]bool{},
	}
	for _, entry := range entries {
		hostname := entryHostname(entry)
		switch {
		case hostname == "*":
			policy.anyHost = true
		case isIPAddress(hostname):
			// IP addresses are always allowed
		case strings.HasPrefix(hostname, "*.") && validHostname(hostname[2:]):
			policy.suffixes = append(policy.suffixes, hostname[1:])
		case validHostname(hostname):
			policy.names[hostname] = true
		default:
			skipped = append(skipped, entry)
		}
	}
	return policy, skipped
}

// allowedHostsEntries splits the AllowedHosts config into its entries, separated by commas or whitespace.
func allowedHostsEntries(value string) (entries []string) {
	return splitList(value)
}

// splitList splits a config value into its entries, separated by commas or whitespace, as a list pasted one entry per
// line is.
func splitList(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
}

// requireAllowedHosts returns an error when the deployment is LAB or PROD and the AllowedHosts config has no usable
// entry: it is empty, or every entry names no hostname.
func requireAllowedHosts(value string, deployment string) error {
	if deployment != connector.LAB && deployment != connector.PROD {
		return nil
	}
	_, skipped := parseAllowedHosts(value, deployment)
	if len(allowedHostsEntries(value)) > len(skipped) {
		return nil
	}
	return errors.New(
		"AllowedHosts must list the hostnames the ingress serves, or * for any, in the %s deployment",
		deployment,
	)
}

// entryHostname returns the hostname of an AllowedHosts entry, in lowercase, without a scheme, port or path. An entry
// with user info, such as user:pass@app.example, is returned as is, so that it is skipped.
func entryHostname(entry string) string {
	scheme, afterScheme, found := strings.Cut(entry, "://")
	if found && isScheme(scheme) {
		entry = afterScheme
	}
	if i := strings.IndexAny(entry, "/?#"); i >= 0 {
		entry = entry[:i]
	}
	if strings.Contains(entry, "@") {
		return entry
	}
	bracketed := strings.HasPrefix(entry, "[")
	original := entry
	h, _, err := net.SplitHostPort(entry)
	if err == nil {
		entry = h
	}
	entry = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]"))
	if bracketed {
		addr, err := netip.ParseAddr(entry)
		if err != nil || !addr.Is6() {
			// Brackets enclose an IPv6 address only, so [*] or [app.example] is skipped rather than read as * or a name
			return original
		}
	}
	if entry != "*." {
		// A trailing dot that would turn *. into * is kept, so the entry is skipped
		entry = strings.TrimSuffix(entry, ".")
	}
	return entry
}

// isScheme reports whether the text is a URL scheme: a letter followed by letters, digits, +, - or dots.
func isScheme(text string) bool {
	if text == "" {
		return false
	}
	for i, c := range text {
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && (c < '0' || c > '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// validHostname reports whether the lowercase name is a hostname: dot-separated labels of letters, digits, hyphens
// and underscores, with an optional trailing dot.
func validHostname(name string) bool {
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}

// isIPAddress reports whether the hostname is an IP address, with or without the brackets of an IPv6 address.
func isIPAddress(hostname string) bool {
	_, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(hostname, "["), "]"))
	return err == nil
}

// bareHostname returns the hostname of a host as a request addresses it, in lowercase, without its port, the
// brackets of an IPv6 address or a trailing dot.
func bareHostname(host string) string {
	h, _, err := net.SplitHostPort(host)
	if err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// validHost reports whether the Host of a request is well formed: a name or IP address, with no empty label but for a
// trailing dot, brackets around an IPv6 address only, no escape of an ASCII character but in an IPv6 zone, and an
// optional port from 1 to 65535 written without a sign or leading zeros. An empty Host is well formed.
func validHost(host string) bool {
	return host == "" || isPlainHost(host) || isWellFormedHost(host)
}

// isPlainHost reports whether the host is a name or IPv4 address of letters, digits, dots, hyphens and underscores,
// with no empty label but for a trailing dot, and an optional port from 1 to 65535 written without leading zeros. It
// accepts only hosts that isWellFormedHost accepts, and allocates nothing.
func isPlainHost(host string) bool {
	name, port, hasPort := strings.Cut(host, ":")
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '.' {
			if i == 0 || name[i-1] == '.' {
				return false // Empty label
			}
			continue
		}
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	if !hasPort {
		return true
	}
	if port == "" || len(port) > 5 || port[0] == '0' {
		return false
	}
	n := 0
	for i := 0; i < len(port); i++ {
		c := port[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n <= 65535
}

// isWellFormedHost reports whether the non-empty host is well formed, as validHost describes.
func isWellFormedHost(host string) bool {
	// The URL parser checks the escapes
	_, err := url.Parse("http://" + host + "/")
	if err != nil {
		return false
	}
	hostname, port, err := net.SplitHostPort(host)
	if err != nil {
		// No port, unless the host is malformed
		hostname, _, err = net.SplitHostPort(host + ":1")
		if err != nil {
			return false
		}
		port = ""
	}
	if hostname == "" {
		return false
	}
	if strings.HasPrefix(host, "[") {
		addr, err := netip.ParseAddr(hostname)
		if err != nil || !addr.Is6() {
			return false
		}
	} else {
		labels := strings.TrimSuffix(hostname, ".")
		emptyLabel := labels == "" ||
			strings.HasPrefix(labels, ".") ||
			strings.HasSuffix(labels, ".") ||
			strings.Contains(labels, "..")
		if emptyLabel {
			return false
		}
	}
	if port == "" {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

// hostAllowed reports whether the ingress serves the host a request addresses. An IP address is always served, and so
// is a request with no Host, which no browser sends.
func (svc *Service) hostAllowed(host string) bool {
	hostname := bareHostname(host)
	if hostname == "" || isIPAddress(hostname) {
		return true
	}
	policy := svc.allowedHosts.Load()
	return policy != nil && policy.allows(hostname)
}
