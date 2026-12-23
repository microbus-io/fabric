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

package httpingressapi

import (
	"time"

	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "http.ingress.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "HTTPIngress"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 431

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The HTTP ingress microservice relays incoming HTTP requests to the NATS bus.`

/*
TimeBudget specifies the timeout for handling a request, after it has been read.
*/
var TimeBudget = define.Config{ // MARKER: TimeBudget
	Name:       "TimeBudget",
	Value:      time.Duration(0),
	Default:    "20s",
	Validation: "dur [1s,15m]",
}

/*
Ports is a comma-separated list of HTTP ports on which to listen for requests, each a plain number listed once. A port
followed by " tls", e.g. "80, 443 tls, 8080", terminates TLS using the certificates in the working directory, and does
not start without one; a port without it is plain HTTP. Port 80 is always plaintext.
*/
var Ports = define.Config{ // MARKER: Ports
	Name:     "Ports",
	Value:    PortsStr(""),
	Default:  "8080",
	Callback: true,
}

/*
RequestMemoryLimit is the memory capacity used to forward requests, in megabytes. The bodies of the requests in flight may
together take a quarter of it, since forwarding a body takes up to four times its size. A request that does not fit is
refused with a 413. The default of 0 stands for a quarter of the memory that the process may use: its GOMEMLIMIT, if set,
or on Linux the limit of its container or the memory of the machine. Where that is not known, it is 4096.
*/
var RequestMemoryLimit = define.Config{ // MARKER: RequestMemoryLimit
	Name:       "RequestMemoryLimit",
	Value:      int(0),
	Default:    "0",
	Validation: "int [0,]",
}

/*
AllowedOrigins is DEPRECATED. It has been split into AllowedCredentialedOrigins and
AllowedUncredentialedOrigins so that an origin's access to credentials is always explicit.
Setting this config to any non-empty value causes the microservice to refuse to start,
rather than silently ignore an operator's intended posture.

Deprecated: Use AllowedCredentialedOrigins or AllowedUncredentialedOrigins instead
*/
var AllowedOrigins = define.Config{ // MARKER: AllowedOrigins
	Name:  "AllowedOrigins",
	Value: AllowedOriginsStr(""),
}

/*
AllowedCredentialedOrigins is a comma-separated list of CORS origins trusted to make credentialed requests, each an
http or https scheme and a host with an optional port, such as https://app.example.
A listed origin is reflected in Access-Control-Allow-Origin along with Access-Control-Allow-Credentials: true,
permitting the browser to send and read authenticated (cookie-bearing) requests cross-origin.
The wildcard origin and the null origin are rejected: combining any-origin, or the origin that any sandboxed page
sends, with credentials is the classic CORS vulnerability, and this config exists to make it inexpressible.
When both origin lists are empty (the default), no origin is refused, and browsers permit only same-origin reads.
When either list is set, an origin that neither names is refused, except a page's own.
*/
var AllowedCredentialedOrigins = define.Config{ // MARKER: AllowedCredentialedOrigins
	Name:     "AllowedCredentialedOrigins",
	Value:    AllowedCredentialedOriginsStr(""),
	Callback: true,
}

/*
AllowedUncredentialedOrigins is a comma-separated list of CORS origins allowed to make uncredentialed
requests, each an http or https scheme and a host with an optional port, such as https://app.example, or * to allow
all origins. The browser blocks credentials for these origins, which is the correct semantics for a public API, and the
ingress ignores the Authorization cookie that a browser still attaches to a form that they post. An origin listed in
AllowedCredentialedOrigins takes precedence, and so does a page's own.
When both origin lists are empty (the default), no origin is refused, and browsers permit only same-origin reads.
When either list is set, an origin that neither names is refused, except a page's own.
*/
var AllowedUncredentialedOrigins = define.Config{ // MARKER: AllowedUncredentialedOrigins
	Name:     "AllowedUncredentialedOrigins",
	Value:    AllowedUncredentialedOriginsStr(""),
	Callback: true,
}

/*
AllowedHosts is a list of the hostnames the ingress serves, separated by commas or whitespace, such as
app.example.com or *.example.com, or * for any hostname. A request addressed to another hostname is refused with 421.
A request addressed to an IP address, or with no Host, is always allowed. It is required in the LAB and PROD
deployments, where the ingress refuses to start without a usable entry, and an empty value applied while running
serves no hostname, only IP addresses. When empty, the ingress serves only localhost and *.localhost in LOCAL, and
any hostname in TESTING. A scheme, port or path in an entry is ignored, and an entry that names no hostname is
skipped with a warning.
*/
var AllowedHosts = define.Config{ // MARKER: AllowedHosts
	Name:     "AllowedHosts",
	Value:    string(""),
	Callback: true,
}

/*
TrustedProxies is a list of the IP addresses and CIDR ranges of the reverse proxies (CDN, load balancer) in front of
the ingress, separated by commas or whitespace, such as 203.0.113.7 or 10.0.0.0/24. It is used only to attribute a
request to its client IP. A request from a listed proxy is attributed to the first address in its X-Forwarded-For,
read from the right, that is not listed, or to no client when none can be verified. Any other request is attributed
to the address that connected to the ingress. Each listed proxy must append the address it observed to
X-Forwarded-For. An entry that is neither an IP address nor a CIDR range, or that names an IPv6 zone, is skipped with
a warning.
*/
var TrustedProxies = define.Config{ // MARKER: TrustedProxies
	Name:     "TrustedProxies",
	Value:    string(""),
	Callback: true,
}

/*
PortMappings is REMOVED. The x:y->z port-rewrite model has been replaced by AllowedInternalPorts
(internal-port allowlist, no rewrite). Setting this config to any non-empty value causes the
microservice to refuse to start, rather than silently ignore an operator's intended posture.
*/
var PortMappings = define.Config{ // MARKER: PortMappings
	Name:  "PortMappings",
	Value: PortMappingsStr(""),
}

/*
AllowedInternalPorts is the operator-tunable allowlist of internal destination ports the
ingress is willing to forward to, in addition to the implicitly-allowed :443. Entries are
comma-separated and may be a single port or an inclusive range "N-M", e.g. "1234, 10000-11000".
All entries must satisfy 1024 <= port <= 65535; the microservice refuses to start otherwise.
Ports :666 and :888 are hard-blocked in every deployment mode and cannot be allowlisted. In LOCAL
deployment the firewall does not consult this config, though its value is still validated, and every port except :666
and :888 is reachable.
*/
var AllowedInternalPorts = define.Config{ // MARKER: AllowedInternalPorts
	Name:     "AllowedInternalPorts",
	Value:    AllowedInternalPortsStr(""),
	Callback: true,
}

/*
ReadTimeout specifies the timeout for fully reading a request.
*/
var ReadTimeout = define.Config{ // MARKER: ReadTimeout
	Name:       "ReadTimeout",
	Value:      time.Duration(0),
	Default:    "5m",
	Validation: "dur [1s,]",
	Callback:   true,
}

/*
WriteTimeout specifies the timeout for fully writing the response to a request. It runs from before the body of the
request is read, so it should be at least the ReadTimeout plus the longest time budget of any route.
*/
var WriteTimeout = define.Config{ // MARKER: WriteTimeout
	Name:       "WriteTimeout",
	Value:      time.Duration(0),
	Default:    "5m20s",
	Validation: "dur [1s,]",
	Callback:   true,
}

/*
ReadHeaderTimeout specifies the timeout for fully reading the header of a request.
*/
var ReadHeaderTimeout = define.Config{ // MARKER: ReadHeaderTimeout
	Name:       "ReadHeaderTimeout",
	Value:      time.Duration(0),
	Default:    "20s",
	Validation: "dur [1s,]",
	Callback:   true,
}

/*
BlockedPaths is a newline-separated list of paths or extensions to block with a 404.
Paths should not include any arguments and are matched exactly, or as a prefix when they end with /*, such as
/.git/*. An entry of just /* blocks everything.
Extensions are specified with "*.ext" and are matched against the extension of the path only.
The default stops common probes for vulnerabilities early. This is not access control: an endpoint whose path is blocked can
still be reached in other ways, such as a function that is a tool of the MCP portal. Use required claims to protect one.
*/
var BlockedPaths = define.Config{ // MARKER: BlockedPaths
	Name:  "BlockedPaths",
	Value: string(""),
	Default: `/.git/*
/_ignition/*
/actuator/*
/api/sonicos/*
/autodiscover/*
/catalog-portal/*
/cf_scripts/*
/cgi-bin/*
/containers/json
/dns-query
/ecp/*
/geoserver/*
/logon/LogonPoint/*
/manager/html
/mifs/*
/owa/*
/remote/login
/remote/logincheck
/solr/*
/vpn/index.html
/wsman
*.asp
*.aspx
*.cfm
*.cgi
*.dll
*.env
*.esp
*.exe
*.jhtml
*.jsa
*.jsp
*.mwsl
*.php
*.shtml`,
	Callback: true,
}

/*
WebSocketsEnabled enables WebSocket upgrades on the HTTP listeners. Turning it off drains the open connections.
*/
var WebSocketsEnabled = define.Config{ // MARKER: WebSocketsEnabled
	Name:       "WebSocketsEnabled",
	Value:      bool(false),
	Default:    "false",
	Validation: "bool",
	Callback:   true,
}

/*
WebSocketMaxLifetime is the longest a WebSocket connection stays open, from 1 second to 24 hours, and at least a minute
outside the LOCAL and TESTING deployments. At its end, the ingress asks the client to reconnect, and closes the connection
once the calls pending on it complete. Each connection's lifetime is shortened by up to a tenth at random, so connections
opened together do not reconnect together. Clients that reconnect now and then spread over the replicas of the ingress.
*/
var WebSocketMaxLifetime = define.Config{ // MARKER: WebSocketMaxLifetime
	Name:       "WebSocketMaxLifetime",
	Value:      time.Duration(0),
	Default:    "1h",
	Validation: "dur [1s,24h]",
}

/*
RelayToSocket relays a request to the WebSocket connection that the ext- segment of its host names, and returns the
client's reply.
Rather than call it directly, fire the events that the remote clients serve, defined on port :435, with their generated
multicast trigger, given a router of this package, AllSockets or AnySocket, which find the connections by their labels.

An error that the client replies with is returned as an error, with its status and no fault code.
A call that the client does not answer fails with one of these fault codes:
- websocket_gone, a 410: the connection is closed, or closing, and the request did not reach the client. The host does
not come back, so find the client's new connection, or another client.
- severed, a 410: the connection closed after the request was sent and before the reply. The client may have done the work.
- time_budget, a 408: the client did not reply in time.
A request with more than 32KB of headers fails with a 431.
If the replica of the ingress that holds the connection is gone, the call fails with the ack_timeout of any request that
no microservice takes, which means the same as websocket_gone. An endpoint that returns it should return a 410 with the
fault code websocket_gone instead, since the framework turns an ack_timeout that is returned into a 502.
*/
var RelayToSocket = define.Web{ // MARKER: RelayToSocket
	Name: "RelayToSocket",
	Host: Hostname, Method: "ANY", Route: ":435/{path...}", Manual: true,
}

/*
FindSockets finds the connections of this replica whose labels match the selector. A connection that is draining is found for
the few seconds that it takes calls while its client reconnects. Call it with the multicast client to search every
replica.
*/
var FindSockets = define.Function{ // MARKER: FindSockets
	Name: "FindSockets",
	Host: Hostname, Method: "POST", Route: ":444/find-sockets", LoadBalancing: define.None, Manual: true,
	In: FindSocketsIn{}, Out: FindSocketsOut{},
}

type FindSocketsIn struct { // MARKER: FindSockets
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
}

type FindSocketsOut struct { // MARKER: FindSockets
	Sockets []Socket `json:"sockets,omitzero" jsonschema_description:"Matching sockets"`
}

/*
AddSocketLabels adds labels to the connections of every replica whose labels match the selector. The ingress sets the labels
clientKey and sub itself, so they cannot be added. Call it with the multicast client to wait for every replica.
*/
var AddSocketLabels = define.Function{ // MARKER: AddSocketLabels
	Name: "AddSocketLabels",
	Host: Hostname, Method: "POST", Route: ":444/add-socket-labels", LoadBalancing: define.None, Manual: true,
	In: AddSocketLabelsIn{}, Out: AddSocketLabelsOut{},
}

type AddSocketLabelsIn struct { // MARKER: AddSocketLabels
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
	Labels   SocketLabels   `json:"labels,omitzero" jsonschema_description:"Labels to add"`
}

type AddSocketLabelsOut struct { // MARKER: AddSocketLabels
}

/*
RemoveSocketLabels removes labels from the connections of every replica whose labels match the selector. The ingress sets the
labels clientKey and sub itself, so they cannot be removed. Call it with the multicast client to wait for every replica.
*/
var RemoveSocketLabels = define.Function{ // MARKER: RemoveSocketLabels
	Name: "RemoveSocketLabels",
	Host: Hostname, Method: "POST", Route: ":444/remove-socket-labels", LoadBalancing: define.None, Manual: true,
	In: RemoveSocketLabelsIn{}, Out: RemoveSocketLabelsOut{},
}

type RemoveSocketLabelsIn struct { // MARKER: RemoveSocketLabels
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
	Labels   SocketLabels   `json:"labels,omitzero" jsonschema_description:"Labels to remove"`
}

type RemoveSocketLabelsOut struct { // MARKER: RemoveSocketLabels
}

/*
CloseSockets closes the connections of every replica whose labels match the selector, and tells their clients not to
reconnect. Call it with the multicast client to wait for every replica.
*/
var CloseSockets = define.Function{ // MARKER: CloseSockets
	Name: "CloseSockets",
	Host: Hostname, Method: "POST", Route: ":444/close-sockets", LoadBalancing: define.None, Manual: true,
	In: CloseSocketsIn{}, Out: CloseSocketsOut{},
}

type CloseSocketsIn struct { // MARKER: CloseSockets
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
}

type CloseSocketsOut struct { // MARKER: CloseSockets
}
