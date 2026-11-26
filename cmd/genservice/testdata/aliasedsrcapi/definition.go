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

// Package aliasedsrcapi is an upstream fixture whose outbound event's fields name a package under an alias, pinning
// that a downstream inbound event's generated code imports that package under the same name.
package aliasedsrcapi

import (
	"time"

	u "net/url"

	"github.com/microbus-io/fabric/define"
)

// Hostname is the default hostname of the microservice.
const Hostname = "aliasedsrc.example"

// OnTock fires on each tock.
var OnTock = define.OutboundEvent{
	Host: Hostname, Method: "POST", Route: ":417/on-tock",
	In: OnTockIn{}, Out: OnTockOut{},
}

// OnTockIn are the input arguments of OnTock.
type OnTockIn struct {
	Origin u.URL `json:"origin,omitzero"`
}

// OnTockOut are the output arguments of OnTock.
type OnTockOut struct {
	Delay time.Duration `json:"delay,omitzero"`
}
