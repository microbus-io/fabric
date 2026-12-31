## Design Rationale

### One feature option per subscription, enforced at option-application time

Exactly one of `Function`, `Web`, `InboundEvent`, `Task`, `Workflow` must be applied. Each of these options checks `if
sub.Type != ""` and returns an error if a type was already set. The check happens *during option application* - not in
`NewSubscription`'s post-validation - so the error surfaces at the offending call site (`sub.Function(...)` after
`sub.Web()`) rather than as a generic "type already set" later.

`NewSubscription` separately validates that `sub.Type` is non-empty after applying all options, catching the "no feature
option supplied" case.

### `specPath` and the host/port/route triple are not the same field

A subscription stores the route the user supplied (`specPath`, e.g. `:888/ping` or `//all/ping`) *separately* from the
parsed-out `Host`, `Port`, and `Path` fields. The reason is `RefreshHostname`: when the connector's hostname changes
(e.g., testing scenarios that re-host a connector), the parsed triple can be recomputed from `specPath` against the new
default host without re-running the user's options.

The default queue is not resolved here either: `Queue` holds `DefaultQueueName` until the connector activates the
subscription, so that a microservice that is renamed does not keep the queue of its former hostname.

The connector's `SetHostname` calls it on the subscriptions made so far, which would otherwise hold a stale `Host`. It
is not called once the connector starts, when the hostname cannot change, since request handlers and the OpenAPI
handler read `Host` without a lock.

### Route hostnames wrap `httpx.ValidateHostname` with a translation pre-pass

`httpx.ValidateHostname` is identity-strict by design (lowercase letters, digits, dots, hyphens; no underscore; no
`id-`, `loc-` or `ext-` first segment; not `all` or `*.all`). Subscription routes need to accept a slightly looser
shape - cross-host registrations like `//my_.xml/path` or `//my$.xml/path` are legal because the ingress proxy maps URL
specials into the hostname segment - so `NewSubscription` and `RefreshHostname` route the parsed hostname through a
private helper `validateRouteHostname` before storing it.

The helper does three things, in order:

1. Lowercases the input. Routes are accepted in mixed case (`//UPPERCASE.xml/path`) so they match request URLs after
   equivalent normalization downstream. The path portion stays case-sensitive because it lives in `u.Path`, separate
   from `u.Hostname()`.
2. Short-circuits when the canonical input is exactly `all`. The framework registers control-plane mirror subscriptions
   on `//all<route>` and needs them to validate; `all` is rejected by `httpx.ValidateHostname` (it's a reserved
   broadcast hostname for identities), so this carve-out is necessary at the route layer.
3. Otherwise applies the **`x` translation pre-pass** and hands the result to `httpx.ValidateHostname`. The pre-pass
   (`translateHostnameSpecials`) replaces every byte outside `[a-zA-Z0-9.-]` with the placeholder `x`. So `my_.xml`
   becomes `myx.xml`, `my$.xml` becomes `myx.xml`, both pass the strict check, and the *original* hostname is what gets
   stored on the `Subscription`.

The translation is a hack to reuse the single strict validator for two slightly different shapes. It lives privately
inside the `sub` package - exporting it from `httpx` would invite ad-hoc reuse in places that should just call
`ValidateHostname` directly. The strict-validator rules still apply to the substituted form, so `id-foo.bar`, `loc-us`
and `ext-x.y` are rejected even when registered as routes (the reserved-prefix bytes survive the translation unchanged).

The asymmetry between identity and route hostnames is intentional: identity is the wire-form name that NATS ACLs and the
verified-source path pin against; route hostnames are URL patterns where the ingress proxy may need to encode
URL-special characters into the hostname segment. The same `Connector` typically owns both - its identity passes the
strict check directly, and any additional `//other.host/path` routes pass through the translation pre-pass.

### A route on every host

A route written `//*:<port>/<path>` is on every host: its `Host` is `*`, and the connector subscribes it with any host
for the destination of its subjects, so that it receives the requests to that port whatever their host. A microservice
that owns a port this way serves as a proxy for its delivery. The queue decides the delivery, as for any subscription:
without a queue every replica receives each request, and with one, one replica does. `httpx.JoinHostAndPath` resolves the
`*` to the host it joins, so `NewSubscription` takes it from the route itself (`everyHost`). Only that spelling counts:
the host `*` in a route written as a full URL, such as `https://*:435/x`, is refused, and `//*.example/x` names the
literal host `*.example`.

No route is refused by its host and port, `*` included. Do not refuse a route on another named host by its port at
registration: tests stand in for another microservice's control endpoints that way, such as the metrics service's, which
subscribe to `//<host>:888/metrics` from a connector of another name, since one of that name has the route already.

### `Subscription.Subs` is the connector piggybacking on this struct

The `Subs` field (slice of `*transport.Subscription`) is populated by the connector during `activateSub` with one
transport subscription per locality prefix. The `sub` package itself never reads or writes it. The cleaner design would
be for the connector to wrap `Subscription` in its own struct and keep transport bookkeeping there, but `Subscription`
is effectively framework-internal and the wrapper was skipped for convenience. Treat the field as a connector concern
even though it lives on this struct.

A subscription created via `NewSubscription` always has `Subs == nil`.

`Activation` and `InFlight` are connector state too: the number of the activation that last put the subscription on the
bus, or zero once its deliveries are to be dropped, and the count of its requests in flight, with which the connector
drains the subscription and drops a delivery of an activation that is over. They are atomics, so a `Subscription` must
not be copied by value. `Stop` cancels the requests in flight on a manual subscription that is drained during shutdown,
for good, since it is not activated again. Its context hangs off the background context rather than the connector's,
which would hold on to every subscription that was removed.

### `Inputs` and `Outputs` are reflection seeds, not request-handling state

The `Inputs` / `Outputs` fields hold zero-value struct instances supplied via the feature options (`Function(in, out)`,
`InboundEvent(in, out)`, etc.). They are *only* used by the connector's OpenAPI handler, which walks them via reflection
to build per-field JSON schemas. Nothing in the request-handling path consults them.

`Web()` doesn't take inputs/outputs because raw web handlers operate on `http.ResponseWriter` / `*http.Request` directly
and have no typed schema to reflect.

### `sub.Type` values match `openapi.Feature*` strings by convention, not by import

`TypeFunction = "function"`, `TypeWeb = "web"`, `TypeInboundEvent = "inboundevent"`, `TypeTask = "task"`, `TypeWorkflow
= "workflow"` are deliberately equal to the corresponding `openapi.Feature*` constants in another package.
`connector/control.go`'s `handleOpenAPI` passes `s.Type` straight through into `openapi.Endpoint.Type` without
translation.

The duplication is intentional: `sub` does not import `openapi` (which would be the wrong direction), so the constants
are mirrored as plain string literals. If you add a new feature type here, mirror it in `openapi/` and grep for the
existing constants to find every site that pattern-matches them.

### `Manual` / `Automatic` and `NoTrace` / `Trace` are reset pairs, not toggle pairs

`Manual()` and `NoTrace()` are the meaningful options. `Automatic()` and `Trace()` reset them - they exist to undo a
prior `Manual` or `NoTrace` in a programmatically composed option list. In hand-written code you almost never call
`Automatic` or `Trace`; the defaults already match.

`Manual` opts a subscription out of the connector's automatic activation and deactivation passes. User code (or
framework infrastructure) is responsible for calling `Connector.ActivateSubscription` once the backing resource is
ready, and `Connector.DeactivateSubscription` when it goes away. Typical backing resources: a Python venv, the
distributed cache, an ML model load, a database pool, anything not ready by the end of `OnStartup` or that may need to
be rebuilt mid-lifecycle (e.g. on a `410 Gone` from a remote allocator).

Pair with `Tag(...)` to group related subscriptions and operate on them as a set by iterating
`Connector.Subscriptions()`.

### `RequiredClaims` is parsed at Subscribe-time, evaluated per-request

The `RequiredClaims(boolExp)` option parses the expression when it is applied, and keeps the `boolexp.Expr`, which is
safe for concurrent use, on the subscription. A malformed expression therefore fails at `Subscribe`, not at the first
request, and no request parses it again. The connector's request handler evaluates it against an actor's claims.

### Method validation accepts only known HTTP verbs (case-insensitive) plus `ANY`

The `knownMethods` map enumerates the methods accepted on a subscription: the standard HTTP methods other than
`CONNECT` (GET, HEAD, POST, PUT, DELETE, OPTIONS, TRACE, PATCH) plus the framework wildcard `ANY` meaning "match any
method." Input is normalized to uppercase before lookup, so callers can write `Method("post")` or `Method("Get")` and
the stored `Subscription.Method` is always uppercase.

Unknown tokens (typos like `POSTT`, made-up verbs like `INFO`, or empty strings) fail at option-application time with
`405 Method Not Allowed` - `Method(...)` and `At(...)` validate inside the option closure, so the error surfaces at the
offending call site rather than later in `NewSubscription`. `NewSubscription` re-checks the final `Method` value as a
defensive central guard.

The connector enforces a stricter set on the inbound request path: the methods of
`httpx.IsStandardMethod`, answering any other with a `501`. That set excludes `ANY` because `ANY` is a subscription-side
match-anything sentinel and should never appear on the wire. The two sets are deliberately separate: the sub package
owns the registration-time vocabulary; `httpx` owns the wire-time vocabulary. Keeping them in lockstep is a manual
concern - if you add a new method here, add it to `httpx`'s set of standard methods too.

`CONNECT` is in neither set. It asks a proxy for a tunnel to a host and port, which a bus that carries one request and
its response cannot give, and a client reads a `2xx` answer to it as an open tunnel. It does not survive the bus either:
`http.ReadRequest` parses the target of a `CONNECT` as a bare host and port, so the absolute URL that a request carries
over NATS comes out with the host `https:` and the real host in its path.

### Path argument validation is strict and fail-fast

`validatePathArgs` rejects:

- Path arguments that don't span an entire segment (`/x{foo}` or `/{foo}x` are illegal).
- Greedy arguments (`{name...}`) anywhere but the last segment.
- Arguments without a name (`{}`, `{...}`), and names that are not lowercase Go identifiers. A handler reads an argument
  by its name, so one without a name would need a made-up one that its developer has to know.
- A name that the route repeats. A function has one argument of a name, so a request with two values for it has no
  meaning, and a client fills only the first.

`NewSubscription` also refuses a route with a query or a fragment. Neither takes part in matching, so `/a?x=1` would
take every request to `/a`, whatever its query. Its port is between 0 and 65535, where 0 stands for every port.

These are enforced at `NewSubscription` time, not at request dispatch. A malformed route fails the `Subscribe` call, not
a later request. `genservice` creates a subscription of each route in `definition.go`, so that it refuses what would
fail the startup, with no checks of its own to keep in step.

### `TimeBudget` is endpoint self-protection, not upstream propagation

`TimeBudget(d)` only shortens the inbound handler's own context deadline, to `min(caller budget, d)`. It is not
discovered or carried on the wire, so an upstream caller never learns a callee's declared budget and keeps
waiting its own configured timeout. The value protects the endpoint that declares it, nothing more.

This is acceptable rather than a gap because in the normal case the handler observes `ctx.Done()` and returns
promptly, so the upstream sees the error well inside its own budget - propagation is achieved through the fast
return, not through the caller knowing the number. A callee that goes away is noticed by its missing
heartbeats, or by the caller's own timeout where none are sent. The connector applies the clamp in `handleRequest` (after the caller-budget and
`maxTimeBudget` clamps, before the `timeBudgetMargin` check); the foreman's per-dispatch ceiling and the
matching crash-recovery-latency trade-off are documented in `coreservices/foreman/CLAUDE.md`.
