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

package aliased

import (
	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/dwarf/workflow"
	trace "go.opentelemetry.io/proto/otlp/trace/v1"
	"go.yaml.in/yaml/v3"
	u "net/url"
	time "time"
)

import "context"

// Service is the hand-written half of the aliased fixture.
type Service struct {
	*Intermediate // IMPORTANT: Do not remove
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) { return nil }

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) { return nil }

/*
Wait waits within a fractional time budget.
*/
func (svc *Service) Wait(ctx context.Context, delay time.Duration, claims jwt.MapClaims, doc *yaml.Node) (at time.Time, span *trace.Span, err error) { // MARKER: Wait
	// TODO: Implement Wait
	return
}

/*
Tick runs every minute and a half.
*/
func (svc *Service) Tick(ctx context.Context) (err error) { // MARKER: Tick
	// TODO: Implement Tick
	return
}

/*
OnTock reacts to the aliased source's event.
*/
func (svc *Service) OnTock(ctx context.Context, origin u.URL) (delay time.Duration, err error) { // MARKER: OnTock
	// TODO: Implement OnTock
	return
}

/*
Flow is a workflow whose input names a package that no other feature uses, which intermediate.go, referring to
the workflow's In and Out only as api types, must not import.
*/
func (svc *Service) Flow(ctx context.Context) (graph *workflow.Graph, err error) { // MARKER: Flow
	// TODO: Define the Flow workflow graph
	graph = workflow.NewGraph("Flow")
	return
}
