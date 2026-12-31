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

package configuratorapi

import (
	"github.com/microbus-io/fabric/define"
	"time"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "configurator.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "Configurator"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 265

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The configurator holds the config values of the application, which it reads from the config files when it starts, and gives each microservice the values that are set for it.`

/*
Values returns the values that are set for the caller's hostname, of the config properties with the given names. A
property with no value set is left out. A microservice fetches its configs by itself, when it starts up and whenever it is
told to refresh them, so there is normally no need to call Values.
*/
var Values = define.Function{ // MARKER: Values
	Name: "Values",
	Host: Hostname, Method: "ANY", Route: ":888/values",
	In: ValuesIn{}, Out: ValuesOut{},
}

// ValuesIn are the input arguments of Values.
type ValuesIn struct { // MARKER: Values
	Names []string `json:"names,omitzero"`
}

// ValuesOut are the output arguments of Values.
type ValuesOut struct { // MARKER: Values
	Values map[string]string `json:"values"`
}

/*
Refresh tells all microservices to contact the configurator and refresh their configs, and waits for them to apply the
values that changed. An error is returned if any of the microservices fails to refresh its configs, such as because a
value is not valid. Refresh does not read the config files again: restart the configurator for an edit to take effect.
*/
var Refresh = define.Function{ // MARKER: Refresh
	Name: "Refresh",
	Host: Hostname, Method: "ANY", Route: ":444/refresh",
	In: RefreshIn{}, Out: RefreshOut{},
}

// RefreshIn are the input arguments of Refresh.
type RefreshIn struct { // MARKER: Refresh
}

// RefreshOut are the output arguments of Refresh.
type RefreshOut struct { // MARKER: Refresh
}

/*
SyncRepo is used by the replicas of the configurator to agree on one set of values, that of the replica that loaded its
config files last.
*/
var SyncRepo = define.Function{ // MARKER: SyncRepo
	Name: "SyncRepo",
	Host: Hostname, Method: "ANY", Route: ":127/sync-repo",
	LoadBalancing: define.None,
	In:            SyncRepoIn{}, Out: SyncRepoOut{},
}

// SyncRepoIn are the input arguments of SyncRepo.
type SyncRepoIn struct { // MARKER: SyncRepo
	Timestamp time.Time                    `json:"timestamp,omitzero"`
	Values    map[string]map[string]string `json:"values,omitzero"`
}

// SyncRepoOut are the output arguments of SyncRepo.
type SyncRepoOut struct { // MARKER: SyncRepo
}

// PeriodicRefresh tells all microservices to contact the configurator and refresh their configs, in case they missed a
// refresh or failed one. An error is returned if any of the microservices fails to refresh its configs.
var PeriodicRefresh = define.Ticker{ // MARKER: PeriodicRefresh
	Name:     "PeriodicRefresh",
	Interval: "5m",
}
