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

// AllowedOriginsStr is the value of the deprecated AllowedOrigins config, which must be empty.
type AllowedOriginsStr string

// String returns the value as a plain string.
func (o AllowedOriginsStr) String() string {
	return string(o)
}

// Validate returns an error if the value is not empty.
func (o AllowedOriginsStr) Validate() error {
	if strings.TrimSpace(string(o)) != "" {
		return errors.New(
			"AllowedOrigins has been split into AllowedCredentialedOrigins and AllowedUncredentialedOrigins (got '%s')",
			string(o),
		)
	}
	return nil
}
