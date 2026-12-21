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

package openapiportal

import (
	"context"
	"net/http"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/openapiportal/openapiportalapi"
	"github.com/microbus-io/fabric/dlru"
)

var (
	_ context.Context
	_ *http.Request
	_ time.Duration
	_ *errors.TracedError
	_ *openapiportalapi.Client
)

// Service implements the openapi.core microservice. It exposes two web endpoints,
// Document (machine-readable JSON) and Explorer (human-readable HTML), both surfacing
// the bus's OpenAPI documents.
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	cache *dlru.Cache
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	svc.cache, err = svc.NewDistribCache(ctx, "Documents", 64*1024*1024, 30*time.Second)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	if svc.cache != nil {
		err = svc.cache.Close(ctx)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

/*
Document returns the OpenAPI 3.1 document as JSON. Without a hostname query arg, returns an aggregate covering every microservice on the bus. With ?hostname=<host>, returns the document of that microservice alone. Either lists only the endpoints on the port of the request that the claims of the caller allow.
*/
func (svc *Service) Document(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Document
	if hostname := r.URL.Query().Get("hostname"); hostname != "" {
		return svc.openAPISingle(w, r, hostname)
	}
	return svc.openAPIAggregate(w, r)
}

/*
Explorer renders a human-friendly HTML browser for the OpenAPI documents on the bus. Without ?hostname=<host>, lists every service. With ?hostname=<host>, shows that service's endpoints.
*/
func (svc *Service) Explorer(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Explorer
	if hostname := r.URL.Query().Get("hostname"); hostname != "" {
		return svc.exploreHost(w, r, hostname)
	}
	return svc.exploreList(w, r)
}
