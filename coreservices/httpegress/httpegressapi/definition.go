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

package httpegressapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "http.egress.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "HTTPEgress"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 175

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The HTTP egress microservice relays HTTP requests to the internet.`

/*
ResponseMemoryLimit is the memory capacity used to relay responses, in megabytes. The bodies of the responses being read
may together take a quarter of it, since relaying a body takes up to four times its size. A response that does not fit is
refused with a 502. The default of 0 stands for a quarter of the memory that the process may use: its GOMEMLIMIT, if set,
or on Linux the limit of its container or the memory of the machine. Where that is not known, it is 4096.
*/
var ResponseMemoryLimit = define.Config{ // MARKER: ResponseMemoryLimit
	Name:       "ResponseMemoryLimit",
	Value:      int(0),
	Default:    "0",
	Validation: "int [0,]",
}

/*
MaxResponseSize is the size of the largest response body that the egress relays, in megabytes, at least 1 and 4 by
default. A body is measured as the caller gets it, which is decompressed unless the request set the header
Accept-Encoding or Range. A larger response is refused with a 502. A request that expects a larger response, or only a
smaller one, sets its own limit, in bytes, in the header Max-Response-Size, which applies in place of this one.
*/
var MaxResponseSize = define.Config{ // MARKER: MaxResponseSize
	Name:       "MaxResponseSize",
	Value:      int(0),
	Default:    "4",
	Validation: "int [1,]",
}

/*
MakeRequest sends an HTTP request to a URL outside the application, and returns the response, whatever its status. In Go,
use the Do, Get and Post methods of the client, which call it. The body is the request to send, in the text format of
HTTP/1.1, with the full URL in its first line, such as GET https://example.com/path HTTP/1.1.

The deadline of the caller bounds the request. A request that runs out of time is a 504, though the destination may have
done the work. A destination that cannot be reached is a 502. Redirects are followed, for up to 10 requests in all.
The egress asks for a compressed response and decompresses it, unless the request sets the header Accept-Encoding or
Range. Protocol upgrades are not supported.

In the LAB and PROD deployments, a request to a non-public destination is refused with a 403: loopback, private,
link-local (including the cloud metadata endpoint) and other non-public addresses. If the environment routes the
request through an HTTP proxy (HTTP_PROXY, HTTPS_PROXY, NO_PROXY), it is refused if its URL names such an address,
localhost or a name under it, or a host that is not a standard hostname or IP address. The proxy resolves and connects
to every other destination, and is responsible for enforcing the policy on them.

Headers that begin with Microbus-, and the headers Traceparent and Tracestate, belong to the bus. They are removed from
the request before it is sent, and from the response. All other headers are sent, including Cookie and Authorization.

A response is refused with a 502 if its body is larger than the config MaxResponseSize, if it does not fit in the memory
that the config ResponseMemoryLimit allows for all responses, or if it has more than 32KB of headers. The header
Max-Response-Size sets another limit on the body for one request, in bytes. It is read from the request to send, or else
from the request to this endpoint, and is not sent to the destination. A value that is not a positive number is a 400.
*/
var MakeRequest = define.Web{ // MARKER: MakeRequest
	Name: "MakeRequest",
	Host: Hostname, Method: "POST", Route: ":444/make-request",
}
