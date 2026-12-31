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

package openapiportalapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "openapi.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "OpenAPIPortal"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 172

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The OpenAPI portal serves an OpenAPI 3.1 document that covers every microservice on the bus, the document of each
microservice alone, and an HTML page to browse them. They list only the endpoints on the port of the request that the
claims of the caller allow.`

/*
Document returns an OpenAPI 3.1 document as JSON. Use it to find out which endpoints the application has, and how to call
them. Without the query argument hostname, the document covers all microservices on the bus, and may be up to 30 seconds
out of date. With ?hostname=<host>, it covers that microservice alone. A hostname that is not valid is a 400, and one
that no microservice has is a 404.

The document lists the functions, web handlers and workflows on the port of the request, 443 by default, that the claims
of the caller allow. It leaves out tasks and events. If one of the microservices on the bus fails to describe its
endpoints, the call for all of them returns an error, rather than a document without that microservice.
*/
var Document = define.Web{ // MARKER: Document
	Name: "Document",
	Host: Hostname, Method: "GET", Route: "//openapi.json:0",
}

/*
Explorer renders an HTML page on which a person can browse the endpoints of the application. Without the query argument
hostname, it lists the microservices, and may be up to 30 seconds out of date. With ?hostname=<host>, it shows the
endpoints of that microservice. A hostname that is not valid is a 400, and one that no microservice has is a 404.

The page covers the functions, web handlers and workflows on the request's port, 443 by default, that the caller can
access. The list omits microservices with no eligible endpoints. If a microservice returns an error while describing
its endpoints, the aggregate view returns an error.
*/
var Explorer = define.Web{ // MARKER: Explorer
	Name: "Explorer",
	Host: Hostname, Method: "GET", Route: "//openapi:0",
}
