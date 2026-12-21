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
	"encoding/json"
	"maps"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/control/controlapi"
	"github.com/microbus-io/fabric/coreservices/openapiportal/openapiportalapi"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/openapi"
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

	body, err = json.Marshal(aggregate)
	return body, errors.Trace(err)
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

// exploreList renders a one-line summary per service, which it takes from the document of all microservices.
func (svc *Service) exploreList(w http.ResponseWriter, r *http.Request) error {
	body, err := svc.loadAggregate(r)
	if err != nil {
		return errors.Trace(err)
	}
	var doc openapi.Document
	err = json.Unmarshal(body, &doc)
	if err != nil {
		return errors.Trace(err)
	}
	counts := map[string]int{}
	for _, methods := range doc.Paths {
		for _, op := range methods {
			for _, tag := range op.Tags {
				counts[tag]++
			}
		}
	}
	var entries []*exploreSvc
	for _, tag := range doc.Tags {
		entries = append(entries, &exploreSvc{
			Hostname:    tag.Name,
			Description: tag.Description,
			Count:       counts[tag.Name],
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Hostname < entries[j].Hostname })

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	return errors.Trace(svc.WriteResTemplate(w, "explore.html", &exploreData{Services: entries}))
}

// exploreOp is the per-operation data passed into the explore template's host view.
// Schemas are pre-marshaled to indented JSON strings so the template can drop them straight
// into a `<pre>` block.
type exploreOp struct {
	Method      string
	Path        string
	Summary     string
	Description string
	Name        string
	FeatureType string
	Parameters  []*exploreParam
	RequestBody string
	Responses   []*exploreResp
}

// exploreSvc is one row in the list view: hostname, description, and the count of operations
// the caller can reach on the requested port.
type exploreSvc struct {
	Hostname    string
	Description string
	Count       int
}

// exploreData is the unified template input for both the list view (Hostname empty,
// Services populated) and the host view (Hostname set, Operations populated). One struct
// keeps the template happy regardless of which branch runs.
type exploreData struct {
	Hostname    string
	Description string
	Services    []*exploreSvc
	Operations  []*exploreOp
}

// exploreParam describes one parameter on an operation. `In` is "query" / "path" / "header".
type exploreParam struct {
	Name        string
	In          string
	Required    bool
	Description string
	Schema      string
}

// exploreResp describes one response code on an operation. `Schema` is empty when the
// response has no JSON content (e.g. plain web responses).
type exploreResp struct {
	Code        string
	Description string
	Schema      string
}

// exploreHost fetches a single service's doc and renders its operations sorted by path
// then method.
func (svc *Service) exploreHost(w http.ResponseWriter, r *http.Request, hostname string) error {
	doc, err := svc.fetchDocument(r, hostname)
	if err != nil {
		return errors.Trace(err)
	}

	var ops []*exploreOp
	for path, methods := range doc.Paths {
		for method, op := range methods {
			ops = append(ops, buildExploreOp(doc, method, path, op))
		}
	}
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].Path != ops[j].Path {
			return ops[i].Path < ops[j].Path
		}
		return ops[i].Method < ops[j].Method
	})

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	return errors.Trace(svc.WriteResTemplate(w, "explore.html", &exploreData{
		Hostname:    doc.Info.Title,
		Description: doc.Info.Description,
		Operations:  ops,
	}))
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
	if errors.FaultCode(err) == "ack_timeout" {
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

// openAPISingle writes the document of a single microservice.
func (svc *Service) openAPISingle(w http.ResponseWriter, r *http.Request, hostname string) error {
	doc, err := svc.fetchDocument(r, hostname)
	if err != nil {
		return errors.Trace(err)
	}
	pruneSchemas(doc)
	body, err := json.Marshal(doc)
	if err != nil {
		return errors.Trace(err)
	}
	return writeJSON(w, body)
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

// buildExploreOp assembles the expanded data for one operation: parameters, request body
// schema, and per-response-code schemas. Schema $refs are followed to the underlying schema
// before marshaling so the user sees the actual shape rather than a pointer. JSON output is
// indented to drop straight into a `<pre>` block.
func buildExploreOp(doc *openapi.Document, method, path string, op *openapi.Operation) *exploreOp {
	eop := &exploreOp{
		Method:      strings.ToUpper(method),
		Path:        path,
		Summary:     op.Summary,
		Description: op.Description,
		Name:        op.XName,
		FeatureType: op.XFeatureType,
	}
	for _, p := range op.Parameters {
		if p == nil {
			continue
		}
		eop.Parameters = append(eop.Parameters, &exploreParam{
			Name:        p.Name,
			In:          p.In,
			Required:    p.Required,
			Description: p.Description,
			Schema:      schemaToJSON(doc, p.Schema),
		})
	}
	if op.RequestBody != nil {
		if media := op.RequestBody.Content["application/json"]; media != nil {
			eop.RequestBody = schemaToJSON(doc, media.Schema)
		}
	}
	codes := make([]string, 0, len(op.Responses))
	for code := range op.Responses {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	// Collapse responses with identical schemas into one row. Merged code list joined by
	// ", "; merged descriptions joined by " / ".
	bySchema := map[string]*exploreResp{}
	for _, code := range codes {
		resp := op.Responses[code]
		if resp == nil {
			continue
		}
		schema := ""
		if media := resp.Content["application/json"]; media != nil {
			schema = schemaToJSON(doc, media.Schema)
		}
		if schema != "" {
			if existing, ok := bySchema[schema]; ok {
				existing.Code += ", " + code
				if resp.Description != "" && !strings.Contains(existing.Description, resp.Description) {
					if existing.Description == "" {
						existing.Description = resp.Description
					} else {
						existing.Description += " / " + resp.Description
					}
				}
				continue
			}
		}
		er := &exploreResp{
			Code:        code,
			Description: resp.Description,
			Schema:      schema,
		}
		if schema != "" {
			bySchema[schema] = er
		}
		eop.Responses = append(eop.Responses, er)
	}
	return eop
}

// schemaToJSON returns an indented JSON sample object for a schema - what the user would
// send or receive on the wire - rather than the schema definition itself. Leaves are Go
// zero values; `$ref`s are followed recursively (cycles short-circuit at the second visit).
func schemaToJSON(doc *openapi.Document, schema *jsonschema.Schema) string {
	if schema == nil {
		return ""
	}
	var buf strings.Builder
	writeExample(&buf, doc, schema, map[string]bool{}, "")
	return buf.String()
}

// writeExample emits a sample JSON value for `schema` into `buf` with `indent` as the
// current line's leading whitespace. The walk is hand-written so property order matches
// the schema's declared order.
func writeExample(buf *strings.Builder, doc *openapi.Document, schema *jsonschema.Schema, visiting map[string]bool, indent string) {
	if schema == nil {
		buf.WriteString("null")
		return
	}
	if schema.Ref != "" {
		const prefix = "#/components/schemas/"
		if strings.HasPrefix(schema.Ref, prefix) && doc != nil && doc.Components != nil {
			key := schema.Ref[len(prefix):]
			if visiting[key] {
				buf.WriteString("null")
				return
			}
			if target, ok := doc.Components.Schemas[key]; ok && target != nil {
				visiting[key] = true
				writeExample(buf, doc, target, visiting, indent)
				delete(visiting, key)
				return
			}
		}
		buf.WriteString("null")
		return
	}
	switch schema.Type {
	case "object", "":
		writeExampleObject(buf, doc, schema, visiting, indent)
	case "array":
		writeExampleArray(buf, doc, schema, visiting, indent)
	case "string":
		// Date placeholders use Go's reference date so they read as idiomatic to anyone
		// who's seen a `time.Format` layout.
		switch schema.Format {
		case "date-time":
			buf.WriteString(`"2006-01-02T15:04:05Z"`)
		case "date":
			buf.WriteString(`"2006-01-02"`)
		default:
			buf.WriteString(`"string"`)
		}
	case "integer":
		buf.WriteString("0")
	case "number":
		buf.WriteString("0")
	case "boolean":
		buf.WriteString("false")
	case "null":
		buf.WriteString("null")
	default:
		buf.WriteString("null")
	}
}

// writeExampleObject walks the schema's declared properties in order and emits one indented
// `"key": <value>` line per property. When no fixed properties are declared but
// `additionalProperties` is, a single placeholder entry under `"key"` shows the value shape.
func writeExampleObject(buf *strings.Builder, doc *openapi.Document, schema *jsonschema.Schema, visiting map[string]bool, indent string) {
	type kv struct {
		key    string
		schema *jsonschema.Schema
	}
	var pairs []kv
	if schema.Properties != nil {
		for p := schema.Properties.Oldest(); p != nil; p = p.Next() {
			pairs = append(pairs, kv{p.Key, p.Value})
		}
	}
	if len(pairs) == 0 {
		for _, value := range schema.PatternProperties { // The values of a map with integer keys
			pairs = append(pairs, kv{"0", value})
			break
		}
	}
	if len(pairs) == 0 && schema.AdditionalProperties != nil {
		pairs = append(pairs, kv{"key", schema.AdditionalProperties})
	}
	if len(pairs) == 0 {
		buf.WriteString("{}")
		return
	}
	buf.WriteString("{\n")
	inner := indent + "  "
	for i, p := range pairs {
		buf.WriteString(inner)
		kb, _ := json.Marshal(p.key)
		buf.Write(kb)
		buf.WriteString(": ")
		writeExample(buf, doc, p.schema, visiting, inner)
		if i < len(pairs)-1 {
			buf.WriteByte(',')
		}
		buf.WriteByte('\n')
	}
	buf.WriteString(indent)
	buf.WriteByte('}')
}

// writeExampleArray emits a single-element array showing the item shape, or `[]` when no
// item schema is declared.
func writeExampleArray(buf *strings.Builder, doc *openapi.Document, schema *jsonschema.Schema, visiting map[string]bool, indent string) {
	if schema.Items == nil {
		buf.WriteString("[]")
		return
	}
	buf.WriteString("[\n")
	inner := indent + "  "
	buf.WriteString(inner)
	writeExample(buf, doc, schema.Items, visiting, inner)
	buf.WriteByte('\n')
	buf.WriteString(indent)
	buf.WriteByte(']')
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
	var claims map[string]json.RawMessage // Raw, since large numbers lose digits when decoded
	err = json.Unmarshal(payload, &claims)
	if err != nil {
		return nil, errors.Trace(err)
	}
	for _, name := range []string{"jti", "iat", "nbf", "exp"} {
		delete(claims, name)
	}
	canonical, err := json.Marshal(claims)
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
