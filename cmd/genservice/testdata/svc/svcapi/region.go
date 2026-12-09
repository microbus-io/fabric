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

package svcapi

import (
	"errors"
	"strings"
)

// RegionCode is a named string type whose Validate method checks the value of the Region config.
type RegionCode string

// Validate returns an error if the region is not a lowercase code.
func (r RegionCode) Validate() error {
	if r == "" || strings.ToLower(string(r)) != string(r) {
		return errors.New("region must be a lowercase code")
	}
	return nil
}
