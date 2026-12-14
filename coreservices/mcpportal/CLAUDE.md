## Design Rationale

### Single wire endpoint, internal dispatch

The microservice exposes one HTTP endpoint (`POST //mcp:0`) and dispatches on the JSON-RPC `method` field. This matches MCP clients' expectation of one URL per server (Claude Desktop, Claude Code, custom integrations). Splitting into three Microbus endpoints would not be MCP-compliant - real clients send JSON-RPC envelopes to a single URL.

### Capabilities: tools only, no `listChanged`

The server advertises the `tools` capability without `listChanged`. The bus's tool set is effectively static within a session - microservices come and go between deploys, not mid-session - so sending `notifications/tools/list_changed` would force MCP clients to re-fetch without delivering meaningful new state. If real use cases for in-session tool churn appear (auth-gated tools that surface after login, plugin-style runtime registration), `listChanged` is purely additive and can be added without breaking clients.

### Stateless dispatch, no SSE

Every supported method is request/response. We do not stream: no `notifications/*` are emitted, no `Last-Event-ID` resumption, no SSE bookkeeping. Plain `POST /mcp` with a JSON response works for every method. The "stateful edge / sticky sessions / DistribCache" machinery only matters once we adopt server-push, which we don't.

### `tools/list` derives from the OpenAPI portal

Tool definitions come from the openapi portal's aggregate document, not by walking the bus directly. This piggybacks on the portal's per-claim and per-port filtering - the caller's authorization is enforced once at the source, not duplicated here. The MCP microservice forwards its request port to the portal via a `pub.URL` override: the portal filters by the port its request was addressed to (`httpx.EffectivePort`), which would otherwise be the wildcard `0` of the portal's route, and keep only the paths on `:0`.

### Input schemas are objects that stand on their own

MCP requires the `inputSchema` of a tool to be of type `object`, and a client that validates the reply of `tools/list`
may reject all of it over one tool. An operation whose request body is a list or a scalar is therefore left out of the
catalog. It could not work as a tool either, since the `arguments` of a call are always an object. An untyped body does
accept an object, so it is listed, with the type added.

The client does not have the OpenAPI document, so `toolschema.Input` resolves every reference into it. It inlines a
type where it can, since not every client or model API follows references. A type that refers to itself, directly or
through others, goes under the `$defs` of the tool's own schema instead, once. Do not inline such types up to the point
where one repeats: that leaves a dead reference, and writes a group of types that refer to each other out once for each
order in which they can be reached, which came to 39 MB for 9 types.

### Functions and web handlers only

`tools/list` exposes only function and web operations. Tasks are not independent call units, and workflows are
asynchronous: a flow can run for longer than any request budget, or park on an interrupt waiting for a human. An MCP
`tools/call` is a synchronous request/response that the agent waits on within its turn, so running a workflow behind
it would silently turn an asynchronous unit into a synchronous one, bounded by the ingress time budget and leaving a
running flow behind when the call times out. Posting the workflow URL directly does not run it either; it returns the
graph. A workflow is therefore treated like any unknown name: absent from `tools/list`, and `[404] tool not found` on
`tools/call`.

The explicit way to reach workflows over MCP would be the MCP Tasks extension, where the server answers a long call
with a task handle that the client polls. It maps onto the foreman directly (the flow key as the task ID, `Create` to
start, `Poll` for `tasks/get`), but it needs both client and server to opt in and the portal does not implement it.

### `tools/call` re-fetches the aggregate

The handler re-fetches the aggregate on every call rather than caching the mapping of tools to URLs. The openapi portal's distributed cache already absorbs the cost, and a stateless handler avoids cache-invalidation logic when microservices come or go.

### An envelope without an `id` is a notification

JSON-RPC forbids a reply to a notification, and tells one by the absence of its `id`, whatever the method. An `id` of
`null` is present, so it gets a reply. The portal acts on no notification, and MCP requires an `id` of every request, so
an envelope without one is acknowledged and not dispatched: a `tools/call` without an `id` does not run its tool. The
acknowledgment is a `200` with no body. The `202` that clients know from MCP's Streamable HTTP transport belongs to a
later protocol version than the one the portal declares, whose own HTTP transport is not a single endpoint.

### Errors as content blocks, not JSON-RPC errors

A tool that doesn't exist or fails to invoke returns a `content` array with `isError: true` rather than a JSON-RPC error object. This surfaces the failure to the model so the conversation can continue, rather than failing the whole turn. JSON-RPC errors are reserved for protocol-level failures (parse error, method not found, malformed params, unsupported jsonrpc version).

The error message is plain text, prefixed with the HTTP status code when present (e.g. `[404] tool not found`). MCP clients pass the content directly to the model as natural language - JSON envelopes are unnecessary structure that the model would just have to parse out. The status code prefix is the one piece of structured information worth surfacing because models reason differently about retryable failures (5XX) versus permanent ones (4XX).

In LAB and PROD, `utils.ToolError` keeps the message of a 4xx, which tells the model what to correct, and replaces that
of any other error with the standard text of its status, as the HTTP ingress does for its clients. The portal has to do
so itself: the ingress cannot tell an error inside a reply with a `200`. The JSON-RPC errors follow the same rule, and
the portal logs what they leave out. In LOCAL and TESTING the message is whole.

### `isError` only when `Request` returned an error

In Microbus, `svc.Request` returns a non-nil `error` for every real failure - transport problems, panics, or handlers that returned an error (status code is attached to the error, not delivered as a non-2XX response with `err == nil`). A nil error means the round-trip completed normally; the response status code is whatever the handler chose to write. Web handlers in particular can legitimately return 4XX with `err == nil` to express normal negative results (e.g. 404 for a lookup miss, 304 for not-modified). Treating those as `isError: true` would mislabel normal responses as failures and push the model to retry or apologize when it should just read the body and continue. So `isError: true` is set exactly when `Request` returned an error, never based on the response status code.

### Tool names end with a hash of the endpoint's URL

A tool is named after its `x-name` and a 12-digit hex hash of its method and canonical URL (`host:port/route`, the
aggregate's path key without the leading slash): `Arithmetic_770e749299d7`. Feature names are unique only within a
microservice, but MCP needs unique tool names. The hash supplies the uniqueness. It derives from the operation's method
and route alone, so a name depends only on its own operation, not on what else is deployed or visible to the caller, and
a name never comes to address a different operation. Two routes that declare the same feature get distinct names,
whether they are on different hostnames, on one hostname during a rolling deploy that changes the route, or on a custom
route hostname shared by two microservices. So do same-named operations that share a route with different methods, and
operations on one route whose long names trim to the same prefix. A route change renames the tool, as it already breaks
every other caller of the old route; a rollout that keeps its routes merges into one path key and one name. `tools/list`
and `tools/call` both read the names from one catalog (`toolCatalog`), so a call always resolves the name that was
advertised.

Two operations under one name, which only a collision of the 48-bit hash between operations whose `x-name`s trim to
the same prefix can cause, are logged as an error, and only the first in path and method order is exposed. `llm.core`
fails the call instead, but the portal serves one catalog to every caller, so failing would take every tool away from
everyone over one pair. The order is sorted, so both `tools/list` and `tools/call` keep the same operation.

A tool name keeps up to 24 characters of the `x-name` (`utils.ToolName`), so with the underscore and the 12-digit
hash it is at most 37 characters long. Model APIs accept at most 64 characters of letters, digits, `_` and `-`, and MCP
clients prefix the tools they forward, as Claude Code does with `mcp__<server>__`. The 37 characters leave 27 for the
prefix, so Claude Code's fits a server name of up to 20 characters (64 - 37 - 7). With a longer server name only long
`x-name`s overflow: a 21-character server name overflows from an `x-name` of 24 characters, and each further character
of the server name lowers that by one. A longer `x-name` is trimmed, and the hash keeps a trimmed name unique. A cap
configured per portal would let an operator with a longer server name lower it, but only an operator who knew to; one
fixed cap serves the common server names without a setting. The hash is 48 bits rather than more because a collision
is reported rather than silent (above), so the odds need only be negligible, and each further hex digit would take a
character from the `x-name` or the prefix.

Gemini also requires a leading letter, which the `x-name` supplies since subscription names are upper-case
identifiers. The name carries no hostname: route hostnames may contain `_` and URL specials (the ingress maps an
external URL's first path segment to the internal hostname, so a route on `//$.xml` serves `/$.xml`), and a hostname
would crowd the name. The tool's description is the operation's description, the feature's godoc, which is
what tells the model what the tool does.

### Protocol version

The `protocolVersion` returned by `initialize` is bumped only when MCP spec revisions land *and* handlers are updated to match. The constant lives in `service.go` as `mcpProtocolVersion`.

