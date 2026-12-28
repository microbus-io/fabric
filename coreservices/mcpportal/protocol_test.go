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
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/accesstoken"
	"github.com/microbus-io/fabric/coreservices/mcpportal/mcpportalapi"
	"github.com/microbus-io/fabric/coreservices/openapiportal"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/openapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// MARKER: MCP

func TestMcpportal_Modern(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	tester := dispatchSetup(t, &openapi.Document{
		Paths: map[string]map[string]*openapi.Operation{
			"/calc.example:443/square": {
				"get": {
					XName:        "Square",
					XFeatureType: "function",
				},
			},
		},
	})
	square := utils.ToolName("Square", "GET", "calc.example:443/square")

	// call sends a well-formed request of the 2026-07-28 revision, after the changes that modify makes to it.
	type request struct {
		method  string
		params  map[string]any
		meta    map[string]any
		headers http.Header
	}
	call := func(t *testing.T, method string, params map[string]any, modify func(req *request)) (res *http.Response, resp map[string]any) {
		assert := testarossa.For(t)
		req := &request{
			method: method,
			params: map[string]any{},
			meta: map[string]any{
				"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
				"io.modelcontextprotocol/clientCapabilities": map[string]any{},
			},
			headers: http.Header{
				"Mcp-Protocol-Version": {"2026-07-28"},
				"Mcp-Method":           {method},
			},
		}
		for k, v := range params {
			req.params[k] = v
		}
		if name, ok := params["name"].(string); ok {
			req.headers.Set("Mcp-Name", name)
		}
		if modify != nil {
			modify(req)
		}
		if req.meta != nil {
			req.params["_meta"] = req.meta
		}
		body, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      "x",
			"method":  req.method,
			"params":  req.params,
		})
		assert.NoError(err)
		options := []pub.Option{pub.POST("https://mcp/"), pub.Body(body), pub.ContentType("application/json")}
		for name, values := range req.headers {
			for _, value := range values {
				options = append(options, pub.AddHeader(name, value))
			}
		}
		res, err = tester.Request(ctx, options...)
		assert.Must(assert.NoError(err))
		err = json.NewDecoder(res.Body).Decode(&resp)
		assert.Must(assert.NoError(err))
		assert.Equal("x", resp["id"])
		return res, resp
	}

	t.Run("discover", func(t *testing.T) {
		assert := testarossa.For(t)
		res, resp := call(t, "server/discover", nil, nil)
		assert.Equal(http.StatusOK, res.StatusCode)
		result := resp["result"].(map[string]any)
		assert.Equal("complete", result["resultType"])
		assert.Equal([]any{"2026-07-28", "2025-11-25", "2025-06-18"}, result["supportedVersions"])
		assert.Equal(map[string]any{"tools": map[string]any{}}, result["capabilities"])
		assert.True(result["ttlMs"].(float64) > 0)
		assert.Equal("public", result["cacheScope"])
		info := result["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"].(map[string]any)
		assert.NotEqual("", info["name"])
		assert.NotEqual("", info["version"])
	})

	t.Run("tools_list", func(t *testing.T) {
		assert := testarossa.For(t)
		res, resp := call(t, "tools/list", nil, nil)
		assert.Equal(http.StatusOK, res.StatusCode)
		result := resp["result"].(map[string]any)
		assert.Len(result["tools"], 1)
		assert.Equal("complete", result["resultType"])
		assert.True(result["ttlMs"].(float64) > 0)
		// The tools depend on the claims of the caller
		assert.Equal("private", result["cacheScope"])
	})

	t.Run("tools_call", func(t *testing.T) {
		assert := testarossa.For(t)
		// No microservice serves the tool
		res, resp := call(t, "tools/call", map[string]any{"name": square, "arguments": map[string]any{"x": 1}}, nil)
		assert.Equal(http.StatusOK, res.StatusCode)
		result := resp["result"].(map[string]any)
		assert.Equal("complete", result["resultType"])
		assert.Equal(true, result["isError"])
		text := result["content"].([]any)[0].(map[string]any)["text"].(string)
		assert.True(strings.HasPrefix(text, "[502] "), text)
		assert.Nil(result["ttlMs"])
	})

	t.Run("unknown_tool", func(t *testing.T) {
		assert := testarossa.For(t)
		_, resp := call(t, "tools/call", map[string]any{"name": "Nope"}, nil)
		assert.Equal(float64(-32602), resp["error"].(map[string]any)["code"])
	})

	t.Run("encoded_name", func(t *testing.T) {
		assert := testarossa.For(t)
		_, resp := call(t, "tools/call", map[string]any{"name": "Hello, \u4e16\u754c"}, func(req *request) {
			req.headers.Set("Mcp-Name", "=?base64?SGVsbG8sIOS4lueVjA==?=")
		})
		// The header matches, but there is no such tool
		assert.Equal(float64(-32602), resp["error"].(map[string]any)["code"])
	})

	t.Run("unsupported_version", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, withMeta := range []bool{true, false} {
			res, resp := call(t, "tools/list", nil, func(req *request) {
				req.headers.Set("Mcp-Protocol-Version", "1900-01-01")
				req.meta["io.modelcontextprotocol/protocolVersion"] = "1900-01-01"
				if !withMeta {
					req.meta = nil
				}
			})
			assert.Equal(http.StatusBadRequest, res.StatusCode)
			rpcErr := resp["error"].(map[string]any)
			assert.Equal(float64(-32022), rpcErr["code"])
			data := rpcErr["data"].(map[string]any)
			assert.Equal("1900-01-01", data["requested"])
			assert.Len(data["supported"], 3)
		}
	})

	t.Run("legacy_version_in_meta", func(t *testing.T) {
		assert := testarossa.For(t)
		res, resp := call(t, "ping", nil, func(req *request) {
			req.headers = http.Header{"Mcp-Protocol-Version": {"2025-11-25"}}
			req.meta["io.modelcontextprotocol/protocolVersion"] = "2025-11-25"
		})
		assert.Equal(http.StatusOK, res.StatusCode)
		assert.Equal(map[string]any{}, resp["result"])
	})

	t.Run("unknown_method", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, method := range []string{"initialize", "ping", "subscriptions/listen", "unknown/method"} {
			res, resp := call(t, method, nil, nil)
			assert.Equal(http.StatusNotFound, res.StatusCode, method)
			assert.Equal(float64(-32601), resp["error"].(map[string]any)["code"], method)
		}
	})

	for _, tc := range []struct {
		name   string
		code   int
		modify func(req *request)
	}{
		{"missing_version_header", -32020, func(req *request) { req.headers.Del("Mcp-Protocol-Version") }},
		{"other_version_header", -32020, func(req *request) { req.headers.Set("Mcp-Protocol-Version", "2025-11-25") }},
		{"no_version", -32020, func(req *request) { req.headers.Del("Mcp-Protocol-Version"); req.meta = nil }},
		{"other_version_in_meta", -32020, func(req *request) { req.meta["io.modelcontextprotocol/protocolVersion"] = "2025-11-25" }},
		{"two_version_headers", -32020, func(req *request) {
			req.headers["Mcp-Protocol-Version"] = []string{"2025-11-25", "2026-07-28"}
			req.meta = nil
		}},
		{"encoded_method_header", -32020, func(req *request) { req.headers.Set("Mcp-Method", "=?base64?dG9vbHMvY2FsbA==?=") }},
		{"missing_method_header", -32020, func(req *request) { req.headers.Del("Mcp-Method") }},
		{"other_method_header", -32020, func(req *request) { req.headers.Set("Mcp-Method", "tools/list") }},
		{"other_case_method_header", -32020, func(req *request) { req.headers.Set("Mcp-Method", "Tools/Call") }},
		{"two_method_headers", -32020, func(req *request) { req.headers.Add("Mcp-Method", "tools/list") }},
		{"missing_name_header", -32020, func(req *request) { req.headers.Del("Mcp-Name") }},
		{"other_name_header", -32020, func(req *request) { req.headers.Set("Mcp-Name", "Other") }},
		{"malformed_name_header", -32020, func(req *request) { req.headers.Set("Mcp-Name", "=?base64?*?=") }},
		{"missing_meta", -32602, func(req *request) { req.meta = nil }},
		{"version_not_a_string", -32602, func(req *request) { req.meta["io.modelcontextprotocol/protocolVersion"] = 5 }},
		{"null_version", -32602, func(req *request) { req.meta["io.modelcontextprotocol/protocolVersion"] = nil }},
		{"meta_not_an_object", -32602, func(req *request) { req.meta = nil; req.params["_meta"] = "x" }},
		{"older_version_not_a_string", -32602, func(req *request) {
			req.headers = http.Header{"Mcp-Protocol-Version": {"2025-11-25"}}
			req.meta["io.modelcontextprotocol/protocolVersion"] = 5
		}},
		{"older_empty_version", -32602, func(req *request) {
			req.headers = http.Header{"Mcp-Protocol-Version": {"2025-11-25"}}
			req.meta["io.modelcontextprotocol/protocolVersion"] = ""
		}},
		{"missing_capabilities", -32602, func(req *request) { delete(req.meta, "io.modelcontextprotocol/clientCapabilities") }},
		{"invalid_capabilities", -32602, func(req *request) { req.meta["io.modelcontextprotocol/clientCapabilities"] = "none" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			res, resp := call(t, "tools/call", map[string]any{"name": square}, tc.modify)
			assert.Equal(http.StatusBadRequest, res.StatusCode)
			rpcErr, _ := resp["error"].(map[string]any)
			assert.Equal(float64(tc.code), rpcErr["code"], rpcErr["message"])
		})
	}

	t.Run("only_initialize_without_version", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, method := range []string{"initialize", "ping", "tools/list", "tools/call", "server/discover"} {
			res, resp := call(t, method, map[string]any{"name": square}, func(req *request) {
				req.headers = http.Header{}
				req.meta = nil
			})
			if method == "initialize" {
				assert.Equal(http.StatusOK, res.StatusCode)
				assert.NotNil(resp["result"])
				continue
			}
			assert.Equal(http.StatusBadRequest, res.StatusCode, method)
			rpcErr, _ := resp["error"].(map[string]any)
			assert.Equal(float64(-32020), rpcErr["code"], method)
		}
	})

	t.Run("other_http_methods", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, method := range []string{"GET", "DELETE"} {
			res, err := mcpportalapi.NewClient(tester).MCP(ctx, method, "", nil)
			if assert.NoError(err) {
				assert.Equal(http.StatusMethodNotAllowed, res.StatusCode)
				assert.Equal("POST", res.Header.Get("Allow"))
				body, _ := io.ReadAll(res.Body)
				assert.Len(body, 0)
			}
		}
	})
}

// TestMcpportal_OwnPaths checks the endpoints that .claude/rules/mcp.txt has an application put in front of the portal.
func TestMcpportal_OwnPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	toolSvc := connector.New("own.paths.test")
	double := func(w http.ResponseWriter, r *http.Request) error {
		_, err := w.Write([]byte("{}"))
		return errors.Trace(err)
	}
	forward := func(w http.ResponseWriter, r *http.Request) error {
		res, err := mcpportalapi.NewClient(toolSvc).
			WithOptions(pub.URL("https://mcp:443"), pub.CopyHeaders(r.Header)).
			MCP(r.Context(), r.Method, "", r.Body)
		if err != nil {
			return errors.Trace(err)
		}
		err = httpx.Copy(w, res)
		return errors.Trace(err)
	}
	support, sales := sub.RequiredClaims("roles->'support'"), sub.RequiredClaims("roles->'sales'")
	assert.NoError(toolSvc.Subscribe("OpenTool", double, sub.Function(doubleIn{}, doubleOut{})))
	assert.NoError(toolSvc.Subscribe("SupportTool", double, sub.Function(doubleIn{}, doubleOut{}), support))
	assert.NoError(toolSvc.Subscribe("SalesTool", double, sub.Function(doubleIn{}, doubleOut{}), sales))
	assert.NoError(toolSvc.Subscribe("SupportMCP", forward, sub.At("ANY", "//support-mcp"), sub.Web(), support))
	assert.NoError(toolSvc.Subscribe("SalesMCP", forward, sub.At("ANY", "//sales-mcp"), sub.Web(), sales))

	tester := connector.New("tester.client")
	app := application.New()
	app.Add(accesstoken.NewService(), openapiportal.NewService(), NewService(), toolSvc, tester)
	app.RunInTest(t)

	actor := func(roles ...string) pub.Option {
		return pub.Actor(jwt.MapClaims{"iss": "access.token.core", "idp": "tester", "roles": roles})
	}
	const listTools = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{` +
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	assert.NoError(toolSvc.Subscribe("OpenMCP", forward, sub.At("ANY", "//open-mcp"), sub.Web()))
	list := func(url string, options ...pub.Option) (tools map[string]bool, err error) {
		res, err := tester.Request(ctx, append(options,
			pub.POST(url),
			pub.Body(listTools),
			pub.Header("MCP-Protocol-Version", "2026-07-28"),
			pub.Header("Mcp-Method", "tools/list"),
		)...)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		err = json.NewDecoder(res.Body).Decode(&resp)
		tools = map[string]bool{}
		for _, tool := range resp.Result.Tools {
			tools[tool.Name] = true
		}
		return tools, err
	}
	openTool := utils.ToolName("OpenTool", "POST", "own.paths.test:443/open-tool")
	supportTool := utils.ToolName("SupportTool", "POST", "own.paths.test:443/support-tool")
	salesTool := utils.ToolName("SalesTool", "POST", "own.paths.test:443/sales-tool")

	tools, err := list("https://support-mcp", actor("support"))
	assert.NoError(err)
	assert.True(tools[openTool] && tools[supportTool] && !tools[salesTool], tools)
	tools, err = list("https://sales-mcp", actor("sales"))
	assert.NoError(err)
	assert.True(tools[openTool] && tools[salesTool] && !tools[supportTool], tools)
	tools, err = list("https://sales-mcp", actor("sales", "support"))
	assert.NoError(err)
	assert.True(tools[openTool] && tools[salesTool] && tools[supportTool], tools)

	_, err = list("https://support-mcp")
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	_, err = list("https://support-mcp", actor("sales"))
	assert.Equal(http.StatusForbidden, errors.StatusCode(err))

	// A bearer token that the ingress did not exchange for an actor is refused, rather than taken for none
	bearer := pub.Header("Authorization", "Bearer x.y.z")
	for _, url := range []string{"https://mcp:443", "https://open-mcp"} {
		res, err := tester.Request(ctx, pub.POST(url), pub.Body(listTools), bearer)
		if assert.NoError(err, url) {
			assert.Equal(http.StatusUnauthorized, res.StatusCode, url)
			assert.Equal(`Bearer error="invalid_token"`, res.Header.Get("WWW-Authenticate"), url)
		}
		tools, err = list(url, bearer, actor("support"))
		assert.NoError(err, url)
		assert.True(tools[openTool] && tools[supportTool], url, tools)
		for _, none := range []string{"", "Bearer ", "Basic eDp5"} {
			tools, err = list(url, pub.Header("Authorization", none))
			assert.NoError(err, url, none)
			assert.True(tools[openTool] && !tools[supportTool], url, none, tools)
		}
	}

	res, err := tester.Request(ctx, pub.GET("https://support-mcp"), actor("support"))
	if assert.NoError(err) {
		assert.Equal(http.StatusMethodNotAllowed, res.StatusCode)
	}
}
