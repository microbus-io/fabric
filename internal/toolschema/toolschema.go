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

// Package toolschema describes the input of an endpoint offered as a tool to an LLM or an MCP client, as a JSON Schema
// derived from the endpoint's operation in an OpenAPI document.
package toolschema

import (
	"encoding/json"
	"maps"
	"net/url"
	"strings"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/openapi"
)

const (
	componentPrefix = "#/components/schemas/"
	defPrefix       = "#/$defs/"
)

// TakesObject reports whether the operation's input can be a JSON object, as the arguments of a tool call always are.
// An operation whose request body is a list or a scalar cannot be called as a tool.
func TakesObject(doc *openapi.Document, op *openapi.Operation) bool {
	body := bodySchema(doc, op)
	return body == nil || body.Ref == "" && (body.Type == "" || body.Type == "object")
}

// Input returns the JSON Schema of the input of an operation that TakesObject. It is the schema of the request body, or
// if there is none, an object whose properties are the operation's parameters. The schema is of type "object" and
// stands on its own: the types it refers to are inlined, other than recursive ones, which are under its $defs.
func Input(doc *openapi.Document, op *openapi.Operation) (schema map[string]any, err error) {
	var input any
	body := bodySchema(doc, op)
	if body != nil {
		input, err = decode(body)
	} else {
		input, err = parametersSchema(op)
	}
	if err != nil {
		return nil, errors.Trace(err)
	}
	in := &inliner{
		doc:        doc,
		components: map[string]any{},
		recursive:  map[string]bool{},
		defs:       map[string]any{},
	}
	inlined, err := in.inline(input)
	if err != nil {
		return nil, errors.Trace(err)
	}
	schema, ok := inlined.(map[string]any)
	if !ok {
		schema = map[string]any{} // A schema of true admits any input
	}
	if schema["type"] == nil {
		schema["type"] = "object"
	}
	if len(in.defs) > 0 {
		schema["$defs"] = in.defs
	}
	return schema, nil
}

// bodySchema returns the schema of the operation's request body, or nil if it has none. A reference is followed to the
// type it names.
func bodySchema(doc *openapi.Document, op *openapi.Operation) *jsonschema.Schema {
	if op.RequestBody == nil {
		return nil
	}
	media := op.RequestBody.Content["application/json"]
	if media == nil {
		return nil
	}
	schema := media.Schema
	seen := map[string]bool{}
	for schema != nil && !seen[schema.Ref] {
		seen[schema.Ref] = true
		target := component(doc, schema.Ref)
		if target == nil {
			break
		}
		schema = target
	}
	return schema
}

// parametersSchema returns the schema of an object whose properties are the operation's parameters.
func parametersSchema(op *openapi.Operation) (schema map[string]any, err error) {
	props := map[string]any{}
	var required []any
	for _, p := range op.Parameters {
		if p == nil || p.Name == "" {
			continue
		}
		var prop any = map[string]any{"type": "string"}
		if p.Schema != nil {
			prop, err = decode(p.Schema)
			if err != nil {
				return nil, errors.Trace(err)
			}
		}
		if m, ok := prop.(map[string]any); ok && p.Description != "" && m["description"] == nil {
			m["description"] = p.Description
		}
		props[p.Name] = prop
		if p.Required {
			required = append(required, p.Name)
		}
	}
	schema = map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema, nil
}

// inliner replaces the references of a schema to the components of an OpenAPI document.
type inliner struct {
	doc        *openapi.Document
	components map[string]any  // Decoded, by key
	recursive  map[string]bool // Whether a component refers to itself, directly or through others, by key
	defs       map[string]any  // The recursive components that the schema refers to, by key
}

// inline returns a copy of the decoded schema v in which each reference to a component is replaced by the component, or
// if it is recursive, by a reference to $defs. The keywords beside a reference are kept.
func (in *inliner) inline(v any) (result any, err error) {
	switch t := v.(type) {
	case map[string]any:
		copied := make(map[string]any, len(t))
		key := componentKey(in.doc, t)
		for k, val := range t {
			if k == "$ref" && key != "" {
				continue
			}
			copied[k], err = in.inline(val)
			if err != nil {
				return nil, errors.Trace(err)
			}
		}
		if key == "" {
			return copied, nil
		}
		target, err := in.component(key)
		if err != nil {
			return nil, errors.Trace(err)
		}
		recursive, err := in.isRecursive(key)
		if err != nil {
			return nil, errors.Trace(err)
		}
		if recursive {
			if _, ok := in.defs[key]; !ok {
				in.defs[key] = nil // Stops the recursion
				in.defs[key], err = in.inline(target)
				if err != nil {
					return nil, errors.Trace(err)
				}
			}
			copied["$ref"] = defPrefix + escapePointer(key)
			return copied, nil
		}
		inlined, err := in.inline(target)
		if err != nil {
			return nil, errors.Trace(err)
		}
		m, ok := inlined.(map[string]any)
		if !ok {
			return inlined, nil
		}
		maps.Copy(m, copied)
		return m, nil
	case []any:
		copied := make([]any, len(t))
		for i := range t {
			copied[i], err = in.inline(t[i])
			if err != nil {
				return nil, errors.Trace(err)
			}
		}
		return copied, nil
	default:
		return v, nil
	}
}

// component returns the decoded component of the key.
func (in *inliner) component(key string) (v any, err error) {
	v, ok := in.components[key]
	if ok {
		return v, nil
	}
	v, err = decode(in.doc.Components.Schemas[key])
	if err != nil {
		return nil, errors.Trace(err)
	}
	in.components[key] = v
	return v, nil
}

// isRecursive reports whether the component refers to itself, directly or through others.
func (in *inliner) isRecursive(key string) (recursive bool, err error) {
	recursive, ok := in.recursive[key]
	if ok {
		return recursive, nil
	}
	seen := map[string]bool{}
	pending := []string{key}
	for len(pending) > 0 && !seen[key] {
		next := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		v, err := in.component(next)
		if err != nil {
			return false, errors.Trace(err)
		}
		for _, ref := range referredKeys(in.doc, v) {
			if !seen[ref] {
				seen[ref] = true
				pending = append(pending, ref)
			}
		}
	}
	in.recursive[key] = seen[key]
	return seen[key], nil
}

// referredKeys returns the keys of the components that the decoded schema v refers to directly.
func referredKeys(doc *openapi.Document, v any) (keys []string) {
	switch t := v.(type) {
	case map[string]any:
		key := componentKey(doc, t)
		if key != "" {
			keys = append(keys, key)
		}
		for _, val := range t {
			keys = append(keys, referredKeys(doc, val)...)
		}
	case []any:
		for _, val := range t {
			keys = append(keys, referredKeys(doc, val)...)
		}
	}
	return keys
}

// componentKey returns the key of the component that the decoded schema refers to, or an empty string if it is not a
// reference to a component of the document.
func componentKey(doc *openapi.Document, schema map[string]any) string {
	ref, _ := schema["$ref"].(string)
	if component(doc, ref) == nil {
		return ""
	}
	return strings.TrimPrefix(ref, componentPrefix)
}

// component returns the component of the document that ref refers to, or nil if there is none.
func component(doc *openapi.Document, ref string) *jsonschema.Schema {
	key, ok := strings.CutPrefix(ref, componentPrefix)
	if !ok || doc == nil || doc.Components == nil {
		return nil
	}
	return doc.Components.Schemas[key]
}

// decode returns the schema as decoded JSON.
func decode(schema *jsonschema.Schema) (v any, err error) {
	b, err := json.Marshal(schema)
	if err != nil {
		return nil, errors.Trace(err)
	}
	err = json.Unmarshal(b, &v)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return v, nil
}

// escapePointer escapes a key for use in a JSON pointer in the fragment of a URL. The key of a generic type holds
// brackets and slashes.
func escapePointer(key string) string {
	key = strings.ReplaceAll(key, "~", "~0")
	key = strings.ReplaceAll(key, "/", "~1")
	return url.PathEscape(key)
}
