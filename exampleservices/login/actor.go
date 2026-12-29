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

// Actor represents the authenticated user.
// It is parsed from the claims associated with the request.
type Actor struct {
	Subject string   `json:"sub"`
	Roles   []string `json:"roles"`
}

// IsAdmin indicates if the actor can claim the admin role.
func (a Actor) IsAdmin() bool {
	return a.HasRole("a")
}

// IsManager indicates if the actor can claim the manager role.
func (a Actor) IsManager() bool {
	return a.HasRole("m")
}

// IsUser indicates if the actor can claim the user role.
func (a Actor) IsUser() bool {
	return a.HasRole("u")
}

// HasRole checks if the actor can claim the indicated role.
func (a Actor) HasRole(role string) bool {
	return slices.Contains(a.Roles, role)
}

// String prints the actor as JSON.
func (a Actor) String() string {
	b, _ := json.Marshal(a)
	return string(b)
}
