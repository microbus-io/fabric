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
Package toolschema offers an endpoint as a tool to an LLM or an MCP client, from the endpoint's operation in an OpenAPI
document such as [openapi.Render] makes.

[TakesObject] tells whether the endpoint can be a tool. [Input] and [Output] return the JSON Schemas of its arguments and
its reply. [QueryArguments] and [SplitArguments] split the arguments of a call between the query and the body of the
request, and [TakeAttachments] takes the images and other files out of the reply.

The functions do not change the document. The schemas that they return share data with it, so do not modify a schema that
is in use, nor the document.
*/
package toolschema

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/openapi"
)

const (
	componentPrefix = "#/components/schemas/"
	defPrefix       = "#/$defs/"
)

// TakesObject reports whether the operation's input can be a JSON object, as the arguments of a tool call always are. An
// operation whose JSON request body is a list or a scalar cannot be called as a tool. One without a JSON request body can,
// and so can one whose body has a schema that names no type, such as that of an any.
func TakesObject(doc *openapi.Document, op *openapi.Operation) bool {
	body := bodySchema(doc, op)
	if body == nil {
		return true
	}
	return body.Type == "object" || body.Type == "" && body.Ref == "" && !isBoolean(body, false)
}

/*
Input returns the JSON Schema of the input of an operation. Call it only if [TakesObject] is true of the operation.

The schema is of an object whose properties are the operation's parameters, followed by the fields of its JSON request
body, if there is one, each in their order. If a parameter and a field have the same name, the property is that of the
field. The path parameters of a workflow are left out, since they are not fields of its state. If there are both
parameters and a body, so are the limits that the body sets on the number and the names of its fields.

The schema stands on its own: the types it refers to are inlined, other than recursive ones, which are under its $defs.
*/
func Input(doc *openapi.Document, op *openapi.Operation) *jsonschema.Schema {
	input := parametersSchema(op)
	body := bodySchema(doc, op)
	if body != nil {
		input = merge(input, body)
	}
	in := &inliner{
		doc:       doc,
		recursive: map[string]bool{},
		defs:      jsonschema.Definitions{},
	}
	schema := in.inline(input)
	if isBoolean(schema, true) {
		schema = &jsonschema.Schema{} // Admits any input too, but can be given a type
	}
	if schema.Type == "" {
		schema.Type = "object"
	}
	if len(in.defs) > 0 {
		schema.Definitions = in.defs
	}
	return schema
}

// QueryArguments returns the names of the arguments of an operation that a call sends in the query of its request, to give
// to [SplitArguments]. They are the parameters of the operation that its JSON request body has no field for, those in its
// path included, other than the path parameters of a workflow. There are none if the operation has no JSON request body,
// since a call then sends all its arguments in the body.
func QueryArguments(doc *openapi.Document, op *openapi.Operation) (names []string) {
	body := bodySchema(doc, op)
	if body == nil {
		return nil
	}
	for pair := parametersSchema(op).Properties.Oldest(); pair != nil; pair = pair.Next() {
		if body.Properties != nil {
			_, ok := body.Properties.Get(pair.Key)
			if ok {
				continue
			}
		}
		names = append(names, pair.Key)
	}
	return names
}

// SplitArguments splits the arguments of a tool call, a JSON object, between the query and the body of its request. The
// query gets the queryArguments, which are those that [QueryArguments] returned, and the body gets the rest. A query
// argument that is null, or an empty list or object, is taken for not given. Without queryArguments, the body is the
// arguments as they are, without a check. Otherwise, arguments that are neither a JSON object nor null, or that repeat a
// name, are an error.
func SplitArguments(arguments jsontext.Value, queryArguments []string) (query url.Values, body jsontext.Value, err error) {
	if len(queryArguments) == 0 {
		return nil, arguments, nil
	}
	var inBody map[string]jsontext.Value
	err = json.Unmarshal(arguments, &inBody)
	if err != nil {
		return nil, nil, errors.Trace(err)
	}
	inQuery := map[string]jsontext.Value{}
	for _, name := range queryArguments {
		value, ok := inBody[name]
		if ok && string(value) != "null" {
			inQuery[name] = value
		}
		delete(inBody, name)
	}
	query, err = httpx.EncodeDeepObject(inQuery)
	if err != nil {
		return nil, nil, errors.Trace(err)
	}
	body, err = json.Marshal(inBody, json.Deterministic(true))
	if err != nil {
		return nil, nil, errors.Trace(err)
	}
	return query, body, nil
}

// Output returns the JSON Schema of the JSON that an operation returns when it succeeds, or nil if the document does not
// describe any, as for a web handler. The schema need not be of an object. It stands on its own: the types it refers to are
// inlined, other than recursive ones, which are under its $defs.
func Output(doc *openapi.Document, op *openapi.Operation) *jsonschema.Schema {
	res := op.Responses["2XX"]
	if res == nil {
		return nil
	}
	output := contentSchema(doc, res.Content)
	if output == nil {
		return nil
	}
	in := &inliner{
		doc:       doc,
		recursive: map[string]bool{},
		defs:      jsonschema.Definitions{},
	}
	schema := in.inline(output)
	if len(in.defs) > 0 {
		schema.Definitions = in.defs
	}
	return schema
}

// isBoolean reports whether the schema is the given boolean: true admits any value, and false none.
func isBoolean(schema *jsonschema.Schema, value bool) bool {
	b, err := json.Marshal(schema)
	return err == nil && string(b) == strconv.FormatBool(value)
}

// merge returns the schema of an object that has the properties of both schemas. What the body allows of its properties as a
// whole is left out, since it does not hold for the parameters beside them.
func merge(parameters *jsonschema.Schema, body *jsonschema.Schema) *jsonschema.Schema {
	if parameters.Properties.Len() == 0 {
		return body
	}
	merged := jsonschema.Schema{} // Admits any input too, but can be given properties
	if !isBoolean(body, true) {
		merged = *body
	}
	merged.Properties = jsonschema.NewProperties()
	for _, schema := range []*jsonschema.Schema{parameters, body} {
		if schema.Properties == nil {
			continue
		}
		for pair := schema.Properties.Oldest(); pair != nil; pair = pair.Next() {
			merged.Properties.Set(pair.Key, pair.Value)
		}
	}
	merged.MinProperties = nil
	merged.MaxProperties = nil
	merged.PropertyNames = nil
	merged.Required = nil
	for _, name := range slices.Concat(parameters.Required, body.Required) {
		if !slices.Contains(merged.Required, name) { // JSON Schema requires them to be unique
			merged.Required = append(merged.Required, name)
		}
	}
	return &merged
}

// bodySchema returns the schema of the operation's request body, or nil if it has none. The description of the body, which
// the document holds beside the schema, takes the place of the description of its type.
func bodySchema(doc *openapi.Document, op *openapi.Operation) *jsonschema.Schema {
	if op.RequestBody == nil {
		return nil
	}
	schema := contentSchema(doc, op.RequestBody.Content)
	if schema == nil || op.RequestBody.Description == "" || isBoolean(schema, false) {
		return schema
	}
	described := jsonschema.Schema{} // Admits any input too, but can be given a description
	if !isBoolean(schema, true) {
		described = *schema
	}
	described.Description = op.RequestBody.Description
	return &described
}

// contentSchema returns the schema of the JSON of a request or a response, or nil if it has none. A reference is followed
// to the type it names.
func contentSchema(doc *openapi.Document, content map[string]*openapi.MediaType) *jsonschema.Schema {
	media := content["application/json"]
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

// parametersSchema returns the schema of an object whose properties are the operation's parameters. Those in the path of a
// workflow are left out, since they are not fields of its state.
func parametersSchema(op *openapi.Operation) *jsonschema.Schema {
	schema := &jsonschema.Schema{
		Type:       "object",
		Properties: jsonschema.NewProperties(),
	}
	for _, p := range op.Parameters {
		if p == nil || p.Name == "" {
			continue
		}
		if op.XFeatureType == openapi.FeatureWorkflow && p.In == "path" {
			continue
		}
		prop := jsonschema.Schema{Type: "string"}
		if p.Schema != nil {
			prop = *p.Schema
		}
		if prop.Description == "" {
			prop.Description = p.Description
		}
		schema.Properties.Set(p.Name, &prop)
		if p.Required {
			schema.Required = append(schema.Required, p.Name)
		}
	}
	return schema
}

// inliner replaces the references of a schema to the components of an OpenAPI document.
type inliner struct {
	doc       *openapi.Document
	recursive map[string]bool        // Whether a component refers to itself, directly or through others, by key
	defs      jsonschema.Definitions // The recursive components that the schema refers to, by key
}

// inline returns a copy of the schema in which each reference to a component is replaced by the component, or if it is
// recursive, by a reference to $defs. The keywords beside a reference are kept.
func (in *inliner) inline(schema *jsonschema.Schema) *jsonschema.Schema {
	copied := mapSubschemas(schema, in.inline)
	target := component(in.doc, schema.Ref)
	if target == nil {
		return copied
	}
	key := strings.TrimPrefix(schema.Ref, componentPrefix)
	if in.isRecursive(key) {
		if _, ok := in.defs[key]; !ok {
			in.defs[key] = nil // Stops the recursion
			in.defs[key] = in.inline(target)
		}
		copied.Ref = defPrefix + escapePointer(key)
		return copied
	}
	inlined := in.inline(target)
	copied.Ref = ""
	override(inlined, copied)
	return inlined
}

// isRecursive reports whether the component refers to itself, directly or through others.
func (in *inliner) isRecursive(key string) bool {
	recursive, ok := in.recursive[key]
	if ok {
		return recursive
	}
	seen := map[string]bool{}
	pending := []string{key}
	for len(pending) > 0 && !seen[key] {
		next := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, ref := range referredKeys(in.doc, in.doc.Components.Schemas[next]) {
			if !seen[ref] {
				seen[ref] = true
				pending = append(pending, ref)
			}
		}
	}
	in.recursive[key] = seen[key]
	return seen[key]
}

// referredKeys returns the keys of the components that the schema refers to directly.
func referredKeys(doc *openapi.Document, schema *jsonschema.Schema) (keys []string) {
	if component(doc, schema.Ref) != nil {
		keys = append(keys, strings.TrimPrefix(schema.Ref, componentPrefix))
	}
	mapSubschemas(schema, func(sub *jsonschema.Schema) *jsonschema.Schema {
		keys = append(keys, referredKeys(doc, sub)...)
		return sub
	})
	return keys
}

// component returns the component of the document that ref refers to, or nil if there is none.
func component(doc *openapi.Document, ref string) *jsonschema.Schema {
	key, ok := strings.CutPrefix(ref, componentPrefix)
	if !ok || doc == nil || doc.Components == nil {
		return nil
	}
	return doc.Components.Schemas[key]
}

// mapSubschemas returns a copy of the schema in which each schema directly nested in it is replaced by f of it.
func mapSubschemas(schema *jsonschema.Schema, f func(*jsonschema.Schema) *jsonschema.Schema) *jsonschema.Schema {
	copied := *schema
	for _, sub := range []**jsonschema.Schema{
		&copied.Not, &copied.If, &copied.Then, &copied.Else, &copied.Items, &copied.Contains,
		&copied.AdditionalProperties, &copied.PropertyNames, &copied.ContentSchema,
	} {
		if *sub != nil {
			*sub = f(*sub)
		}
	}
	for _, list := range []*[]*jsonschema.Schema{
		&copied.AllOf, &copied.AnyOf, &copied.OneOf, &copied.PrefixItems,
	} {
		*list = slices.Clone(*list)
		for i := range *list {
			(*list)[i] = f((*list)[i])
		}
	}
	for _, dict := range []*map[string]*jsonschema.Schema{
		&copied.DependentSchemas, &copied.PatternProperties,
	} {
		*dict = maps.Clone(*dict)
		for k := range *dict {
			(*dict)[k] = f((*dict)[k])
		}
	}
	if schema.Properties != nil {
		copied.Properties = jsonschema.NewProperties()
		for pair := schema.Properties.Oldest(); pair != nil; pair = pair.Next() {
			copied.Properties.Set(pair.Key, f(pair.Value))
		}
	}
	return &copied
}

// override sets in the schema the keywords that are set in the other.
func override(schema *jsonschema.Schema, other *jsonschema.Schema) {
	to := reflect.ValueOf(schema).Elem()
	from := reflect.ValueOf(other).Elem()
	for i := range from.NumField() {
		if from.Type().Field(i).IsExported() && !from.Field(i).IsZero() {
			to.Field(i).Set(from.Field(i))
		}
	}
}

// escapePointer escapes a key for use in a JSON pointer in the fragment of a URL. The key of a generic type holds
// brackets and slashes.
func escapePointer(key string) string {
	key = strings.ReplaceAll(key, "~", "~0")
	key = strings.ReplaceAll(key, "/", "~1")
	return url.PathEscape(key)
}
