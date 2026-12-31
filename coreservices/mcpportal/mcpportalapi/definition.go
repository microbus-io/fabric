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
const Description = `The MCP portal exposes the functions of the application as tools to LLM clients via the Model Context Protocol (MCP).
Clients connect to it at /mcp of the HTTP ingress. It requires the OpenAPI portal, openapi.core, in the application.`

/*
MCP is the endpoint to which clients of the Model Context Protocol connect, such as LLM applications, at /mcp of the HTTP
ingress. It lists the functions of the application as tools, and calls them. A client sees, and can call, only the
functions on the port of its request, 443 by default, whose required claims its token meets. A client without a token
gets the functions that require no claims. A function whose request body is not an object, such as a list, is not a tool.

A client posts one JSON-RPC 2.0 message in each request, and gets one back. The methods are server/discover, tools/list
and tools/call, and for older clients initialize and ping. The endpoint serves clients of revision 2026-07-28 of the
protocol, whose requests each name their protocol version, and of 2025-11-25 and 2025-06-18, which start with
initialize. A message without an id is a notification, which is acknowledged with a 202 and no body, and has no effect.

A failed tool invocation returns a result with isError set and the status code and message in text. In LAB and PROD,
errors outside the 4xx range use the standard status text. An HTTP method other than POST returns 405, and a rejected
bearer token, such as an expired one, returns 401.
*/
var MCP = define.Web{ // MARKER: MCP
	Name: "MCP",
	Host: Hostname, Method: "ANY", Route: "//mcp:0",
}
