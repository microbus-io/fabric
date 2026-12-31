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

// Package aliasedapi is a fixture whose definition names packages under aliases and by their paths: a redundant
// alias time "time", a redundant alias of a versioned path (jwt), an alias that a package declaring another name
// requires (trace for a package that declares v1), a versioned path left bare (yaml), a package imported under the
// name of a parameter of the generated code (value), and an aliased source package of an inbound event whose own
// fields use an alias. Generated code copies field and config types as written, so
// each generated file imports these packages under the same names. Its durations are strings, one of them
// fractional.
package aliasedapi

import (
	value "image"
	"net/netip"
	"net/url"
	time "time"

	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/fabric/define"
	trace "go.opentelemetry.io/proto/otlp/trace/v1"
	"go.yaml.in/yaml/v3"

	client "github.com/microbus-io/fabric/cmd/genservice/testdata/aliasedsrc/aliasedsrcapi"
)

// Hostname is the default hostname of the microservice.
const Hostname = "aliased.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Aliased"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 1

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The aliased microservice is a fixture exercising aliased imports.`

// Timeout is a duration config.
var Timeout = define.Config{
	Name:    "Timeout",
	Value:   time.Duration(0),
	Default: "1s",
}

// Endpoint is a struct config of a standard library type.
var Endpoint = define.Config{
	Name:    "Endpoint",
	Value:   url.URL{},
	Default: "{}",
}

// Origin is a struct config of a package imported under the name of a parameter of the generated code.
var Origin = define.Config{
	Name:    "Origin",
	Value:   value.Point{},
	Default: "{}",
}

// Lag is a gauge whose value is a duration.
var Lag = define.Metric{
	Name:     "Lag",
	Kind:     define.Gauge,
	Value:    time.Duration(0),
	OTelName: "aliased_lag_seconds",
}

// Wait waits within a fractional time budget.
var Wait = define.Function{
	Name: "Wait",
	Host: Hostname, Method: "POST", Route: ":443/wait",
	In: WaitIn{}, Out: WaitOut{},
	TimeBudget: "1.5s",
}

// WaitIn are the input arguments of Wait.
type WaitIn struct {
	Delay  time.Duration `json:"delay,omitzero"`
	Claims jwt.MapClaims `json:"claims,omitzero"`
	Doc    *yaml.Node    `json:"doc,omitzero"`
}

// WaitOut are the output arguments of Wait.
type WaitOut struct {
	At   time.Time   `json:"at"`
	Span *trace.Span `json:"span,omitzero"`
}

// Tick runs every minute and a half.
var Tick = define.Ticker{
	Name:     "Tick",
	Interval: "90s",
}

// OnTock reacts to the aliased source's event.
var OnTock = define.InboundEvent{
	Name:   "OnTock",
	Source: client.OnTock, TimeBudget: "2s", Manual: true,
}

// Flow is a workflow whose input names a package that no other feature uses, which intermediate.go, referring to
// the workflow's In and Out only as api types, must not import.
var Flow = define.Workflow{
	Name: "Flow",
	Host: Hostname, Method: "GET", Route: ":428/flow",
	In: FlowIn{}, Out: FlowOut{},
}

// FlowIn are the input arguments of Flow.
type FlowIn struct {
	Addr netip.Addr `json:"addr,omitzero"`
}

// FlowOut are the output arguments of Flow.
type FlowOut struct{}
