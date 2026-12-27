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

package main

import (
	"path/filepath"
	"strings"

	"github.com/microbus-io/fabric/cmd/internal/bundle"
	"github.com/microbus-io/fabric/cmd/internal/schema"
	"github.com/microbus-io/fabric/httpx"
)

// service is a microservice in the bundle.
type service struct {
	Hostname string
	Name     string // general.name of the manifest, or the base name of the directory in lowercase
	Dir      string // absolute path of the microservice's directory
	Calls    []bundle.Call
	Danger   bool // whether any exposed route (webs, functions, tasks, workflows) is on the trust-root port :666
	Sockets  bool // whether it defines an outbound event on port :435, which remote clients serve over a WebSocket
}

// resolveBundle returns the microservices of the application.
func resolveBundle(mainGo string) (services []service, err error) {
	app, err := bundle.Resolve(mainGo)
	if err != nil {
		return nil, err
	}
	for _, s := range app.Services {
		name := s.Manifest.General.Name
		if name == "" {
			name = strings.ToLower(filepath.Base(s.Dir))
		}
		services = append(services, service{
			Hostname: s.Hostname,
			Name:     name,
			Dir:      s.Dir,
			Calls:    s.Calls,
			Danger:   hasDangerRoute(s.Manifest),
			Sockets:  hasSocketEvent(s.Manifest),
		})
	}
	return services, nil
}

// hasDangerRoute reports whether any of the manifest's exposed routes
// is on the trust-root port :666. Outbound events and inbound-event
// subscriptions are excluded - those go on :417 by convention; the
// trust-root capability is about caller-reachable RPC/web/task/workflow
// endpoints.
func hasDangerRoute(m *schema.Manifest) bool {
	for _, r := range m.ExposedRoutes() {
		if isPort(r.Route, "666") {
			return true
		}
	}
	return false
}

// hasSocketEvent reports whether any of the manifest's outbound events is on port :435.
func hasSocketEvent(m *schema.Manifest) bool {
	for _, r := range m.OutboundEvents {
		if isPort(r.Route, "435") {
			return true
		}
	}
	return false
}

// isPort reports whether a route is on a port, on the microservice's own
// hostname, such as ":666/path", or on another, such as "//host:666/path".
func isPort(route string, port string) bool {
	u, err := httpx.ParseURL(httpx.JoinHostAndPath("self.host", route))
	return err == nil && httpx.EffectivePort(u) == port
}
