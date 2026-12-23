## MCP Portal Core Service

Create a core microservice at hostname `mcp.core` that exposes the bus's tools to LLM clients via the Model Context Protocol (MCP). The directory is named `mcpportal` to avoid clashing with a potential `mcp` package name.

Expose one HTTP wire endpoint:

- `MCP` on `ANY //mcp:0` - accepts JSON-RPC 2.0 envelopes by `POST` and dispatches on `method`. Answers any other HTTP method with a 405 and `Allow: POST`. Answers a request with an `Authorization: Bearer` header but no actor with a 401 and `WWW-Authenticate: Bearer error="invalid_token"`, whatever its method.

The `:0` wildcard means the MCP server accepts connections on any ingress port. The `//` prefix makes the path root-relative, so the external URL is `https://ingress.host/mcp` regardless of which port the client connects on.

### JSON-RPC Dispatch

Read the entire request body, unmarshal as `jsonrpcRequest` (preserving `id` and `params` as `json.RawMessage` to echo IDs back unchanged and defer param decoding to each handler). Dispatch on `method`:

- `tools/list` - fetch the OpenAPI portal aggregate and convert each function to an MCP tool descriptor (name, description, inputSchema). Web handlers, which have no typed input, are not exposed, and neither are tasks and workflows: an MCP tool call is synchronous and a workflow is not.
- `tools/call` - re-fetch the aggregate, locate the named tool, reconstruct its bus URL as `"https:/" + pathKey`, send the arguments as JSON with the method of the operation, return the response body as the items of `content`.
- Notifications (any envelope without an `id`, whatever its method) - respond with HTTP 202 and no body, without dispatching. An `id` of `null` is a request.
- Unknown methods - return JSON-RPC error code `-32601`.
- A body that is not JSON - return `-32700`. JSON that is not a valid envelope, such as a batch, one without a `method`, or one whose `id` is not a string, a number or null - return `-32600`, with the `id` if it is valid. `params` that are not an object - return `-32602`.

### Protocol Versions

Support MCP `2026-07-28` beside the older revisions `2025-11-25` and `2025-06-18`, on the same endpoint and without sessions. The `MCP-Protocol-Version` header decides which kind a request is of. It must appear once and match the version in the `_meta`, if there is one, or else respond with HTTP 400 and the error `-32020`. Only an `initialize` request may leave the version out, and is then of the old kind.

For a request of the new kind:

- Check that the `Mcp-Method` and, for `tools/call`, `Mcp-Name` headers each appear once and match the body, decoding an `Mcp-Name` sent as `=?base64?...?=`. Otherwise respond with HTTP 400 and the error `-32020`.
- Respond to an unsupported version with HTTP 400 and the error `-32022`, whose `data` has the `supported` and `requested` versions, and to a missing version or `clientCapabilities` in `_meta` with HTTP 400 and the error `-32602`.
- `server/discover` - respond with `supportedVersions`, `capabilities: {tools: {}}`, `ttlMs` and `cacheScope: "public"`.
- Add `resultType: "complete"` and the server's identity in `_meta` to each result, and `ttlMs` (30 seconds) and `cacheScope: "private"` to that of `tools/list`.
- Respond to an unknown tool with the error `-32602`, and to an unknown method, `initialize` and `ping` included, with HTTP 404 and the error `-32601`.

For a request of the old kind:

- `initialize` - respond with the `protocolVersion` that the client asks for if it is one of the older revisions, or else the latest of them, `capabilities: {tools: {}}`, and `serverInfo: {name: "Microbus MCP Portal", version: <connector version>}`.
- `ping` - respond with `{}`.

### Tool List

Fetch the OpenAPI portal aggregate via `openapiportalapi.NewClient(svc).WithOptions(pub.URL(overrideURL)).Document(...)` where `overrideURL` replaces the `:0` port in `openapiportalapi.Document.URL()` with the request's actual port (defaulting to `443`). This forces the portal to filter tools to the caller's port.

Iterate paths and methods in sorted order. Skip operations with an empty `x-name`. Name each tool `utils.ToolName(x-name, method, pathKey)`, passing the path key without its leading slash (e.g. `Arithmetic_770e749299d7`). Record each name with `utils.ToolNames.Claim`; if a name already stands for a different operation, log the collision as an error and skip the later operation. Skip operations whose input cannot be an object (`toolschema.TakesObject`), logging them at the debug level. Build `inputSchema` with `toolschema.Input`: an object with the operation's parameters and the fields of its request body as properties, with the types of the OpenAPI document inlined and recursive ones under the schema's own `$defs`.

### Tool Call

Re-fetch the aggregate on every `tools/call` (the OpenAPI portal caches it). Resolve the named tool from the same catalog that `tools/list` reads. Empty the path arguments of its URL, send the arguments that its request body has no field for in the query (`toolschema.QueryArguments`, `toolschema.SplitArguments`), and the others in the body. Return the JSON as a `text` item, without the attachments of the reply (`toolschema.TakeAttachments`). Follow it, for each attachment, with a `text` item that has its label, such as `cover:` or `chapters[0]:`, and an `image` or `audio` item, or for another media type an embedded `resource` with a `blob` and a URI made of the label. An attachment with a `URI` is a `resource_link` named by its label. Send `{}` for `arguments` that are missing or `null`, and refuse others that are not an object with the error `-32602`. Return errors as content blocks with `isError: true` rather than JSON-RPC errors, so the LLM can continue the conversation. Prefix the error message with the HTTP status code when present (e.g. `[404] tool not found`), which `utils.ToolError` gives. Set `isError: true` only when `svc.Request` returns an error, not on non-2xx responses with a nil error.

### Design Notes

- The microservice is stateless per request - no session state, no SSE, no `listChanged` notifications.
- Tool discovery is claim-filtered at the source (the OpenAPI portal); no authorization logic lives here.
- Tool names end with a hash of the operation's method and URL, so a name depends only on its own operation, and both `tools/list` and `tools/call` read them from the same catalog.
