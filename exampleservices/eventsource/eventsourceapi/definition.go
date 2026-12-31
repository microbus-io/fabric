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

package eventsourceapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "eventsource.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "EventSource"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 273

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `EventSource is an example of a microservice that fires events. It fires one before and one after a user registers, for other microservices to react to.`

// OnAllowRegister is fired before a user is registered, so that any event sink can block the registration.
var OnAllowRegister = define.OutboundEvent{ // MARKER: OnAllowRegister
	Name: "OnAllowRegister",
	Host: Hostname, Method: "POST", Route: ":417/on-allow-register",
	In: OnAllowRegisterIn{}, Out: OnAllowRegisterOut{},
}

// OnAllowRegisterIn are the input arguments of OnAllowRegister.
type OnAllowRegisterIn struct { // MARKER: OnAllowRegister
	Email string `json:"email,omitzero" jsonschema_description:"Email is the address of the user to register"`
}

// OnAllowRegisterOut are the output arguments of OnAllowRegister.
type OnAllowRegisterOut struct { // MARKER: OnAllowRegister
	Allow bool `json:"allow" jsonschema_description:"Allow is false to block the registration"`
}

// OnRegistered is fired after a user is registered. The registration does not wait for the event sinks to handle it.
var OnRegistered = define.OutboundEvent{ // MARKER: OnRegistered
	Name: "OnRegistered",
	Host: Hostname, Method: "POST", Route: ":417/on-registered",
	In: OnRegisteredIn{}, Out: OnRegisteredOut{},
}

// OnRegisteredIn are the input arguments of OnRegistered.
type OnRegisteredIn struct { // MARKER: OnRegistered
	Email string `json:"email,omitzero" jsonschema_description:"Email is the address of the registered user"`
}

// OnRegisteredOut are the output arguments of OnRegistered.
type OnRegisteredOut struct { // MARKER: OnRegistered
}

// Register registers a new user by email, unless an event sink blocks the registration.
var Register = define.Function{ // MARKER: Register
	Name: "Register",
	Host: Hostname, Method: "ANY", Route: ":443/register",
	In: RegisterIn{}, Out: RegisterOut{},
}

// RegisterIn are the input arguments of Register.
type RegisterIn struct { // MARKER: Register
	Email string `json:"email,omitzero" jsonschema_description:"Email is the address of the user to register"`
}

// RegisterOut are the output arguments of Register.
type RegisterOut struct { // MARKER: Register
	Allowed bool `json:"allowed" jsonschema_description:"Allowed is false if an event sink blocked the registration"`
}
