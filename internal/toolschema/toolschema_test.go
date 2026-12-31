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

package toolschema

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/openapi"
)

// document returns an OpenAPI document with the given components, each in JSON.
func document(t *testing.T, components map[string]string) *openapi.Document {
	doc := &openapi.Document{
		Components: &openapi.Components{
			Schemas: map[string]*jsonschema.Schema{},
		},
	}
	for key, component := range components {
		schema := &jsonschema.Schema{}
		testarossa.NoError(t, json.Unmarshal([]byte(component), schema))
		doc.Components.Schemas[key] = schema
	}
	return doc
}

// operation returns an operation whose request body has the given schema, in JSON.
func operation(t *testing.T, body string) *openapi.Operation {
	schema := &jsonschema.Schema{}
	testarossa.NoError(t, json.Unmarshal([]byte(body), schema))
	return &openapi.Operation{
		RequestBody: &openapi.RequestBody{
			Content: map[string]*openapi.MediaType{
				"application/json": {
					Schema: schema,
				},
			},
		},
	}
}

// equalJSON checks that the schema of the operation's input is the expected JSON.
func equalJSON(t *testing.T, expected string, doc *openapi.Document, op *openapi.Operation) {
	assert := testarossa.For(t)
	assert.True(TakesObject(doc, op))
	b, err := json.Marshal(Input(doc, op))
	assert.NoError(err)
	var expectedValue, actualValue any
	assert.NoError(json.Unmarshal([]byte(expected), &expectedValue))
	assert.NoError(json.Unmarshal(b, &actualValue))
	assert.Equal(expectedValue, actualValue)
}

func TestToolSchema_TakesObject(t *testing.T) {
	t.Parallel()
	doc := document(t, map[string]string{
		"Object":  `{"type":"object"}`,
		"List":    `{"type":"array","items":{"type":"string"}}`,
		"ToList":  `{"$ref":"#/components/schemas/List"}`,
		"LoopA":   `{"$ref":"#/components/schemas/LoopB"}`,
		"LoopB":   `{"$ref":"#/components/schemas/LoopA"}`,
		"Nothing": `false`,
	})
	for body, expected := range map[string]bool{
		`{"type":"object"}`: true,
		`{"examples":[{}]}`: true,
		`true`:              true,
		`false`:             false,
		`{"$ref":"#/components/schemas/Nothing"}`: false,
		`{"$ref":"#/components/schemas/Object"}`:  true,
		`{"type":"array"}`:                        false,
		`{"type":"string"}`:                       false,
		`{"$ref":"#/components/schemas/ToList"}`:  false,
		`{"$ref":"#/components/schemas/LoopA"}`:   false,
		`{"$ref":"#/components/schemas/Missing"}`: false,
	} {
		testarossa.Equal(t, expected, TakesObject(doc, operation(t, body)), body)
	}
	testarossa.True(t, TakesObject(doc, &openapi.Operation{}))
}

func TestToolSchema_Input(t *testing.T) {
	t.Parallel()

	t.Run("description_of_body", func(t *testing.T) {
		doc := document(t, map[string]string{
			"IN":   `{"type":"object","description":"Type","additionalProperties":{"type":"string"}}`,
			"Any":  `true`,
			"Node": `{"type":"object","properties":{"next":{"$ref":"#/components/schemas/Node"}}}`,
		})
		op := operation(t, `{"$ref":"#/components/schemas/IN"}`)
		equalJSON(t, `{"type":"object","description":"Type","additionalProperties":{"type":"string"}}`, doc, op)
		op.RequestBody.Description = "Labels by name"
		equalJSON(t, `{"type":"object","description":"Labels by name","additionalProperties":{"type":"string"}}`, doc, op)
		testarossa.Equal(t, "Type", doc.Components.Schemas["IN"].Description) // The document is not changed

		op.Parameters = []*openapi.Parameter{{Name: "id", In: "query", Schema: &jsonschema.Schema{Type: "string"}}}
		equalJSON(t, `{"type":"object","description":"Labels by name","additionalProperties":{"type":"string"},
			"properties":{"id":{"type":"string"}}}`, doc, op)

		op = operation(t, `{"$ref":"#/components/schemas/Any"}`)
		op.RequestBody.Description = "Anything"
		equalJSON(t, `{"type":"object","description":"Anything"}`, doc, op)

		op = operation(t, `{"$ref":"#/components/schemas/Node"}`)
		op.RequestBody.Description = "First node"
		equalJSON(t, `{"type":"object","description":"First node","properties":{"next":{"$ref":"#/$defs/Node"}},
			"$defs":{"Node":{"type":"object","properties":{"next":{"$ref":"#/$defs/Node"}}}}}`, doc, op)
	})

	t.Run("nested_types", func(t *testing.T) {
		doc := document(t, map[string]string{
			"IN":    `{"$ref":"#/components/schemas/Outer"}`,
			"Outer": `{"type":"object","properties":{"list":{"type":"array","items":{"$ref":"#/components/schemas/Inner"}}}}`,
			"Inner": `{"type":"object","description":"Type","properties":{"name":{"type":"string"}}}`,
		})
		equalJSON(t, `{"type":"object","properties":{"list":{"type":"array","items":
			{"type":"object","description":"Type","properties":{"name":{"type":"string"}}}}}}`,
			doc, operation(t, `{"$ref":"#/components/schemas/IN"}`))
	})

	t.Run("keywords_beside_reference", func(t *testing.T) {
		doc := document(t, map[string]string{
			"Inner": `{"type":"object","description":"Type"}`,
		})
		equalJSON(t, `{"type":"object","properties":{"x":{"type":"object","description":"Field"}}}`,
			doc, operation(t, `{"type":"object","properties":{"x":{"$ref":"#/components/schemas/Inner","description":"Field"}}}`))
	})

	t.Run("every_keyword", func(t *testing.T) {
		doc := document(t, map[string]string{
			"Leaf": `{"type":"string"}`,
		})
		body := `{"type":"object",
			"properties":{"a":REF},"patternProperties":{"^b":REF},"additionalProperties":REF,"propertyNames":REF,
			"dependentSchemas":{"c":REF},"allOf":[REF],"anyOf":[REF],"oneOf":[REF],"not":REF,"if":REF,"then":REF,"else":REF,
			"prefixItems":[REF],"items":REF,"contains":REF,"contentSchema":REF}`
		equalJSON(t, strings.ReplaceAll(body, "REF", `{"type":"string"}`),
			doc, operation(t, strings.ReplaceAll(body, "REF", `{"$ref":"#/components/schemas/Leaf"}`)))
	})

	t.Run("document_and_order_are_kept", func(t *testing.T) {
		assert := testarossa.For(t)
		doc := document(t, map[string]string{
			"IN":    `{"type":"object","properties":{"z":{"$ref":"#/components/schemas/Point"},"a":{"type":"string"}}}`,
			"Point": `{"type":"object","properties":{"y":{"type":"integer"},"x":{"type":"integer"}}}`,
		})
		before, err := json.Marshal(doc, json.Deterministic(true))
		assert.NoError(err)
		schema, err := json.Marshal(Input(doc, operation(t, `{"$ref":"#/components/schemas/IN"}`)))
		assert.NoError(err)
		assert.Equal(`{"properties":{"z":{"properties":{"y":{"type":"integer"},"x":{"type":"integer"}},"type":"object"},`+
			`"a":{"type":"string"}},"type":"object"}`, string(schema))
		after, err := json.Marshal(doc, json.Deterministic(true))
		assert.NoError(err)
		assert.Equal(string(before), string(after))
	})

	t.Run("any_input", func(t *testing.T) {
		doc := document(t, nil)
		equalJSON(t, `{"type":"object","examples":[{}]}`, doc, operation(t, `{"examples":[{}]}`))
		equalJSON(t, `{"type":"object"}`, doc, operation(t, `true`))
	})

	t.Run("parameters", func(t *testing.T) {
		doc := document(t, map[string]string{
			"Node": `{"type":"object","properties":{"next":{"$ref":"#/components/schemas/Node"}}}`,
		})
		op := &openapi.Operation{
			Parameters: []*openapi.Parameter{
				{Name: "x", In: "query", Schema: &jsonschema.Schema{Type: "integer"}, Required: true},
				{Name: "y", In: "query", Description: "The y arg"},
				{Name: "z", In: "query", Schema: &jsonschema.Schema{Ref: "#/components/schemas/Node"}, Description: "The z arg"},
			},
		}
		equalJSON(t, `{"type":"object","required":["x"],"properties":{
			"x":{"type":"integer"},
			"y":{"type":"string","description":"The y arg"},
			"z":{"$ref":"#/$defs/Node","description":"The z arg"}
		},"$defs":{"Node":{"type":"object","properties":{"next":{"$ref":"#/$defs/Node"}}}}}`, doc, op)
	})

	t.Run("parameters_and_body", func(t *testing.T) {
		doc := document(t, map[string]string{
			"IN":   `{"$ref":"#/components/schemas/Node"}`,
			"Node": `{"type":"object","required":["name"],"properties":{"name":{"type":"string"},"next":{"$ref":"#/components/schemas/Node"}}}`,
		})
		for body, expected := range map[string]string{
			`{"$ref":"#/components/schemas/IN"}`: `{"type":"object","required":["id","name"],"properties":{
				"id":{"type":"string"},"x":{"type":"boolean"},"name":{"type":"string"},"next":{"$ref":"#/$defs/Node"}},
				"$defs":{"Node":{"type":"object","required":["name"],"properties":{
				"name":{"type":"string"},"next":{"$ref":"#/$defs/Node"}}}}}`,
			`{"type":"object","additionalProperties":{"type":"string"}}`: `{"type":"object","additionalProperties":{"type":"string"},
				"required":["id"],"properties":{"id":{"type":"string"},"x":{"type":"boolean"}}}`,
			`true`: `{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"x":{"type":"boolean"}}}`,
		} {
			op := operation(t, body)
			op.Parameters = []*openapi.Parameter{
				{Name: "id", In: "path", Schema: &jsonschema.Schema{Type: "string"}, Required: true},
				{Name: "x", In: "query", Schema: &jsonschema.Schema{Type: "boolean"}},
			}
			equalJSON(t, expected, doc, op)
		}
	})

	t.Run("parameter_required_in_body_too", func(t *testing.T) {
		assert := testarossa.For(t)
		doc := document(t, nil)
		op := operation(t, `{"type":"object","required":["x","id","name"],"properties":{
			"id":{"type":"integer"},"name":{"type":"string"},"x":{"type":"string"}}}`)
		op.Parameters = []*openapi.Parameter{
			{Name: "id", In: "path", Schema: &jsonschema.Schema{Type: "string"}, Required: true},
		}
		assert.Equal([]string{"id", "x", "name"}, Input(doc, op).Required)
	})

	t.Run("limits_of_map_beside_parameters", func(t *testing.T) {
		doc := document(t, nil)
		body := `{"type":"object","minProperties":1,"maxProperties":1,"propertyNames":{"maxLength":1},
			"additionalProperties":{"type":"string","maxLength":3}}`
		op := operation(t, body)
		equalJSON(t, body, doc, op)
		op.Parameters = []*openapi.Parameter{
			{Name: "id", In: "path", Schema: &jsonschema.Schema{Type: "string"}, Required: true},
		}
		equalJSON(t, `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}},
			"additionalProperties":{"type":"string","maxLength":3}}`, doc, op)
	})

	t.Run("recursive_types", func(t *testing.T) {
		doc := document(t, map[string]string{
			// A recursive type at the root is an object in place, not a reference
			"Node": `{"type":"object","properties":{
				"children":{"type":"array","items":{"$ref":"#/components/schemas/Node"}},
				"leaf":{"$ref":"#/components/schemas/Leaf"}}}`,
			"Leaf": `{"type":"object"}`,
		})
		node := `{"type":"object","properties":{"children":{"type":"array","items":{"$ref":"#/$defs/Node"}},"leaf":{"type":"object"}}`
		equalJSON(t, node+`,"$defs":{"Node":`+node+`}}}`,
			doc, operation(t, `{"$ref":"#/components/schemas/Node"}`))
	})

	t.Run("escaped_key", func(t *testing.T) {
		doc := document(t, map[string]string{
			"Page[a/b.C]": `{"type":"object","properties":{"next":{"$ref":"#/components/schemas/Page[a/b.C]"}}}`,
		})
		equalJSON(t, `{"type":"object","properties":{"next":{"$ref":"#/$defs/Page%5Ba~1b.C%5D"}},
			"$defs":{"Page[a/b.C]":{"type":"object","properties":{"next":{"$ref":"#/$defs/Page%5Ba~1b.C%5D"}}}}}`,
			doc, operation(t, `{"$ref":"#/components/schemas/Page[a/b.C]"}`))
	})

	t.Run("types_that_refer_to_each_other", func(t *testing.T) {
		assert := testarossa.For(t)
		// Writing the types out along each path takes a size that is factorial in their number
		const n = 12
		components := map[string]string{}
		for i := range n {
			props := ""
			for j := range n {
				if j > 0 {
					props += ","
				}
				props += fmt.Sprintf(`"p%d":{"$ref":"#/components/schemas/T%d"}`, j, j)
			}
			components[fmt.Sprintf("T%d", i)] = `{"type":"object","properties":{` + props + `}}`
		}
		doc := document(t, components)
		schema := Input(doc, operation(t, `{"$ref":"#/components/schemas/T0"}`))
		assert.Len(schema.Definitions, n)
		b, err := json.Marshal(schema)
		assert.NoError(err)
		assert.True(len(b) < 10000, len(b))
		assert.NotContains(string(b), "#/components/")
	})
}

func TestToolSchema_Output(t *testing.T) {
	t.Parallel()
	doc := document(t, map[string]string{
		"OUT":   `{"$ref":"#/components/schemas/Outer"}`,
		"Outer": `{"type":"object","properties":{"list":{"type":"array","items":{"$ref":"#/components/schemas/Inner"}}}}`,
		"Inner": `{"type":"string"}`,
		"Node":  `{"type":"object","properties":{"next":{"$ref":"#/components/schemas/Node"}}}`,
		"Empty": `{"type":"object","properties":{}}`,
	})
	for schema, expected := range map[string]string{
		`{"$ref":"#/components/schemas/OUT"}`:                            `{"type":"object","properties":{"list":{"type":"array","items":{"type":"string"}}}}`,
		`{"$ref":"#/components/schemas/Empty"}`:                          `{"type":"object","properties":{}}`,
		`{"type":"array","items":{"$ref":"#/components/schemas/Inner"}}`: `{"type":"array","items":{"type":"string"}}`,
		`true`: `true`,
		`{"$ref":"#/components/schemas/Node"}`: `{"type":"object","properties":{"next":{"$ref":"#/$defs/Node"}},
			"$defs":{"Node":{"type":"object","properties":{"next":{"$ref":"#/$defs/Node"}}}}}`,
	} {
		op := &openapi.Operation{
			Responses: map[string]*openapi.Response{
				"2XX": {
					Content: operation(t, schema).RequestBody.Content,
				},
			},
		}
		b, err := json.Marshal(Output(doc, op))
		testarossa.NoError(t, err)
		var expectedValue, actualValue any
		testarossa.NoError(t, json.Unmarshal([]byte(expected), &expectedValue))
		testarossa.NoError(t, json.Unmarshal(b, &actualValue))
		testarossa.Equal(t, expectedValue, actualValue, schema)
	}
	testarossa.Nil(t, Output(doc, &openapi.Operation{}))
	testarossa.Nil(t, Output(doc, &openapi.Operation{Responses: map[string]*openapi.Response{"2XX": {}}}))
}

// TestToolSchema_QueryArguments checks that the query gets the parameters that the body has no field for.
func TestToolSchema_QueryArguments(t *testing.T) {
	t.Parallel()

	doc := document(t, map[string]string{
		"IN": `{"type":"object","properties":{"name":{"type":"string"},"KEY":{"type":"string"}}}`,
	})
	parameters := []*openapi.Parameter{
		{Name: "key", In: "path"},
		{Name: "x", In: "query"},
	}
	for _, tc := range []struct {
		name     string
		body     string
		expected []string
	}{
		{"struct", `{"$ref":"#/components/schemas/IN"}`, []string{"key", "x"}},
		{"map", `{"type":"object","additionalProperties":{"type":"string"}}`, []string{"key", "x"}},
		{"any", `true`, []string{"key", "x"}},
		{"fields_of_the_body", `{"type":"object","properties":{"key":{"type":"string"},"x":{"type":"string"}}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			op := operation(t, tc.body)
			op.Parameters = parameters
			assert.Equal(tc.expected, QueryArguments(doc, op))
		})
	}

	t.Run("no_body", func(t *testing.T) {
		assert := testarossa.For(t)
		assert.Len(QueryArguments(doc, &openapi.Operation{Parameters: parameters}), 0)
	})

	t.Run("path_of_workflow", func(t *testing.T) {
		assert := testarossa.For(t)
		op := operation(t, `{"$ref":"#/components/schemas/IN"}`)
		op.Parameters = parameters[:1]
		op.XFeatureType = openapi.FeatureWorkflow
		assert.Len(QueryArguments(doc, op), 0)
	})
}

// TestToolSchema_SplitArguments checks which part of a request each argument goes to.
func TestToolSchema_SplitArguments(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name           string
		arguments      string
		queryArguments []string
		query          string
		body           string
	}{
		{"none_in_query", `{ "b":1, "a":null }`, nil, ``, `{ "b":1, "a":null }`},
		{"both", `{"key":"a/b","n":9007199254740993,"name":"Ann","big":9007199254740993}`, []string{"key", "n"},
			`key=a%2Fb&n=9007199254740993`, `{"big":9007199254740993,"name":"Ann"}`},
		{"nested", `{"key":{"x":[1,2]},"name":{"x":[1,2]}}`, []string{"key"}, `key%5Bx%5D%5B0%5D=1&key%5Bx%5D%5B1%5D=2`, `{"name":{"x":[1,2]}}`},
		{"null", `{"key":null,"name":null}`, []string{"key"}, ``, `{"name":null}`},
		{"text_null", `{"key":"null"}`, []string{"key"}, `key=%22null%22`, `{}`},
		{"not_given", `{"name":"Ann"}`, []string{"key"}, ``, `{"name":"Ann"}`},
		{"case_of_letters", `{"key":"a","KEY":"b"}`, []string{"key"}, `key=a`, `{"KEY":"b"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			query, body, err := SplitArguments(jsontext.Value(tc.arguments), tc.queryArguments)
			assert.NoError(err)
			assert.Equal(tc.query, query.Encode())
			assert.Equal(tc.body, string(body))
		})
	}

	assert := testarossa.For(t)
	_, _, err := SplitArguments(jsontext.Value(`[1]`), []string{"key"})
	assert.Error(err)
}
