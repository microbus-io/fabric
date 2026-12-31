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
const Version = 470

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The HTTP ingress microservice relays HTTP requests from outside the application to its microservices, and calls of microservices to clients that are connected over WebSockets.`

/*
TimeBudget is the most time that the application may take to respond to a request, once the ingress has read the
request in full. It is 20 seconds by default, and 15 minutes at most. A request that runs out of time is answered with
a 504, though the microservice that took it may still complete the work.
*/
var TimeBudget = define.Config{ // MARKER: TimeBudget
	Name:       "TimeBudget",
	Value:      time.Duration(0),
	Default:    "20s",
	Validation: "dur [1s,15m]",
}

/*
Ports is a comma-separated list of the TCP ports on which the ingress listens for HTTP requests, 8080 by default. Each
is a plain number, listed once. A port followed by " tls" serves HTTPS, and any other port serves plain HTTP, e.g.
"80, 443 tls, 8080". Port 80 cannot be marked "tls".
The TLS certificates are pairs of files in the working directory, such as app-cert.pem and app-key.pem, or cert.pem
and key.pem. A port that is marked "tls" does not start without a certificate.
The ingress fails to start if it cannot listen on one of the ports. If the config changes while the ingress is
running, the other ports start, and the ingress keeps trying those that failed.
*/
var Ports = define.Config{ // MARKER: Ports
	Name:     "Ports",
	Value:    PortsStr(""),
	Default:  "8080",
	Callback: true,
}

/*
RequestMemoryLimit is the memory capacity used to forward requests, in megabytes. The bodies of the requests in flight
may together take a quarter of it, since forwarding a body takes up to four times its size. A request that does not
fit is refused with a 413. The default of 0 stands for a quarter of the memory that the process may use: its
GOMEMLIMIT, if set, or on Linux the limit of its container or the memory of the machine. Where that is not known, it
is 4096.
*/
var RequestMemoryLimit = define.Config{ // MARKER: RequestMemoryLimit
	Name:       "RequestMemoryLimit",
	Value:      int(0),
	Default:    "0",
	Validation: "int [0,]",
}

/*
AllowedCredentialedOrigins is a comma-separated list of the CORS origins that are trusted to make credentialed
requests, each an http or https scheme and a host with an optional port, such as https://app.example. Pages of a
listed origin can send requests that carry the user's cookies, and read the responses. The ingress answers them with
their origin in Access-Control-Allow-Origin, and with Access-Control-Allow-Credentials: true.
The wildcard origin * and the null origin, which any sandboxed page sends, are not valid here, since any site could
then act as the user.
When both origin lists are empty (the default), no origin is refused, and browsers permit only same-origin reads,
unless an endpoint sets CORS headers of its own. When either list is set, a request from an origin that neither names
is refused with a 403 unless the ingress recognizes it as same-origin. The ingress uses the browser's Sec-Fetch-Site
header when present. Without it, a plain HTTP origin is recognized only for loopback requests to a loopback host in
LOCAL. List any other plain HTTP origin explicitly if its clients omit the header.
*/
var AllowedCredentialedOrigins = define.Config{ // MARKER: AllowedCredentialedOrigins
	Name:     "AllowedCredentialedOrigins",
	Value:    AllowedCredentialedOriginsStr(""),
	Callback: true,
}

/*
AllowedUncredentialedOrigins is a comma-separated list of the CORS origins that are allowed to make uncredentialed
requests, each an http or https scheme and a host with an optional port, such as https://app.example, or * to allow
all origins. Use it for a public API.
Pages of these origins can read only the responses to requests that are made without cookies. The browser can still
attach cookies to a form that they post, so the ingress removes the Authorization cookie from their requests. It
passes on all other cookies. An origin that is also listed in AllowedCredentialedOrigins is credentialed, and * does
not apply to pages of the ingress's own origin.
When both origin lists are empty (the default), no origin is refused, and browsers permit only same-origin reads,
unless an endpoint sets CORS headers of its own. When either list is set, a request from an origin that neither names
is refused with a 403 unless the ingress recognizes it as same-origin. The ingress uses the browser's Sec-Fetch-Site
header when present. Without it, a plain HTTP origin is recognized only for loopback requests to a loopback host in
LOCAL. List any other plain HTTP origin explicitly if its clients omit the header.
*/
var AllowedUncredentialedOrigins = define.Config{ // MARKER: AllowedUncredentialedOrigins
	Name:     "AllowedUncredentialedOrigins",
	Value:    AllowedUncredentialedOriginsStr(""),
	Callback: true,
}

/*
AllowedHosts is a list of the hostnames that the ingress serves, separated by commas or whitespace. An entry is a
hostname such as app.example.com, a wildcard such as *.example.com, which covers all names under example.com but not
example.com itself, or * for any hostname. A request addressed to another hostname is refused with a 421. A request
addressed to an IP address, or with no Host, is always allowed.
In the LAB and PROD deployments, AllowedHosts is required: the ingress refuses to start without a usable entry. If the
value is emptied while the ingress is running there, no hostname is served, only IP addresses. When empty in other
deployments, the ingress serves only localhost and *.localhost in LOCAL, and any hostname in TESTING.
A scheme, port or path in an entry is ignored, and an entry that names no hostname is skipped with a warning.
*/
var AllowedHosts = define.Config{ // MARKER: AllowedHosts
	Name:     "AllowedHosts",
	Value:    string(""),
	Callback: true,
}

/*
TrustedProxies is a list of the IP addresses and CIDR ranges of the reverse proxies in front of the ingress, such as a
CDN or a load balancer, separated by commas or whitespace, e.g. "203.0.113.7, 10.0.0.0/24". It is empty by default. It
is used only to tell the IP address of the client of a request, such as for traces.
A request that comes from a listed proxy is attributed to the first address in its X-Forwarded-For, read from the
right, that is not listed, or to no client when none can be verified. Any other request is attributed to the address
that connected to the ingress. Each listed proxy must append the address that it observed to X-Forwarded-For.
An entry that is neither an IP address nor a CIDR range, or that names an IPv6 zone, is skipped with a warning.
*/
var TrustedProxies = define.Config{ // MARKER: TrustedProxies
	Name:     "TrustedProxies",
	Value:    string(""),
	Callback: true,
}

/*
AllowedInternalPorts is a comma-separated list of the internal ports to which the ingress forwards requests, in
addition to port 443, which is always allowed. Each entry is a port or an inclusive range, e.g. "1234, 10000-11000",
from 1024 to 65535. The ingress does not start with any other value. It is empty by default. A request for a port that
is not allowed is answered with a 404.
Ports 127, 666 and 888 are blocked in every deployment and cannot be allowed. In the LOCAL deployment, all other ports
are allowed, whatever the value, though it still has to be valid.
*/
var AllowedInternalPorts = define.Config{ // MARKER: AllowedInternalPorts
	Name:     "AllowedInternalPorts",
	Value:    AllowedInternalPortsStr(""),
	Callback: true,
}

/*
ReadTimeout is the most time that the ingress takes to read a request in full, header and body, at least 1 second and
5 minutes by default. A request whose body is still arriving by then is refused with a 408.
*/
var ReadTimeout = define.Config{ // MARKER: ReadTimeout
	Name:       "ReadTimeout",
	Value:      time.Duration(0),
	Default:    "5m",
	Validation: "dur [1s,]",
	Callback:   true,
}

/*
WriteTimeout is the most time until the response to a request is written in full, at least 1 second and 5m20s by
default. It starts before the body of the request is read, so set it to at least the ReadTimeout plus the longest time
budget of any route. When it runs out, the client may not get the response, though the microservice may have done the
work.
*/
var WriteTimeout = define.Config{ // MARKER: WriteTimeout
	Name:       "WriteTimeout",
	Value:      time.Duration(0),
	Default:    "5m20s",
	Validation: "dur [1s,]",
	Callback:   true,
}

/*
ReadHeaderTimeout is the most time that the ingress takes to read the header of a request, at least 1 second and 20
seconds by default. The connection of a client that takes longer is closed.
*/
var ReadHeaderTimeout = define.Config{ // MARKER: ReadHeaderTimeout
	Name:       "ReadHeaderTimeout",
	Value:      time.Duration(0),
	Default:    "20s",
	Validation: "dur [1s,]",
	Callback:   true,
}

/*
BlockedPaths is a newline-separated list of paths and extensions to block with a 404.
A path is matched exactly, or as a prefix if it ends with /*: /.git/* blocks /.git and everything under it, and an
entry of just /* blocks everything. Leave out query arguments. An extension is written as *.ext, such as *.php, and is
matched against the extension of the path only.
The default stops common probes for vulnerabilities early. A value that you set replaces the default list.
This is not access control: an endpoint whose path is blocked can still be reached in other ways, such as a function
that is a tool of the MCP portal. Use required claims to protect an endpoint.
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
WebSocketsEnabled lets clients with an allocation from AllocateSocket open WebSocket connections. It defaults to
true. Disabling it rejects new connections and asks existing clients to replace their connections. The ingress
drops a connection after one minute if its client has not acknowledged a replacement.
*/
var WebSocketsEnabled = define.Config{ // MARKER: WebSocketsEnabled
	Name:       "WebSocketsEnabled",
	Value:      bool(true),
	Default:    "true",
	Validation: "bool",
	Callback:   true,
}

/*
WebSocketMaxLifetime is the longest that a client keeps a WebSocket connection before it has to replace it, from 1
second to 24 hours, and 1 hour by default. Outside the LOCAL and TESTING deployments, a value of less than a minute
counts as a minute. A change applies to new connections only.
At the end of the lifetime, the ingress asks the client to open another connection. Once the client has, the ingress
closes the old connection as soon as the calls that are pending on it complete. If the client has not after a minute,
the ingress closes the connection, and the pending calls fail.
Each connection's lifetime is shortened by up to a tenth at random, so that connections that were opened together are
not replaced together. As they are replaced, connections spread over the replicas of the ingress.
*/
var WebSocketMaxLifetime = define.Config{ // MARKER: WebSocketMaxLifetime
	Name:       "WebSocketMaxLifetime",
	Value:      time.Duration(0),
	Default:    "1h",
	Validation: "dur [1s,24h]",
}

/*
ClientJS serves the JavaScript client with which a page connects to the ingress over a WebSocket, and serves the
functions that microservices call. It is an ES module, which a page imports from /sockets/client.js. It is answered
with a 404 while the config WebSocketsEnabled is off.
*/
var ClientJS = define.Web{ // MARKER: ClientJS
	Name: "ClientJS",
	Host: Hostname, Method: "GET", Route: "//sockets/client.js",
}

/*
AllocateSocket allocates a WebSocket connection to a client outside the application, such as a browser, and returns
the allocation, with which the client opens the connection at /sockets/connect?alloc=. Call it from the function of
your microservice that accepts the client. Whoever has the allocation can open the connection, once and within 30
seconds, so return it to the client only.

The client acts as a microservice at the hostname, and gets only the events of that hostname, which is that of the
microservice that defines them. The connection has no labels until the application gives it some. If the actor of the
call has a sub claim that is a string, LabelSocket labels the connection only for an actor with the same one. The call
fails with a 503 while the config WebSocketsEnabled is off.
*/
var AllocateSocket = define.Function{ // MARKER: AllocateSocket
	Name: "AllocateSocket",
	Host: Hostname, Method: "POST", Route: ":444/allocate-socket",
	In: AllocateSocketIn{}, Out: AllocateSocketOut{},
}

type AllocateSocketIn struct { // MARKER: AllocateSocket
	Hostname string `json:"hostname,omitzero" jsonschema_description:"Hostname of the microservice whose events the client gets"`
}

type AllocateSocketOut struct { // MARKER: AllocateSocket
	Allocation string `json:"allocation" jsonschema_description:"Secret with which the client opens the connection, once"`
}

/*
ClaimSocket takes the allocation of a WebSocket connection from the replica that holds it, and returns the hostname
that the client acts as, and the sub claim of the actor to whom it was allocated, if any. The replica to which a
client connects calls it. An allocation that was already claimed, or that is too old, is a 404.

It is private to the replicas of the ingress.
*/
var ClaimSocket = define.Function{ // MARKER: ClaimSocket
	Name: "ClaimSocket",
	Host: Hostname, Method: "POST", Route: ":127/claim-socket", Manual: true,
	In: ClaimSocketIn{}, Out: ClaimSocketOut{},
}

type ClaimSocketIn struct { // MARKER: ClaimSocket
	Allocation string `json:"allocation,omitzero" jsonschema_description:"Allocation of the connection, as AllocateSocket returned it"`
}

type ClaimSocketOut struct { // MARKER: ClaimSocket
	Hostname string `json:"hostname" jsonschema_description:"Hostname of the microservice whose events the client gets"`
	Sub      string `json:"sub" jsonschema_description:"Subject of the actor to whom the connection was allocated"`
}

/*
HandOverSocketLabels gives the labels of the WebSocket connection at the address to the connection at the successor
address, which its client is opening in its place. It returns once the successor has the labels. From then on, the
successor gets changes of them too. The connection goes on as before, until its client gives it up.

The sub is that of the actor to whom the successor was allocated. The call fails with a 403 if it is not the same as
that of the connection. The replica to which a client connects calls it.

It is private to the replicas of the ingress.
*/
var HandOverSocketLabels = define.Function{ // MARKER: HandOverSocketLabels
	Name: "HandOverSocketLabels",
	Host: Hostname, Method: "POST", Route: ":127/hand-over-socket-labels", Manual: true,
	In: HandOverSocketLabelsIn{}, Out: HandOverSocketLabelsOut{},
}

type HandOverSocketLabelsIn struct { // MARKER: HandOverSocketLabels
	Address   string `json:"address,omitzero" jsonschema_description:"Address of the connection"`
	Successor string `json:"successor,omitzero" jsonschema_description:"Address of the connection that takes its place"`
	Sub       string `json:"sub,omitzero" jsonschema_description:"Subject of the actor to whom the successor was allocated"`
}

type HandOverSocketLabelsOut struct { // MARKER: HandOverSocketLabels
}

/*
InheritSocketLabels gives the WebSocket connection at the address, which is yet to open, the labels of the connection
that it is to replace. They take the place of any labels that it has. The replica that holds the connection to replace
calls it.

It is private to the replicas of the ingress.
*/
var InheritSocketLabels = define.Function{ // MARKER: InheritSocketLabels
	Name: "InheritSocketLabels",
	Host: Hostname, Method: "POST", Route: ":127/inherit-socket-labels", Manual: true,
	In: InheritSocketLabelsIn{}, Out: InheritSocketLabelsOut{},
}

type InheritSocketLabelsIn struct { // MARKER: InheritSocketLabels
	Address string       `json:"address,omitzero" jsonschema_description:"Address of the connection"`
	Labels  SocketLabels `json:"labels,omitzero" jsonschema_description:"Labels of the other connection"`
}

type InheritSocketLabelsOut struct { // MARKER: InheritSocketLabels
}

/*
RelabelSockets changes labels of the WebSocket connections to this replica that match the selector, and that have the
labels of a connection to the replica that calls. The change is add, set or remove. A replica that is told to change
labels calls it on the replicas that hold the connections that are taking the place of its own, since the change may
have reached those replicas before the connections had their labels.

It is private to the replicas of the ingress.
*/
var RelabelSockets = define.Function{ // MARKER: RelabelSockets
	Name: "RelabelSockets",
	Host: Hostname, Method: "POST", Route: ":127/relabel-sockets", Manual: true,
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
LabelSocket sets labels of the WebSocket connection at the address, in place of the values that it has for them, such
as when a page joins a room. A label that is given an empty list is removed. The other labels stay. The ingress tells
a client the address of its connection when it opens, and the client passes the address to the function of the
application that labels it.

The connection of a user who is signed in is labeled only for that user, by the sub claim: a call with another actor,
or with none, fails with a 403. If the client is replacing the connection, the call labels the new one too. It fails
with a 503 if the new one may not have been labeled, and can be made again. If the connection is closed, or was
replaced more than a few seconds ago, the call fails with a 410 and the fault code socket_gone.
*/
var LabelSocket = define.Function{ // MARKER: LabelSocket
	Name: "LabelSocket",
	Host: Hostname, Method: "POST", Route: ":444/label-socket", Manual: true,
	In: LabelSocketIn{}, Out: LabelSocketOut{},
}

type LabelSocketIn struct { // MARKER: LabelSocket
	Address string       `json:"address,omitzero" jsonschema_description:"Address of the connection, as the ingress told its client"`
	Labels  SocketLabels `json:"labels,omitzero" jsonschema_description:"Labels to set, of which one without values is removed"`
}

type LabelSocketOut struct { // MARKER: LabelSocket
}

/*
RelayToSocket relays the requests to port :435 of every host to remote clients, over their WebSocket connections, and
returns their replies.

To reach clients by who they are, do not call this endpoint: define an event on port :435 and fire it with the option
Select. It goes to every client that acts as the host of the event and whose labels match. An event without the
option, or without any labels in it, is refused with a 400.

To reach a single connection, set the Address of its Socket with ForHost. An error that the client replies with is
returned as an error, with its status and no fault code. The call can also fail with one of these errors:
  - socket_gone, a 410: the connection is closed, or closing, and the request did not reach the client. The address
    does not come back, so find the client's new connection, or another client.
  - severed, a 410: the connection closed after the request was sent and before the reply. The client may have done
    the work.
  - undelivered, a 404: the caller could not confirm delivery to the ingress replica. The replica may be gone,
    or its acknowledgement may have been lost. The client may already have received the request.
  - A 504 with no fault code: the client did not reply in time. The client may have done the work.
  - A 431 with no fault code: the request has more than 32KB of headers.
*/
var RelayToSocket = define.Web{ // MARKER: RelayToSocket
	Name: "RelayToSocket",
	Host: Hostname, Method: "ANY", Route: "//*:435/{path...}", LoadBalancing: define.None, Manual: true,
}

/*
FindSockets returns the WebSocket connections whose labels match the selector, whatever hostname their clients act as.
Each replica of the ingress returns its own connections, so call it with the multicast client, and range over the
responses, to search every replica. A replica that does not acknowledge the call in time is left out without an error.

A connection that its client was asked to replace is still found, marked as draining, for as long as it takes new
calls: until shortly after the client has replaced it, or for about a minute if the client does not.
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
	Sockets []Socket `json:"sockets" jsonschema_description:"Connections of the replica that match"`
}

/*
AddSocketLabels adds values to the labels of the WebSocket connections whose labels match the selector, whatever
hostname their clients act as. The values that they have already stay. Every replica of the ingress acts on its own
connections, so call it with the multicast client, and range over the responses, to wait for all of them. A 503 means
that a connection that was being replaced may have missed the change: make the call again.
*/
var AddSocketLabels = define.Function{ // MARKER: AddSocketLabels
	Name: "AddSocketLabels",
	Host: Hostname, Method: "POST", Route: ":444/add-socket-labels", LoadBalancing: define.None, Manual: true,
	In: AddSocketLabelsIn{}, Out: AddSocketLabelsOut{},
}

type AddSocketLabelsIn struct { // MARKER: AddSocketLabels
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
	Labels   SocketLabels   `json:"labels,omitzero" jsonschema_description:"Labels to add, with their values"`
}

type AddSocketLabelsOut struct { // MARKER: AddSocketLabels
}

/*
SetSocketLabels sets labels of the WebSocket connections whose labels match the selector, whatever hostname their
clients act as. The new values take the place of those that the connections have for these labels, such as to move a
page from one room to another. A label that is given an empty list is removed. Their other labels stay. Every replica
of the ingress acts on its own connections, so call it with the multicast client, and range over the responses, to
wait for all of them. A 503 means that a connection that was being replaced may have missed the change: make the call
again.
*/
var SetSocketLabels = define.Function{ // MARKER: SetSocketLabels
	Name: "SetSocketLabels",
	Host: Hostname, Method: "POST", Route: ":444/set-socket-labels", LoadBalancing: define.None, Manual: true,
	In: SetSocketLabelsIn{}, Out: SetSocketLabelsOut{},
}

type SetSocketLabelsIn struct { // MARKER: SetSocketLabels
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
	Labels   SocketLabels   `json:"labels,omitzero" jsonschema_description:"Labels to set, of which one without values is removed"`
}

type SetSocketLabelsOut struct { // MARKER: SetSocketLabels
}

/*
RemoveSocketLabels removes the given values from the labels of the WebSocket connections whose labels match the
selector, whatever hostname their clients act as. A label that is left without values is removed, and one that is
given an empty list stays as it is. To remove a label whatever its values, use SetSocketLabels with an empty list.
Every replica of the ingress acts on its own connections, so call it with the multicast client, and range over the
responses, to wait for all of them. A 503 means that a connection that was being replaced may have missed the change:
make the call again.
*/
var RemoveSocketLabels = define.Function{ // MARKER: RemoveSocketLabels
	Name: "RemoveSocketLabels",
	Host: Hostname, Method: "POST", Route: ":444/remove-socket-labels", LoadBalancing: define.None, Manual: true,
	In: RemoveSocketLabelsIn{}, Out: RemoveSocketLabelsOut{},
}

type RemoveSocketLabelsIn struct { // MARKER: RemoveSocketLabels
	Selector SocketSelector `json:"selector,omitzero" jsonschema_description:"Labels that a connection must have, with the values that each may have"`
	Labels   SocketLabels   `json:"labels,omitzero" jsonschema_description:"Labels to remove values from, with the values to remove"`
}

type RemoveSocketLabelsOut struct { // MARKER: RemoveSocketLabels
}

/*
KillSockets drops the WebSocket connections whose labels match the selector, whatever hostname their clients act as,
at once, along with the calls that are pending on them. Every replica of the ingress acts on its own connections, so
call it with the multicast client, and range over the responses, to wait for all of them.

A client that is still there connects again, for which the application has to accept it anew. If the clients are to
stay away, or to do anything first, call them with an event instead. KillSockets misses a connection that is just
being opened, such as that of a client that replaces its own.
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
OpenSockets is the number of WebSocket connections that are open, by the hostname that their clients act as. A client
has two for a moment while one replaces the other.
*/
var OpenSockets = define.Metric{ // MARKER: OpenSockets
	Name: "OpenSockets",
	Kind: define.Gauge, Value: int(0), Labels: []string{"hostname"},
	OTelName:   "microbus_websocket_open_connections",
	Observable: true,
}

/*
ClosedSockets counts the WebSocket connections that closed, by the hostname that their clients act as, and the reason:
"replaced" if the client had moved to another connection, as it does at the end of each WebSocketMaxLifetime;
"not_replaced" if it was asked to and did not in time; "closed" if the client closed it, or it dropped; "heartbeat" if
the client did not answer a ping; "write_failed" if a message could not be written; "killed" by KillSockets; and
"shutdown" if it was still open at the deadline of a shutdown.
*/
var ClosedSockets = define.Metric{ // MARKER: ClosedSockets
	Name: "ClosedSockets",
	Kind: define.Counter, Value: int(0), Labels: []string{"hostname", "reason"},
	OTelName: "microbus_websocket_closed_connections",
}
