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

package betaapi

import (
	"github.com/microbus-io/fabric/define"
)

// Hostname is the default hostname of the microservice.
const Hostname = "beta.fixture"

// Name is the decorative PascalCase name of the microservice.
const Name = "Beta"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 1

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Beta is a fixture of the tests of the bundle package.`

// Save saves.
var Save = define.Function{ // MARKER: Save
	Name: "Save",
	Host: Hostname, Method: "POST", Route: ":444/save",
	In: SaveIn{}, Out: SaveOut{},
}

// SaveIn are the input arguments of Save.
type SaveIn struct { // MARKER: Save
	ID string `json:"id,omitzero"`
}

// SaveOut are the output arguments of Save.
type SaveOut struct { // MARKER: Save
}
