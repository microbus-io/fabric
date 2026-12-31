# Developing With the Microbus Framework

## Instructions for Agents

**CRITICAL**: This project follows a microservices architecture based on the Microbus framework. Always follow the patterns and conventions in this file.

**CRITICAL**: Before performing any task, check for pertinent skills in `.claude/skills/`. Follow the workflow of the most relevant skill.

**CRITICAL**: After completing any change to a microservice, always follow the `housekeeping` skill.

**CRITICAL**: After compaction of the context window, re-read this file.

**CRITICAL**: Comments in the code that include the word `HINT` or `MARKER` in all-caps are there to guide you. Do not remove them.

**CRITICAL**: Never edit a file with a comment that includes `Code generated` and `DO NOT EDIT`.

### Reading Framework Design Notes

When you need to understand *why* a Microbus framework package behaves a certain way (not just *how* to use it), read the `CLAUDE.md` file inside that package in the local Go module cache. These files capture design rationale that godoc does not, and they are not bundled into this project. Substitute the package (e.g. `connector`) for `<package>`:

```bash
ver=$(go list -m -f '{{.Version}}' github.com/microbus-io/fabric)
cat "$(go env GOMODCACHE)/github.com/microbus-io/fabric@$ver/<package>/CLAUDE.md"
```

The module cache is read-only; do not edit those files. If `go list` reports the framework is not in `go.mod`, the project does not depend on Microbus and these notes do not apply.

## Key Concepts

### Microservices and Features

A Microbus application comprises a multitude of microservices that communicate over a messaging bus using the HTTP protocol.

A microservice consists of the following features:
- **Web handler endpoints** - raw `http.ResponseWriter`/`http.Request` handlers for serving HTML, files, or custom HTTP responses
- **Functional endpoints (RPCs)** - typed request/response functions with input/output structs, marshaling, and client stubs
- **Outbound events** - messages this microservice fires for others to consume
- **Inbound event sinks** - handlers that react to events emitted by other microservices
- **Configuration properties** - runtime settings (strings, durations, booleans, etc.)
- **Task endpoints** - typed handlers for agentic workflow steps, receiving and returning state via a `workflow.Flow` carrier
- **Workflow graphs** - definitions of agentic workflow structure, describing task transitions and conditions
- **Tickers** - recurring operations on a schedule
- **Metrics** - counters, gauges, and histograms for observability

### Subscription Route

The subscription route of an endpoint is resolved relative to the hostname of the microservice to form an internal Microbus URL. External clients reach the endpoint through the HTTP ingress proxy, which prepends the microservice hostname to the path. For example, route `/my/path` on `myservice.hostname` is internally `https://myservice.hostname/my/path` and externally `https://webserver.hostname/myservice.hostname/my/path`.

It's recommended to set the route of a subscription to match the name of its handler, in kebab-case, e.g. `/my-handler`.

The route `/` maps to the root path of the microservice. A route is required: `cmd/genservice` refuses an empty one.

Set a port by prepending it to the route, e.g. `:123/my-path`. A port alone with no path is also valid, e.g. `:123`. The default port is `:443`.

Encase path arguments in curly braces, e.g. `/foo/{foo}/bar/{bar}`. Append a `...` to the name of the last path argument to capture the remainder of the path, e.g. `/my-path/{greedy...}`. Every path argument has a name, used once in the route. Path arguments must span an entire segment of the route. A route such as `/x{bad}x` is not allowed, and neither is one with a query or a fragment, such as `/search?q=x`.

The routes of a microservice may not overlap: no request may match two of its subscriptions, or it fails to start. A path argument matches any value, so `/orders/{id}` overlaps with `/orders/search` for the same method or `ANY`. Give one of them another path, such as `/order-search`, or handle both in one endpoint. Routes that differ only in the names of their path arguments must name them alike, also if their methods differ, since they are one path to OpenAPI: not `GET /orders/{id}` and `DELETE /orders/{orderID}`. The port `:0` matches any port, so `:0/{path...}` overlaps with the built-in endpoints on `:888`: name the port instead.

Start a route with `//` or `https://` to set an absolute path mapped to the root of the ingress proxy (e.g. `//my/path` becomes `https://webserver.hostname/my/path`). The special route `//root` maps to `/`.

### Ports

The route port selects where a subscription matches. Conventional assignments include `:443` for standard endpoints,
`:444` for mesh-internal endpoints, `:417` for events, `:428` for tasks, `:435` for events that remote clients serve
over a WebSocket (see `.claude/rules/websockets.txt`), `:888` for management, `:127` for the replicas of a microservice
alone, and `:666` for trust roots. A subscription on `:0` matches any port other than `:127` and `:666`.

The table shows which destination ports the firewall permits for a matching route on a configured HTTP ingress.

| Internal route | `LOCAL` ingress | Ingress outside `LOCAL` |
| --- | --- | --- |
| `:443` | Allowed | Allowed |
| `:0` wildcard | Matches allowed destination ports, including `:443` | Matches allowed destination ports, including `:443` |
| `:127`, `:666` or `:888` | Blocked | Blocked |
| Other ports below 1024, including `:444`, `:417`, `:428`, and `:435` | Allowed | Blocked |
| `:1024` to `:65535` | Allowed | Allowed when listed in `AllowedInternalPorts` |

The table covers the ingress firewall. For broker traffic, check the caller's NATS `PUB` and the receiver's
`SUB` permissions. Short-circuit calls within a process do not traverse the broker. Choose ports and access policy
together. In particular, a claimless `:0` or `:443` endpoint is public wherever the ingress exposes its route, and
`:444` can be reachable when running in `LOCAL`. Use `requiredClaims` for sensitive functions and web handlers,
including endpoints that use a stored credential on a caller's behalf.

Use `:127`, the private port, for an endpoint that only the replicas of the same microservice call, such as one that
synchronizes their state. The connector refuses a call from any other microservice with a `500`, so the handler does not
check `FromHost`, and needs no `requiredClaims`. Call it with the microservice's own client: `NewMulticastClient(svc)`
for all replicas, the caller included, or `NewClient(svc).ForHost(id+"."+svc.Hostname())` for one, by its `ID()`. In a
test, call it with the client of the microservice under test, or of a second replica, since the tester is refused. Do
not place one in a microservice that calls URLs that it is given, which could be made to call it.

Reserve `:666` for trust roots: endpoints whose compromise undermines the framework's security guarantees, such as
minting tokens with arbitrary claims or running shell commands on the host. Do not place an endpoint on `:666`
without confirming it meets that threshold, and treat each new `:666` endpoint or call site as an expansion of the
trust-root tier. **Leave `requiredClaims` empty on `:666` trust-root endpoints.** A token minter that requires its
own token prevents a caller from obtaining its first token. Restrict NATS `:666` `PUB` rights to explicitly trusted
caller bundles, and keep trust-root microservices isolated from untrusted callers.

### Magic HTTP Arguments

Functional endpoints use typed Go function signatures for their inputs and outputs. Three special argument names - `httpRequestBody`, `httpResponseBody` and `httpStatusCode` - provide direct control over HTTP request/response semantics from within a functional endpoint.

- **`httpRequestBody`** - Input argument deserialized directly from the HTTP request body. Other inputs come from query/path arguments. None of them can have the name of a field of the `httpRequestBody`, in a function or an event, so that each name stands for one value: for a `Person` with a `Key`, use `PUT /persons/{personKey}`, and not `{key}`.
- **`httpResponseBody`** - Output argument serialized as the sole HTTP response body. Other outputs are excluded. It is JSON whatever its type, so use a web handler to return an image or a file to a browser.
- **`httpStatusCode`** - `int` output argument that sets the HTTP status code (defaults to `200`).

Used together they expose a functional endpoint as a REST API - e.g. a `POST` create taking
`httpRequestBody *Object` and returning `(key ObjectKey, httpStatusCode int, err error)` with
`http.StatusCreated`, or a `GET` load returning `(httpResponseBody *Object, httpStatusCode int, err error)`
with `http.StatusNotFound` when absent.

### Authentication and Authorization

Microbus uses JWT-based authentication. Endpoints can require specific claims using `requiredClaims` boolean expressions (e.g. `roles->'admin'`); the expression syntax is in Required JWT Claims below.

For functions and web handlers outside the trust-root tier, use `requiredClaims` to express which actors may
call a sensitive endpoint. An empty expression admits every caller who can reach the route. Use the Ports table
to check reachability across deployment modes, and leave publicly reachable routes ungated only when their
operations are intentionally public.

**IMPORTANT**: If the microservice reads actor claims (`frame.Of(ctx).ParseActor`), imports auth-related packages (`bearertokenapi`, `accesstokenapi`), or the task involves setting up authentication infrastructure, read `.claude/rules/auth.txt` before proceeding.

### Required JWT Claims

`requiredClaims` is a boolean expression over access token claims. Supported syntax:

- Boolean operators `&&`, `||` and `!`. `&&` binds tighter than `||`
- Comparison operators `==`, `!=`, `<`, `<=`, `>` and `>=`
- Regexp operators `=~` and `!~`, with the value on the left and the quoted regular expression on the right, e.g. `email=~"@example\.com$"`
- Contains operator `->`, with a list on the left, e.g. `roles->'admin'` checks whether the value `"admin"` is present in the claim `"roles": ["admin", "elevated"]`
- Length `len(claim)` of a list or an object, e.g. `len(roles)>=2`
- Grouping operators `(` and `)`, also to negate a condition, e.g. `!(roles->'admin')`
- Constants `true`, `false` and `nil`, numbers of magnitude below 2^53, and strings in `'`, `"` or `` ` ``. Write a larger ID as a string
- Paths: `.` for a property of a nested object, `['any key']` for a key that is not a name of letters, digits and underscores, e.g. `['https://example.com/roles']->'admin'`, and `[0]` for an element of a list

A claim on its own is true unless it is absent, `nil`, `false`, zero, or an empty string, list or object. Quote a value only if it is a string: `roles->admin` looks for the value of the claim `admin`.

Two claims that are both missing do not compare: `dept==owner` is false, and so is `dept!=owner`. A negation such as `!(dept==owner)` is therefore true for an actor who has neither. Compare with `nil` to check for a missing claim. The `when` of a workflow follows the same rule.

Issuer verification is enforced at the framework layer: the connector pins JWKS lookup to the framework's token services, and the `iss` claim of every verified token is guaranteed to match a pinned hostname. Adding an `iss=~"access.token.core"` predicate to `requiredClaims` is therefore redundant and should be omitted. The `idp` claim holds the issuer of the claims that the access token was minted from, which for a request through the HTTP ingress is always `https://bearer.token.core`, and not an external identity provider. To know which provider signed the user in, have the microservice that mints the bearer token add a claim of its own, under a name other than `idp`, which is overwritten.

### SQL-Backed Microservices

A microservice that keeps its data in a SQL database uses the [`github.com/microbus-io/sequel`](https://github.com/microbus-io/sequel) package, which gives MySQL, MariaDB, PostgreSQL, CockroachDB, SQL Server and SQLite one API, with migrations, testing databases and telemetry. The microservice opens and migrates the database in `OnStartup` and closes it in `OnShutdown`, and its endpoints run their SQL directly, with no further persistence layer.

**IMPORTANT**: Before adding a SQL database to a microservice, or if the microservice uses SQL (imports `database/sql` or `github.com/microbus-io/sequel`), read `.claude/rules/sequel.txt`.

### Agentic Workflows

Agentic workflows allow microservices to collaborate on multi-step processes. A workflow is a directed graph of tasks orchestrated by the Foreman core service. Each task is an endpoint that reads from and writes to a shared state carried by a `*workflow.Flow`. Tasks are registered on port `:428` by default. To invoke another microservice's workflow as an isolated child flow from inside a task body, use its generated `xapi.NewSubgraph(flow)` client (the `Executor` is test-only); see `.claude/rules/workflows.txt`.

**A task is not an independent call unit.** A task is only ever a node in a graph; the independently-invocable, engine-backed unit is the workflow. There is no way to call a task as a synchronous function, expose it as an LLM tool, or run it as a standalone child flow - to make one unit of work invocable, author a (one-node) workflow and run or subgraph it. Composition from inside a task body is therefore either graph composition (the callee is a node in the same graph, sharing state) or a subgraph of a declared workflow (state-isolated). If the same logic must exist as both a function and a task, extract a plain Go helper that both handlers call, rather than making the task callable as a function.

In this codebase, **"workflow", "agent", and "agentic workflow" are interchangeable terms** for the same `workflow.Graph` construct. An LLM call is not a prerequisite - rule-based, deterministic, small-model, and LLM-driven workflows are all agents. When a user says "create an agent" or "create an agentic workflow", they mean "create a workflow"; use the `add-workflow` skill. When they say "agent step" or "agentic task", they mean a task endpoint; use the `add-task` skill. A microservice whose sole purpose is to host one workflow is scaffolded with `add-microservice` like any other, and its hostname follows the same domain-oriented naming as every other host - there is no special suffix that marks a host as an agent.

**IMPORTANT**: If the microservice defines tasks or workflows (has `tasks` or `workflows` in its `manifest.yaml`), read `.claude/rules/workflows.txt` before proceeding.

### Calling Python

Microservices that need Python libraries (PyTorch, pandas, sentence-transformers, etc.) for their core compute own a Python virtual environment, and the local subprocess that runs in it, via the [`github.com/microbus-io/pyvenv`](https://github.com/microbus-io/pyvenv) module. The Go side handles all framework concerns (logging, tracing, config, downstream calls); Python is a pure compute kernel reached via local pipes to a long-lived worker subprocess.

**IMPORTANT**: If the microservice's directory contains a `python.go` and/or a `service.py` at its root (i.e. it was scaffolded with `add-python-microservice`), read `.claude/rules/python.txt` before proceeding.

### Going live during `OnStartup`

The connector puts a microservice live, activating its subscriptions and announcing them, once `OnStartup` returns. Code
in `OnStartup` that needs the microservice to be reachable, such as code that asks other microservices to call it back,
calls `svc.ActivateAutomaticSubscriptions()` first. The microservice is live from that point, and the connector finds
the work done when `OnStartup` returns. Once live, a config refresh may also call the `OnChanged` callbacks, so
set up what they use before the call. The call waits for NATS to confirm the subscriptions, best effort: a failure is
logged, not returned, and the next call on the bus reports a connection that is down. The call is idempotent, and a
subscription registered with `svc.Subscribe` after the microservice is live is activated at once, unless it is manual.

### Manual subscriptions and per-name activation

A subscription can be registered with the `sub.Manual()` option, in which case the connector skips it during the user-business activation wave of `Startup` and during the deactivation wave of `Shutdown`. The subscription stays off the bus, and unicast callers get a `404` `undelivered`, until user code (typically inside `OnStartup` or a resource-ready callback) brings it online via `svc.ActivateSubscription(names...)`, which waits for NATS to confirm the named subscriptions before it returns. The confirmation is best effort: a failure is logged, not returned, and NATS registers the subscriptions when the connection comes back. A subscription generated from `definition.go` is named by its declaration's `Name` field, e.g. `svc.ActivateSubscription(myapi.MyFunction.Name)`. The symmetric `svc.DeactivateSubscription(ctx, names...)` takes it back off the bus while leaving it registered, and returns once the requests in flight on it complete, or `ctx` ends, so that the resource behind it can be released safely. In `OnShutdown`, requests that do not complete within half of the time left of the shutdown budget are cancelled, as those on automatic subscriptions are before it, so that time is left to release the resource. A manual subscription belongs to the microservice through `OnShutdown`, which takes it off before it releases the resource; one still active after `OnShutdown` is taken off without waiting for its requests, and logged.

Useful when a handler depends on a heavy resource (Python venv, database connection, ML model load) that isn't ready by the end of `OnStartup`, or that may need to be rebuilt mid-lifecycle (e.g. on a `410 Gone` from a remote allocator). The microservice goes live on the bus immediately for control-plane reachability while the manual handler stays off-bus until the resource is provisioned. Unicast callers' load balancing routes around the cold replica until the sub activates.

Activation is valid from `OnStartup` until shutdown begins, and refused from then on, so that a late callback of a resource cannot put a subscription back on the bus. Deactivation is valid through `OnShutdown` too, which is where a microservice takes its manual subscriptions off before it releases what they use.

To act on a group of related subscriptions, tag them at registration with `sub.Tag("name")` (multiple tags allowed) and iterate `svc.Subscriptions()` to filter by tag, type, or any other field on `connector.SubscriptionInfo`. `svc.ActivateSubscription(names...)` is idempotent, and activating the group in one call waits once for all of it.

```go
var names []string
for _, s := range svc.Subscriptions() {
    if slices.Contains(s.Tags, "python") {
        names = append(names, s.Name)
    }
}
err := svc.ActivateSubscription(names...)
```

The pattern lets a microservice with multiple manual groups (e.g. a Python venv and a database pool) recover one group without disturbing the other.

### Manifest

Each microservice has a `manifest.yaml` documenting the features it *exposes* - its interface contract. Read all
manifests when starting work to build a map of the system. Outbound dependencies (which microservices it calls),
database usage, and HTTP egress targets are *not* here - those are derived from source by `cmd/gencreds` (ACL signing)
and `cmd/gentopology` (topology diagram).

**IMPORTANT**: `myserviceapi/definition.go` is the single source of truth. `manifest.yaml`, `myserviceapi/client.go`,
`intermediate.go`, `mock.go`, and `mock_test.go` are generated from it by `cmd/genservice` (the `housekeeping`
skill runs it). Hand edits to those files are overwritten on the next regeneration. Change `definition.go` and
regenerate, never the reverse - so you never author manifest YAML, only read it.

Top-level sections: `general`, `webs`, `functions`, `outboundEvents`, `inboundEvents`, `configs`, `tickers`,
`metrics`, `tasks`, `workflows`. Each feature is keyed by its PascalCase name with a `description` and, where
applicable, a `signature`. The YAML is self-describing; the non-obvious decode rules are:

- **`general`**: holds `name`, `hostname`, `description`, `package`, and `modifiedAt`. `hostname` is unique
  across the app; `modifiedAt` is RFC 3339 UTC at the actual edit time (not midnight).
- **`method`** (webs/functions/events): one of `GET HEAD POST PUT DELETE OPTIONS TRACE PATCH`, or `ANY` for
  all methods. Case-insensitive; unknown tokens are rejected at registration with `405`.
- **`loadBalancing`**: `default` (load-balanced on the hostname queue), `none` (multicast to all peers), or a custom
  queue name matching `^[a-zA-Z0-9\.]+$`, of up to 1024 characters (load-balanced within the queue, multicast across
  queues).
- **`requiredClaims`**: a boolean expression over JWT claims; the request is denied if unmet (syntax in Required JWT
  Claims above).
- **`timeBudget`**: per-endpoint max duration declared via the `sub.TimeBudget` option. The framework shortens the
  inbound deadline to `min(caller budget, declared)` and cancels an over-running handler via its context. Recorded
  only when declared, and only the declared value (never the deployment-effective one); otherwise the connector
  default and the foreman `TimeBudget` ceiling apply. Same meaning for tasks. The value is the duration string as
  `definition.go` writes it, e.g. `5s`.
- **`signature`**: a valid Go signature. Configs - the getter, return type `string`/`int`/`float64`/
  `time.Duration`/`bool`. Tasks - excludes `ctx`, `flow *workflow.Flow`, `err`; an `Out`-suffixed output is the
  read-modify-write pair of its same-named input (i.e. `foo`/`fooOut` map to the same state field). Workflows - declared input
  fields before the parens, output fields inside, an `Out` suffix marking a read-modify-write field; types are
  informational since state is untyped JSON.
- **`configs`**: `secret` (never logged), `callback` (`OnChanged` fires on change), `default`, and `validation`:
  `str <regexp>`, `bool`, `int [0,60]`, `float [0.0,1.0)`, `dur (0s,24h]`, `set Red|Green|Blue`, `url`, `email`,
  `json`. Range brackets: `[` inclusive, `(` exclusive; omit a bound for open-ended (`int [1,]`, `dur [,24h]`). A rule
  prefixed with `optional` (`optional url`) also admits the empty value; without it, a rule that rejects the empty
  value makes the config required.
- **`metrics`**: `kind` is `counter`/`gauge`/`histogram`; `buckets` are histogram boundaries; `otelName` is the
  OpenTelemetry name; `observable` metrics are measured just-in-time. The `otelName` of a counter carries **no**
  `_total` suffix - that suffix is a Prometheus convention the scrape exporter appends at the `/metrics` boundary
  (de-duplicating if already present), whereas the OTLP push path uses the name verbatim; so a counter named
  `app_requests` is queried in Prometheus as `app_requests_total`.
- **`tickers`**: `interval` is the duration between iterations, the duration string as `definition.go` writes it.
- **`inboundEvents`**: `package` is the import path of the event-source microservice.

### Markers

Each feature of a microservice has corresponding code across several files: the declaration in `*api/definition.go`, the handler in `service.go`, the subscription in `intermediate.go`, the client stub in `*api/client.go`, the mock in `mock.go`, and the test in `service_test.go`. To locate all code related to a specific feature, search for `// MARKER: FeatureName` comments within the microservice's directory. For example, to find all code related to the `Hello` feature of the `hello.example` microservice, search for `MARKER: Hello` under its directory.

Markers are scoped to a single microservice - different microservices can define features with the same name, so always search within the specific microservice's directory.

## Project Structure

- Each microservice lives in its own directory with a `*api/` subdirectory for its public interface (client stubs, types, and endpoint declarations)
- The main app is at `main/main.go`

### API Package Layout

Each `*api/` directory contains:

- **`definition.go`** (hand-written, the single source of truth) - the public contract: the `Hostname`, `Name`, `Version`, and `Description` consts, and one `define.*` var per feature together with its In/Out struct types, e.g. `var MyEndpoint = define.Function{Name: "MyEndpoint", Host: Hostname, Method: "POST", Route: "/my-endpoint", In: MyEndpointIn{}, Out: MyEndpointOut{}}`. Declare each feature in exactly that form, one name to a `var` and a plain `define.*` literal as its value, and import `define` without an alias: `cmd/genservice` refuses any other. Every `define.*` var sets `Name` to the name of the var, and code names the feature by it at run time rather than by a string, e.g. `svc.ActivateSubscription(myapi.MyEndpoint.Name)`. The In and Out structs are named after the feature, one pair per feature, declared in the api package with no anonymous members. Each field becomes a parameter of the generated code, named after the field with its leading capitals lowered, so no field may be named `Ctx`, `Err`, `Svc`, `Error`, `Errors`, `T` or `Assert`, nor `Flow` in a task or workflow, nor `Status` or `Yield` in a workflow, nor a name that lowers to a Go keyword or a predeclared type or constant, such as `Type`, `Default`, `Range`, `String` or `Any`, and no two fields of a feature may lower to the same name: an output that echoes input `X` is `XEcho`, and a task's read-modify-write output of `Count` is `CountOut`. The var's godoc is the feature's description; write it as a `/* */` block comment for better readability when it spans multiple lines. Write it for a reader who sees only that text, such as an LLM that chooses a tool, or a developer who reads the OpenAPI document. Start with the name of the feature and what it does, then say when to use it, and what it does not do if that is easy to assume. Mention side effects, such as a charge or an email. Use plain text, without `[Name]` links or markdown, and leave out how it is implemented. Describe the arguments and results in the `jsonschema_description` tags of their fields rather than in the godoc. Keep backticks and `*/` out of the godoc, which the generated code copies into a raw string and a block comment, and write field values as literals rather than named constants or variables (other than `Host: Hostname`): `cmd/genservice` reads them without evaluating the code and rejects a value it cannot read. Durations are strings, e.g. `TimeBudget: "5s"` and `Interval: "1m30s"`. `cmd/genservice` names an import by the last element of its path, or the element before a major version element (`github.com/golang-jwt/jwt/v5` is `jwt`), so name each of the project's own packages after the last element of its path, and import any other package whose name differs from that under an alias, e.g. `trace "go.opentelemetry.io/proto/otlp/trace/v1"`, whose package is named `v1`. Import `time` only as the standard `"time"`, without an alias, and give no other package the name `time`.
- **sibling type files** (hand-written) - one per complex domain type (e.g. `point.go` -> `type Point struct{...}`), plus type aliases to other packages' types (`type Point = anotherapi.Point`).
- **`client.go`** (generated by `cmd/genservice`) - the proxy stubs: `Client`, `MulticastClient`, `MulticastTrigger`, `Hook`, `Executor`, `Subgraph`, and per-feature methods with `Response` wrappers for multicast.

Feature declarations and In/Out structs belong in `definition.go`. The OpenAPI document is *not* maintained here - it's built at runtime by the connector (`connector/control.go`) from the live subscription map, scoped to `Function`/`Web`/`Workflow` features and filtered by the caller's actor claims.
- `config.yaml` sets configuration properties, scoped by microservice hostname or `all:`. Secrets go in git-ignored `config.local.yaml`
  ```yaml
  my.service:
    MyConfig: value
  all:
    SharedConfig: true
  ```
- `env.yaml` sets OS environment variables that are not already set. Secrets go in git-ignored `env.local.yaml`

## Common Patterns

### Working With Static Resource Files

Place static resource files in the `resources` directory of the microservice, or a subdirectory thereof. These files are embedded inside the binary using `go:embed`.

Resource files are accessed in the code using `svc.ReadResFile` or `svc.ResFS`.

If the file is a text or HTML template, use `svc.WriteResTemplate(w, "template.html", data)` to read and execute it in a single operation. HTML templates must be named with a `.html` extension for proper escaping. `svc.WriteResTemplate` does not support func maps or custom delimiters - use the standard library pattern if either is required.

### Calling Downstream Microservices

Use the generated client stub for type-safe communication with downstream microservices. Four client types are available in each `*api` package:

- **`NewClient`** - unicast (one-to-one) request/response. Returns a single result, load-balanced among peers.
- **`NewMulticastClient`** - multicast (one-to-many) request/response. Returns an iterator of zero or more responses from all peers.
- **`NewMulticastTrigger`** - fires outbound events defined in the microservice's API. Used by the event source to notify subscribers.
- **`NewHook`** - subscribes to inbound events from another microservice. Used by event sinks to react to events.

Prefer to create a client or a hook in the same expression that calls it, as in the examples below, rather than keep one in a variable or a struct field or pass it to a function. It holds no more than `svc`, a hostname and options, so create it again for each call. `cmd/gencreds` derives the NATS permissions of the microservice from that expression, and grants a client it cannot follow every endpoint of its microservice, other than those on port `:666`, which it denies. Likewise, pass a string literal to `ForHost` where the hostname is fixed, since any other argument is granted every hostname, and spell out the `pub` options of a `svc.Request` or `svc.Publish` in the function that calls it, since options that arrive from elsewhere are granted every URL. Write the URL as a string literal, and set the parts that vary as path and query arguments, e.g. `svc.Request(ctx, pub.GET("https://other.host/items/{id}"), pub.QueryArg("id", id))`, rather than concatenate it, so that only that endpoint is granted. Where the URL is known only at run time, declare the endpoints that the request can reach with `pub.Grant` in its options, e.g. `pub.Grant(otherapi.Load)`, which is also checked when the request is made. This does not apply to tests.

**IMPORTANT**: Before writing a call whose URL or hostname is known only at run time, or one that a microservice makes from code outside its directory, such as a claims transformer or a middleware in `main.go`, or a shared package, and when `cmd/gencreds --check` gives a warning, read `.claude/rules/acl.txt`.

Unicast returns a single result; trace and propagate its error:

```go
validated, err := downstreamapi.NewClient(svc).ValidateOrder(ctx, orderID)
if err != nil {
	return errors.Trace(err)
}
```

Multicast (a one-to-many call, or firing an outbound event and awaiting responses) returns an iterator of zero or
more responses; call `.Get()` on each element for its result and error:

```go
for e := range downstreamapi.NewMulticastClient(svc).ValidateOrder(ctx, orderID) {
	validated, err := e.Get()
	if err != nil {
		return errors.Trace(err)
	}
	// ...
}
```

Fire-and-forget an outbound event in a goroutine launched with `svc.Go`, calling the trigger without ranging over it:

```go
svc.Go(ctx, func(ctx context.Context) (err error) {
	myserviceapi.NewMulticastTrigger(svc).OnOrderCreated(ctx, order)
	return nil
})
```

Subscribe to an inbound event - typically in `OnStartup` - with
`eventsourceapi.NewHook(svc).OnOrderCreated(svc.onOrderCreated)`, where the handler has the event's signature and
returns an `error`.

The `ctx` of a handler ends when the handler returns, and a call to another microservice ends with it. Do not use it for
a call that must outlast the handler, such as an event that is fired and forgotten: make such a call in `svc.Go`, or
range over its responses before the handler returns. The `ctx` that `svc.Parallel` gives its jobs ends the same way,
when `svc.Parallel` returns, or as soon as a job fails. A call on a `ctx` that is already cancelled is not sent. One
whose `ctx` is cancelled while it waits returns an error that wraps `context.Canceled`, or the usual `404` `undelivered`
if none took the request. The other microservice is not told, and may still complete the work, as after a timeout, so
retry only what is safe to repeat.

A multicast ends, when it is cancelled or times out, with an error for each microservice that took the request and did
not respond yet, after the responses that arrived. `frame.Of(e.HTTPResponse).FromHost()` and `FromID()` name it. A loop
that returns at the first error sees only one of them.

A handler's `ctx` can also end while the handler works, when its time budget runs out or its microservice shuts down,
and the process can stop at any point. Changes that must happen together, such as charging a card and recording the
charge, must not be left half done with no way to recover: make them one transaction, or make each one safe to repeat,
keyed by the operation, such as `flow.StepKey()` in a task, so that running the work again completes it. Do not reverse
committed changes because the `ctx` ended: its caller stopped waiting, and did not ask for the work to be undone.
Compensation that must happen belongs in the workflow, as an `onError` transition or a task of its own.

### Logging

Use `svc.LogDebug`, `svc.LogInfo`, `svc.LogWarn` and `svc.LogError` to print to the log. Logs include attributes in the `slog` name=value pair pattern, e.g. `svc.LogError(ctx, "Job failed", "job", jobID, "error", err)`. Use the label `"error"` when logging an `error`. In most cases there is no need to log errors - any error returned from an endpoint is automatically logged by Microbus.

Write the message as a fixed string, and put everything that varies in attributes, such as an ID or the text of an error. The message is a label of the `microbus_log_messages` metric, so one that varies adds a series to it for each value: write `svc.LogInfo(ctx, "Order shipped", "order", orderID)`, and not `svc.LogInfo(ctx, "Order "+orderID+" shipped")`.

`svc.LogDebug` calls are filtered out by default. Set the env var `MICROBUS_LOG_DEBUG=1` (e.g. when running `go test` or starting a binary) to enable verbose debug output when diagnosing an issue.

### Distributed Tracing

Every call to an endpoint is automatically wrapped with a trace span. The span can be accessed via `svc.Span(ctx)` and extended with `SetAttributes` or `LogInfo` using the slog name=value pair pattern. All downstream service calls automatically participate in the trace.

### Goroutines

Use `svc.Go(ctx, func)` to launch a goroutine in the context of a microservice. It runs until the microservice shuts down: shutdown waits for up to half of its budget for it to complete, then cancels its context, before `OnShutdown`. `svc.Go` refuses to launch once shutdown cancels its context, which includes `OnShutdown`. Use `svc.Parallel(ctx, func1, func2, ...)` to launch multiple goroutines and wait for all to complete. Each job receives a cancelable subcontext of `ctx` that is canceled when any job errors, so a job that observes its context can abandon its work early; a job that should run to completion regardless can ignore its context argument and capture the outer `ctx` instead.

For long-lived background work that should run for the whole microservice lifetime (worker pools,
refillers, model warmers, periodic reconcilers), launch raw goroutines from `OnStartup` passing
`svc.Lifetime()` as the root context. `svc.Lifetime()` is valid by the time `OnStartup` runs and
stays valid through `OnShutdown`; the framework cancels it only after `OnShutdown` returns. Track
your goroutines with a `sync.WaitGroup` and drain them inside `OnShutdown` before returning, so
in-flight work finishes cleanly before the lifetime ctx is cancelled. Don't capture `OnStartup`'s
`ctx` argument for this: it's cancelled once the startup ends, out from under long-running
goroutines.

Shutdown takes the microservice off the bus, waits for up to half of its budget for the requests in flight on its
subscriptions to complete, and cancels those that do not, together with its tickers and the goroutines launched with
`svc.Go`, before it calls `OnShutdown`. The wait is bounded, so a handler that does not return once its context is
cancelled can still be running when `OnShutdown` releases what it uses; release resources in a way that a late request
fails on cleanly. Manual subscriptions take requests through `OnShutdown` until the microservice takes them off.

Return from `OnStartup` and `OnShutdown` when their `ctx` ends. The framework waits for both to
return, so a callback that ignores its `ctx` holds up the whole application's startup or shutdown,
and the shutdown steps after `OnShutdown` get only what remains of the budget. A shutdown has a
deadline of 28 seconds by default. A startup has none, unless `MICROBUS_STARTUP_TIME_BUDGET` sets
one, and its `ctx` ends when the process is told to stop. A request made on a `ctx` without a deadline
has the default time budget of 15 minutes: give it a shorter one with the `pub.Timeout` option.

### Making HTTP Web Requests

HTTP requests to the web should use the HTTP egress proxy rather than the standard Go `http.Client`.

```go
func (svc *Service) FetchListFromWeb(ctx context.Context) (result []string, err error) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	resp, err := httpegressapi.NewClient(svc).Do(ctx, req)
	// Process response here...
	return result, nil
}
```

Add the HTTP egress proxy to the main app in `main/main.go`, if not already added.

The egress refuses with a `502` a response whose body is larger than its `MaxResponseSize` config, 4MB by default. Set the
header `Max-Response-Size` of a request that expects a larger response to the most it should take, in bytes. The egress
does not send it to the destination. Set a low one for a URL that a user or an LLM chose. A microservice that wraps a
remote API sets it on the requests that need it, rather than raise `MaxResponseSize` for the whole application:

```go
req, _ := http.NewRequest(http.MethodGet, "https://example.com/export.json", nil)
req.Header.Set("Max-Response-Size", strconv.Itoa(500<<20)) // 500MB
resp, err := httpegressapi.NewClient(svc).Do(ctx, req)
```

With `Get` and `Post`, which take no request, give it as an option of the client:
`httpegressapi.NewClient(svc).WithOptions(pub.Header("Max-Response-Size", strconv.Itoa(500<<20))).Get(ctx, url)`.

A response is held in memory whole, and takes up to four times its size while it is relayed. The responses being read may
together take a quarter of the egress's `ResponseMemoryLimit` config. By default, that quarter is a sixteenth of the memory of
the process, such as 128MB of 2GB. A response that does not fit is refused with a `502` whatever its header says. An
application that downloads large files needs the memory for them, or fetches them in parts with the `Range` header, if the
server supports it.

### Miscellaneous

- **Sleeping**: `svc.Sleep(ctx, dur)` returns early if `ctx` or the microservice's lifetime is canceled,
  returning the canceling context's error (`context.Canceled` or `context.DeadlineExceeded`), traced, or `nil` if
  the full duration elapsed. Propagate a non-nil return so a canceled or shutting-down operation stops promptly
  instead of blocking and continuing as if it had slept:

  ```go
  err := svc.Sleep(ctx, dur)
  if err != nil {
      return errors.Trace(err)
  }
  ```

- **JSON**: read and write JSON that crosses the bus yourself, such as in a web handler, with `httpx.UnmarshalPayload` and
  `httpx.MarshalPayload`. They read and write it as the generated code does: a `time.Duration` as an integer of
  nanoseconds, and the keys of a map in a fixed order. JSON in a format of its own, such as that of a remote API or of
  a protocol such as MCP, takes `encoding/json/v2` and that format's rules instead.

- **Large integers**: a number that passes through an untyped value, such as an `any` or a `map[string]any`, the initial
  state or resume data of a flow, the claims of an actor, a `requiredClaims` or `when` expression, or the reducer of a
  workflow, is a `float64`, exact only up to 2^53, about 9 * 10^15. A field of an integer type, such as `int64`, is
  exact at any size. Carry an ID that can be larger, such as a Snowflake ID, as a `string` wherever it is not in such a
  field.

### Config Callbacks

A config's value is validated before it is committed. At startup an invalid value fails `Startup`, and a refresh that
brings one is rejected whole, keeping the current values. Put every check of a value in its validation (a `Validation`
rule, or a struct type with `dv8` tags or a `Validate` method), not in its callback. An `OnChanged<Name>` callback
applies a value that passed validation, reading it with the config's getter, and returns an error only when the
environment is not ready for it, such as a port in use. A callback that fails is called again at the next refresh,
within 5 minutes, so a microservice that must recover sooner retries on its own.

### Recording Metrics

Use `svc.IncrementMyMetric(ctx, delta)` for counters and `svc.RecordMyMetric(ctx, value)` for gauges and histograms. The method names are generated from the metric name defined in the manifest.

### Mocking

#### Mocking Microservices

A microservice's `Mock` provides type-safe methods for mocking all its endpoints. Build a test app from the
microservice under test, a `connector.New("tester.client")` (wrapped in the relevant `*api.NewClient`), and mocks
for its downstream microservices, then `app.RunInTest(t)`:

```go
webpayMock := webpay.NewMock()
webpayMock.MockCharge(func(ctx context.Context, userID string, amount int) (success bool, balance int, err error) {
	return true, 100, nil
})
app := application.New()
app.Add(
	// HINT: Add microservices or mocks required for this test
	svc, tester, webpayMock,
)
app.RunInTest(t)
```

#### Mocking the HTTP Egress Proxy

Mock the HTTP egress proxy with `httpegress.NewMock()` (added to the test app like any mock) to avoid real network
requests. In `MockMakeRequest`, extract the proxied request with `http.ReadRequest(bufio.NewReader(r.Body))`, branch
on its method/URL, and write the response; `defer httpEgressMock.MockMakeRequest(nil)` to reset:

```go
httpEgressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
	req, _ := http.ReadRequest(bufio.NewReader(r.Body))
	if req.Method == "GET" && req.URL.String() == "https://api.example.com/data" {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	} else {
		w.WriteHeader(http.StatusNotFound)
	}
	return nil
})
defer httpEgressMock.MockMakeRequest(nil)
```

Only the wrapper's own tests should mock the egress proxy directly. Upstream microservices should mock the wrapper itself using its `NewMock()`.

### Error Handling

#### Tracing Errors

Use `errors.Trace(err)` to associate the current stack location with the error. Stack traces are preserved across microservice boundaries. Attach properties using the `slog` name=value pair pattern, and HTTP status codes as unpaired arguments: `errors.Trace(err, "userID", userID, http.StatusBadRequest)`.

Properties are for the logs and for other microservices. An external client does not see them outside `LOCAL` and `TESTING`. To show one to clients, end its name with a bang, such as `"maxSize!"`. The client sees it as `maxSize`, whatever the status of the error, also when a microservice further down the chain set it, so mark only what any client may know. The bang is part of the name in code, so set a property that code reads too under both names:

```go
return errors.New("too many requests", http.StatusTooManyRequests,
	"userID", userID,    // Only in the logs
	"retryAfter", wait,  // Read by other microservices
	"retryAfter!", wait, // Shown to clients as retryAfter
)
```

#### New Errors

Use `errors.New` to create new errors. Do not use the deprecated constructors `errors.Newc`, `errors.Newf` or `errors.Newcf`.
Error strings should not be capitalized (unless beginning with proper nouns or acronyms), nor end with punctuation.

```go
if count == 0 {
	return errors.New("no objects")
}
```

`errors.New` supports `fmt`-style formatting, `slog` name=value properties, HTTP status codes as unpaired arguments, a fault code as an unpaired string in square brackets, and error wrapping with `%w`. All can be combined:

```go
file, err := os.Open(fileName)
if err != nil {
	return errors.New("failed to open file '%s': %w", fileName, err,
		"fileName", fileName,
		http.StatusInternalServerError,
		"[file_not_opened]",
	)
}
```

An error passed as an unpaired argument is wrapped too, so `errors.Is` and `errors.As` find it, but its message is left out of that of the new error: `errors.New("failed to open file", err)` says only `failed to open file`. Write `%w` wherever the cause belongs in the message.

Outside `LOCAL` and `TESTING`, an external client sees the message of a `4xx`, which includes that of an error it wraps with `%w`, and only the standard text of the status of a `5xx`. So wrap an internal error, such as that of a database or a file, with `%w` in a `5xx` only. Give a `4xx` a message of its own, and keep the cause for the logs in a property:

```go
return errors.New("another person has this email", http.StatusConflict, "cause", err.Error())
```

The status of the error that an endpoint returns also decides how its microservice reports it. A `5xx` is logged as an
error and any other status as info, and a `5xx` other than `503` also has the trace exported in `PROD`. So return a `503`
for a failure that is known and temporary, such as a provider that is down, and a `500` or a `502` for one that someone
should look into.

A fault code names the cause of an error independent of its status code, so that a caller can act on the cause without
parsing the message. Read it with `errors.FaultCode(err)`. It survives wrapping and the bus, and is not shown to
external clients outside `LOCAL` and `TESTING`. The framework marks two of the errors it raises:

- `undelivered`: the request did not reach a handler, or none that it reached had an answer. It is a `503` when the
  microservice that took the request refused it, because it was shutting down or the body did not arrive in full. It is
  a `404` that says `no answer` when every microservice that acked the request had nothing to answer. It is a `404` too
  when none acked the request in time, which almost always means that none took it, but an ack that is late or lost on
  the bus can hide one that did, whose handler then runs. So retry after a `404` only what is safe to repeat. Only the
  microservice that made the request sees the fault code: a handler that returns it replies to its own caller without
  the code, and with a `502` in place of a `404`, so a `404` from a microservice is always its own answer, such as a
  record that does not exist. To answer otherwise when a dependency is missing, check for `undelivered` where the call
  is made, and return the error you want.
- `severed`, a `503`: the work was cut off and may run again, because the microservice that took the request shut down
  or went away while it worked on it, its reply was lost on the bus, or a reply sent in fragments stopped arriving. The
  work may have been done, and may still be running. It reaches the callers further up too, since their work was cut
  off with it. It is a `410` if what went away is a WebSocket client of the HTTP ingress.

A time budget that runs out is a `504`, with no fault code.

A request whose time budget is longer than 20 seconds asks its responder to ack it again every 5 seconds while it works
on it, outside `LOCAL`, and fails with `severed` when the responder goes silent for 20 seconds after its ack.

#### Retrying

Microbus does not retry a request that failed. Do not add a loop that does, such as on a `503` or a `429`: it adds load to a
microservice when it can bear it the least, and loops at each level multiply. Return the error. If the work must be done, make it a
task of a workflow, which the foreman runs again after an outage or a restart, and which can wait out a failure of what it
calls with `flow.Retry`, over hours or days.

### Caching

A distributed cache lets the replicas of a microservice share one cache, each replica holding a shard of it. Create it
in `OnStartup` with `svc.NewDistribCache(ctx, name, maxMemory, maxAge)`, keep it in a field of the `Service` struct,
and close it in `OnShutdown`. The name tells the microservice's caches apart: a letter followed by letters or digits,
used once regardless of case. `maxMemory` is the bytes each replica holds and `maxAge` how long an element is kept from
when it was stored; choose them for the data, or take them from configs. Loading an element protects it from eviction
when memory runs out, and does not extend its life, so `maxAge` bounds how stale a value can be. Zero or less disables
the cache, which then stores nothing. A cache left open when `OnShutdown` returns is taken off the bus and logged.

```go
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	cache *dlru.Cache
}

func (svc *Service) OnStartup(ctx context.Context) (err error) {
	svc.cache, err = svc.NewDistribCache(ctx, "Orders", 64<<20, time.Hour)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	if svc.cache != nil {
		err = svc.cache.Close(ctx)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}
```

A key has at most 16KB: use a hash in place of a longer one. Use `Get`, `Set`, `Delete`, `Peek`, `Has` or `Clear` to
interact with the cache, and `GetOrCompute` to compute a missing value. Concurrent requests in one process share the
computation.

### Reading Path Argument Values

To read the value of a path argument in a web handler, use `r.PathValue("argumentName")`. Do not use `httpx.PathValues`.

```go
// RenderObjectProperty's route is /object/{id}/property/{prop}

func (svc *Service) RenderObjectProperty(w http.ResponseWriter, r *http.Request) (err error) {
	id := r.PathValue("id")
	prop := r.PathValue("prop")
	// ...
}
```

To read the value of a path argument in a functional endpoint, name an argument the same as the path argument. If the function argument type is not a string, an attempt will be made to convert it to the right type.

```go
// LoadObject's route is /load/{category}/{name...}

func (svc *Service) LoadObject(ctx context.Context, category int, name string) (object SomeObject, err error) {
	// ...
}
```

### Exposing Endpoints as LLM Tools

To let an LLM invoke endpoints from other microservices, pass a `[]string` of endpoints, each its method and URL (e.g. `calculatorapi.Arithmetic.MethodURL()`, which is `GET https://calculator.example/arithmetic`), as the `toolURLs` argument of `llmapi.NewClient(svc).Chat(ctx, provider, model, items, toolURLs, options)`. Endpoints from multiple services can be combined. The LLM service fetches each host's OpenAPI document, finds the matching operation, and converts it into a callable tool. See the godoc on `llmapi.Client.Chat` for a full example.

Use `MethodURL()` rather than `URL()`: a URL without a method stands for `POST`, and fails the call if the endpoint takes another.

Only functions can be `Chat` tools, and not web handlers, which have no typed input to describe to the LLM; a tool that names any other feature type, or an endpoint the caller's claims do not satisfy, fails the `Chat` call. A `FeatureWorkflow` endpoint can be a tool only of the `ChatLoop` workflow, which runs it as a dynamic subgraph: `Chat` is synchronous and rejects workflow tools with a `400`. The MCP portal exposes only functions. Each tool is named after its endpoint name and a hash of its method and URL (e.g. `Arithmetic_770e749299d7`), so same-named endpoints stay distinct; the endpoint's godoc is the tool's description.

The LLM sees the arguments of a function side by side, whether they are in its path, its query or the fields of its `httpRequestBody`.

Take an ID that can exceed 2^53, about 9 * 10^15, such as a Snowflake ID, as a `string` in an endpoint that is a tool. Gemini rounds a larger number in the arguments of a tool, so an integer argument gets another ID, or fails the call.

To show the model an image, a PDF or another file, return it as an `llmapi.Attachment`, or as a list or a map of them:

```go
func (svc *Service) ReadAloud(ctx context.Context, articleID string) (title string, audio llmapi.Attachment, err error)
```

Name the result after what it is, since the model sees the name as a label before the attachment: `audio:`, or `audio[0]:` in a list and `audio[key]:` in a map. Set the `Name` of the attachment for another label. Only a result itself counts: an attachment deeper in a struct stays in the JSON, as base64 that the model cannot see.

Prefer to return the content by value, in `Data`, rather than by reference, in `URI`. The provider of the LLM fetches a `URI` itself, and again in every turn, since the whole conversation is sent each time. If it cannot, because the link is dead, has expired, or needs a sign-in, the turn fails, and so does every later turn of that conversation. Use a `URI` only for a public address that outlasts the conversation, and never the URL of an endpoint on the bus, which the provider cannot reach.

Not every provider takes every media type: Claude takes no audio, for one. The model is then told of the attachment in a note, rather than shown it. With LiteLLM, whether a type is taken depends on the provider behind it, and one that is not can fail the conversation.

The `llm.core` service orchestrates the tool-calling loop. Do not `ForHost` the client to a provider (`claudellm`, `chatgptllm`, `geminillm`) directly - that bypasses the loop.

**IMPORTANT**: Before adding an MCP server, or changing which endpoints MCP clients see, read `.claude/rules/mcp.txt`.

### Connecting to Remote APIs

Wrap each remote API (e.g. a third-party web service) in its own microservice. This:
- Encapsulates connection logic, URLs, and request/response structures in one place
- Stores credentials in a single secret configuration property
- Generates type-safe client stubs for use by upstream microservices
- Enables mocking of the remote system in tests

Create a functional endpoint or web handler for each operation of the remote API. Use the HTTP egress proxy for making the outbound HTTP requests.

### Calling Browsers and Other Remote Clients

A browser, a worker or another client outside the application can keep a WebSocket open to the HTTP ingress, over which
microservices call it, such as to push a message to a page. Use it rather than have a client poll for changes, or open
WebSockets in a microservice of your own.

**IMPORTANT**: If the microservice accepts WebSockets, or calls clients that are connected over them (uses
`httpingressapi` or port `:435`), or if you write a page or another client that connects, read
`.claude/rules/websockets.txt` before proceeding.

### Passing Requests On

**IMPORTANT**: Before writing a microservice that passes requests on, such as a proxy that receives the requests to a
port of every microservice, or whose handler answers one request more than once, read `.claude/rules/proxy.txt`.

## Conventions

### Naming Conventions

- PascalCase for types: `User`, `OrderStatus`
- PascalCase for public functions: `GetUserById`, `ProcessOrder`
- camelCase for private functions: `getUserById`, `processOrder`
- Name a function after what it does, and to what: `reserveAmount`, and not `process`
- lowercase for hostnames: `userservice.example`
- kebab-case for URL routes and paths: `/annual-report`
- lowercase for file names: `userservice.go, mytype.go`
- camelCase for JSON tags: `json:"myProperty,omitzero"`, or `json:"myProperty"` for a field of an Out struct that is not a
  pointer, so that a caller, such as an LLM, sees a 0, a `false` or an empty list. A result that can have no value is a
  pointer with `omitzero`, whose nil is left out. `cmd/genservice` refuses any other tag in an Out struct

The hostname naming convention (segment structure, when to include each segment, folding a role word into the leaf)
is a creation-time concern documented in the `name-microservice` skill, which the scaffolding skills consult.

### Naming-Driven Behavior

Microbus uses a number of naming conventions to drive framework behavior without explicit configuration. These are listed here as a single index; each is documented in detail near the feature it governs.

| Pattern | What it does | Where |
|---|---|---|
| `httpRequestBody`, `httpResponseBody`, `httpStatusCode` | Magic HTTP arguments on functional endpoints. The named arg is bound directly to the HTTP request/response body or status code. | Magic HTTP Arguments |
| Path argument names matching function arg names | A function argument whose name matches a `{argName}` segment in the route is auto-populated from the path. | Reading Path Argument Values |
| `dv8` tags and `Validate(ctx) error` / `Validate() error` methods on api types | Enforced automatically on the In structs of functions, tasks, and events after decoding (an invalid payload is rejected `400` before the handler runs, failing a flow at the offending task) and on structured config values before they are committed. Inert on Out structs. | `add-type` skill |

### OpenAPI Parameter Descriptions

Per-field descriptions enrich the OpenAPI spec (better docs and LLM tool-calling accuracy) via a single
convention: a `jsonschema_description:"..."` tag on the In/Out struct field (read by `invopop/jsonschema`).
Absent, descriptions are simply empty and the endpoint godoc remains the endpoint description. The tag works
uniformly for body fields, scalar query/path arguments, and fields within nested custom struct types.

```go
type ForecastIn struct {
    City string `json:"city,omitzero" jsonschema_description:"The city name, e.g. San Francisco"`
    Days int    `json:"days,omitzero" jsonschema_description:"Number of days to forecast, 1-14"`
}

type DayForecast struct {
    Date string  `json:"date,omitzero" jsonschema_description:"Date is the forecast date in ISO 8601 format"`
    High float64 `json:"high,omitzero" jsonschema_description:"High is the high temperature in Fahrenheit"`
}
```

Use the dedicated `jsonschema_description` tag rather than the `jsonschema:"description=..."` subtag form: it is
read whole, so the description may contain commas (the `jsonschema` tag is comma-split into directives, which
truncates a description at its first comma). Reserve the `jsonschema:"..."` tag for other directives such as
`jsonschema:"example=6"`. The legacy `Input:`/`Output:` godoc-section convention has been retired; descriptions
live only on the fields.

A `jsonschema_description` tag on a magic HTTP body field (`HTTPRequestBody`/`HTTPResponseBody`, whose `json` tag is
`-`) describes the body payload as a whole; it surfaces on the OpenAPI request-body/response node. This is the only
way to describe a magic body over a non-struct type (e.g. `[]string`), and it complements the endpoint's own godoc.

```go
type CreateIn struct {
    HTTPRequestBody *Object `json:"-" jsonschema_description:"The object to create"`
}
type LoadOut struct {
    HTTPResponseBody *Object `json:"-" jsonschema_description:"The loaded object"`
    HTTPStatusCode   int     `json:"-"`
}
```

## Development Workflow

### Building a Microservice With Skills

Always use skills in `.claude/skills/` to build microservices. Scaffold with `add-microservice`, then use `add-feature` skills for each feature.

The skills with `author: microbus.io` in the `metadata` of their `SKILL.md` belong to the framework, and upgrading Microbus deletes and replaces them. Do not edit them. A project's own skill goes in a folder of its own under `.claude/skills/`, without that line, also when it starts as a copy of a framework skill.

The available feature skills are:

| Skill | Feature |
|---|---|
| `add-config` | Configuration property |
| `add-metric` | Metric |
| `add-outbound-event` | Outbound event |
| `add-websocket-function` | Function that browsers and other remote clients serve over a WebSocket |
| `add-function` | Functional endpoint (RPC) |
| `add-web` | Web handler endpoint |
| `add-inbound-event` | Inbound event sink |
| `add-task` | Task endpoint (workflow / agent step) |
| `add-workflow` | Workflow graph (agent / agentic workflow definition) |
| `add-ticker` | Ticker |

The recommended order is configs, metrics, outbound events, functions, webs, inbound events, tasks, workflows, then tickers. This order is not mandatory but it follows the natural dependency chain - for example, a function may reference a configuration property or record a metric, so those should exist first. Workflows reference task endpoints, so tasks should be defined first.

To modify or remove an existing feature, use `modify-feature` or `remove-feature`. Both invoke `housekeeping` at the end. Wire-format-affecting changes (renamed routes, renamed hostnames) don't require regenerating other services' manifests - NATS ACLs are derived from source at deploy time by `cmd/gencreds`, so per-service manifests stay focused on what each service exposes.

To find what is wrong with existing code use `review-microservice`, `review-changes` or `review-architecture`, and to fix what they find use `fix-microservice`.

### Open Findings

Open findings are kept beside the code that they are about: public ones in `TODO.md`, which is committed, and private ones, such as those about security, in `TODO.local.md`, which is not.

**IMPORTANT**: Before adding to, editing or working through either file, read `.claude/rules/todo.txt`. It says which file and directory an entry goes in, and how to work with `TODO.local.md` from a git worktree or a branch.

### Building the Project

Use `go vet ./main/...` to verify compilation (not `go build`, which conflicts with the `main/` directory name). For a binary: `go build -o app ./main/...`.
