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
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/toolschema"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/openapi"
	"github.com/microbus-io/fabric/pub"

	"github.com/microbus-io/fabric/coreservices/control/controlapi"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
)

// fetchTools resolves a list of Microbus endpoints, each a URL that its method may precede, into the LLM tool
// definitions consumed by the chat loop. URLs are grouped by host:port; each distinct host's OpenAPI document is
// fetched once via the control microservice and scanned for the operation matching each method and URL.
func (svc *Service) fetchTools(ctx context.Context, toolURLs []string) ([]llmapi.Tool, error) {
	if len(toolURLs) == 0 {
		return nil, nil
	}

	type urlInfo struct {
		method   string
		url      string
		hostPort string
		docKey   string
	}
	infos := make([]urlInfo, 0, len(toolURLs))
	hostOrder := make([]string, 0)
	seenHost := map[string]bool{}
	for _, raw := range toolURLs {
		method, toolURL := splitToolMethod(raw)
		hostPort, docKey, err := canonicalizeToolURL(toolURL)
		if err != nil {
			return nil, errors.Trace(err, "url", raw)
		}
		infos = append(infos, urlInfo{method: method, url: toolURL, hostPort: hostPort, docKey: docKey})
		if !seenHost[hostPort] {
			seenHost[hostPort] = true
			hostOrder = append(hostOrder, hostPort)
		}
	}

	docs := make(map[string]*openapi.Document, len(hostOrder))
	var docsMu sync.Mutex
	jobs := make([]func(ctx context.Context) error, 0, len(hostOrder))
	for _, hp := range hostOrder {
		jobs = append(jobs, func(ctx context.Context) error {
			doc, err := svc.fetchOpenAPIDoc(ctx, hp)
			if err != nil {
				return errors.Trace(err, "host", hp)
			}
			docsMu.Lock()
			docs[hp] = doc
			docsMu.Unlock()
			return nil
		})
	}
	err := svc.Parallel(ctx, jobs...)
	if err != nil {
		return nil, err // No trace
	}

	tools := make([]llmapi.Tool, 0, len(infos))
	names := utils.ToolNames{}
	for _, info := range infos {
		doc := docs[info.hostPort]
		ops := doc.Paths[info.docKey]
		if len(ops) == 0 {
			return nil, errors.New("no openapi entry for tool URL", "url", info.url, http.StatusBadRequest)
		}
		op := ops[strings.ToLower(info.method)]
		if op == nil {
			methods := strings.ToUpper(strings.Join(slices.Sorted(maps.Keys(ops)), ", "))
			return nil, errors.New("tool takes %s and not %s, use its MethodURL", methods, info.method,
				"url", info.url,
				http.StatusBadRequest,
			)
		}
		tool, err := operationToTool(info.url, info.method, op, doc)
		if err != nil {
			return nil, errors.Trace(err, "url", info.url)
		}
		canonicalURL := strings.TrimPrefix(info.docKey, "/")
		tool.Name = utils.ToolName(tool.Name, tool.Method, canonicalURL)
		// An endpoint listed twice is included once
		added, err := names.Claim(tool.Name, tool.Method, canonicalURL)
		if err != nil {
			return nil, errors.Trace(err, "url", info.url)
		}
		if added {
			tools = append(tools, tool)
		}
	}
	return tools, nil
}

// fetchOpenAPIDoc retrieves the OpenAPI document for a specific host via the connector's
// built-in /openapi.json handler, which lives on :888 regardless of the port a tool listens
// on. The returned doc covers endpoints across all ports (filtered by the caller's claims);
// the per-tool path lookup keys remain port-qualified, so the call site can match on the
// tool's actual host:port.
func (svc *Service) fetchOpenAPIDoc(ctx context.Context, hostPort string) (*openapi.Document, error) {
	host, _, _ := strings.Cut(hostPort, ":")
	doc, status, err := controlapi.NewClient(svc).ForHost(host).OpenAPI(ctx)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if status != 0 && status != http.StatusOK {
		return nil, errors.New("openapi fetch failed", "status", status)
	}
	if doc == nil {
		return nil, errors.New("empty openapi document")
	}
	return doc, nil
}

// splitToolMethod splits the method that may precede a tool URL from it. No method is the same as ANY, for which the
// OpenAPI document lists a function or a workflow as POST.
func splitToolMethod(raw string) (method string, toolURL string) {
	method, toolURL, ok := strings.Cut(strings.TrimSpace(raw), " ")
	if !ok {
		method, toolURL = "ANY", method
	}
	method = strings.ToUpper(method)
	if method == "ANY" {
		method = "POST"
	}
	return method, strings.TrimSpace(toolURL)
}

// canonicalizeToolURL parses a tool URL and returns the host:port (port defaulting to 443) and
// the canonical OpenAPI path key (e.g. "/calculator.example:443/arithmetic").
func canonicalizeToolURL(raw string) (hostPort, docKey string, err error) {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", errors.Trace(err)
	}
	if u.Hostname() == "" {
		return "", "", errors.New("missing hostname in tool URL")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", "", errors.New("query arguments not allowed in tool URL", http.StatusBadRequest)
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}
	hostPort = u.Hostname() + ":" + port
	path := u.Path
	if path == "" {
		path = "/"
	}
	// Reconcile path-arg syntax with what openapi/render.go emits in doc.Paths keys: {name...} (framework's
	// greedy form) is stripped to {name}, since OpenAPI's path templating syntax has no notion of greedy
	// matching. Without this, a Def with a greedy path arg would canonicalize to a docKey that no entry in
	// doc.Paths matches.
	path = canonicalizePathArgs(path)
	docKey = "/" + hostPort + path
	return hostPort, docKey, nil
}

// canonicalizePathArgs rewrites path arguments to match the form used by the OpenAPI renderer.
// See openapi/render.go for the source of truth.
func canonicalizePathArgs(path string) string {
	parts := strings.Split(path, "/")
	for i := range parts {
		if !strings.HasPrefix(parts[i], "{") || !strings.HasSuffix(parts[i], "}") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(parts[i], "{"), "}")
		name = strings.TrimSuffix(name, "...")
		parts[i] = "{" + name + "}"
	}
	return strings.Join(parts, "/")
}

// operationToTool converts an OpenAPI operation into an LLM-callable tool.
func operationToTool(toolURL, method string, op *openapi.Operation, doc *openapi.Document) (llmapi.Tool, error) {
	switch op.XFeatureType {
	case openapi.FeatureFunction, openapi.FeatureWorkflow:
	default:
		return llmapi.Tool{}, errors.New("unsupported feature type", "type", op.XFeatureType, http.StatusBadRequest)
	}
	name := op.XName
	if name == "" {
		name = firstWord(op.Summary)
	}
	if name == "" {
		name = firstWord(op.Description)
	}
	if !toolschema.TakesObject(doc, op) {
		return llmapi.Tool{}, errors.New("tool input is not an object", http.StatusBadRequest)
	}
	schema, err := json.Marshal(toolschema.Input(doc, op), json.Deterministic(true))
	if err != nil {
		return llmapi.Tool{}, errors.Trace(err)
	}
	var outputSchema jsontext.Value
	output := toolschema.Output(doc, op)
	if output != nil {
		outputSchema, err = json.Marshal(output, json.Deterministic(true))
		if err != nil {
			return llmapi.Tool{}, errors.Trace(err)
		}
	}
	return llmapi.Tool{
		Name:           name,
		Description:    op.Description,
		InputSchema:    schema,
		QueryArguments: toolschema.QueryArguments(doc, op),
		OutputSchema:   outputSchema,
		URL:            toolURL,
		Method:         strings.ToUpper(method),
		Type:           op.XFeatureType,
	}, nil
}

// firstWord extracts the leading identifier-like token (letters, digits, underscore) from s,
// skipping any leading non-identifier characters. Returns "" if no such token exists.
func firstWord(s string) string {
	start := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		isIdent := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
		if start < 0 {
			if isIdent {
				start = i
			}
			continue
		}
		if !isIdent {
			return s[start:i]
		}
	}
	if start < 0 {
		return ""
	}
	return s[start:]
}

// toolErrorResult returns the result that tells the LLM that a tool failed. The provider of the LLM is outside the
// application, so it is not given the internal details of the error other than in LOCAL and TESTING.
func (svc *Service) toolErrorResult(err error) jsontext.Value {
	redact := svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING
	_, message := utils.ToolError(err, redact)
	result, _ := json.Marshal(map[string]string{"error": message})
	return result
}

// toolArguments returns the arguments of a tool call, or an error if they are not a JSON object. A call without any has
// those of an empty object.
func toolArguments(tc llmapi.ToolCall) (arguments jsontext.Value, err error) {
	if len(tc.Arguments) == 0 {
		return jsontext.Value("{}"), nil
	}
	if !utils.IsJSONObject(tc.Arguments) {
		return nil, errors.New("tool arguments are not a JSON object", http.StatusBadRequest)
	}
	return tc.Arguments, nil
}

// declaredFields returns the fields that the schema of an object declares. Without a schema, it returns them all.
func declaredFields(fields map[string]jsontext.Value, schema jsontext.Value) (map[string]jsontext.Value, error) {
	if len(schema) == 0 {
		return fields, nil
	}
	var object struct {
		Properties map[string]jsontext.Value `json:"properties"`
	}
	err := json.Unmarshal(schema, &object)
	if err != nil {
		return nil, errors.Trace(err)
	}
	declared := map[string]jsontext.Value{}
	for name, value := range fields {
		_, ok := object.Properties[name]
		if ok {
			declared[name] = value
		}
	}
	return declared, nil
}

// toolResult returns the result of a tool call from the JSON that the tool replied with, whose attachments are taken out of
// the Output to the Attachments.
func toolResult(callID string, reply []byte, outputSchema jsontext.Value) (result llmapi.ToolResult, err error) {
	result = llmapi.ToolResult{CallID: callID, Output: string(reply)}
	if len(outputSchema) == 0 {
		return result, nil
	}
	var schema jsonschema.Schema
	err = json.Unmarshal(outputSchema, &schema)
	if err != nil {
		return result, errors.Trace(err)
	}
	rest, attachments := toolschema.TakeAttachments(&schema, reply)
	result.Output = string(rest)
	for _, a := range attachments {
		var data []byte
		if a.Data != "" {
			data, err = base64.StdEncoding.DecodeString(a.Data)
			if err != nil {
				return result, errors.Trace(err)
			}
		}
		result.Attachments = append(result.Attachments, llmapi.Attachment{
			Name:      a.Label,
			MediaType: a.MediaType,
			Data:      data,
			URI:       a.URI,
		})
	}
	return result, nil
}

// executeTool invokes a Microbus endpoint over the bus with the given arguments and returns its result.
func (svc *Service) executeTool(ctx context.Context, tc llmapi.ToolCall, tools []llmapi.Tool) (result llmapi.ToolResult, err error) {
	failed := func(err error) llmapi.ToolResult {
		return llmapi.ToolResult{CallID: tc.ID, Output: string(svc.toolErrorResult(err))}
	}

	// Find the tool definition to get the URL and method
	var def llmapi.Tool
	for _, t := range tools {
		if t.Name == tc.Name {
			def = t
			break
		}
	}
	if def.URL == "" {
		// Tell the LLM, which can correct the name, rather than failing the whole chat
		return failed(errors.New("tool not found: %s", tc.Name, http.StatusNotFound)), nil
	}

	// Count this invocation regardless of the dispatch path; outcome is flipped to "error" on any failure,
	// including the soft failures (transport error, >=400 status) that this function folds into the tool result.
	outcome := "ok"
	defer func() { svc.IncrementToolCalls(ctx, 1, def.URL, def.Type, outcome) }()

	arguments, err := toolArguments(tc)
	if err != nil {
		outcome = "error"
		return failed(err), nil
	}
	query, body, err := toolschema.SplitArguments(arguments, def.QueryArguments)
	if err != nil {
		outcome = "error"
		return failed(err), nil
	}

	// Ensure the URL has a scheme
	toolURL := def.URL
	if !strings.Contains(toolURL, "://") {
		toolURL = "https://" + toolURL
	}
	// Empty the path arguments, which the request would otherwise fill from its query
	toolURL, err = httpx.FillPathArguments(toolURL)
	if err != nil {
		outcome = "error"
		return result, errors.Trace(err)
	}

	// Use the method from the tool definition, default to POST
	method := def.Method
	if method == "" || method == "ANY" {
		method = "POST"
	}

	// Invoke the endpoint over the bus
	resp, err := svc.Request(
		ctx,
		pub.Method(method),
		pub.URL(toolURL),
		pub.GrantURL("ANY https://*:0/{path...}"),
		pub.Query(query),
		pub.Body(body),
		pub.ContentType("application/json"),
	)
	if err != nil {
		// Return the error as a tool result rather than failing the whole chat
		outcome = "error"
		return failed(err), nil
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusBadRequest {
		outcome = "error"
		body, _ := io.ReadAll(resp.Body)
		errResult, _ := json.Marshal(map[string]string{"error": string(body)})
		return llmapi.ToolResult{CallID: tc.ID, Output: string(errResult)}, nil
	}

	reply, err := io.ReadAll(resp.Body)
	if err != nil {
		outcome = "error"
		return result, errors.Trace(err)
	}
	result, err = toolResult(tc.ID, reply, def.OutputSchema)
	if err != nil {
		outcome = "error"
		return result, errors.Trace(err)
	}
	return result, nil
}
