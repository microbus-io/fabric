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
	"fmt"
	"slices"
	"sort"

	"github.com/microbus-io/fabric/cmd/internal/bundle"
)

// aclInputOf returns what the rule builder needs of what a microservice calls.
func aclInputOf(s *bundle.Service) aclInput {
	in := aclInput{Self: s.Hostname}
	downstream := map[string][]aclEndpoint{}
	for _, c := range s.Calls {
		switch c.Kind {
		case bundle.Publish:
			ep := aclEndpoint{Route: c.Route, Method: c.Method, HostnameOverride: c.ForHost}
			if !slices.Contains(downstream[c.Host], ep) {
				downstream[c.Host] = append(downstream[c.Host], ep)
			}
		case bundle.Hook:
			ev := aclInboundEvent{Hostname: c.Host, Route: c.Route, Method: c.Method}
			if c.ForHost != "" {
				ev.Hostname = c.ForHost
			}
			if !slices.Contains(in.InboundEvents, ev) {
				in.InboundEvents = append(in.InboundEvents, ev)
			}
		case bundle.Subscribe:
			r := aclOwnRoute{Route: c.Route, Method: c.Method}
			if !slices.Contains(in.OwnRoutes, r) {
				in.OwnRoutes = append(in.OwnRoutes, r)
			}
		}
	}
	for _, host := range sortedKeys(downstream) {
		eps := downstream[host]
		sort.Slice(eps, func(i, j int) bool { return fmt.Sprint(eps[i]) < fmt.Sprint(eps[j]) })
		in.Downstream = append(in.Downstream, aclDownstream{Hostname: host, Endpoints: eps})
	}
	sort.Slice(in.InboundEvents, func(i, j int) bool { return fmt.Sprint(in.InboundEvents[i]) < fmt.Sprint(in.InboundEvents[j]) })
	return in
}

// sortedKeys returns the keys of a map in order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
