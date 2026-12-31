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

// Package openapi renders an OpenAPI 3.1 document of the endpoints of a microservice. [Render] converts a [Service], which
// describes the microservice and each [Endpoint] of it, into a [Document].
//
// Every microservice already serves its own document on port 888, so you need this package only to read such a document,
// or to render one yourself.
package openapi

// Service describes a microservice and its endpoints, for [Render] to convert into an OpenAPI document.
type Service struct {
	ServiceName string // The hostname of the microservice
	Description string
	Version     int
	Endpoints   []*Endpoint

	// RemoteURI is the public URL of a resource of the microservice, such as
	// https://example.com/my.service.example/openapi.json. If it includes the hostname of the microservice in its path, the
	// URL of the server in the document is the part before the hostname. Otherwise, or if RemoteURI is empty, the URL of the
	// server is "/", which is relative to the URL that the document is fetched from.
	RemoteURI string
}
