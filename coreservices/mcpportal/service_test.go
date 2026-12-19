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

package mcpportal

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/invopop/jsonschema"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/openapiportal"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/openapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/mcpportal/mcpportalapi"
)

var (
	_ context.Context
	_ io.Reader
	_ *http.Request
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ pub.Option
	_ sub.Option
	_ *errors.TracedError
	_ *workflow.Flow
	_ testarossa.Asserter
	_ mcpportalapi.Client
)

// MARKER: MCP

// dispatchSetup wires an mcpportal under test plus a mock openapi portal that returns the
// given doc. The returned tester is the bus client tests issue requests through.
func dispatchSetup(t *testing.T, doc *openapi.Document) *connector.Connector {
	t.Helper()
	svc := NewService()
	portalMock := openapiportal.NewMock()
	portalMock.MockDocument(func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return errors.Trace(json.NewEncoder(w).Encode(doc))
	})
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, portalMock, tester)
	app.RunInTest(t)
	return tester
}

// rpcCall sends one JSON-RPC envelope to the MCP wire endpoint and parses the response.
// The route is `//mcp:0` (absolute), so the full URL is `https://mcp/` - addressing the
// `mcp` host directly rather than `mcp.core/...`.
func rpcCall(ctx context.Context, tester *connector.Connector, envelope map[string]any) (map[string]any, *http.Response, error) {
	body, err := json.Marshal(envelope)
	if err != nil {
		return nil, nil, err
	}
	return rpcCallRaw(ctx, tester, body)
}

// rpcCallRaw issues a POST with arbitrary bytes, used by the parse-error test that needs to
// send invalid JSON.
func rpcCallRaw(ctx context.Context, tester *connector.Connector, body []byte) (map[string]any, *http.Response, error) {
	res, err := tester.Request(ctx, pub.POST("https://mcp/"), pub.Body(body), pub.ContentType("application/json"))
	if err != nil {
		return nil, nil, err
	}
	if res == nil || res.Body == nil {
		return nil, res, nil
	}
	defer res.Body.Close()
	respBytes, _ := io.ReadAll(res.Body)
	if len(strings.TrimSpace(string(respBytes))) == 0 {
		return nil, res, nil
	}
	var resp map[string]any
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		return nil, res, err
	}
	return resp, res, nil
}

func TestMcpportal_Dispatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// Synthetic aggregate: same-named functions on different hosts, same-named functions on one
	// path with different methods, functions on route hostnames that are not plain, and a web
	// handler, a task and a workflow that must not be exposed.
	doc := &openapi.Document{
		OpenAPI: "3.1.0",
		Info:    openapi.Info{Title: "Microbus", Version: "1"},
		Paths: map[string]map[string]*openapi.Operation{
			"/calc.example:443/square": {
				"get": {
					XName:        "Square",
					XFeatureType: "function",
					Summary:      "Square(x int)",
					Description:  "Squares x.",
					Parameters: []*openapi.Parameter{
						{Name: "x", In: "query", Schema: &jsonschema.Schema{Type: "integer"}, Required: true},
					},
				},
			},
			"/calc_example:443/text": {
				"get": {
					XName:        "Square",
					XFeatureType: "function",
					Description:  "Squares text, on a route hostname with an underscore.",
				},
			},
			"/shared.example:443/record": {
				"get": {
					XName:        "Record",
					XFeatureType: "function",
					Description:  "Loads a record, from one microservice on a shared hostname.",
				},
				"post": {
					XName:        "Record",
					XFeatureType: "function",
					Description:  "Stores a record, from another microservice on a shared hostname.",
				},
			},
			"/my$.xml:443/lookup": {
				"get": {
					XName:        "Lookup",
					XFeatureType: "function",
					Description:  "Looks up, on a route hostname with a URL special character.",
				},
			},
			"/geometry.example:443/square": {
				"get": {
					XName:        "Square",
					XFeatureType: "function",
					Description:  "Other square.",
				},
			},
			"/calc.example:443/page": {
				"get": {
					XName:        "Page",
					XFeatureType: "web",
					Description:  "Renders a page.",
				},
			},
			"/calc.example:428/cube": {
				"post": {
					XName:        "Cube",
					XFeatureType: "task",
					Description:  "Cubes x.",
				},
			},
			"/calc.example:428/power": {
				"post": {
					XName:        "Power",
					XFeatureType: "workflow",
					Description:  "Raises x to a power.",
				},
			},
		},
	}

	tester := dispatchSetup(t, doc)

	t.Run("initialize", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
		})
		assert.NoError(err)
		assert.Equal(float64(1), resp["id"])
		result := resp["result"].(map[string]any)
		assert.Equal("2025-11-25", result["protocolVersion"])
		assert.Equal(map[string]any{"tools": map[string]any{}}, result["capabilities"])
		assert.NotEqual("", result["serverInfo"].(map[string]any)["name"])
		assert.Nil(result["resultType"])
	})

	t.Run("initialize_negotiates_version", func(t *testing.T) {
		assert := testarossa.For(t)
		for requested, expected := range map[string]string{
			"2024-11-05": "2024-11-05",
			"2025-03-26": "2025-03-26",
			"2025-06-18": "2025-06-18",
			"2025-11-25": "2025-11-25",
			"2026-07-28": "2025-11-25", // Has no handshake
			"1900-01-01": "2025-11-25",
		} {
			resp, _, err := rpcCall(ctx, tester, map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"method":  "initialize",
				"params":  map[string]any{"protocolVersion": requested},
			})
			if assert.NoError(err) {
				assert.Equal(expected, resp["result"].(map[string]any)["protocolVersion"], requested)
			}
		}
	})

	t.Run("ping", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      "p",
			"method":  "ping",
		})
		assert.NoError(err)
		assert.Equal("p", resp["id"])
		_, hasResult := resp["result"]
		assert.True(hasResult)
	})

	t.Run("tools_list", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/list",
		})
		assert.NoError(err)
		result := resp["result"].(map[string]any)
		tools := result["tools"].([]any)
		assert.Equal(6, len(tools))
		// Same-named operations are told apart by the hash of their URLs
		valid := regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,36}$`)
		names := map[string]bool{}
		for _, raw := range tools {
			name := raw.(map[string]any)["name"].(string)
			assert.True(valid.MatchString(name), "invalid tool name %q", name)
			names[name] = true
		}
		assert.Equal(6, len(names))
		assert.True(names[utils.ToolName("Square", "GET", "calc.example:443/square")])
		assert.True(names[utils.ToolName("Square", "GET", "geometry.example:443/square")])
		assert.True(names[utils.ToolName("Record", "GET", "shared.example:443/record")])
		assert.True(names[utils.ToolName("Record", "POST", "shared.example:443/record")])
		assert.True(strings.HasPrefix(utils.ToolName("Square", "GET", "calc.example:443/square"), "Square_"))
	})

	t.Run("tools_call_not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params":  map[string]any{"name": "DoesNotExist", "arguments": map[string]any{}},
		})
		assert.NoError(err)
		// Missing tool surfaces as a content-block error rather than a JSON-RPC error so
		// the LLM gets the message and can react.
		result := resp["result"].(map[string]any)
		assert.Equal(true, result["isError"])
	})

	t.Run("tools_call_workflow_not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      "tcw",
			"method":  "tools/call",
			"params": map[string]any{
				"name":      utils.ToolName("Power", "POST", "calc.example:428/power"),
				"arguments": map[string]any{},
			},
		})
		assert.NoError(err)
		result := resp["result"].(map[string]any)
		assert.Equal(true, result["isError"])
		content := result["content"].([]any)
		assert.Contains(content[0].(map[string]any)["text"], "tool not found")
	})

	t.Run("method_not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "unknown/method",
		})
		assert.NoError(err)
		errObj := resp["error"].(map[string]any)
		assert.Equal(float64(rpcMethodNotFound), errObj["code"])
	})

	t.Run("parse_error", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCallRaw(ctx, tester, []byte(`{ not json`))
		assert.NoError(err)
		errObj := resp["error"].(map[string]any)
		assert.Equal(float64(rpcParseError), errObj["code"])
	})

	t.Run("notification_no_response", func(t *testing.T) {
		assert := testarossa.For(t)
		// Notifications carry no `id` and produce no response body per JSON-RPC.
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"method":  "notifications/initialized",
		})
		assert.NoError(err)
		assert.Nil(resp)
	})

	t.Run("request_method_without_id_no_response", func(t *testing.T) {
		assert := testarossa.For(t)
		// An envelope without an `id` is a notification, whatever its method
		for _, method := range []string{"ping", "tools/list", "unknown/method"} {
			resp, res, err := rpcCall(ctx, tester, map[string]any{
				"jsonrpc": "2.0",
				"method":  method,
			})
			assert.NoError(err)
			assert.Nil(resp)
			assert.Equal(http.StatusAccepted, res.StatusCode)
		}
	})

	t.Run("null_id_gets_response", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCallRaw(ctx, tester, []byte(`{"jsonrpc":"2.0","id":null,"method":"ping"}`))
		assert.NoError(err)
		assert.NotNil(resp["result"])
	})

	t.Run("invalid_jsonrpc_version", func(t *testing.T) {
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "1.0",
			"id":      5,
			"method":  "ping",
		})
		assert.NoError(err)
		errObj := resp["error"].(map[string]any)
		assert.Equal(float64(rpcInvalidRequest), errObj["code"])
	})

	t.Run("batch_request_returns_parse_error", func(t *testing.T) {
		// JSON-RPC 2.0 allows array batches; the MCP spec inherits this. Our handler does
		// not implement batch dispatch (it `json.Unmarshal`s into a single envelope), so a
		// batch body is rejected as a parse error. This test pins that behavior so a future
		// batch implementation surfaces as a deliberate change rather than a silent break.
		assert := testarossa.For(t)
		resp, _, err := rpcCallRaw(ctx, tester, []byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","id":2,"method":"ping"}]`))
		assert.NoError(err)
		errObj := resp["error"].(map[string]any)
		assert.Equal(float64(rpcParseError), errObj["code"])
	})

	t.Run("tools_list_excludes_other_features", func(t *testing.T) {
		// The connector's OpenAPI document includes web handlers, tasks and workflows
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      "tl",
			"method":  "tools/list",
		})
		assert.NoError(err)
		result := resp["result"].(map[string]any)
		tools := result["tools"].([]any)
		for _, raw := range tools {
			tool := raw.(map[string]any)
			name := tool["name"].(string)
			assert.False(strings.Contains(name, "Page") || strings.Contains(name, "Cube") || strings.Contains(name, "Power"), "unexpected tool exposed: %q", name)
		}
	})
}

// doubleIn / doubleOut and doubleTextIn / doubleTextOut are the typed inputs/outputs of the
// synthetic tool services used in TestMcpportal_ToolsCallEndToEnd. They live at file scope so
// the openapi portal's reflector can see exported field names.
type doubleIn struct {
	X int `json:"x"`
}
type doubleOut struct {
	Result int `json:"result"`
}
type doubleTextIn struct {
	S string `json:"s"`
}
type doubleTextOut struct {
	Result string `json:"result"`
}

// TestMcpportal_ToolsCallEndToEnd verifies the full tools/call happy path through real
// services: two tool connectors each expose a `Double` function with a different schema,
// the real openapi portal aggregates their OpenAPI docs, and the mcpportal handler resolves
// each tool by its URL-hashed name from that aggregate and forwards the call to its own host.
func TestMcpportal_ToolsCallEndToEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Tool service: one function endpoint that doubles a number.
	toolSvc := connector.New("tool.test")
	err := toolSvc.Subscribe("Double", func(w http.ResponseWriter, r *http.Request) error {
		var in doubleIn
		err := json.NewDecoder(r.Body).Decode(&in)
		if err != nil {
			return errors.Trace(err)
		}
		w.Header().Set("Content-Type", "application/json")
		return errors.Trace(json.NewEncoder(w).Encode(doubleOut{Result: in.X * 2}))
	}, sub.Function(doubleIn{}, doubleOut{}))
	assert.Must(assert.NoError(err))

	// Text service: a same-named function endpoint that doubles a string.
	textSvc := connector.New("text.test")
	err = textSvc.Subscribe("Double", func(w http.ResponseWriter, r *http.Request) error {
		var in doubleTextIn
		err := json.NewDecoder(r.Body).Decode(&in)
		if err != nil {
			return errors.Trace(err)
		}
		w.Header().Set("Content-Type", "application/json")
		return errors.Trace(json.NewEncoder(w).Encode(doubleTextOut{Result: in.S + in.S}))
	}, sub.Function(doubleTextIn{}, doubleTextOut{}))
	assert.Must(assert.NoError(err))

	mcpSvc := NewService()
	portalSvc := openapiportal.NewService()
	tester := connector.New("tester.client")

	app := application.New()
	app.Add(mcpSvc, portalSvc, toolSvc, textSvc, tester)
	app.RunInTest(t)

	doubleTool := utils.ToolName("Double", "POST", "tool.test:443/double")
	doubleTextTool := utils.ToolName("Double", "POST", "text.test:443/double")

	callTool := func(t *testing.T, name string, args map[string]any) (text string, isError bool) {
		assert := testarossa.For(t)
		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      name,
				"arguments": args,
			},
		})
		assert.Must(assert.NoError(err))
		result := resp["result"].(map[string]any)
		isError, _ = result["isError"].(bool)
		content := result["content"].([]any)
		return content[0].(map[string]any)["text"].(string), isError
	}

	t.Run("same_name_tools_listed_separately", func(t *testing.T) {
		assert := testarossa.For(t)

		resp, _, err := rpcCall(ctx, tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/list",
		})
		assert.NoError(err)
		result := resp["result"].(map[string]any)
		tools := map[string]map[string]any{}
		for _, raw := range result["tools"].([]any) {
			tool := raw.(map[string]any)
			tools[tool["name"].(string)] = tool
		}
		if assert.NotNil(tools[doubleTool]) {
			props := tools[doubleTool]["inputSchema"].(map[string]any)["properties"].(map[string]any)
			assert.Equal("integer", props["x"].(map[string]any)["type"])
		}
		if assert.NotNil(tools[doubleTextTool]) {
			props := tools[doubleTextTool]["inputSchema"].(map[string]any)["properties"].(map[string]any)
			assert.Equal("string", props["s"].(map[string]any)["type"])
		}
		assert.Nil(tools["Double"])
	})

	t.Run("each_tool_reaches_its_host", func(t *testing.T) {
		assert := testarossa.For(t)

		// `text` is the JSON-encoded response body from the tool, e.g. `{"result":42}`.
		text, isError := callTool(t, doubleTool, map[string]any{"x": 21})
		assert.False(isError)
		var out doubleOut
		assert.NoError(json.Unmarshal([]byte(text), &out))
		assert.Equal(42, out.Result)

		text, isError = callTool(t, doubleTextTool, map[string]any{"s": "ab"})
		assert.False(isError)
		var textOut doubleTextOut
		assert.NoError(json.Unmarshal([]byte(text), &textOut))
		assert.Equal("abab", textOut.Result)
	})

	t.Run("bare_name_not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		text, isError := callTool(t, "Double", map[string]any{"x": 21})
		assert.True(isError)
		assert.Contains(text, "tool not found")
	})
}

type listBodyIn struct {
	HTTPRequestBody []string `json:"-"`
}
type anyBodyIn struct {
	HTTPRequestBody any `json:"-"`
}
type treeNode struct {
	Name     string      `json:"name"`
	Children []*treeNode `json:"children"`
}
type treeIn struct {
	Root treeNode `json:"root"`
}

// TestMcpportal_InputSchemas checks that the schema of each listed tool is an object that stands on its own.
func TestMcpportal_InputSchemas(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	echo := func(w http.ResponseWriter, r *http.Request) error {
		_, err := io.Copy(w, r.Body)
		return errors.Trace(err)
	}
	toolSvc := connector.New("input.schemas.test")
	assert.NoError(toolSvc.Subscribe("ListBody", echo, sub.Function(listBodyIn{}, doubleOut{})))
	assert.NoError(toolSvc.Subscribe("AnyBody", echo, sub.Function(anyBodyIn{}, doubleOut{})))
	assert.NoError(toolSvc.Subscribe("Tree", echo, sub.Function(treeIn{}, doubleOut{})))

	tester := connector.New("tester.client")
	app := application.New()
	app.Add(NewService(), openapiportal.NewService(), toolSvc, tester)
	app.RunInTest(t)

	resp, _, err := rpcCall(ctx, tester, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	})
	assert.NoError(err)
	schemas := map[string]map[string]any{}
	for _, raw := range resp["result"].(map[string]any)["tools"].([]any) {
		tool := raw.(map[string]any)
		schema := tool["inputSchema"].(map[string]any)
		assert.Equal("object", schema["type"], tool["name"])
		b, _ := json.Marshal(schema)
		assert.NotContains(string(b), "#/components/", tool["name"])
		schemas[tool["name"].(string)] = schema
	}
	listBody := utils.ToolName("ListBody", "POST", "input.schemas.test:443/list-body")
	assert.Nil(schemas[listBody])
	assert.NotNil(schemas[utils.ToolName("AnyBody", "POST", "input.schemas.test:443/any-body")])
	tree := schemas[utils.ToolName("Tree", "POST", "input.schemas.test:443/tree")]
	if assert.NotNil(tree) {
		assert.Len(tree["$defs"], 1)
	}

	// A tool that is not listed cannot be called either
	resp, _, err = rpcCall(ctx, tester, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      listBody,
			"arguments": map[string]any{},
		},
	})
	assert.NoError(err)
	result := resp["result"].(map[string]any)
	assert.Equal(true, result["isError"])
	assert.Contains(result["content"].([]any)[0].(map[string]any)["text"], "tool not found")
}

func TestMCPPortal_MCP(t *testing.T) { // MARKER: MCP
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := mcpportalapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.MCP(ctx, "", nil)
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/
}

// TestMcpportal_ErrorDetails checks that the message of an internal error is whole only in LOCAL and TESTING.
func TestMcpportal_ErrorDetails(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	message := func(deployment string, err error) string {
		svc := NewService()
		assert.NoError(svc.SetDeployment(deployment))
		content := svc.errorContent(err)
		assert.Equal(true, content["isError"])
		return content["content"].([]map[string]any)[0]["text"].(string)
	}
	internal, invalid := "[500] internal server error", "[400] city is required"
	for _, deployment := range []string{connector.LAB, connector.PROD} {
		assert.Equal(internal, message(deployment, errors.New("SELECT secret")))
		assert.Equal(invalid, message(deployment, errors.New("city is required", http.StatusBadRequest)))
	}
	for _, deployment := range []string{connector.LOCAL, connector.TESTING} {
		assert.Equal("[500] SELECT secret", message(deployment, errors.New("SELECT secret")))
		assert.Equal(invalid, message(deployment, errors.New("city is required", http.StatusBadRequest)))
	}
}

type bytesOut struct {
	HTTPResponseBody []byte `json:"-"`
}

// TestMcpportal_BytesReply checks the content item of a tool that returns bytes.
func TestMcpportal_BytesReply(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	replies := map[string]struct {
		body []byte
		item map[string]any
	}{
		"Markdown": {[]byte("# Title"), map[string]any{"type": "text", "text": "# Title"}},
		"Empty":    {nil, map[string]any{"type": "text", "text": ""}},
		"Binary":   {[]byte{0, 1, 2}, map[string]any{"type": "text", "text": "AAEC"}},
		"Image": {
			[]byte("\x89PNG\r\n\x1a\n"),
			map[string]any{"type": "image", "data": "iVBORw0KGgo=", "mimeType": "image/png"},
		},
		"Audio": {
			[]byte("ID3\x03"),
			map[string]any{"type": "audio", "data": "SUQzAw==", "mimeType": "audio/mpeg"},
		},
	}
	toolSvc := connector.New("bytes.reply.test")
	for name, reply := range replies {
		err := toolSvc.Subscribe(name, func(w http.ResponseWriter, r *http.Request) error {
			return httpx.WriteOutputPayload(w, bytesOut{HTTPResponseBody: reply.body})
		}, sub.At("POST", ":443/"+strings.ToLower(name)), sub.Function(struct{}{}, bytesOut{}))
		assert.NoError(err)
	}
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(NewService(), openapiportal.NewService(), toolSvc, tester)
	app.RunInTest(t)

	for name, reply := range replies {
		resp, _, err := rpcCall(t.Context(), tester, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name": utils.ToolName(name, "POST", "bytes.reply.test:443/"+strings.ToLower(name)),
			},
		})
		if assert.NoError(err) {
			assert.Equal([]any{reply.item}, resp["result"].(map[string]any)["content"], name)
		}
	}
}

func TestMcpportal_ContentItem(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for contentType, expected := range map[string]string{
		"image/png":             "image/png",
		"IMAGE/PNG":             "image/png",
		"audio/wave; codecs=1":  "audio/wave",
		"image":                 "",
		"imagery/png":           "",
		"text/plain; charset=x": "",
		"application/json":      "",
		"":                      "",
	} {
		item := contentItem(contentType, []byte("x"))
		if expected == "" {
			assert.Equal(map[string]any{"type": "text", "text": "x"}, item, contentType)
		} else {
			assert.Equal(expected, item["mimeType"], contentType)
			assert.Equal("eA==", item["data"], contentType)
		}
	}

	// The formats that .claude/rules/mcp.txt names
	for signature, expected := range map[string]string{
		"\x89PNG\r\n\x1a\n":          "image",
		"\xff\xd8\xff":               "image",
		"GIF89a":                     "image",
		"RIFF\x00\x00\x00\x00WEBPVP": "image",
		"RIFF\x00\x00\x00\x00WAVE":   "audio",
		"<svg></svg>":                "text",
		"fLaC\x00\x00\x00\x22":       "text",
	} {
		w := httpx.NewResponseRecorder()
		err := httpx.WriteOutputPayload(w, bytesOut{HTTPResponseBody: []byte(signature)})
		assert.NoError(err)
		assert.Equal(expected, contentItem(w.Header().Get("Content-Type"), []byte(signature))["type"], signature)
	}
}
