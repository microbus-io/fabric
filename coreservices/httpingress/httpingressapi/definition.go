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
const Version = 460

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
WebSocketsEnabled lets clients open WebSockets to the HTTP listeners. Each takes an allocation, which only a microservice that calls
AllocateSocket gives. Turning it off drains the open connections.
*/
var WebSocketsEnabled = define.Config{ // MARKER: WebSocketsEnabled
	Name:       "WebSocketsEnabled",
	Value:      bool(true),
	Default:    "true",
	Validation: "bool",
	Callback:   true,
}

/*
WebSocketMaxLifetime is the longest a WebSocket connection stays open, from 1 second to 24 hours, and at least a minute
outside the LOCAL and TESTING deployments. At its end, the ingress asks the client to reconnect. It closes the connection
once the client has and the calls pending on it complete, or after a minute if the client has not. Each connection's lifetime is shortened by up to a tenth at random, so connections
opened together do not reconnect together. Clients that reconnect now and then spread over the replicas of the ingress.
*/
var WebSocketMaxLifetime = define.Config{ // MARKER: WebSocketMaxLifetime
	Name:       "WebSocketMaxLifetime",
	Value:      time.Duration(0),
	Default:    "1h",
	Validation: "dur [1s,24h]",
}

/*
ClientJS serves the JavaScript client with which a page connects to the ingress over a WebSocket, and serves the functions that
microservices call. It is an ES module, which a page imports from /sockets/client.js. It is not found while WebSocketsEnabled is
off.
*/
var ClientJS = define.Web{ // MARKER: ClientJS
	Name: "ClientJS",
	Host: Hostname, Method: "GET", Route: "//sockets/client.js",
}

/*
AllocateSocket allocates a WebSocket connection to a client that acts as a microservice at the hostname, and returns the allocation,
with which the client opens it at /sockets/connect?alloc=. The allocation opens the connection once, and within 30 seconds, for
whoever has it, so return it to the client only. The connection has two labels, which the ingress sets itself: hostname, and
clientKey, which is one of its own if the client passes none. The hostname is where the events that are for the client go, such as that
of the microservice that defines them. If the call has an actor, the connection is labeled for that one only, by the claim sub.
*/
var AllocateSocket = define.Function{ // MARKER: AllocateSocket
	Name: "AllocateSocket",
	Host: Hostname, Method: "POST", Route: ":444/allocate-socket",
	In: AllocateSocketIn{}, Out: AllocateSocketOut{},
}

type AllocateSocketIn struct { // MARKER: AllocateSocket
	Hostname  string `json:"hostname,omitzero" jsonschema_description:"Hostname of the events that the client gets"`
	ClientKey string `json:"clientKey,omitzero" jsonschema_description:"Random key of 16 to 64 letters and digits that the client made up, or empty for a client of its own"`
}

type AllocateSocketOut struct { // MARKER: AllocateSocket
	Allocation string `json:"allocation,omitzero" jsonschema_description:"Secret with which the client opens the connection, once"`
}

/*
ClaimSocket takes the allocation of a WebSocket connection from the replica that holds it, and returns the labels of the
connection, and the sub of the actor to whom it was allocated, if any. The replica to which a client connects calls it.

It is for the replicas of the ingress alone, and fails with a 403 for any other caller.
*/
var ClaimSocket = define.Function{ // MARKER: ClaimSocket
	Name: "ClaimSocket",
	Host: Hostname, Method: "POST", Route: ":444/claim-socket", Manual: true,
	In: ClaimSocketIn{}, Out: ClaimSocketOut{},
}

type ClaimSocketIn struct { // MARKER: ClaimSocket
	Allocation string `json:"allocation,omitzero" jsonschema_description:"Allocation of the connection, as AllocateSocket returned it"`
}

type ClaimSocketOut struct { // MARKER: ClaimSocket
	Labels SocketLabels `json:"labels,omitzero" jsonschema_description:"Labels of the connection: hostname and clientKey"`
	Sub    string       `json:"sub,omitzero" jsonschema_description:"Subject of the actor to whom the connection was allocated"`
}

/*
HandOverSocketLabels has the WebSocket connection at the address give the labels that the application gave it to the connection at the
successor address, which its client is opening in its place. It returns once that one has them. From then on, it gets changes of them
too. The owner is the labels hostname and clientKey of the successor, and sub the subject of its actor. The call fails with a 403 if they
are not those of the connection. The replica to which a client connects calls it. The connection goes on as before, until its client gives it up.

It is for the replicas of the ingress alone, and fails with a 403 for any other caller.
*/
var HandOverSocketLabels = define.Function{ // MARKER: HandOverSocketLabels
	Name: "HandOverSocketLabels",
	Host: Hostname, Method: "POST", Route: ":444/hand-over-socket-labels", Manual: true,
	In: HandOverSocketLabelsIn{}, Out: HandOverSocketLabelsOut{},
}

type HandOverSocketLabelsIn struct { // MARKER: HandOverSocketLabels
	Address   string       `json:"address,omitzero" jsonschema_description:"Address of the connection"`
	Successor string       `json:"successor,omitzero" jsonschema_description:"Address of the connection that takes its place"`
	Owner     SocketLabels `json:"owner,omitzero" jsonschema_description:"Labels hostname and clientKey of the successor"`
	Sub       string       `json:"sub,omitzero" jsonschema_description:"Subject of the actor to whom the successor was allocated"`
}

type HandOverSocketLabelsOut struct { // MARKER: HandOverSocketLabels
}

/*
InheritSocketLabels gives the WebSocket connection at the address, which is yet to open, the labels of the one that it is to replace.
They take the place of those that it has other than hostname and clientKey. The replica that holds the other one calls it.

It is for the replicas of the ingress alone, and fails with a 403 for any other caller.
*/
var InheritSocketLabels = define.Function{ // MARKER: InheritSocketLabels
	Name: "InheritSocketLabels",
	Host: Hostname, Method: "POST", Route: ":444/inherit-socket-labels", Manual: true,
	In: InheritSocketLabelsIn{}, Out: InheritSocketLabelsOut{},
}

type InheritSocketLabelsIn struct { // MARKER: InheritSocketLabels
	Address string       `json:"address,omitzero" jsonschema_description:"Address of the connection"`
	Labels  SocketLabels `json:"labels,omitzero" jsonschema_description:"Labels that the application gave to the other connection"`
}

type InheritSocketLabelsOut struct { // MARKER: InheritSocketLabels
}

/*
RelabelSockets changes labels of the WebSocket connections whose labels match the selector, of those of this replica that have the
labels of a connection to the replica that calls. The change is add, set or remove. A replica that gets such a change calls it at those
that hold the connections which are taking the place of its own, since the change may have reached them before these had their labels.

It is for the replicas of the ingress alone, and fails with a 403 for any other caller.
*/
var RelabelSockets = define.Function{ // MARKER: RelabelSockets
	Name: "RelabelSockets",
	Host: Hostname, Method: "POST", Route: ":444/relabel-sockets", Manual: true,
	In: RelabelSocketsIn{}, Out: RelabelSocketsOut{},
}

type RelabelSocketsIn struct { // MARKER: RelabelSockets
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
	Change   string         `json:"change,omitzero" jsonschema_description:"How to change the labels: add, set or remove" dv8:"notzero,oneof add|set|remove"`
	Labels   SocketLabels   `json:"labels,omitzero" jsonschema_description:"Labels to change"`
}

type RelabelSocketsOut struct { // MARKER: RelabelSockets
}

/*
LabelSocket sets labels of the WebSocket connection at the address, in place of the values that it has for them, such as when
a page joins a room. A label that is given an empty list is removed. The other labels stay. The ingress tells a client the address of its connection when it opens, and the
client passes it to the function of the application that labels it. Any replica takes the call, and has the one that holds the
connection label it.

The connection of a user who is signed in is labeled only for that user, whom the claim sub tells: a call with another actor, or
with none, fails with a 403. So does one with another hostname than that which the client acts as, so that an application labels
the clients of another one only if it means to. The ingress sets the labels hostname and clientKey itself, so they cannot be set. If the client
is replacing the connection, the call labels the new one too. If the connection is closed, or was replaced a while ago, the call
fails with a 410 and the fault code socket_gone.
*/
var LabelSocket = define.Function{ // MARKER: LabelSocket
	Name: "LabelSocket",
	Host: Hostname, Method: "POST", Route: ":444/label-socket", Manual: true,
	In: LabelSocketIn{}, Out: LabelSocketOut{},
}

type LabelSocketIn struct { // MARKER: LabelSocket
	Hostname string       `json:"hostname,omitzero" jsonschema_description:"Hostname that the client acts as, as given to AllocateSocket"`
	Address  string       `json:"address,omitzero" jsonschema_description:"Address of the connection, as the ingress told its client"`
	Labels   SocketLabels `json:"labels,omitzero" jsonschema_description:"Labels to set, of which one without values is removed"`
}

type LabelSocketOut struct { // MARKER: LabelSocket
}

/*
RelayToSocket relays the requests to port :435 of every host to remote clients, over their WebSocket connections, and
returns their replies.
An event that a microservice defines on port :435 and fires with the option Select goes to every client whose labels match. That
is how to reach clients by who they are, rather than to call this endpoint. An event without the option is refused with a 400.
A request to the Address of a Socket, which ForHost sets, goes to that connection alone.

An error that the client replies with is returned as an error, with its status and no fault code.
A call to a connection that the client does not answer fails with one of these:
- socket_gone, a 410: the connection is closed, or closing, and the request did not reach the client. The address does
not come back, so find the client's new connection, or another client.
- severed, a 410: the connection closed after the request was sent and before the reply. The client may have done the work.
- a 504: the client did not reply in time.
A request with more than 32KB of headers fails with a 431.
If the replica of the ingress that holds the connection is gone, the call fails with the fault code undelivered of any
request that no microservice takes. As with any, an ack that is lost can hide that the request reached the client.
*/
var RelayToSocket = define.Web{ // MARKER: RelayToSocket
	Name: "RelayToSocket",
	Host: Hostname, Method: "ANY", Route: "//*:435/{path...}", LoadBalancing: define.None, Manual: true,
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
hostname and clientKey itself, so they cannot be added. Call it with the multicast client to wait for every replica.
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
SetSocketLabels sets labels of the connections of every replica whose labels match the selector, in place of the values that
they have for these labels, such as to move a page from one room to another. A label that is given an empty list is removed. Their
other labels stay. The ingress sets the
labels hostname and clientKey itself, so they cannot be set. Call it with the multicast client to wait for every replica.
*/
var SetSocketLabels = define.Function{ // MARKER: SetSocketLabels
	Name: "SetSocketLabels",
	Host: Hostname, Method: "POST", Route: ":444/set-socket-labels", LoadBalancing: define.None, Manual: true,
	In: SetSocketLabelsIn{}, Out: SetSocketLabelsOut{},
}

type SetSocketLabelsIn struct { // MARKER: SetSocketLabels
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
	Labels   SocketLabels   `json:"labels,omitzero" jsonschema_description:"Labels to set"`
}

type SetSocketLabelsOut struct { // MARKER: SetSocketLabels
}

/*
RemoveSocketLabels removes labels from the connections of every replica whose labels match the selector. The ingress sets the
labels hostname and clientKey itself, so they cannot be removed. Call it with the multicast client to wait for every replica.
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
KillSockets drops the connections of every replica whose labels match the selector, at once, along with the calls that are pending
on them. A client that is still there connects again, for which the application has to accept it anew. It misses a connection that is
just being opened, such as that of a client that replaces its own. If the clients are to stay away, or to do anything first, call them
with an event instead. Call KillSockets with the multicast client to wait for every replica.
*/
var KillSockets = define.Function{ // MARKER: KillSockets
	Name: "KillSockets",
	Host: Hostname, Method: "POST", Route: ":444/kill-sockets", LoadBalancing: define.None, Manual: true,
	In: KillSocketsIn{}, Out: KillSocketsOut{},
}

type KillSocketsIn struct { // MARKER: KillSockets
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
}

type KillSocketsOut struct { // MARKER: KillSockets
}

/*
OpenSockets is the number of WebSocket connections that are open, by the hostname that their clients act as. A client has two for a
moment while one replaces the other.
*/
var OpenSockets = define.Metric{ // MARKER: OpenSockets
	Name: "OpenSockets",
	Kind: define.Gauge, Value: int(0), Labels: []string{"hostname"},
	OTelName:   "microbus_websocket_open_connections",
	Observable: true,
}

/*
ClosedSockets counts the WebSocket connections that closed, by the hostname that their clients act as, and the reason: "replaced" if
the client had moved to another connection, as it does about once an hour; "not_replaced" if it was asked to and did not; "closed" if
the client closed it, or it dropped; "heartbeat" if the client did not answer; "write_failed" if a message could not be written;
"killed" by KillSockets; and "shutdown" if it was still open at the deadline of a shutdown.
*/
var ClosedSockets = define.Metric{ // MARKER: ClosedSockets
	Name: "ClosedSockets",
	Kind: define.Counter, Value: int(0), Labels: []string{"hostname", "reason"},
	OTelName: "microbus_websocket_closed_connections",
}
