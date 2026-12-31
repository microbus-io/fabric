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

package metricsapi

import (
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "metrics.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "Metrics"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 219

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The metrics microservice collects the metrics of the other microservices into a single target for Prometheus to scrape.`

/*
SecretKey is the key that a request to collect the metrics must provide, in an "Authorization: Bearer" header. The key is
optional in the LOCAL and TESTING deployments. In others, collecting the metrics fails until it is set.
*/
var SecretKey = define.Config{ // MARKER: SecretKey
	Name:   "SecretKey",
	Value:  string(""),
	Secret: true,
}

/*
Collect returns the latest metrics of all microservices in the Prometheus text exposition format, for a Prometheus server
to scrape, merging each metric family across replicas. The "service" query argument limits it to the microservice with
that hostname. The secret key must be provided in an "Authorization: Bearer" header if one is configured, and a wrong key
is a 401.

Only the replicas that run with the environment variable MICROBUS_PROMETHEUS_EXPORTER set to 1 have metrics to collect. A
replica that fails to respond within 80% of the scrape timeout, or whose metrics cannot be read, is left out of the
aggregate. If no replica is left, as when the microservice named by the "service" query argument has none running, it
fails with a 503.
*/
var Collect = define.Web{ // MARKER: Collect
	Name: "Collect",
	Host: Hostname, Method: "GET", Route: "/collect",
}
