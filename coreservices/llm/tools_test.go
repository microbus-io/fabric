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

package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/sub"
)

func TestCanonicalizeToolURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		raw      string
		hostPort string
		docKey   string
	}{
		{
			name:     "explicit https port 443",
			raw:      "https://calculator.example:443/arithmetic",
			hostPort: "calculator.example:443",
			docKey:   "/calculator.example:443/arithmetic",
		},
		{
			name:     "missing port defaults to 443",
			raw:      "https://calculator.example/arithmetic",
			hostPort: "calculator.example:443",
			docKey:   "/calculator.example:443/arithmetic",
		},
		{
			name:     "missing scheme and port",
			raw:      "calculator.example/arithmetic",
			hostPort: "calculator.example:443",
			docKey:   "/calculator.example:443/arithmetic",
		},
		{
			name:     "http scheme defaults to 80",
			raw:      "http://calculator.example/arithmetic",
			hostPort: "calculator.example:80",
			docKey:   "/calculator.example:80/arithmetic",
		},
		{
			name:     "non-default internal port preserved",
			raw:      "https://calc.example:444/foo",
			hostPort: "calc.example:444",
			docKey:   "/calc.example:444/foo",
		},
		{
			name:     "named path arg passes through",
			raw:      "https://yellowpages.example:443/persons/{personKey}",
			hostPort: "yellowpages.example:443",
			docKey:   "/yellowpages.example:443/persons/{personKey}",
		},
		{
			name:     "greedy path arg has dots stripped",
			raw:      "https://files.example:443/load/{path...}",
			hostPort: "files.example:443",
			docKey:   "/files.example:443/load/{path}",
		},
		{
			name:     "greedy path arg mid-route",
			raw:      "https://files.example:443/load/{category}/{name...}",
			hostPort: "files.example:443",
			docKey:   "/files.example:443/load/{category}/{name}",
		},
		{
			name:     "empty path becomes root",
			raw:      "https://svc.example:443",
			hostPort: "svc.example:443",
			docKey:   "/svc.example:443/",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			hostPort, docKey, err := canonicalizeToolURL(tc.raw)
			assert.NoError(err)
			assert.Equal(tc.hostPort, hostPort)
			assert.Equal(tc.docKey, docKey)
		})
	}
}

func TestCanonicalizeToolURL_Errors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
	}{
		{name: "missing hostname", raw: ":443/path"},
		{name: "empty string", raw: ""},
		{name: "query arguments", raw: "https://calculator.example/arithmetic?op=%2B"},
		{name: "empty query", raw: "https://calculator.example/arithmetic?"},
		{name: "invalid escape", raw: "https://calculator.example/%zz"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			_, _, err := canonicalizeToolURL(tc.raw)
			if assert.Error(err) {
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
			}
		})
	}
}

func TestSplitToolMethod(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for raw, expected := range map[string][2]string{
		"GET https://my.service/path": {"GET", "https://my.service/path"},
		" delete  my.service/{id} ":   {"DELETE", "my.service/{id}"},
		"ANY https://my.service/path": {"POST", "https://my.service/path"},
		"https://my.service/path":     {"POST", "https://my.service/path"},
	} {
		method, toolURL := splitToolMethod(raw)
		assert.Equal(expected, [2]string{method, toolURL}, raw)
	}
}

func TestDeclaredFields(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, tc := range []struct {
		schema   string
		expected []string
	}{
		{`{"type":"object","properties":{"a":{"type":"integer"},"c":{"type":"string"}}}`, []string{"a"}},
		{`{"type":"object","properties":{"A":{}}}`, nil},
		{`{"type":"object","properties":{}}`, nil},
		{`{"type":"object"}`, nil},
	} {
		fields := map[string]jsontext.Value{"a": jsontext.Value("856049323422744577"), "b": jsontext.Value("{}")}
		declared, err := declaredFields(fields, jsontext.Value(tc.schema))
		if assert.NoError(err, tc.schema) {
			assert.Equal(tc.expected, slices.Sorted(maps.Keys(declared)), tc.schema)
		}
	}

	// All the fields must not pass for lack of a schema
	_, err := declaredFields(map[string]jsontext.Value{"a": jsontext.Value("1")}, nil)
	assert.Error(err)
}

// TestLLM_WorkflowToolSchemas checks that the schemas of a workflow tool have the fields of its In and Out structs, and no
// others.
func TestLLM_WorkflowToolSchemas(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type in struct {
		ID              string `json:"id,omitzero"`
		HTTPRequestBody string `json:"httpRequestBody,omitzero"`
	}
	type out struct {
		Done             bool   `json:"done,omitzero"`
		HTTPResponseBody string `json:"httpResponseBody,omitzero"`
	}
	noop := func(w http.ResponseWriter, r *http.Request) error { return nil }
	workflows := connector.New("workflow.schemas.test")
	var toolURLs []string
	for _, method := range []string{"GET", "POST"} {
		route := ":428/" + strings.ToLower(method) + "/{id}/{other}"
		err := workflows.Subscribe(method+"Flow", noop, sub.At(method, route), sub.Workflow(in{}, out{}))
		assert.NoError(err)
		toolURLs = append(toolURLs, method+" https://workflow.schemas.test"+route)
	}
	svc := NewService()
	app := application.New()
	app.Add(svc, workflows)
	app.RunInTest(t)

	tools, err := svc.fetchTools(t.Context(), toolURLs)
	assert.NoError(err)
	assert.Len(tools, 2)
	names := func(schema jsontext.Value) []string {
		var object struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		assert.NoError(json.Unmarshal(schema, &object))
		assert.Len(object.Required, 0)
		return slices.Sorted(maps.Keys(object.Properties))
	}
	for _, tool := range tools {
		assert.Equal([]string{"httpRequestBody", "id"}, names(tool.InputSchema), tool.Method)
		assert.Equal([]string{"done", "httpResponseBody"}, names(tool.OutputSchema), tool.Method)
	}
}

func TestToolResult(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	const schema = `{"type":"object","properties":{"title":{"type":"string"},"cover":{"type":"object","properties":{"name":{"type":"string"},
		"mediaType":{"type":"string"},"data":{"type":"string","contentEncoding":"base64"},"uri":{"type":"string"}}}}}`
	const cover = `"cover":{"mediaType":"image/png","data":"iVBORw=="}`
	png := func(name string) []llmapi.Attachment {
		return []llmapi.Attachment{
			{
				Name:      name,
				MediaType: "image/png",
				Data:      []byte("\x89PNG"),
			},
		}
	}
	for _, tc := range []struct {
		reply       string
		schema      string
		output      string
		attachments []llmapi.Attachment
	}{
		{`{"title":"T",` + cover + `}`, schema, `{"title":"T"}`, png("cover")},
		{`{"cover":{"name":"Front","mediaType":"image/png","data":"iVBORw=="}}`, schema, `{"cover":{"name":"Front"}}`, png("Front")},
		{`{"title":"T"}`, schema, `{"title":"T"}`, nil},
		{`{"title":"T","cover":{"mediaType":"image/png","uri":"https://x"}}`, schema, `{"title":"T"}`,
			[]llmapi.Attachment{{Name: "cover", MediaType: "image/png", URI: "https://x"}}},
		{`{` + cover + `}`, ``, `{` + cover + `}`, nil},
	} {
		result, err := toolResult("x", []byte(tc.reply), jsontext.Value(tc.schema))
		assert.NoError(err)
		assert.Equal("x", result.CallID)
		assert.Equal(tc.output, result.Output, tc.reply)
		assert.Equal(tc.attachments, result.Attachments, tc.reply)
	}
}
