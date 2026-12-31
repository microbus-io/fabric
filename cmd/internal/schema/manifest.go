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

// Package schema reads the manifest.yaml of a microservice, and encodes hostnames and paths as the connector does in NATS
// subjects, for the commands that read the microservices of an application, such as gencreds and gentopology.
package schema

import (
	"fmt"
	"os"

	"go.yaml.in/yaml/v3"
)

// Manifest is the part of a manifest.yaml that the commands use. The features are keyed by their names. Configs, metrics,
// tickers and most properties of the endpoints are left out, and [ReadManifest] ignores them. Add a field here to read one.
type Manifest struct {
	General        General             `yaml:"general"`
	Webs           map[string]Route    `yaml:"webs"`
	Functions      map[string]Route    `yaml:"functions"`
	Tasks          map[string]Route    `yaml:"tasks"`
	Workflows      map[string]Route    `yaml:"workflows"`
	OutboundEvents map[string]Route    `yaml:"outboundEvents"`
	InboundEvents  map[string]EventSub `yaml:"inboundEvents"`
	Downstream     []Downstream        `yaml:"downstream"`
}

// General identifies the microservice of a manifest.
type General struct {
	Name     string `yaml:"name"`
	Hostname string `yaml:"hostname"`
	Package  string `yaml:"package"` // The import path of the microservice
}

// Route is the method and the route of an endpoint or an outbound event, as definition.go writes them. The manifest gives no
// method for tasks and workflows, so theirs is empty.
type Route struct {
	Method string `yaml:"method"`
	Route  string `yaml:"route"`
}

// EventSub is an inbound event of the microservice, keyed by the name of the event, such as OnOrderCreated. It names only the
// microservice that fires the event. The hostname, the method and the route are in the definition.go of that microservice.
type EventSub struct {
	Package string `yaml:"package"` // The import path of the *api package of the microservice that fires the event
}

// Downstream is a microservice that the one of the manifest calls. The manifests that genservice writes list none: find what
// a microservice calls from its code, with the bundle package.
type Downstream struct {
	Hostname string `yaml:"hostname"`
	Package  string `yaml:"package,omitempty"`
}

// ReadManifest reads the manifest.yaml at the path. A manifest without a hostname is an error.
func ReadManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if m.General.Hostname == "" {
		return nil, fmt.Errorf("manifest %s: general.hostname is empty", path)
	}
	return &m, nil
}

// ExposedRoutes returns the routes of the endpoints of the microservice: its web handlers, functions, tasks and workflows,
// in no particular order. Outbound events are left out.
func (m *Manifest) ExposedRoutes() []Route {
	out := make([]Route, 0,
		len(m.Webs)+len(m.Functions)+len(m.Tasks)+len(m.Workflows))
	for _, r := range m.Webs {
		out = append(out, r)
	}
	for _, r := range m.Functions {
		out = append(out, r)
	}
	for _, r := range m.Tasks {
		out = append(out, r)
	}
	for _, r := range m.Workflows {
		out = append(out, r)
	}
	return out
}
