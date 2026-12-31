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

package helloapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "hello.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Hello"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 328

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Hello is an example that shows many of the features of a microservice in one place, such as configs, web endpoints, a ticker, and a call to another microservice.`

// Greeting is the word that the Hello endpoint greets with.
var Greeting = define.Config{ // MARKER: Greeting
	Name:    "Greeting",
	Value:   string(""),
	Default: "Hello",
}

// Repeat is the number of times that the Hello endpoint prints the greeting.
var Repeat = define.Config{ // MARKER: Repeat
	Name:       "Repeat",
	Value:      int(0),
	Default:    "1",
	Validation: "int [0,100]",
}

// Hello prints a greeting to the name in the name query argument, or to the World if there is none.
var Hello = define.Web{ // MARKER: Hello
	Name: "Hello",
	Host: Hostname, Method: "ANY", Route: "/hello",
}

// Echo responds with the incoming request, in the wire format of HTTP.
var Echo = define.Web{ // MARKER: Echo
	Name: "Echo",
	Host: Hostname, Method: "ANY", Route: "/echo",
}

// Ping pings all microservices, and lists the ID and hostname of each instance that responds.
var Ping = define.Web{ // MARKER: Ping
	Name: "Ping",
	Host: Hostname, Method: "ANY", Route: "/ping",
}

// Calculator serves a web page with a calculator. It leaves the calculation to the calculator microservice, to
// demonstrate a call from one microservice to another.
var Calculator = define.Web{ // MARKER: Calculator
	Name: "Calculator",
	Host: Hostname, Method: "ANY", Route: "/calculator",
}

// BusPNG serves an image from the embedded resources.
var BusPNG = define.Web{ // MARKER: BusPNG
	Name: "BusPNG",
	Host: Hostname, Method: "GET", Route: "/bus.png",
}

// Localization prints hello in the language that best matches the Accept-Language header of the request, or in English
// if none does.
var Localization = define.Web{ // MARKER: Localization
	Name: "Localization",
	Host: Hostname, Method: "ANY", Route: "/localization",
}

// Root serves the home page of the application, at the root path of the HTTP ingress proxy.
var Root = define.Web{ // MARKER: Root
	Name: "Root",
	Host: Hostname, Method: "ANY", Route: "//root",
}

// TickTock writes a message to the log every 10 seconds.
var TickTock = define.Ticker{ // MARKER: TickTock
	Name:     "TickTock",
	Interval: "10s",
}
