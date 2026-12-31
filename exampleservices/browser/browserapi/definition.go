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

package browserapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "browser.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Browser"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 137

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The Browser microservice shows the source code of web pages, which it fetches through the HTTP egress proxy.`

// Browse shows an address bar and, if the query argument url is set, the source code of the page at that URL. A URL without
// a scheme, such as example.com, is fetched over https.
var Browse = define.Web{ // MARKER: Browse
	Name: "Browse",
	Host: Hostname, Method: "ANY", Route: "/browse",
}
