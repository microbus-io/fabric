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

/*
Package controlapi implements the public API of the control.core microservice,
including clients and data structures.

Control declares the management endpoints that every microservice serves on port 888, so that there is a client to
call them with. The microservice itself does nothing, and cannot be included in an application.

Use the clients with ForHost, since no microservice answers on the hostname control.core. Name the hostname of a
microservice, or "all" to reach every microservice with a multicast:

	for r := range controlapi.NewMulticastClient(svc).ForHost("all").Ping(ctx) {
		// ...
	}
*/
package controlapi

import (
	"context"
	"fmt"
	"iter"

	"github.com/microbus-io/fabric/frame"
)

// ServiceInfo identifies a microservice that answered a ping. Version is set only by [MulticastClient.PingVersions] and
// [MulticastClient.PingInstances], and ID only by the latter.
type ServiceInfo struct {
	Hostname string
	Version  int
	ID       string
}

// PingServices pings the microservices and returns each hostname that answers once, however many replicas it has. The other
// fields of [ServiceInfo] are left empty. Call it on a client with ForHost("all") to reach all microservices. A
// microservice that does not answer, or answers with an error, is left out.
func (_c MulticastClient) PingServices(ctx context.Context) iter.Seq[*ServiceInfo] {
	return func(yield func(*ServiceInfo) bool) {
		seen := map[string]bool{}
		for pingRes := range _c.Ping(ctx) {
			_r := (*multicastResponse)(pingRes)
			if _r.err != nil {
				continue
			}
			f := frame.Of(_r.HTTPResponse)
			info := &ServiceInfo{
				Hostname: f.FromHost(),
			}
			if seen[info.Hostname] {
				continue
			}
			seen[info.Hostname] = true
			if !yield(info) {
				return
			}
		}
	}
}

// PingVersions pings the microservices and returns each pair of hostname and version that answers once. The ID of the
// [ServiceInfo] is left empty. Call it on a client with ForHost("all") to reach all microservices. A microservice that does
// not answer, or answers with an error, is left out.
func (_c MulticastClient) PingVersions(ctx context.Context) iter.Seq[*ServiceInfo] {
	return func(yield func(*ServiceInfo) bool) {
		seen := map[string]bool{}
		for pingRes := range _c.Ping(ctx) {
			_r := (*multicastResponse)(pingRes)
			if _r.err != nil {
				continue
			}
			f := frame.Of(_r.HTTPResponse)
			info := &ServiceInfo{
				Hostname: f.FromHost(),
				Version:  f.FromVersion(),
			}
			key := fmt.Sprintf("%s:%d", info.Hostname, info.Version)
			if seen[key] {
				continue
			}
			seen[key] = true
			if !yield(info) {
				return
			}
		}
	}
}

// PingInstances pings the microservices and returns every replica that answers. Call it on a client with ForHost("all") to
// reach all microservices. A replica that does not answer, or answers with an error, is left out.
func (_c MulticastClient) PingInstances(ctx context.Context) iter.Seq[*ServiceInfo] {
	return func(yield func(*ServiceInfo) bool) {
		for pingRes := range _c.Ping(ctx) {
			_r := (*multicastResponse)(pingRes)
			if _r.err != nil {
				continue
			}
			f := frame.Of(_r.HTTPResponse)
			info := &ServiceInfo{
				Hostname: f.FromHost(),
				Version:  f.FromVersion(),
				ID:       f.FromID(),
			}
			if !yield(info) {
				return
			}
		}
	}
}
