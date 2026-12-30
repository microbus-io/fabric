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
const Version = 174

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
MaxResponseSize is the size of the largest response body to relay, in megabytes, as the caller gets it: decompressed,
unless the request asked for a coding itself. A larger response is refused with a 502. A request that expects more, or
less, sets its own limit, in bytes, in the header Max-Response-Size.
*/
var MaxResponseSize = define.Config{ // MARKER: MaxResponseSize
	Name:       "MaxResponseSize",
	Value:      int(0),
	Default:    "4",
	Validation: "int [1,]",
}

/*
MakeRequest proxies a request to a URL and returns the HTTP response, respecting the timeout set in the context.
The proxied request is expected to be posted in the body of the request in binary form (RFC7231).

In any deployment other than LOCAL and TESTING, a request to a non-public destination is refused with a 403: loopback, private,
link-local (including the cloud metadata endpoint) and other non-public addresses. A request that the environment
routes through an HTTP proxy (HTTP_PROXY, HTTPS_PROXY, NO_PROXY) is refused if its URL names such an address,
localhost or a name under it, or a host that is not a standard hostname or IP address. The proxy resolves and
connects to every other destination, and is responsible for enforcing the policy on them.

The headers that the bus adds to a message are not sent to the destination, nor accepted from it: those that begin with
Microbus-, Traceparent and Tracestate. A destination that cannot be reached is a 502.

A response whose body is larger than MaxResponseSize is refused with a 502. The header Max-Response-Size sets another limit
for one request, in bytes. It is read from the proxied request, or else from the request to this endpoint, and is not sent
to the destination.
*/
var MakeRequest = define.Web{ // MARKER: MakeRequest
	Name: "MakeRequest",
	Host: Hostname, Method: "POST", Route: ":444/make-request",
}
