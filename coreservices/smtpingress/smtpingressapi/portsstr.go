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

package smtpingressapi

import (
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
)

// PortsStr is the value of the Ports config: a comma-separated list of ports, each optionally followed by " tls", such as
// "25, 587 tls".
type PortsStr string

// PortEntry is a port of the Ports config, and whether the config marks it "tls", which offers STARTTLS on it.
type PortEntry struct {
	Port int
	TLS  bool
}

// Entries returns the ports, in the order that they are listed. A port must be a number from 1 to 65535, written plainly,
// such as 587 but not 0587, optionally followed by " tls" in any case, and listed once, or else Entries returns an error.
// Empty entries are skipped.
func (p PortsStr) Entries() (entries []PortEntry, err error) {
	listed := map[int]bool{}
	for entry := range strings.SplitSeq(string(p), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		tls := false
		if len(entry) > 4 && strings.EqualFold(entry[len(entry)-4:], " tls") {
			tls = true
			entry = strings.TrimSpace(entry[:len(entry)-4])
		}
		port, convErr := strconv.Atoi(entry)
		if convErr != nil || port < 1 || port > 65535 || strconv.Itoa(port) != entry {
			return nil, errors.New("invalid port '%s'", entry)
		}
		if listed[port] {
			return nil, errors.New("port '%d' is listed more than once", port)
		}
		listed[port] = true
		entries = append(entries, PortEntry{Port: port, TLS: tls})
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
