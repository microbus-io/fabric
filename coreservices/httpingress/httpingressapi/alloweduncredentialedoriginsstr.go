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

// AllowedUncredentialedOriginsStr is the value of the AllowedUncredentialedOrigins config: a comma-separated list of
// CORS origins, each an http or https scheme and a host, with an optional port, such as https://app.example, or * for
// any origin.
type AllowedUncredentialedOriginsStr string

// String returns the value as a plain string.
func (o AllowedUncredentialedOriginsStr) String() string {
	return string(o)
}

// Origins returns the origins of the list, as they are written, leaving out empty entries. An entry of * stands for any
// origin. It does not validate them.
func (o AllowedUncredentialedOriginsStr) Origins() []string {
	return splitOrigins(string(o))
}

// Validate returns an error if an entry is neither the wildcard origin * nor an origin that a browser can send, such as
// one with a path or with a hostname that is not in ASCII. An empty list is valid.
func (o AllowedUncredentialedOriginsStr) Validate() error {
	for _, origin := range o.Origins() {
		if origin == "*" {
			continue
		}
		err := checkOrigin(origin)
		if err != nil {
			return err // No trace
		}
	}
	return nil
}
