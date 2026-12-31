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

package httpx

import (
	"regexp"
	"strings"

	"github.com/microbus-io/errors"
)

var (
	hostnameValidator = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)*$`)
)

/*
ValidateHostname checks that the hostname is one that a microservice can have, and returns an error if it is not:
  - It has 1 to 252 characters.
  - It consists of segments of lowercase letters, digits and hyphens, separated by single dots.
  - It does not start with "id-", "loc-" or "ext-", which are reserved.
  - It is not "all" and does not end in ".all", which are reserved.
  - It is not "null", which YAML reads as a null when it is a key of a config file.

ValidateHostname does not trim the hostname nor change it to lowercase: a hostname that needs either is an error.
*/
func ValidateHostname(hostname string) error {
	if hostname == "" {
		return errors.New("invalid hostname '%s'", hostname)
	}
	if len(hostname) >= 253 {
		return errors.New("invalid hostname '%s'", hostname)
	}
	if !hostnameValidator.MatchString(hostname) {
		return errors.New("invalid hostname '%s'", hostname)
	}
	if strings.HasPrefix(hostname, "id-") || strings.HasPrefix(hostname, "loc-") || strings.HasPrefix(hostname, "ext-") {
		return errors.New("invalid hostname '%s' (reserved prefix)", hostname)
	}
	if hostname == "all" || strings.HasSuffix(hostname, ".all") || hostname == "null" {
		return errors.New("invalid hostname '%s' (reserved)", hostname)
	}
	return nil
}
