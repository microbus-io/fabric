## Design Rationale

### Single wire endpoint, internal dispatch

The microservice exposes one HTTP endpoint (`//mcp:0`) and dispatches on the JSON-RPC `method` field. This matches MCP clients' expectation of one URL per server (Claude Desktop, Claude Code, custom integrations). Splitting into three Microbus endpoints would not be MCP-compliant - real clients send JSON-RPC envelopes to a single URL.

### Capabilities: tools only, no `listChanged`

The server advertises the `tools` capability without `listChanged`. The bus's tool set is effectively static within a session - microservices come and go between deploys, not mid-session - so sending `notifications/tools/list_changed` would force MCP clients to re-fetch without delivering meaningful new state. If real use cases for in-session tool churn appear (auth-gated tools that surface after login, plugin-style runtime registration), `listChanged` is purely additive and can be added without breaking clients.

Newer clients learn of a change from the `ttlMs` of `tools/list` instead. It is the 30 seconds that the OpenAPI portal
caches the document that the tools come from. Its `cacheScope` is `private`, because the tools depend on the caller's
claims, and a shared cache would show one caller the tools of another.

### Stateless dispatch, no SSE

Every supported method is request/response. We do not stream: no `notifications/*` are emitted, no `Last-Event-ID` resumption, no SSE bookkeeping. Plain `POST /mcp` with a JSON response works for every method. The "stateful edge / sticky sessions / DistribCache" machinery only matters once we adopt server-push, which we don't.

The endpoint subscribes to `ANY` method only to answer those other than `POST` with a `405`. Older clients open a `GET`
stream after the handshake and send a `DELETE` at the end. Their revisions of the spec have a server without streams or
sessions answer with a `405`, not with the `404` of a route that is not there.

### `tools/list` derives from the OpenAPI portal

Tool definitions come from the openapi portal's aggregate document, not by walking the bus directly. This piggybacks on the portal's per-claim and per-port filtering - the caller's authorization is enforced once at the source, not duplicated here. The MCP microservice forwards its request port to the portal via a `pub.URL` override: the portal filters by the port its request was addressed to (`httpx.EffectivePort`), which would otherwise be the wildcard `0` of the portal's route, and keep only the paths on `:0`.

### Input schemas are objects that stand on their own

MCP requires the `inputSchema` of a tool to be of type `object`, and a client that validates the reply of `tools/list`
may reject all of it over one tool. An operation whose request body is a list or a scalar is therefore left out of the
catalog. It could not work as a tool either, since the `arguments` of a call are always an object. An untyped body does
accept an object, so it is listed, with the type added.

`httpRequestBody` is a convention of the Go code that a client does not see: the fields of the body are arguments of the tool,
beside those that the function takes from its path and its query. A call sends the latter in the query, since the body has no
place for them (`toolschema.SplitArguments`), and leaves the path arguments of the URL empty, which a function then takes from
the query. Do not fill the path, as `pub` does from the query of any other request: a request is routed by its decoded path, so
with a slash in an argument a call would reach another endpoint than that of the tool.

The client does not have the OpenAPI document, so `toolschema.Input` resolves every reference into it. It inlines a
type where it can, since not every client or model API follows references. A type that refers to itself, directly or
through others, goes under the `$defs` of the tool's own schema instead, once. Do not inline such types up to the point
where one repeats: that leaves a dead reference, and writes a group of types that refer to each other out once for each
order in which they can be reached, which came to 39 MB for 9 types.

### Functions only

`tools/list` exposes only functions. A web handler has no typed input, so its tool could not tell a model which
arguments to pass, and most return pages for people. Leaving them out also keeps MCP endpoints off the list, which are
web handlers: the portal's own, and those that applications put in front of it. Do not mark endpoints one by one as
hidden instead, which every application would have to remember for each of its own. `llm.core`
refuses a web handler as a tool for the same reason.

Tasks are not independent call units, and workflows are
asynchronous: a flow can run for longer than any request budget, or park on an interrupt waiting for a human. An MCP
`tools/call` is a synchronous request/response that the agent waits on within its turn, so running a workflow behind
it would silently turn an asynchronous unit into a synchronous one, bounded by the ingress time budget and leaving a
running flow behind when the call times out. Posting the workflow URL directly does not run it either; it returns the
graph. A workflow is therefore treated like any unknown name: absent from `tools/list`, and `[404] tool not found` on
`tools/call`.

The explicit way to reach workflows over MCP would be the MCP Tasks extension, where the server answers a long call
with a task handle that the client polls. It maps onto the foreman directly (the flow key as the task ID, `Create` to
start, `Poll` for `tasks/get`), but it needs both client and server to opt in and the portal does not implement it.

### Attachments are items of their own

A model reads base64 inside the JSON text as text, at the cost of every character, and cannot see the image. So the
attachments of a reply are taken out of the JSON, and each becomes an item. MCP gives an image or audio no name, and a
model is not told which field an item came from, so a text with the field's name, or the `Name` of the attachment, precedes each.

Any other file is an embedded `resource`, which clients support to different degrees. Its URI is required, and is made up
of the label: nothing can be read from it. The spec has a server that embeds resources declare the `resources` capability
too, but as a SHOULD, and the portal does not: it has no resources to list or read.

Only a result itself, or an element of a list or a map that is one, is taken. One deeper in the reply stays as it is, which
keeps the rule and the labels simple.

`toolschema.TakeAttachments` recognizes an attachment by the tool's output schema: a string `mediaType`, and a `data` in
base64, as the renderer describes any `[]byte`. The Go type does not reach the portal. Do not mark the type with a keyword
of its own instead: `jsonschema` drops the keywords that it does not know when the document is read back. Do not go by the
reply alone either, where a `data` that is ordinary text looks the same.

An attachment with a `URI` is a `resource_link`, which the client fetches on its own.

Do not offer links to endpoints on the bus, read through the portal with `resources/read`. The portal is behind the HTTP
ingress, so a client could name any `GET` endpoint and reach it around the firewall, the blocked paths and the middleware.
Nor does reading through the ingress help: it strips the actor, and its middleware would run twice for one request. A file
of the application is returned as data, or linked to by its external URL.

### `tools/call` re-fetches the aggregate

The handler re-fetches the aggregate on every call rather than caching the mapping of tools to URLs, so that it has no cache to
invalidate when microservices come or go. The distributed cache of the OpenAPI portal spares the multicast. What remains is the
parsing of the document, which took 25 ms for 400 functions on an M1 Pro.

### An envelope without an `id` is a notification

JSON-RPC forbids a reply to a notification, and tells one by the absence of its `id`, whatever the method. An `id` of
`null` is present, so it gets a reply. The portal acts on no notification, and MCP requires an `id` of every request, so
an envelope without one is acknowledged and not dispatched: a `tools/call` without an `id` does not run its tool. The
acknowledgment is a `202` with no body, as the Streamable HTTP transport requires.

### Errors as content blocks, not JSON-RPC errors

A tool that fails to invoke returns a `content` array with `isError: true` rather than a JSON-RPC error object. So does a tool that doesn't exist, to an older client. A client of `2026-07-28` gets a JSON-RPC error for it, as the spec asks, which tells it to fetch again a list of tools that it cached. This surfaces the failure to the model so the conversation can continue, rather than failing the whole turn. JSON-RPC errors are reserved for protocol-level failures (parse error, invalid envelope, method not found, malformed params, `arguments` that are not an object, unsupported jsonrpc version).

The error message is plain text, prefixed with the HTTP status code when present (e.g. `[404] tool not found`). MCP clients pass the content directly to the model as natural language - JSON envelopes are unnecessary structure that the model would just have to parse out. The status code prefix is the one piece of structured information worth surfacing because models reason differently about retryable failures (5XX) versus permanent ones (4XX).

So a tool whose microservice is not on the bus, as during a deployment, is a `502`, rather than the `404` marked
`undelivered` of the framework, and a time budget that ran out is the framework's `504`. The portal does not retry
either.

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

### Two kinds of clients on one endpoint

MCP `2026-07-28` has no handshake: each request names its version and capabilities in its `_meta`, and mirrors its
version, method and tool name in headers. Every earlier revision opens with `initialize`. The spec lets a server support
either kind or both, and a client that knows only one kind fails at a server of the other. The portal supports both,
since what tells them apart, in `protocol.go`, is small next to the clients that it keeps. `checkProtocol` decides by
the version in the header, not by the method, so each request stands on its own and the portal keeps no session. Only
`initialize` may come without a version, since the client does not know yet which one to name.

- **The headers are checked against the body** because a proxy may route or authorize by them, and a request whose
  headers say one thing and its body another would pass the proxy as the one and run as the other. A header that appears
  twice is refused for the same reason. So is a version in the body other than that of the header, whichever they are:
  the version tells the proxy whether it can trust the other headers. Only `Mcp-Name` may be encoded in base64, as in the
  spec, since a proxy does not expect it of the others.
- **`server/discover` and the error for an unsupported version list the older versions too,** so that a client that does
  not know `2026-07-28` can fall back to one of them.
- **The two older revisions are served alike.** What differs between them does not touch a server that has only tools.
- **Revisions before `2025-06-18` are not supported.** Their requests do not name a version, so they cannot be told from
  those of a client that leaves out the header, and they lack links. `initialize` answers their clients with the latest of
  the older revisions, as the spec asks, and they disconnect if they do not know it.

`params`, `arguments` and `_meta` that are null are taken for none, which is how an encoder can write an empty one. This gets no
request around the check of its headers, since a request whose body names no version is served by the version in its header.

Add a revision to the lists in `protocol.go` only together with what it requires of the handlers.

### A refused token is not taken for none

The portal is open to everyone, and lists the tools that the actor may call. So a client whose token is refused would get a
`200` with fewer tools, and nothing would tell the user why. The spec requires a `401` for such a token, by which the client
gets another. Two places answer it:

- **The HTTP ingress refuses a token of `bearer.token.core`,** such as one that expired, before the request gets to the portal
  (`coreservices/httpingress/middleware/CLAUDE.md`). It removes such a token from the request also when it accepts it, so the
  portal never sees one.
- **The portal refuses any other bearer token** (`tokenRefused`), such as that of an outside identity provider, which the ingress
  leaves in the `Authorization` header for microservices to authenticate. The portal accepts none, so a bearer token that comes
  without an actor is a `401`, by any method.

A client without a token still gets the open tools. The actor alone decides what a client may see and call, and the portal
reads the header only to tell a token that was not accepted from none.

Only the header counts, by which the spec has clients send their token. The ingress takes a token from the `Authorization`
cookie too, but that is for browsers, which are not clients of the portal: MCP is an envelope over the endpoints made for LLMs,
and a page calls the endpoints themselves through the ingress.

### What is left to the ingress

The spec requires a server to validate `Origin`, against DNS rebinding. The HTTP ingress does it for every endpoint: it
serves only its `AllowedHosts`, and refuses with a `403` an origin that its lists of origins exclude. The portal does not
publish the metadata of an authorization server, so a client gets its token some other way. An application that wants a
`401` for a caller without one puts an endpoint of its own in front of the portal, as `.claude/rules/mcp.txt` describes.
