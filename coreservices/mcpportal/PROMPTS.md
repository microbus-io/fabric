## MCP Portal Core Service

Create a core microservice at hostname `mcp.core` that exposes the bus's tools to LLM clients via the Model Context Protocol (MCP). The directory is named `mcpportal` to avoid clashing with a potential `mcp` package name.

Expose one HTTP wire endpoint:

- `MCP` on `POST //mcp:0` - accepts JSON-RPC 2.0 envelopes and dispatches on `method`.

The `:0` wildcard means the MCP server accepts connections on any ingress port. The `//` prefix makes the path root-relative, so the external URL is `https://ingress.host/mcp` regardless of which port the client connects on.

### JSON-RPC Dispatch

Read the entire request body, unmarshal as `jsonrpcRequest` (preserving `id` and `params` as `json.RawMessage` to echo IDs back unchanged and defer param decoding to each handler). Dispatch on `method`:

- `initialize` - respond with `protocolVersion` (`"2024-11-05"`), `capabilities: {tools: {}}`, and `serverInfo: {name: "Microbus MCP Portal", version: <connector version>}`.
- `tools/list` - fetch the OpenAPI portal aggregate and convert each function and web operation to an MCP tool descriptor (name, description, inputSchema). Tasks and workflows are not exposed: an MCP tool call is synchronous and a workflow is not.
- `tools/call` - re-fetch the aggregate, locate the named tool, reconstruct its bus URL as `"https:/" + pathKey`, POST the arguments as JSON, return the response body as `content[0].text`.
- `ping` - respond with `{}`.
- Notifications (any envelope without an `id`, whatever its method) - respond with HTTP 200 and no body, without dispatching. An `id` of `null` is a request.
- Unknown methods - return JSON-RPC error code `-32601`.

### Tool List

Fetch the OpenAPI portal aggregate via `openapiportalapi.NewClient(svc).WithOptions(pub.URL(overrideURL)).Document(...)` where `overrideURL` replaces the `:0` port in `openapiportalapi.Document.URL()` with the request's actual port (defaulting to `443`). This forces the portal to filter tools to the caller's port.

Iterate paths and methods in sorted order. Skip operations with an empty `x-name`. Name each tool `utils.ToolName(x-name, method, pathKey)`, passing the path key without its leading slash (e.g. `Arithmetic_770e749299d7`). Record each name with `utils.ToolNames.Claim`; if a name already stands for a different operation, log the collision as an error and skip the later operation. Skip operations whose input cannot be an object (`toolschema.TakesObject`), logging them at the debug level. Build `inputSchema` with `toolschema.Input`: the request body's schema, or an object synthesized from the operation's parameters when there is no request body, with the types of the OpenAPI document inlined and recursive ones under the schema's own `$defs`.

### Tool Call

Re-fetch the aggregate on every `tools/call` (the portal's distributed cache absorbs the cost). Resolve the named tool from the same catalog that `tools/list` reads. Return errors as content blocks with `isError: true` rather than JSON-RPC errors, so the LLM can continue the conversation. Prefix the error message with the HTTP status code when present (e.g. `[404] tool not found`). Set `isError: true` only when `svc.Request` returns an error, not on non-2xx responses with a nil error.

### Design Notes

- The service is stateless per request - no session state, no SSE, no `listChanged` notifications.
- Tool discovery is claim-filtered at the source (the OpenAPI portal); no authorization logic lives here.
- Tool names end with a hash of the operation's method and URL, so a name depends only on its own operation, and both `tools/list` and `tools/call` read them from the same catalog.
