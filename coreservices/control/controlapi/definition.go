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

package controlapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "control.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "Control"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 239

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Control declares the management endpoints that every microservice serves on port 888, so that there is a client to
call them with. The microservice itself does nothing, and cannot be included in an application.`

/*
OnNewSubs informs the other microservices that a microservice has new subscriptions. It is meant for the framework, which
fires and handles it by itself.
*/
var OnNewSubs = define.OutboundEvent{ // MARKER: OnNewSubs
	Name: "OnNewSubs",
	Host: Hostname, Method: "POST", Route: ":888/on-new-subs",
	In: OnNewSubsIn{}, Out: OnNewSubsOut{},
}

// OnNewSubsIn are the input arguments of OnNewSubs.
type OnNewSubsIn struct { // MARKER: OnNewSubs
}

// OnNewSubsOut are the output arguments of OnNewSubs.
type OnNewSubsOut struct { // MARKER: OnNewSubs
}

/*
Ping responds with a pong, which is always 0. Multicast it to the hostname "all" to find the microservices that are up:
the frame of each response tells which replica it is from.
*/
var Ping = define.Function{ // MARKER: Ping
	Name: "Ping",
	Host: Hostname, Method: "ANY", Route: ":888/ping",
	LoadBalancing: define.None,
	In:            PingIn{}, Out: PingOut{},
}

// PingIn are the input arguments of Ping.
type PingIn struct { // MARKER: Ping
}

// PingOut are the output arguments of Ping.
type PingOut struct { // MARKER: Ping
	Pong int `json:"pong"`
}

/*
ConfigRefresh has the microservice fetch its config values from the configurator, and apply those that changed. It fails
if the configurator does not answer, or if a value is not valid or cannot be applied. To refresh all microservices, call
Refresh of the configurator instead.
*/
var ConfigRefresh = define.Function{ // MARKER: ConfigRefresh
	Name: "ConfigRefresh",
	Host: Hostname, Method: "ANY", Route: ":888/config-refresh",
	LoadBalancing: define.None,
	In:            ConfigRefreshIn{}, Out: ConfigRefreshOut{},
}

// ConfigRefreshIn are the input arguments of ConfigRefresh.
type ConfigRefreshIn struct { // MARKER: ConfigRefresh
}

// ConfigRefreshOut are the output arguments of ConfigRefresh.
type ConfigRefreshOut struct { // MARKER: ConfigRefresh
}

/*
Trace has the microservice export the spans that it still holds of the trace with the given ID, and those of it that end
soon after. It has an effect only in the PROD deployment, where a trace is otherwise exported only on certain errors.
*/
var Trace = define.Function{ // MARKER: Trace
	Name: "Trace",
	Host: Hostname, Method: "ANY", Route: ":888/trace",
	LoadBalancing: define.None,
	In:            TraceIn{}, Out: TraceOut{},
}

// TraceIn are the input arguments of Trace.
type TraceIn struct { // MARKER: Trace
	ID string `json:"id,omitzero" jsonschema_description:"The ID of the trace, in 32 hexadecimal digits"`
}

// TraceOut are the output arguments of Trace.
type TraceOut struct { // MARKER: Trace
}

/*
OpenAPI returns the OpenAPI 3.1 document of the microservice. It describes the functions, web handlers, tasks and
workflows that the caller's claims allow it to call, on all ports other than the private port 127. Leave out those on
internal ports before showing the document to external clients.
*/
var OpenAPI = define.Function{ // MARKER: OpenAPI
	Name: "OpenAPI",
	Host: Hostname, Method: "GET", Route: ":888/openapi.json",
	In: OpenAPIIn{}, Out: OpenAPIOut{},
}

// OpenAPIIn are the input arguments of OpenAPI.
type OpenAPIIn struct { // MARKER: OpenAPI
}

// OpenAPIOut are the output arguments of OpenAPI.
type OpenAPIOut struct { // MARKER: OpenAPI
	HTTPResponseBody *Document `json:"-"`
	HTTPStatusCode   int       `json:"-"`
}

/*
Metrics returns the Prometheus metrics collected by the microservice. It responds with a 501 unless the microservice runs
with the environment variable MICROBUS_PROMETHEUS_EXPORTER set to 1.
*/
var Metrics = define.Web{ // MARKER: Metrics
	Name: "Metrics",
	Host: Hostname, Method: "ANY", Route: ":888/metrics",
	LoadBalancing: define.None,
}
