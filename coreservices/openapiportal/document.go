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
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"net/http"
	"strings"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/control/controlapi"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/openapi"
)

// openAPIAggregate writes the document of all microservices.
func (svc *Service) openAPIAggregate(w http.ResponseWriter, r *http.Request) error {
	body, err := svc.loadAggregate(r)
	if err != nil {
		return errors.Trace(err)
	}
	return writeJSON(w, body)
}

// loadAggregate returns the JSON of the document of all microservices, which is cached by the claims of the caller and the
// port of the request. Requests that miss the cache at the same time share the work of building it.
func (svc *Service) loadAggregate(r *http.Request) (body []byte, err error) {
	reqPort := httpx.EffectivePort(r.URL)
	cacheKey := "agg:" + claimsDigest(r) + ":" + reqPort
	body, err = svc.cache.LoadOrCompute(r.Context(), cacheKey, func(ctx context.Context) ([]byte, error) {
		return svc.buildAggregate(ctx, reqPort)
	}, dlru.Compress(true))
	return body, errors.Trace(err)
}

// buildAggregate multicasts `//all:888/openapi.json` and merges the per-service docs into one document with one tag per
// service. It lists only the operations on the port, and prunes orphan schemas and tags.
func (svc *Service) buildAggregate(ctx context.Context, reqPort string) (body []byte, err error) {
	aggregate := &openapi.Document{
		OpenAPI: "3.1.0",
		Info: openapi.Info{
			Title:   "Microbus",
			Version: "1",
		},
		Paths: map[string]map[string]*openapi.Operation{},
		Components: &openapi.Components{
			Schemas:         map[string]*jsonschema.Schema{},
			SecuritySchemes: map[string]*openapi.SecurityScheme{},
		},
	}

	tagsByName := map[string]*openapi.Tag{}
	for r := range controlapi.NewMulticastClient(svc).ForHost("all").OpenAPI(ctx) {
		doc, status, err := r.Get()
		if err != nil {
			return nil, errors.Trace(err)
		}
		if status != 0 && status != http.StatusOK {
			return nil, errors.New("openapi fetch failed", "status", status)
		}
		if doc == nil {
			continue
		}
		hostname := doc.Info.Title
		if _, exists := tagsByName[hostname]; !exists && hostname != "" {
			tag := &openapi.Tag{Name: hostname, Description: doc.Info.Description}
			tagsByName[hostname] = tag
			aggregate.Tags = append(aggregate.Tags, tag)
		}
		// Merge paths, port-filtered and tagged.
		filterOperations(doc, reqPort)
		for path, methods := range doc.Paths {
			if aggregate.Paths[path] == nil {
				aggregate.Paths[path] = map[string]*openapi.Operation{}
			}
			for method, op := range methods {
				if hostname != "" {
					op.Tags = append(op.Tags, hostname)
				}
				aggregate.Paths[path][method] = op
			}
		}
		// Merge components.
		if doc.Components != nil {
			maps.Copy(aggregate.Components.Schemas, doc.Components.Schemas)
			maps.Copy(aggregate.Components.SecuritySchemes, doc.Components.SecuritySchemes)
		}
	}

	pruneSchemas(aggregate)

	// Prune tags whose service contributed no kept operation.
	usedTags := map[string]bool{}
	for _, methods := range aggregate.Paths {
		for _, op := range methods {
			for _, t := range op.Tags {
				usedTags[t] = true
			}
		}
	}
	keptTags := aggregate.Tags[:0]
	for _, t := range aggregate.Tags {
		if usedTags[t.Name] {
			keptTags = append(keptTags, t)
		}
	}
	aggregate.Tags = keptTags

	body, err = json.Marshal(aggregate, json.Deterministic(true))
	return body, errors.Trace(err)
}

// openAPISingle writes the document of a single microservice.
func (svc *Service) openAPISingle(w http.ResponseWriter, r *http.Request, hostname string) error {
	doc, err := svc.fetchDocument(r, hostname)
	if err != nil {
		return errors.Trace(err)
	}
	pruneSchemas(doc)
	body, err := json.Marshal(doc, json.Deterministic(true))
	if err != nil {
		return errors.Trace(err)
	}
	return writeJSON(w, body)
}

// fetchDocument returns the document of the microservice with the hostname, with only the operations on the port of the
// request. The hostname comes from the client: one that is not valid is a 400, and one that no microservice has is a 404.
func (svc *Service) fetchDocument(r *http.Request, hostname string) (doc *openapi.Document, err error) {
	hostname = strings.ToLower(hostname)
	err = httpx.ValidateHostname(hostname)
	if err != nil {
		return nil, errors.Trace(err, http.StatusBadRequest)
	}
	doc, status, err := controlapi.NewClient(svc).ForHost(hostname).OpenAPI(r.Context())
	if errors.FaultCode(err) == "undelivered" {
		return nil, errors.New("no microservice with the hostname '%s'", hostname, http.StatusNotFound)
	}
	if err != nil {
		return nil, errors.Trace(err)
	}
	if status != 0 && status != http.StatusOK {
		return nil, errors.New("openapi fetch failed", "status", status)
	}
	if doc == nil {
		return nil, errors.New("empty openapi document", http.StatusBadGateway)
	}
	filterOperations(doc, httpx.EffectivePort(r.URL))
	return doc, nil
}

// filterOperations drops the operations of the document that are on another port than the one given, and those of a type
// that the portal does not list, such as tasks.
func filterOperations(doc *openapi.Document, port string) {
	for path, methods := range doc.Paths {
		for method, op := range methods {
			if op == nil || !aggregatableFeatureType(op.XFeatureType) || !portMatches(path, port) {
				delete(methods, method)
			}
		}
		if len(methods) == 0 {
			delete(doc.Paths, path)
		}
	}
}

// aggregatableFeatureType is the whitelist of x-feature-type values the portal
// exposes. The connector's :888/openapi.json includes every type (including
// task) so internal inspectors can discover them, but the portal is a public
// surface consumed by MCP clients and LLM tool resolution - tasks would
// otherwise leak as callable tools. Each downstream consumer that should not
// see tasks runs its own whitelist; the portal's lives here.
func aggregatableFeatureType(t string) bool {
	switch t {
	case openapi.FeatureFunction, openapi.FeatureWeb, openapi.FeatureWorkflow:
		return true
	}
	return false
}

// portMatches reports whether the OpenAPI path key matches the requested port. Path keys have
// the form `/host:port/...`; a path on `:0` is treated as a wildcard that matches any port.
func portMatches(path, port string) bool {
	p := pathPort(path)
	return p == port || p == "0"
}

// pathPort extracts the port segment from a `/host:port/...` path key. Returns "" if the path
// does not match that shape.
func pathPort(path string) string {
	rest := strings.TrimPrefix(path, "/")
	host, _, _ := strings.Cut(rest, "/")
	_, port, ok := strings.Cut(host, ":")
	if !ok {
		return ""
	}
	return port
}

// pruneSchemas drops the schemas that the paths of the document do not refer to, directly or through other schemas.
func pruneSchemas(doc *openapi.Document) {
	if doc.Components == nil {
		return
	}
	kept := map[string]bool{}
	pending := schemaRefs(doc.Paths)
	for len(pending) > 0 {
		key := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		schema := doc.Components.Schemas[key]
		if schema == nil || kept[key] {
			continue
		}
		kept[key] = true
		pending = append(pending, schemaRefs(schema)...)
	}
	for key := range doc.Components.Schemas {
		if !kept[key] {
			delete(doc.Components.Schemas, key)
		}
	}
}

// schemaRefs returns the keys of the schemas that the JSON of the value refers to with a `$ref` of the form
// `#/components/schemas/<key>`.
func schemaRefs(value any) (keys []string) {
	b, err := json.Marshal(value)
	if err != nil {
		return nil // Encoding the document fails too
	}
	refs := strings.Split(string(b), `"$ref":"#/components/schemas/`)
	for _, ref := range refs[1:] {
		key, _, _ := strings.Cut(ref, `"`)
		keys = append(keys, key)
	}
	return keys
}

// claimsDigest returns a digest of the claims of the caller to use as a cache key component. Two tokens with the same
// claims share a digest, though each has an ID and times of its own. Anonymous callers map to a single shared key.
func claimsDigest(r *http.Request) string {
	actor := r.Header.Get(frame.HeaderActor)
	if actor == "" {
		return "anon"
	}
	canonical, err := lastingClaims(actor)
	if err != nil {
		canonical = []byte(actor)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// lastingClaims returns the claims of a JWT in a fixed order, without those that differ in each token that is issued.
func lastingClaims(token string) ([]byte, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.Trace(err)
	}
	var claims map[string]jsontext.Value
	err = json.Unmarshal(payload, &claims)
	if err != nil {
		return nil, errors.Trace(err)
	}
	for _, name := range []string{"jti", "iat", "nbf", "exp"} {
		delete(claims, name)
	}
	// Each value in its canonical form, so that tokens that list the keys of an object in another order share a digest
	for name, value := range claims {
		canonical := value.Clone()
		if canonical.Canonicalize() == nil {
			claims[name] = canonical
		}
	}
	canonical, err := json.Marshal(claims, json.Deterministic(true))
	if err != nil {
		return nil, errors.Trace(err)
	}
	return canonical, nil
}

// writeJSON writes the body as application/json with Cache-Control: private, no-store.
func writeJSON(w http.ResponseWriter, body []byte) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_, err := w.Write(body)
	return errors.Trace(err)
}
