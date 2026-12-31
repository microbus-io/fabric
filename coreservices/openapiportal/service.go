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

// Service implements the openapi.core microservice, which serves the OpenAPI documents of the microservices on the bus as
// JSON, and as an HTML page for people to browse.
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
Document returns an OpenAPI 3.1 document as JSON. Use it to find out which endpoints the application has, and how to call
them. Without the query argument hostname, the document covers all microservices on the bus, and may be up to 30 seconds
out of date. With ?hostname=<host>, it covers that microservice alone. A hostname that is not valid is a 400, and one
that no microservice has is a 404.

The document lists the functions, web handlers and workflows on the port of the request, 443 by default, that the claims
of the caller allow. It leaves out tasks and events. If one of the microservices on the bus fails to describe its
endpoints, the call for all of them returns an error, rather than a document without that microservice.
*/
func (svc *Service) Document(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Document
	if hostname := r.URL.Query().Get("hostname"); hostname != "" {
		return svc.openAPISingle(w, r, hostname)
	}
	return svc.openAPIAggregate(w, r)
}

/*
Explorer renders an HTML page on which a person can browse the endpoints of the application. Without the query argument
hostname, it lists the microservices, and may be up to 30 seconds out of date. With ?hostname=<host>, it shows the
endpoints of that microservice. A hostname that is not valid is a 400, and one that no microservice has is a 404.

The page covers the functions, web handlers and workflows on the request's port, 443 by default, that the caller can
access. The list omits microservices with no eligible endpoints. If a microservice returns an error while describing
its endpoints, the aggregate view returns an error.
*/
func (svc *Service) Explorer(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Explorer
	if hostname := r.URL.Query().Get("hostname"); hostname != "" {
		return svc.exploreHost(w, r, hostname)
	}
	return svc.exploreList(w, r)
}
