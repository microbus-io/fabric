/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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

package login

import (
	"encoding/json/v2"
	"slices"
)

// Actor is the user who is signed in, parsed from the claims of the actor of the request.
type Actor struct {
	Subject string   `json:"sub"`
	Roles   []string `json:"roles"`
}

// IsAdmin reports whether the actor has the admin role, "a".
func (a Actor) IsAdmin() bool {
	return a.HasRole("a")
}

// IsManager reports whether the actor has the manager role, "m".
func (a Actor) IsManager() bool {
	return a.HasRole("m")
}

// IsUser reports whether the actor has the user role, "u". An admin does not have it, unless it is given too.
func (a Actor) IsUser() bool {
	return a.HasRole("u")
}

// HasRole reports whether the actor has the role, such as "a", "m" or "u".
func (a Actor) HasRole(role string) bool {
	return slices.Contains(a.Roles, role)
}

// String returns the actor as JSON.
func (a Actor) String() string {
	b, _ := json.Marshal(a)
	return string(b)
}
