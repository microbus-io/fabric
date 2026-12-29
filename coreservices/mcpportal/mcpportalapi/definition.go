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

package mcpportalapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "mcp.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "MCPPortal"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 18

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The MCP portal exposes the functions on the bus as tools to LLM clients via the Model Context Protocol.
Clients send JSON-RPC 2.0 envelopes to a single wire endpoint (POST //mcp:0); the microservice
dispatches on the JSON-RPC method to handlers for server/discover, tools/list, and tools/call.`

/*
MCP is the JSON-RPC 2.0 wire endpoint for Model Context Protocol clients. It reads one envelope and
dispatches on the JSON-RPC method to internal handlers for server/discover, tools/list, and tools/call,
writing one envelope back. It serves clients of revision 2026-07-28, whose requests each name their
protocol version, and of 2025-11-25 and 2025-06-18, which start with initialize. An envelope without an id is a
notification, which is not dispatched and is acknowledged with a 202 and no body. A method other than
POST is answered with a 405, and a bearer token that was not accepted, such as one that expired, with a 401.
*/
var MCP = define.Web{ // MARKER: MCP
	Name: "MCP",
	Host: Hostname, Method: "ANY", Route: "//mcp:0",
}
