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

package alphaapi

import (
	"github.com/microbus-io/fabric/define"
)

// Hostname is the default hostname of the microservice.
const Hostname = "alpha.fixture"

// Name is the decorative PascalCase name of the microservice.
const Name = "Alpha"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 1

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Alpha is a fixture of the tests of the bundle package.`

// Load loads.
var Load = define.Function{ // MARKER: Load
	Name: "Load",
	Host: Hostname, Method: "GET", Route: ":444/load",
	In: LoadIn{}, Out: LoadOut{},
}

// LoadIn are the input arguments of Load.
type LoadIn struct { // MARKER: Load
	ID string `json:"id,omitzero"`
}

// LoadOut are the output arguments of Load.
type LoadOut struct { // MARKER: Load
	Value string `json:"value,omitzero"`
}

// Mint mints a token.
var Mint = define.Function{ // MARKER: Mint
	Name: "Mint",
	Host: Hostname, Method: "ANY", Route: ":666/mint",
	In: MintIn{}, Out: MintOut{},
}

// MintIn are the input arguments of Mint.
type MintIn struct { // MARKER: Mint
	Claims map[string]any `json:"claims,omitzero"`
}

// MintOut are the output arguments of Mint.
type MintOut struct { // MARKER: Mint
	Token string `json:"token,omitzero"`
}

// OnTick fires.
var OnTick = define.OutboundEvent{ // MARKER: OnTick
	Name: "OnTick",
	Host: Hostname, Method: "POST", Route: ":417/on-tick",
	In: OnTickIn{}, Out: OnTickOut{},
}

// OnTickIn are the input arguments of OnTick.
type OnTickIn struct { // MARKER: OnTick
	N int `json:"n,omitzero"`
}

// OnTickOut are the output arguments of OnTick.
type OnTickOut struct { // MARKER: OnTick
}
