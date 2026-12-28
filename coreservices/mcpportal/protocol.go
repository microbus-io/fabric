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
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// modernVersion is the revision of the MCP spec whose requests each name their protocol version, with no handshake.
const modernVersion = "2026-07-28"

// legacyVersions are the revisions of the MCP spec that open with an initialize handshake, and whose later requests name
// the version in a header, latest first.
var legacyVersions = []string{"2025-11-25", "2025-06-18"}

// Keys of the _meta of a request or a result.
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
)

// MCP error codes, in the range that the spec reserves for its own.
const (
	rpcHeaderMismatch     = -32020
	rpcUnsupportedVersion = -32022
)

// cacheTTL is how long a client may keep the reply of tools/list and server/discover. It is the time that the OpenAPI
// portal caches the document that the tools come from.
const cacheTTL = 30 * time.Second

// supportedVersions returns the revisions of the MCP spec that the portal serves, latest first.
func supportedVersions() []string {
	return append([]string{modernVersion}, legacyVersions...)
}

// negotiateVersion returns the revision with which to answer an initialize request: the one it asks for if the portal
// supports it with a handshake, or else the latest that the portal does.
func negotiateVersion(params jsontext.Value) string {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	if slices.Contains(legacyVersions, p.ProtocolVersion) {
		return p.ProtocolVersion
	}
	return legacyVersions[0]
}

// checkProtocol tells whether to serve the request by the rules of modernVersion or by those of legacyVersions, and
// checks that its header names a supported version and that its headers match its body. Only an initialize request may
// name no version.
func checkProtocol(r *http.Request, req *jsonrpcRequest) (modern bool, rpcErr *jsonrpcError) {
	var p struct {
		Meta map[string]jsontext.Value `json:"_meta"`
		Name string                    `json:"name"`
	}
	if len(req.Params) > 0 {
		err := json.Unmarshal(req.Params, &p)
		if err != nil {
			return false, badRequest(rpcInvalidParams, "invalid params")
		}
	}
	var version string
	rawVersion, ok := p.Meta[metaProtocolVersion]
	if ok {
		err := json.Unmarshal(rawVersion, &version)
		if err != nil || version == "" {
			return false, badRequest(rpcInvalidParams, "invalid _meta field: "+metaProtocolVersion)
		}
	}
	headerVersion := r.Header.Get("MCP-Protocol-Version")

	if req.Method == "initialize" && version == "" && len(r.Header.Values("MCP-Protocol-Version")) == 0 {
		return false, nil
	}
	rpcErr = matchHeader(r, "MCP-Protocol-Version", cmp.Or(version, headerVersion))
	if rpcErr != nil {
		return true, rpcErr
	}
	if slices.Contains(legacyVersions, headerVersion) {
		return false, nil
	}
	if headerVersion != modernVersion {
		return true, unsupportedVersion(headerVersion)
	}
	if version == "" {
		return true, badRequest(rpcInvalidParams, "missing _meta field: "+metaProtocolVersion)
	}
	rpcErr = matchHeader(r, "Mcp-Method", req.Method)
	if rpcErr != nil {
		return true, rpcErr
	}
	if req.Method == "tools/call" && p.Name != "" {
		rpcErr = matchHeader(r, "Mcp-Name", p.Name)
		if rpcErr != nil {
			return true, rpcErr
		}
	}
	var capabilities map[string]jsontext.Value
	err := json.Unmarshal(p.Meta[metaClientCapabilities], &capabilities)
	if err != nil || capabilities == nil {
		return true, badRequest(rpcInvalidParams, "missing or invalid _meta field: "+metaClientCapabilities)
	}
	return true, nil
}

// matchHeader returns an error unless the request has exactly one value of the header, and it matches that of the body.
// Only Mcp-Name may be encoded.
func matchHeader(r *http.Request, name string, bodyValue string) *jsonrpcError {
	values := r.Header.Values(name)
	if len(values) == 0 {
		return badRequest(rpcHeaderMismatch, "Header mismatch: missing "+name+" header")
	}
	if len(values) > 1 {
		return badRequest(rpcHeaderMismatch, "Header mismatch: more than one "+name+" header")
	}
	value, ok := values[0], true
	if name == "Mcp-Name" {
		value, ok = decodeHeader(value)
	}
	if !ok || value != bodyValue {
		message := "Header mismatch: " + name + " header does not match the body value " + strconv.Quote(bodyValue)
		return badRequest(rpcHeaderMismatch, message)
	}
	return nil
}

// decodeHeader decodes a header value that a client sent as =?base64?...?= because it is not safe in a header.
func decodeHeader(value string) (decoded string, ok bool) {
	encoded, ok := strings.CutPrefix(value, "=?base64?")
	if !ok {
		return value, true
	}
	encoded, ok = strings.CutSuffix(encoded, "?=")
	if !ok {
		return value, true
	}
	b, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", false
	}
	return string(b), true
}

// badRequest returns an error to answer with a 400.
func badRequest(code int, message string) *jsonrpcError {
	return &jsonrpcError{
		Code:       code,
		Message:    message,
		statusCode: http.StatusBadRequest,
	}
}

// unsupportedVersion returns the error for a protocol version that the portal does not support, which lists those that
// it does.
func unsupportedVersion(requested string) *jsonrpcError {
	rpcErr := badRequest(rpcUnsupportedVersion, "Unsupported protocol version")
	rpcErr.Data = map[string]any{
		"supported": supportedVersions(),
		"requested": requested,
	}
	return rpcErr
}
