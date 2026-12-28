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

// Package svcapi is the service fixture exercising intermediate.go generation for the endpoint feature
// kinds: functions, web handlers, tasks, and workflows.
package svcapi

import (
	"net/netip"
	"time"

	"github.com/microbus-io/fabric/define"

	"github.com/microbus-io/fabric/cmd/genservice/testdata/src/srcapi"
)

// Hostname is the default hostname of the microservice.
const Hostname = "svc.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Svc"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 1

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The svc microservice is a fixture exercising every feature kind for code generation.`

// Greet returns a greeting for a name.
var Greet = define.Function{
	Name: "Greet",
	Host: Hostname, Method: "POST", Route: ":443/greet",
	RequiredClaims: "roles->'user'",
	TimeBudget:     "5s",
	In:             GreetIn{}, Out: GreetOut{},
}

// GreetIn are the input arguments of Greet.
type GreetIn struct {
	Name string `json:"name,omitzero"`
	Max  int    `json:"max,omitzero"` // A parameter named after a predeclared function
}

// GreetOut are the output arguments of Greet.
type GreetOut struct {
	Greeting string `json:"greeting,omitzero"`
}

// Adopt registers a pet and returns the adoption time. It exercises qualification of a domain type
// (Pet -> svcapi.Pet) and an external type (time.Time) in the generated service-package files.
var Adopt = define.Function{
	Name: "Adopt",
	Host: Hostname, Method: "POST", Route: ":443/adopt",
	In: AdoptIn{}, Out: AdoptOut{},
}

// AdoptIn are the input arguments of Adopt.
type AdoptIn struct {
	Pet Pet `json:"pet,omitzero"`
}

// AdoptOut are the output arguments of Adopt.
type AdoptOut struct {
	Since time.Time `json:"since,omitzero"`
}

// Browse exercises a method in lowercase, an array, and a generic type over a domain type.
var Browse = define.Function{
	Name: "Browse",
	Host: Hostname, Method: "any", Route: ":443/browse",
	In: BrowseIn{}, Out: BrowseOut{},
}

// BrowseIn are the input arguments of Browse.
type BrowseIn struct {
	Digest [0x4]byte `json:"digest,omitzero"`
	After  string    `json:"after,omitzero"`
}

// BrowseOut are the output arguments of Browse.
type BrowseOut struct {
	Found Page[Pet] `json:"found,omitzero"`
}

// Pet is a domain type adopted by the microservice.
type Pet struct {
	Name string `json:"name,omitzero" dv8:"notzero"`
	Age  int    `json:"age,omitzero"`
}

// Ping checks liveness; it takes and returns nothing.
var Ping = define.Function{
	Name: "Ping",
	Host: Hostname, Method: "POST", Route: ":443/ping",
	LoadBalancing: define.None, Manual: true,
	In: PingIn{}, Out: PingOut{},
}

// PingIn are the input arguments of Ping.
type PingIn struct{}

// PingOut are the output arguments of Ping.
type PingOut struct{}

// CreatePet exercises the httpRequestBody / httpStatusCode magic arguments (REST create).
var CreatePet = define.Function{
	Name: "CreatePet",
	Host: Hostname, Method: "POST", Route: ":443/pets",
	In: CreatePetIn{}, Out: CreatePetOut{},
}

// CreatePetIn are the input arguments of CreatePet.
type CreatePetIn struct {
	HTTPRequestBody *Pet `json:"-" jsonschema_description:"The pet to create"`
}

// CreatePetOut are the output arguments of CreatePet.
type CreatePetOut struct {
	Key            string `json:"key,omitzero"`
	HTTPStatusCode int    `json:"-"`
}

// LoadPet exercises the httpResponseBody / httpStatusCode magic arguments (REST load).
var LoadPet = define.Function{
	Name: "LoadPet",
	Host: Hostname, Method: "GET", Route: ":443/pets/{petID}",
	In: LoadPetIn{}, Out: LoadPetOut{},
}

// LoadPetIn are the input arguments of LoadPet.
type LoadPetIn struct {
	PetID int64 `json:"petID,omitzero"`
}

// LoadPetOut are the output arguments of LoadPet.
type LoadPetOut struct {
	HTTPResponseBody *Pet `json:"-"`
	HTTPStatusCode   int  `json:"-"`
}

// AltHost registers on another host via the //host:port/path form. Its output is a type alias of another api
// package's type.
var AltHost = define.Function{
	Name: "AltHost",
	Host: Hostname, Method: "GET", Route: "//alt.example:0/alt",
	In: AltHostIn{}, Out: AltHostOut{},
}

// AltHostIn are the input arguments of AltHost.
type AltHostIn struct{}

// AltHostOut are the output arguments of AltHost.
type AltHostOut struct {
	Thing SrcThing `json:"thing,omitzero"`
}

// Dashboard serves an HTML dashboard on any method (ANY -> 4-arg web client).
var Dashboard = define.Web{
	Name: "Dashboard",
	Host: Hostname, Method: "ANY", Route: "/dashboard",
}

// Status serves a plain status page (GET -> 2-arg web client, no body).
var Status = define.Web{
	Name: "Status",
	Host: Hostname, Method: "GET", Route: "/status",
	Manual: true,
}

// Upload accepts a file upload (POST -> 3-arg web client, with body), gated by claims that hold a backtick, quotes and
// the end of a block comment.
var Upload = define.Web{
	Name: "Upload",
	Host: Hostname, Method: "POST", Route: "/upload",
	RequiredClaims: "roles->'admin' || nick==\"a`b\" || path=~\"^x*/\"",
}

// ProcessStep is a workflow task that processes an item.
var ProcessStep = define.Task{
	Name: "ProcessStep",
	Host: Hostname, Method: "POST", Route: ":428/process-step",
	In: ProcessStepIn{}, Out: ProcessStepOut{},
}

// ProcessStepIn are the input arguments of ProcessStep.
type ProcessStepIn struct {
	Item string `json:"item,omitzero" dv8:"notzero"`
}

// ProcessStepOut are the output arguments of ProcessStep.
type ProcessStepOut struct {
	Done bool `json:"done,omitzero"`
}

// ReviewStep is a workflow task whose output read-modify-writes the shared "count" state field.
var ReviewStep = define.Task{
	Name: "ReviewStep",
	Host: Hostname, Method: "POST", Route: ":428/review-step",
	TimeBudget: "1s",
	In:         ReviewStepIn{}, Out: ReviewStepOut{},
}

// ReviewStepIn are the input arguments of ReviewStep.
type ReviewStepIn struct {
	Count int `json:"count,omitzero"`
}

// ReviewStepOut are the output arguments of ReviewStep.
type ReviewStepOut struct {
	CountOut int `json:"count,omitzero"`
}

// MainFlow is the top-level workflow graph.
var MainFlow = define.Workflow{
	Name: "MainFlow",
	Host: Hostname, Method: "GET", Route: ":428/main-flow",
	In: MainFlowIn{}, Out: MainFlowOut{},
}

// MainFlowIn are the input arguments of MainFlow.
type MainFlowIn struct {
	Item string `json:"item,omitzero"`
	Pet  Pet    `json:"pet,omitzero"`
}

// MainFlowOut are the output arguments of MainFlow.
type MainFlowOut struct {
	Done  bool      `json:"done,omitzero"`
	Since time.Time `json:"since,omitzero"`
}

// OnSrcEvent handles the upstream srcapi.OnSrcEvent event.
var OnSrcEvent = define.InboundEvent{
	Name:   "OnSrcEvent",
	Source: srcapi.OnSrcEvent,
}

// OnPeerSeen fires when a peer is observed. Peer is a non-scalar field whose package (net/netip) is
// imported by no other feature, pinning that an outbound event's field types reach client.go (its
// Trigger) but never intermediate.go, which generates no handler for an outbound event.
var OnPeerSeen = define.OutboundEvent{
	Name: "OnPeerSeen",
	Host: Hostname, Method: "POST", Route: ":417/on-peer-seen",
	In: OnPeerSeenIn{}, Out: OnPeerSeenOut{},
}

// OnPeerSeenIn are the input arguments of OnPeerSeen.
type OnPeerSeenIn struct {
	Peer netip.Addr `json:"peer,omitzero"`
}

// OnPeerSeenOut are the output arguments of OnPeerSeen.
type OnPeerSeenOut struct {
	Ack bool `json:"ack,omitzero"`
}

// RequestsTotal counts requests handled, labelled by status.
var RequestsTotal = define.Metric{
	Name: "RequestsTotal",
	Kind: define.Counter, Value: int(0), Labels: []string{"status", "error"},
	OTelName: "svc_requests_total",
}

// QueueDepth records the current queue depth, observed just-in-time via OnObserveQueueDepth.
var QueueDepth = define.Metric{
	Name: "QueueDepth",
	Kind: define.Gauge, Value: int(0),
	OTelName: "svc_queue_depth", Observable: true,
}

// LatencySeconds records request latency in seconds.
var LatencySeconds = define.Metric{
	Name: "LatencySeconds",
	Kind: define.Histogram, Value: float64(0),
	Buckets:  []float64{0.1, 0.5, 1, 5},
	OTelName: "svc_latency_seconds",
}

// Zone is a string config whose type is an alias.
var Zone = define.Config{
	Name:    "Zone",
	Value:   ZoneName(""),
	Default: "us",
}

// Grace is a duration config whose type is an alias.
var Grace = define.Config{
	Name:    "Grace",
	Value:   GracePeriod(0),
	Default: "5s",
}

// APIKey is a stored credential; never logged.
var APIKey = define.Config{
	Name:   "APIKey",
	Value:  string(""),
	Secret: true,
}

// MaxItems caps the number of items processed per run; changes fire OnChangedMaxItems.
var MaxItems = define.Config{
	Name:       "MaxItems",
	Value:      int(0),
	Default:    "100",
	Validation: "int [1,1000]",
	Callback:   true,
}

// DenyList is a newline-separated denylist; exercises a multi-line config default round-tripping
// through a backtick raw string (real newlines, not a literal \n) into the manifest and getter.
var DenyList = define.Config{
	Name:  "DenyList",
	Value: string(""),
	Default: `/admin
/.git
*.env`,
}

// Region is the region the microservice serves; exercises a named string config validated by its type's method.
var Region = define.Config{
	Name:     "Region",
	Value:    RegionCode(""),
	Default:  "us",
	Callback: true,
}

// Mascot is the pet representing the microservice; exercises a struct-valued config.
var Mascot = define.Config{
	Name:       "Mascot",
	Value:      Pet{},
	Default:    `{"name":"Rex","age":3}`,
	Validation: "json",
}

// RefreshInterval controls how often state is refreshed.
var RefreshInterval = define.Config{
	Name:       "RefreshInterval",
	Value:      time.Duration(0),
	Default:    "1m",
	Validation: "dur (0s,24h]",
}

// Reconcile runs a periodic reconciliation.
var Reconcile = define.Ticker{
	Name:     "Reconcile",
	Interval: "30s",
}
