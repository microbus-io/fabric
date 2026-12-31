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

package control

import (
	"context"
	"net/http"

	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/coreservices/control/controlapi"
)

/*
Service implements the control.core microservice.

Control declares the management endpoints that every microservice serves on port 888, so that there is a client to
call them with. The microservice itself does nothing, and cannot be included in an application.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	return errors.New("unstartable")
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

/*
Ping responds with a pong, which is always 0. Multicast it to the hostname "all" to find the microservices that are up:
the frame of each response tells which replica it is from.
*/
func (svc *Service) Ping(ctx context.Context) (pong int, err error) { // MARKER: Ping
	return 0, nil
}

/*
ConfigRefresh has the microservice fetch its config values from the configurator, and apply those that changed. It fails
if the configurator does not answer, or if a value is not valid or cannot be applied. To refresh all microservices, call
Refresh of the configurator instead.
*/
func (svc *Service) ConfigRefresh(ctx context.Context) (err error) { // MARKER: ConfigRefresh
	return nil
}

/*
Trace has the microservice export the spans that it still holds of the trace with the given ID, and those of it that end
soon after. It has an effect only in the PROD deployment, where a trace is otherwise exported only on certain errors.
*/
func (svc *Service) Trace(ctx context.Context, id string) (err error) { // MARKER: Trace
	return nil
}

/*
Metrics returns the Prometheus metrics collected by the microservice. It responds with a 501 unless the microservice runs
with the environment variable MICROBUS_PROMETHEUS_EXPORTER set to 1.
*/
func (svc *Service) Metrics(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Metrics
	return nil
}

/*
OpenAPI returns the OpenAPI 3.1 document of the microservice. It describes the functions, web handlers, tasks and
workflows that the caller's claims allow it to call, on all ports other than the private port 127. Leave out those on
internal ports before showing the document to external clients.
*/
func (svc *Service) OpenAPI(ctx context.Context) (httpResponseBody *controlapi.Document, httpStatusCode int, err error) { // MARKER: OpenAPI
	return nil, 0, nil
}
