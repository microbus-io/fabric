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
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
)

// AllowedInternalPortsStr is the value of the AllowedInternalPorts config: comma-separated ports and inclusive ranges
// "N-M", e.g. "1234, 10000-11000", each port in [1024,65535].
type AllowedInternalPortsStr string

// Ports returns the set of the ports that the entries name. A port that is not in [1024,65535], or a range whose end is
// before its start, is an error. The set of an empty list is empty.
func (p AllowedInternalPortsStr) Ports() (ports map[int]bool, err error) {
	ports = map[int]bool{}
	for entry := range strings.SplitSeq(string(p), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		start, end, isRange := strings.Cut(entry, "-")
		startPort, err := strconv.Atoi(strings.TrimSpace(start))
		if err != nil {
			return nil, errors.New("invalid port '%s' in AllowedInternalPorts", entry)
		}
		endPort := startPort
		if isRange {
			endPort, err = strconv.Atoi(strings.TrimSpace(end))
			if err != nil {
				return nil, errors.New("invalid port range '%s' in AllowedInternalPorts", entry)
			}
			if endPort < startPort {
				return nil, errors.New("inverted port range '%s' in AllowedInternalPorts", entry)
			}
		}
		if startPort < 1024 || endPort > 65535 {
			return nil, errors.New("port '%s' out of range [1024,65535] in AllowedInternalPorts", entry)
		}
		for port := startPort; port <= endPort; port++ {
			ports[port] = true
		}
	}
	return ports, nil
}

// String returns the value as a plain string.
func (p AllowedInternalPortsStr) String() string {
	return string(p)
}

// Validate returns an error if an entry is not a port or a range of ports in [1024,65535]. An empty list is valid.
func (p AllowedInternalPortsStr) Validate() error {
	_, err := p.Ports()
	return err // No trace
}
