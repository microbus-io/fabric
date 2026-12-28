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
	"encoding/json/v2"
	"net/http"
	"sort"
	"strings"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/openapi"
)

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
