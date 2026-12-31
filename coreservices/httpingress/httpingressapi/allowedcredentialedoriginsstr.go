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
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/microbus-io/errors"
)

// AllowedCredentialedOriginsStr is the value of the AllowedCredentialedOrigins config: a comma-separated list of CORS
// origins, each an http or https scheme and a host, with an optional port, such as https://app.example.
type AllowedCredentialedOriginsStr string

// String returns the value as a plain string.
func (o AllowedCredentialedOriginsStr) String() string {
	return string(o)
}

// Origins returns the origins of the list, as they are written, leaving out empty entries. It does not validate them.
func (o AllowedCredentialedOriginsStr) Origins() []string {
	return splitOrigins(string(o))
}

// Validate returns an error if an entry is not an origin that a browser can send, such as one with a path or with a
// hostname that is not in ASCII. The wildcard origin * and the null origin are errors too. An empty list is valid.
func (o AllowedCredentialedOriginsStr) Validate() error {
	for _, origin := range o.Origins() {
		switch {
		case origin == "*":
			return errors.New("the wildcard origin cannot be credentialed; list it in AllowedUncredentialedOrigins instead")
		case strings.EqualFold(origin, "null"):
			return errors.New("the null origin cannot be credentialed, since any sandboxed page sends it")
		}
		err := checkOrigin(origin)
		if err != nil {
			return err // No trace
		}
	}
	return nil
}

// splitOrigins returns the entries of a comma-separated list, other than empty ones.
func splitOrigins(list string) (origins []string) {
	for origin := range strings.SplitSeq(list, ",") {
		origin = strings.TrimSpace(origin)
		if origin != "" {
			origins = append(origins, origin)
		}
	}
	return origins
}

// checkOrigin returns an error if the value is not an origin that a browser can send: an http or https scheme and a host,
// with an optional port. The hostname is in ASCII, as in https://xn--bcher-kva.example, and the port is written plainly.
func checkOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		strings.Contains(u.Host, "*") || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return errors.New("'%s' is not an origin such as https://app.example", origin)
	}
	for _, c := range u.Hostname() {
		if c > unicode.MaxASCII {
			return errors.New("the hostname of '%s' must be written as browsers do, such as xn--bcher-kva.example", origin)
		}
	}
	port := u.Port()
	if port != "" || strings.HasSuffix(u.Host, ":") {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return errors.New("the port of '%s' is not valid", origin)
		}
	}
	return nil
}
