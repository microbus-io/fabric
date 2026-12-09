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

// PortMappingsStr is the value of the removed PortMappings config, which must be empty.
type PortMappingsStr string

// String returns the value as a plain string.
func (m PortMappingsStr) String() string {
	return string(m)
}

// Validate returns an error if the value is not empty.
func (m PortMappingsStr) Validate() error {
	if strings.TrimSpace(string(m)) != "" {
		return errors.New("PortMappings has been removed; use AllowedInternalPorts (got '%s')", string(m))
	}
	return nil
}
