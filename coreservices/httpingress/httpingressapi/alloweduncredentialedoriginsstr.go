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
)

// AllowedUncredentialedOriginsStr is the value of the AllowedUncredentialedOrigins config: a comma-separated list of
// CORS origins, each an http or https scheme and a host, with an optional port, such as https://app.example, or * for
// any origin.
type AllowedUncredentialedOriginsStr string

// String returns the value as a plain string.
func (o AllowedUncredentialedOriginsStr) String() string {
	return string(o)
}

// Validate returns an error if an entry is neither an origin nor the wildcard origin.
func (o AllowedUncredentialedOriginsStr) Validate() error {
	for origin := range strings.SplitSeq(string(o), ",") {
		origin = strings.TrimSpace(origin)
		if origin == "" || origin == "*" {
			continue
		}
		err := checkOrigin(origin)
		if err != nil {
			return err // No trace
		}
	}
	return nil
}
