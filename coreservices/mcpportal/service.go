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
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/mcpportal/mcpportalapi"
	"github.com/microbus-io/fabric/coreservices/openapiportal/openapiportalapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/toolschema"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/openapi"
	"github.com/microbus-io/fabric/pub"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ mcpportalapi.Client
)

// JSON-RPC 2.0 error codes (https://www.jsonrpc.org/specification#error_object).
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603
)

/*
Service implements the mcp.core microservice.

The MCP portal exposes the functions of the application as tools to LLM clients via the Model Context Protocol (MCP).
Clients connect to it at /mcp of the HTTP ingress. It requires the OpenAPI portal, openapi.core, in the application.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

// jsonrpcRequest is one JSON-RPC 2.0 envelope. `ID` is left as raw JSON so we can echo
// numeric or string IDs back unchanged. `Params` is also raw - each method handler decodes
// the shape it expects.
type jsonrpcRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	Method  string         `json:"method"`
	Params  jsontext.Value `json:"params,omitempty"`
	ID      jsontext.Value `json:"id,omitempty"`
}

// jsonrpcError is the inner error object of a JSON-RPC failure response.
type jsonrpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`

	statusCode int // HTTP status of the response, 200 if zero
}

/*
MCP is the endpoint to which clients of the Model Context Protocol connect, such as LLM applications, at /mcp of the HTTP
ingress. It lists the functions of the application as tools, and calls them. A client sees, and can call, only the
functions on the port of its request, 443 by default, whose required claims its token meets. A client without a token
gets the functions that require no claims. A function whose request body is not an object, such as a list, is not a tool.

A client posts one JSON-RPC 2.0 message in each request, and gets one back. The methods are server/discover, tools/list
and tools/call, and for older clients initialize and ping. The endpoint serves clients of revision 2026-07-28 of the
protocol, whose requests each name their protocol version, and of 2025-11-25 and 2025-06-18, which start with
initialize. A message without an id is a notification, which is acknowledged with a 202 and no body, and has no effect.

A failed tool invocation returns a result with isError set and the status code and message in text. In LAB and PROD,
errors outside the 4xx range use the standard status text. An HTTP method other than POST returns 405, and a rejected
bearer token, such as an expired one, returns 401.
*/
func (svc *Service) MCP(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: MCP
	if tokenRefused(r) {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		w.WriteHeader(http.StatusUnauthorized)
		return nil
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return writeRPCError(w, nil, &jsonrpcError{Code: rpcParseError, Message: "failed to read request body"})
	}
	if !jsontext.Value(body).IsValid() {
		return writeRPCError(w, nil, &jsonrpcError{Code: rpcParseError, Message: "invalid JSON envelope"})
	}
	// The id is read on its own, since decoding stops at the first member of the wrong type, and a reply must echo it
	var envelope struct {
		ID jsontext.Value `json:"id,omitempty"`
	}
	_ = json.Unmarshal(body, &envelope)
	var req jsonrpcRequest
	err = json.Unmarshal(body, &req)
	req.ID = envelope.ID
	if !validID(req.ID) {
		return writeRPCError(w, nil, &jsonrpcError{Code: rpcInvalidRequest, Message: "id is not a string or a number"})
	}
	if err != nil || req.Method == "" {
		return writeRPCError(w, req.ID, &jsonrpcError{Code: rpcInvalidRequest, Message: "invalid request"})
	}
	if req.JSONRPC != "2.0" {
		return writeRPCError(w, req.ID, &jsonrpcError{Code: rpcInvalidRequest, Message: "missing or invalid jsonrpc version"})
	}

	if len(req.ID) == 0 {
		// A notification may not be replied to
		w.WriteHeader(http.StatusAccepted)
		return nil
	}

	modern, rpcErr := checkProtocol(r, &req)
	if rpcErr != nil {
		return writeRPCError(w, req.ID, rpcErr)
	}
	var result map[string]any
	if modern {
		result, rpcErr = svc.dispatchModern(r, &req)
	} else {
		result, rpcErr = svc.dispatchLegacy(r, &req)
	}
	if rpcErr != nil {
		return writeRPCError(w, req.ID, rpcErr)
	}
	return writeRPCResult(w, req.ID, result)
}

// tokenRefused reports whether the request has a bearer token but no actor, which is how the HTTP ingress passes on a
// request with a token of an issuer other than the bearer token service.
func tokenRefused(r *http.Request) bool {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	return strings.EqualFold(scheme, "Bearer") && strings.TrimSpace(token) != "" && r.Header.Get(frame.HeaderActor) == ""
}

// validID reports whether the raw JSON of an id is a string, a number or null, or whether there is none.
func validID(id jsontext.Value) bool {
	return len(id) == 0 || !strings.ContainsRune("{[tf", rune(id[0]))
}

// dispatchLegacy handles a request by the rules of legacyVersions.
func (svc *Service) dispatchLegacy(r *http.Request, req *jsonrpcRequest) (map[string]any, *jsonrpcError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": negotiateVersion(req.Params),
			"capabilities":    capabilities(),
			"serverInfo":      svc.serverInfo(),
		}, nil
	case "tools/list":
		return svc.handleToolsList(r)
	case "tools/call":
		return svc.handleToolsCall(r, req.Params, false)
	case "ping":
		return map[string]any{}, nil
	default:
		return nil, &jsonrpcError{Code: rpcMethodNotFound, Message: "method not found: " + req.Method}
	}
}

// dispatchModern handles a request by the rules of modernVersion.
func (svc *Service) dispatchModern(r *http.Request, req *jsonrpcRequest) (result map[string]any, rpcErr *jsonrpcError) {
	switch req.Method {
	case "server/discover":
		result = map[string]any{
			"supportedVersions": supportedVersions(),
			"capabilities":      capabilities(),
			"ttlMs":             cacheTTL.Milliseconds(),
			"cacheScope":        "public",
		}
	case "tools/list":
		result, rpcErr = svc.handleToolsList(r)
		if rpcErr == nil {
			result["ttlMs"] = cacheTTL.Milliseconds()
			result["cacheScope"] = "private" // The tools depend on the claims of the caller
		}
	case "tools/call":
		result, rpcErr = svc.handleToolsCall(r, req.Params, true)
	default:
		rpcErr = &jsonrpcError{
			Code:       rpcMethodNotFound,
			Message:    "method not found: " + req.Method,
			statusCode: http.StatusNotFound,
		}
	}
	if rpcErr != nil {
		return nil, rpcErr
	}
	result["resultType"] = "complete"
	result["_meta"] = map[string]any{metaServerInfo: svc.serverInfo()}
	return result, nil
}

// capabilities are the MCP capabilities of the portal.
func capabilities() map[string]any {
	return map[string]any{
		"tools": map[string]any{},
	}
}

// serverInfo identifies the portal to clients.
func (svc *Service) serverInfo() map[string]any {
	return map[string]any{
		"name":    "Microbus MCP Portal",
		"version": strconv.Itoa(int(svc.Version())),
	}
}

// toolEntry is an operation of the OpenAPI aggregate exposed as an MCP tool.
type toolEntry struct {
	name   string
	method string
	path   string
	op     *openapi.Operation
}

// toolCatalog returns the operations of the OpenAPI aggregate that are exposed as MCP tools, each under its tool name,
// sorted by path and method. An operation whose input cannot be an object is left out. Of two operations whose names
// collide, only the first is exposed, and the collision is logged.
func (svc *Service) toolCatalog(ctx context.Context, doc *openapi.Document) []toolEntry {
	pathKeys := make([]string, 0, len(doc.Paths))
	for p := range doc.Paths {
		pathKeys = append(pathKeys, p)
	}
	sort.Strings(pathKeys)
	var catalog []toolEntry
	names := utils.ToolNames{}
	for _, path := range pathKeys {
		methods := doc.Paths[path]
		methodKeys := make([]string, 0, len(methods))
		for m := range methods {
			methodKeys = append(methodKeys, m)
		}
		sort.Strings(methodKeys)
		for _, method := range methodKeys {
			op := methods[method]
			if op == nil || op.XName == "" || op.XFeatureType != openapi.FeatureFunction {
				continue
			}
			// Path keys are `/host:port/route`
			canonicalURL := strings.TrimPrefix(path, "/")
			if !toolschema.TakesObject(doc, op) {
				svc.LogDebug(ctx, "Tool input is not an object",
					"method", method,
					"url", canonicalURL,
				)
				continue
			}
			name := utils.ToolName(op.XName, method, canonicalURL)
			_, err := names.Claim(name, method, canonicalURL)
			if err != nil {
				svc.LogError(ctx, "Tool name collision", "error", err)
				continue
			}
			catalog = append(catalog, toolEntry{
				name:   name,
				method: strings.ToUpper(method),
				path:   path,
				op:     op,
			})
		}
	}
	return catalog
}

// handleToolsList converts each operation in the OpenAPI aggregate into an MCP tool
// descriptor.
func (svc *Service) handleToolsList(r *http.Request) (map[string]any, *jsonrpcError) {
	doc, err := svc.fetchAggregate(r)
	if err != nil {
		return nil, svc.fetchError(r.Context(), err)
	}
	tools := make([]map[string]any, 0)
	for _, entry := range svc.toolCatalog(r.Context(), doc) {
		tools = append(tools, map[string]any{
			"name":        entry.name,
			"description": entry.op.Description,
			"inputSchema": toolschema.Input(doc, entry.op),
		})
	}
	return map[string]any{"tools": tools}, nil
}

// handleToolsCall invokes the named tool with the supplied arguments and returns the response body wrapped in MCP's
// `content` array. An error of the tool surfaces as an `isError: true` content block rather than as a JSON-RPC error. So
// does an unknown tool, other than to a client of modernVersion, which gets a JSON-RPC error.
func (svc *Service) handleToolsCall(r *http.Request, params jsontext.Value, modern bool) (map[string]any, *jsonrpcError) {
	var p struct {
		Name      string         `json:"name"`
		Arguments jsontext.Value `json:"arguments"`
	}
	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, &jsonrpcError{Code: rpcInvalidParams, Message: "invalid params"}
	}
	if p.Name == "" {
		return nil, &jsonrpcError{Code: rpcInvalidParams, Message: "missing tool name"}
	}
	arguments := []byte(p.Arguments)
	if len(arguments) == 0 || string(arguments) == "null" {
		arguments = []byte("{}")
	}
	if !utils.IsJSONObject(arguments) {
		return nil, &jsonrpcError{Code: rpcInvalidParams, Message: "arguments are not an object"}
	}

	doc, err := svc.fetchAggregate(r)
	if err != nil {
		return nil, svc.fetchError(r.Context(), err)
	}

	var tool *toolEntry
	for _, entry := range svc.toolCatalog(r.Context(), doc) {
		if entry.name == p.Name {
			tool = &entry
			break
		}
	}
	if tool == nil {
		if modern {
			return nil, &jsonrpcError{Code: rpcInvalidParams, Message: "Unknown tool: " + p.Name}
		}
		return svc.errorContent(errors.New("tool not found", "name", p.Name, http.StatusNotFound)), nil
	}

	query, body, err := toolschema.SplitArguments(arguments, toolschema.QueryArguments(doc, tool.op))
	if err != nil {
		return svc.errorContent(err), nil
	}
	// Path keys are `/host:port/route`; reconstruct the full bus URL. Empty its path arguments, which the request would
	// otherwise fill from its query.
	toolURL, err := httpx.FillPathArguments("https:/" + tool.path)
	if err != nil {
		return svc.errorContent(err), nil
	}
	res, err := svc.Request(r.Context(),
		pub.Method(tool.method),
		pub.URL(toolURL),
		pub.GrantURL("ANY https://*:0/{path...}"),
		pub.Query(query),
		pub.Body(body),
		pub.ContentType("application/json"),
	)
	if err != nil {
		return svc.errorContent(err), nil
	}
	respBody, _ := io.ReadAll(res.Body)
	return map[string]any{
		"content": contentItems(toolschema.Output(doc, tool.op), respBody),
	}, nil
}

// contentItems returns the reply of a tool as the items of MCP's `content` array: the JSON as text, then each attachment.
// An image or audio has an item type of its own, and any other file is an embedded resource, each after a text with its
// label. One that has a URI is a link named by the label.
func contentItems(schema *jsonschema.Schema, reply []byte) []map[string]any {
	rest, attachments := toolschema.TakeAttachments(schema, reply)
	items := []map[string]any{}
	if rest != nil || len(attachments) == 0 {
		items = append(items, map[string]any{"type": "text", "text": string(rest)})
	}
	for i, a := range attachments {
		if a.URI != "" {
			link := map[string]any{"type": "resource_link", "name": cmp.Or(a.Label, "attachment"), "uri": a.URI}
			if a.MediaType != "" {
				link["mimeType"] = a.MediaType
			}
			items = append(items, link)
			continue
		}
		if a.Label != "" {
			items = append(items, map[string]any{"type": "text", "text": a.Label + ":"})
		}
		kind, _, _ := strings.Cut(a.MediaType, "/")
		if kind == "image" || kind == "audio" {
			items = append(items, map[string]any{"type": kind, "data": a.Data, "mimeType": a.MediaType})
			continue
		}
		// The URI is required, and only tells the resources of the reply apart
		resource := map[string]any{"uri": "attachment:" + strconv.Itoa(i) + "/" + url.PathEscape(a.Label), "blob": a.Data}
		if a.MediaType != "" {
			resource["mimeType"] = a.MediaType
		}
		items = append(items, map[string]any{"type": "resource", "resource": resource})
	}
	return items
}

// fetchAggregate retrieves the OpenAPI portal's aggregate doc for the port of the request, which defaults to 443.
func (svc *Service) fetchAggregate(r *http.Request) (*openapi.Document, error) {
	port := httpx.EffectivePort(r.URL)
	overrideURL := strings.Replace(openapiportalapi.Document.URL(), ":0", ":"+port, 1)
	res, err := openapiportalapi.NewClient(svc).
		WithOptions(pub.URL(overrideURL)).
		Document(r.Context(), "")
	if err != nil {
		return nil, errors.Trace(err)
	}
	var doc openapi.Document
	err = json.UnmarshalRead(res.Body, &doc)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return &doc, nil
}

// fetchError logs a failure to fetch the tools and returns the error to answer with, which may leave out its details.
func (svc *Service) fetchError(ctx context.Context, err error) *jsonrpcError {
	svc.LogError(ctx, "Fetching tools", "error", err)
	_, message := utils.ToolError(err, svc.redactErrors())
	return &jsonrpcError{
		Code:    rpcInternalError,
		Message: message,
	}
}

// redactErrors reports whether the internal details of an error are kept from the client.
func (svc *Service) redactErrors() bool {
	return svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING
}

// errorContent wraps an error in MCP's content-block shape with `isError: true`. The message is prefixed with the HTTP
// status code, so the model can distinguish retryable failures (5XX) from permanent ones (4XX) without parsing
// structure.
func (svc *Service) errorContent(err error) map[string]any {
	code, message := utils.ToolError(err, svc.redactErrors())
	msg := fmt.Sprintf("[%d] %s", code, message)
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": msg}},
		"isError": true,
	}
}

// writeRPCResult writes a successful JSON-RPC response. `id` is echoed back as raw JSON so
// numeric and string IDs round-trip unchanged.
func writeRPCResult(w http.ResponseWriter, id jsontext.Value, result any) error {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	}, json.Deterministic(true))
	if err != nil {
		return errors.Trace(err)
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(body)
	return errors.Trace(err)
}

// writeRPCError writes a JSON-RPC failure envelope. A nil/empty `id` is rendered as
// `"id": null` per spec.
func writeRPCError(w http.ResponseWriter, id jsontext.Value, rpcErr *jsonrpcError) error {
	w.Header().Set("Content-Type", "application/json")
	resp := map[string]any{
		"jsonrpc": "2.0",
		"error":   rpcErr,
	}
	if len(id) > 0 {
		resp["id"] = id
	} else {
		resp["id"] = nil
	}
	body, err := json.Marshal(resp, json.Deterministic(true))
	if err != nil {
		return errors.Trace(err)
	}
	if rpcErr.statusCode != 0 {
		w.WriteHeader(rpcErr.statusCode)
	}
	_, err = w.Write(body)
	return errors.Trace(err)
}
