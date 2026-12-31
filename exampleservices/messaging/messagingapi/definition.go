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

package messagingapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "messaging.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Messaging"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 233

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Messaging is an example of how microservices communicate, with unicast and multicast requests, and how their instances share a distributed cache.`

// Home makes unicast and multicast requests to the other endpoints of this microservice, and prints which instance
// responded to each.
var Home = define.Web{ // MARKER: Home
	Name: "Home",
	Host: Hostname, Method: "GET", Route: "/home",
}

// NoQueue demonstrates an endpoint for multicast requests. It has no load balancing, so all instances of this
// microservice respond to each request.
var NoQueue = define.Web{ // MARKER: NoQueue
	Name: "NoQueue",
	Host: Hostname, Method: "GET", Route: "/no-queue",
	LoadBalancing: define.None,
}

// DefaultQueue demonstrates an endpoint for unicast requests. It has the default load balancing, so only one of the
// instances of this microservice responds to each request.
var DefaultQueue = define.Web{ // MARKER: DefaultQueue
	Name: "DefaultQueue",
	Host: Hostname, Method: "GET", Route: "/default-queue",
}

// CacheLoad looks up the key query argument in the distributed cache. It finds an element also if another instance of
// this microservice stored it.
var CacheLoad = define.Web{ // MARKER: CacheLoad
	Name: "CacheLoad",
	Host: Hostname, Method: "GET", Route: "/cache-load",
}

// CacheStore stores the value query argument in the distributed cache, under the key query argument.
var CacheStore = define.Web{ // MARKER: CacheStore
	Name: "CacheStore",
	Host: Hostname, Method: "GET", Route: "/cache-store",
}
