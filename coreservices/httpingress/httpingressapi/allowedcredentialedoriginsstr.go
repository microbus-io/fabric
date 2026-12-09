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
	"strings"

	"github.com/microbus-io/errors"
)

// AllowedCredentialedOriginsStr is the value of the AllowedCredentialedOrigins config: a comma-separated list of CORS
// origins, none of them the wildcard origin.
type AllowedCredentialedOriginsStr string

// String returns the value as a plain string.
func (o AllowedCredentialedOriginsStr) String() string {
	return string(o)
}

// Validate returns an error if an origin is the wildcard origin.
func (o AllowedCredentialedOriginsStr) Validate() error {
	for origin := range strings.SplitSeq(string(o), ",") {
		if strings.TrimSpace(origin) == "*" {
			return errors.New("the wildcard origin cannot be credentialed; list it in AllowedUncredentialedOrigins instead")
		}
	}
	return nil
}
