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
	"net/netip"
	"strings"
)

// parseTrustedProxies parses the TrustedProxies config, its entries separated by commas or whitespace, into prefixes,
// an IP address becoming a single-address prefix. It returns the entries it skipped because they are neither an IP
// address nor a CIDR range, or name an IPv6 zone, which matching by address alone would ignore.
func parseTrustedProxies(value string) (prefixes []netip.Prefix, skipped []string) {
	for _, entry := range splitList(value) {
		if strings.Contains(entry, "/") {
			prefix, err := netip.ParsePrefix(entry)
			if err != nil || prefix.Addr().Zone() != "" {
				skipped = append(skipped, entry)
				continue
			}
			if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
				// An IPv4 range written in IPv6, as client addresses are compared in their IPv4 form
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]"))
		if err != nil || addr.Zone() != "" {
			skipped = append(skipped, entry)
			continue
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, skipped
}
