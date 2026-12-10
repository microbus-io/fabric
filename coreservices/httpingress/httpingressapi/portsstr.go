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

package httpingressapi

import (
	"slices"
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
)

// PortsStr is the value of the Ports config: a comma-separated list of ports, each optionally followed by a "tls"
// marker, e.g. "80, 443 tls, 8080".
type PortsStr string

// PortEntry is a port of the Ports config, and whether the config marks it "tls".
type PortEntry struct {
	Port    int
	TLS     bool
	Written []string // The port as each of its listings writes it, such as "08443"
}

// Entries parses the ports. Port 80 cannot be marked "tls", and no other marker is allowed. A port listed more than once
// is one entry, marked if any of its listings is.
func (p PortsStr) Entries() (entries []PortEntry, err error) {
	index := map[int]int{}
	for entry := range strings.SplitSeq(string(p), ",") {
		fields := strings.FieldsFunc(entry, isPortsSpace)
		if len(fields) == 0 {
			continue
		}
		port, convErr := strconv.Atoi(fields[0])
		if convErr != nil || port < 1 || port > 65535 {
			return nil, errors.New("invalid port '%s'", fields[0])
		}
		marked := false
		for _, marker := range fields[1:] {
			if !strings.EqualFold(marker, "tls") {
				return nil, errors.New("unknown marker '%s' of port '%s'", marker, fields[0])
			}
			marked = true
		}
		if port == 80 && marked {
			return nil, errors.New("port 80 cannot be TLS")
		}
		if i, ok := index[port]; ok {
			entries[i].TLS = entries[i].TLS || marked
			if !slices.Contains(entries[i].Written, fields[0]) {
				entries[i].Written = append(entries[i].Written, fields[0])
			}
			continue
		}
		index[port] = len(entries)
		entries = append(entries, PortEntry{Port: port, TLS: marked, Written: []string{fields[0]}})
	}
	return entries, nil
}

// String returns the value as a plain string.
func (p PortsStr) String() string {
	return string(p)
}

// Validate returns an error if the ports do not parse.
func (p PortsStr) Validate() error {
	_, err := p.Entries()
	return err // No trace
}

// isPortsSpace reports whether r separates the fields of a Ports entry.
func isPortsSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
}
