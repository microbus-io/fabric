# Release Migration

*This release's part of the `upgrade-microbus` skill, read by `SKILL.md` next to it.*

## Release Constants

- **`SOURCE`** = the version this release upgrades **from** (the previous release), e.g. `v1.44.0`.
- **`DEST`** = this release's own version, e.g. `v1.45.0`.

```
SOURCE = v1.51.0
DEST   = v1.52.0
```

## Migration (v1.51.0 -> v1.52.0)

*Phase 1 of `SKILL.md` applies this after it pins `go.mod` to `DEST`, and then regenerates the boilerplate and runs
`go vet` itself.*

v1.52.0 is mostly stability fixes, which need no edit. It cannot be rolled out across a mix of versions. Tell the user
to deploy it in this order: let every open flow finish, stop every microservice, upgrade the foreman's existing
databases (10), then start every microservice on v1.52.0 together, since a rolling upgrade can serve inconsistent
results until every replica runs it (3). It moves three framework packages under `internal/`, where a project can no
longer import them: `github.com/microbus-io/fabric/transport`, `github.com/microbus-io/fabric/utils` and
`github.com/microbus-io/fabric/mem`. The generated `mock.go` of a microservice with a workflow imported `utils`, and
Phase 1's `genservice` rewrites it, so only hand-written code needs an edit (1). The foreman now ignores the `Baggage`
of the flow options passed to `Create` and `Run` (2). A few other changes can alter what a project sees at runtime (3).
The token services' `JWKS` endpoint gains an output (4). LLM and MCP tool names change, and `Chat` rejects tool URLs
with query arguments (5). `genservice` rejects a `definition.go` field set from a named constant, and requires a
metric's `Kind` (6). `TimeBudget` and `Interval` become duration strings such as `"5s"` (7), and `genservice` checks a
few more things, each with the fix in its message (8). The workflow engine moves to Dwarf v0.20.2: `flow.Retry` returns
an error with its `yield` (9), and the foreman's existing databases need an upgrade (10). `Application.AddAndStartup` is
removed (11), and so are the distributed cache's `SetOffloadDuration` and `OffloadDuration`, and its `ConsistencyCheck`
and `Replicate` options (12). A new rules file guides Codex, and the project's `AGENTS.md` needs a line pointing to it
(13). A web client's relative URL may no longer name a scheme or host (14). A request's URL and `Host` no longer name
the default port (15). A generated client refuses a request that leaves its endpoint (16). The HTTP ingress no longer
trusts or forwards the `X-Forwarded` headers, makes links relative, and passes the client IP in a header of its own, and
a few APIs that served the forwarding headers change (17). The ingress requires `AllowedHosts` in LAB and PROD (18).
`ActivateSubscription` takes several names, and the subscriber interface gains `ActivateAutomaticSubscriptions` (19).
Every declaration in `definition.go` sets a `Name` field (20). `DeactivateSubscription` takes a context and several
names, and drains what it takes off (21). Shutdown ends the requests in flight and the goroutines of `svc.Go` before it
calls `OnShutdown` (22). The HTTP ingress refuses compressed request bodies (23). The connector no longer creates a
distributed cache: a microservice that uses one creates it with `NewDistribCache`, and `dlru.NewCache` takes a name
rather than a path (24). A config's callback is registered with the config, `SetOnConfigChanged` is removed, and an
invalid config value is rejected rather than replaced by the default (25). A metric's observer is registered with the
metric, and `SetOnObserveMetrics` is removed (26). An error that a responder returned keeps the responder's frame, and
`pub.NewErrorResponse` takes the reply as its first argument (27). Eight configs of the HTTP ingress and the bearer
token carry named string types, which their getters return and their setters take (28). A microservice reads its config
files as the configurator does (29). A config file's `Name: ""` sets an empty value rather than removing the entry, and
a validation rule may be prefixed with `optional` (30). A few smaller changes to the API need an edit where a project
uses them (31), and an api package without a microservice beside it is no longer generated on its own (32). In tests, an
`Executor` runs a workflow without a workflow runner (33). A microservice that the `import-openapi-microservice` skill
generated passed the cookies of its callers to the remote API (34). A task's write to a state field with a reducer now
replaces the field, where it was added to it (35). `Migrate` of a SQL database takes a context (36). The foreman moves
to a group of its own in `main/main.go` (37).

### Before Step 1: Check for Uncommitted Changes

A project upgraded from v1.51.0 reaches this migration without the check for a clean working tree that `SKILL.md`
starts with, since v1.51.0's copy of the skill did not have it. Run it here, leaving out what the upgrade has changed so
far:

```bash
git status --porcelain -- . ':!.claude' ':!go.mod' ':!go.sum'
```

If it prints nothing, or the project is not a git repository, go on to step 1. Otherwise show the output to the user,
and ask whether the changes are their own, or those of an earlier hop of this upgrade, which a project upgraded from a
release before v1.51.0 has. Go on if they are the upgrade's. If they are the user's own, stop: ask them to restore
`.claude`, `go.mod` and `go.sum` with git, commit or stash their changes, and start the upgrade again.

### 1. Replace the Imports of the Moved Packages (Grep-Guided)

Find the code that imports them:

```bash
grep -rlE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '"github.com/microbus-io/fabric/(transport|utils|mem)"' . \
  | xargs -r grep -L 'Code generated .* DO NOT EDIT'
```

Rewrite each use with the standard library, or with a copy of the function in the project:

- `utils.RandomIdentifier(n)`: `rand.Text()` from `crypto/rand` for an unguessable string of 26 characters, or a
  hex-formatted `rand.Uint64()` from `math/rand/v2` for a short unique suffix. Where the code needs exactly `n`
  alphanumeric characters, copy the function.
- `utils.SyncMap[K, V]`: a map guarded by a `sync.RWMutex`, or `sync.Map` where its untyped API is acceptable.
- `utils.UnsafeBytesToString(b)` and `utils.UnsafeStringToBytes(s)`: `string(b)` and `[]byte(s)`, which copy.
- `mem.Alloc(n)`, `mem.Free(b)` and `mem.Copy(b)`: `make([]byte, n)`, nothing, and `bytes.Clone(b)`.
- `utils.ToKebabCase`, `utils.ToSnakeCase`, `utils.IsUpperCaseIdentifier`, `utils.IsLowerCaseIdentifier`,
  `utils.LooksLikeJWT`, `utils.AnyToString`, `utils.IsNil` and `utils.Testing`: copy the function from this release's
  module cache, where it lives at `$(go env GOMODCACHE)/github.com/microbus-io/fabric@v1.52.0/internal/utils`.
- Anything in `transport`: it was the connector's own plumbing, with no replacement. Ask the user what the code
  needs it for.

A new import can land out of order, so run `gofmt -w` on each file edited.

### 2. Stop Setting `Baggage` in the Foreman's Flow Options (Grep-Guided)

The foreman sets a flow's `Baggage` from the verified actor claims of whoever calls `Create` or `Run`, leaves it empty
for a caller with no actor, and ignores any `Baggage` in the `workflow.FlowOptions` passed to it. The flow's tasks run
as that actor. Find code that sets it:

```bash
grep -rlE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\bBaggage\s*:|\.Baggage\s*=[^=]' . \
  | xargs -r grep -L 'Code generated .* DO NOT EDIT' | xargs -r grep -HnE '\bBaggage\s*:|\.Baggage\s*=[^=]'
```

A match that is not a `workflow.FlowOptions` is unrelated: leave it. At each other site:

- **In a test**, where the baggage stood in for the caller's actor, drop it and make the call as that actor instead,
  e.g. `foremanapi.NewClient(tester).WithOptions(pub.Actor(claims)).Create(ctx, ...)`. The foreman has the actor's
  token minted by the issuer its claims name, so the claims carry `"iss": "access.token.core"` and an `idp`, such as
  `"idp": "tester"`, and the test's application adds `accesstoken.NewService()`. Without them the flow fails with
  `missing hostname in URL`.
- **In production code**, a flow started from inside a request already runs as that request's actor, so drop the
  baggage. Code that used the baggage to run a flow as a different identity than its caller no longer can: tell the
  user, and ask how that flow should get its identity.

### 3. Tell the User About the Runtime Changes

Most need no edit, but they can change what a project sees at runtime. Two ask for an edit of the config files: the
ports of the HTTP ingress that serve TLS, and the SMTP ingress's `Ports`.

- **Startup is all or nothing.** When a microservice fails to start, or the startup's time runs out, the
  application's `Startup` (and so `Run` and `RunInTest`) shuts down the microservices it had started. A startup that
  finishes only after its deadline fails too, even if `OnStartup` returned no error. A test that expected the healthy
  microservices of a failed startup to keep running now finds them shut down.
- **PROD requires NATS with TLS.** In PROD, every microservice, the configurator included, now fails to start if its
  connection to NATS is not encrypted. Only a microservice with a secret config used to. In LAB, each logs a warning,
  and one with a secret config now starts. A deployment is PROD by default if `MICROBUS_NATS` names a server that is not
  local. Ask the user whether a deployment connects to NATS without TLS. If one does, NATS must be given a certificate
  and `MICROBUS_NATS` a `tls://` URL before the upgrade, or the deployment, if it is not a production one, set to `LAB`
  with `MICROBUS_DEPLOYMENT`.
- **The HTTP ingress serves TLS only on ports marked `tls`.** A port in `Ports` without the marker is now plain HTTP,
  even when certificate files named for it, such as `443-cert.pem` or `httpingress-443-cert.pem`, are present, where
  those files used to make it TLS. A deployment that served TLS that way adds ` tls` to the port, as in `443 tls`,
  in the `Ports` of `http.ingress.core` in its config files, or wherever the deployment sets it. A port marked `tls`
  with no certificate to serve now fails to start, rather than start and fail every handshake. Search the project's
  config files for the ingress's `Ports`, and tell the user which ports to check.
- **The SMTP ingress listens on `Ports`.** Its `Port` config is replaced by `Ports`, in the HTTP ingress's syntax: a
  comma-separated list such as `25, 587 tls`, with a server on each port. A port marked `tls` offers `STARTTLS`, and
  does not start without a certificate that a sender without SNI is served, a pair named for the port or the server-wide
  `cert.pem`, since many senders send no SNI; a port without the marker offers none, whatever certificate files are
  present, where a pair named for the port used to turn `STARTTLS` on. `MaxClients` is divided among the ports, and
  `Workers` and `MemoryLimit` are shared by them. Find the uses:

  ```bash
  grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\b(Set)?Port\(' . | grep -i smtp
  grep -rn --include='*.yaml' -A8 'smtp.ingress.core:' . | grep -E '^\S*-\s+Port:'
  ```

  Rename `Port` to `Ports` in each config file's `smtp.ingress.core` section, adding ` tls` to the port if the
  deployment relied on certificate files for `STARTTLS`, and replace a call of `SetPort(n)` on the SMTP ingress with
  `SetPorts(smtpingressapi.PortsStr(strconv.Itoa(n)))`, or an untyped constant such as `SetPorts("2525")`.
- **A failed startup is not retried, and a microservice starts once.** The application no longer retries a
  microservice whose `Startup` failed: the startup fails, and `Run` returns, so the process exits and its platform,
  such as Kubernetes, starts it again. A microservice that starts before its NATS broker or the configurator is
  reachable therefore fails, where it used to wait for them for up to 2 minutes. A microservice that needs
  another to be up before it starts goes in a later `Add` group. A microservice that has started, or failed to start,
  cannot start again: `Startup` after `Shutdown` returns an error, so a test that restarted a microservice in place
  creates a new one instead. `Shutdown` while a microservice is still starting up returns an error rather than
  interrupt the startup.
- **Signals during startup.** `Run` now handles SIGINT and SIGTERM while starting up: the signal cancels the startup,
  the microservices that started are shut down, and `Run` returns the startup error, which the standard `main.go`
  turns into exit code 19. After the first signal, a second one ends the process at once with exit code 128 plus the
  signal number, unless it arrives within a second of the first, which counts as the same signal delivered twice.
- **`Interrupt` during startup.** A call to `Application.Interrupt` while `Run` is starting up, for example from an
  `OnStartup` of a program meant to run once and exit, or from a test that interrupts `Run` before it has started,
  now cancels the startup the same way, so `Run` returns an error where it used to return `nil`. Such code should call
  `Interrupt` only once the application has started.
- **One shutdown budget.** The steps after `OnShutdown` now come out of the shutdown budget rather than running past
  it, so an `OnShutdown` that spends the whole budget leaves no time for the last telemetry to be flushed, and a
  distributed cache closed on a context that is done skips its goodbye to its peers.
  `OnStartup` and `OnShutdown` should return by the deadline on their `ctx`.
- **The distributed cache is redesigned.** A load never returns a value older than one a completed store or delete
  left. In exchange, no values move between replicas: a replica that joins starts empty, one that leaves drops its
  keys, and every membership change costs misses, so a full rolling restart keeps none of the entries cached when it
  began. A store or delete whose owner does not answer returns an error with an unknown outcome. Replicas of v1.52.0
  and of earlier releases do not share a cache, so a store or delete on one does not reach the other, and the earlier
  replicas keep serving the values it superseded until they stop. Restart every microservice together rather than
  rolling the release out.
- **LOCAL inference.** Without `MICROBUS_DEPLOYMENT`, a `MICROBUS_NATS` list selects LOCAL only when every broker in
  it is on the local machine. A list that mixes a local and a remote broker now selects PROD, which enforces the
  ingress port firewall and the egress destination guard.
- **The LOCAL plane.** In LOCAL, a microservice without `MICROBUS_PLANE` now runs on a plane named after the project,
  the directory that contains `go.mod`, rather than on `microbus`. A process that joins the local bus from outside
  the project, such as the NATS CLI, needs `MICROBUS_PLANE` set to match.
- **The configurator's deprecated routes are gone.** `configurator.core` no longer serves `:443/values`, `:443/refresh`
  and `:443/sync`, and connectors no longer fall back to them, so a microservice built with a release before v1.9 cannot
  fetch its config from it (step 31 fixes the calls of its removed client methods). A microservice that finds no
  configurator now fails its startup with a `503`, `no response from configurator`.
- **The egress guard** in PROD and LAB also refuses `100.64.0.0/10` (carrier-grade NAT, and Tailscale addresses),
  `168.63.129.16` (Azure's platform endpoint), reserved ranges, and IPv6 addresses that embed a refused IPv4 address.
  With `HTTP_PROXY` or `HTTPS_PROXY` set, a request through the proxy is checked by the host in its URL and the proxy
  must enforce the rest, and the egress fails to start if the setting cannot be parsed.
- **TESTING tokens.** A test that calls with `pub.Actor` claims whose `exp` is in the past, or whose `exp` or `nbf` is
  not a number, now gets a 401.
- **Error statuses.** An error that wraps a `TracedError`, for example through `fmt.Errorf("...: %w", err)`, now
  returns the wrapped error's status code rather than a 500. A test that expected the 500 may fail.
- **A missing dependency is a `502` to the callers further up.** A request that no microservice answers is still a `404`
  to the microservice that sent it. When its handler returns that error, its own caller now gets a `502`, where it got
  the `404` too, and so does an external client of the HTTP ingress. Code that relied on such a `404`, for example to
  treat an optional microservice that is not deployed as an empty result two calls away, has the microservice that makes
  the call check `errors.FaultCode(err) == "ack_timeout"` and answer as it wants, since the fault code does not reach
  the callers further up.
- **An underscore in the hostname of a route is no longer a dot.** A route such as `//my_file.txt` was also reached as
  `my.file.txt`, and a microservice at `my.host` as `my_host`. Each is now reached only by its own name, and a caller
  that used the other spelling gets a `404` ack timeout. The NATS subjects of a route with an underscore in its hostname
  changed, so regenerate the credentials of the microservices that serve or call it with `gencreds`, and upgrade them
  together.
- **The ingress refuses a request with more than 32 KB of headers**, with a `431`, where it took up to 1 MB. One above
  about 64 KB already failed over NATS if it had a large body. Tell the user, in case a client sends very large cookies
  or tokens.
- **The ingress refuses some URLs that it used to forward.** It answers a `404` for a hostname, the first segment of the
  path, with a character other than a letter, a digit, a hyphen, an underscore or a dot, so an endpoint on a route such
  as `//my$.xml` is no longer reachable from outside. So it does for one that addresses a replica or a locality, such as
  `/id-<id>.my.example/path` or `/loc-us.my.example/path`. A path segment such as `{name}` or `%7Bname%7D`, which the
  ingress filled from the query argument `name`, is a `400`: the client puts the value in the path. Calls between
  microservices are not affected. If an external client of the project uses such a URL, change it, or rename the route.
- **The ingress `Ports` config** rejects a malformed value as invalid, where the ingress used to drop its listeners.
- **Token keys expire.** Verifiers trust each key a token service publishes for its `JWKSMaxAge` config (15m by
  default), refreshing it before then, so a bearer key removed from `PrivateKey` or `AltPrivateKey` stops verifying
  within that time of every replica applying the change.
- **The ingress checks each request's host.** The new `AllowedHosts` config lists the hostnames the HTTP ingress serves,
  and a request addressed to another name gets a `421`; an IP address always passes. In LAB and PROD it is required, and
  the ingress refuses to start without it (step 18). Left empty, it serves only `localhost` and `*.localhost` in LOCAL,
  and any name in TESTING. A developer who reaches a LOCAL ingress by another name, such as a hosts-file alias, a
  container's service name or a tunnel, adds that name to `AllowedHosts`. The ingress checks `Host` only, never
  `X-Forwarded-Host`, so a proxy in front must preserve `Host`, as Cloudflare, AWS ALB, Google Cloud, Traefik, Caddy,
  Kubernetes ingress-nginx and Envoy do by default; behind plain nginx, add `proxy_set_header Host $host`, and behind
  Apache, `ProxyPreserveHost On`.
- **Same-origin requests are admitted without listing.** With `AllowedCredentialedOrigins` or
  `AllowedUncredentialedOrigins` set, a page's own requests no longer need its origin listed when the browser marks
  them same-origin (`Sec-Fetch-Site`), when the page is served over HTTPS for the host it calls, or in LOCAL on
  `http://localhost`. A plain-HTTP page outside LOCAL, or one opened by LAN address, still lists its origin.
- **No CORS headers without origin lists.** With both lists empty, responses no longer carry an
  `Access-Control-Allow-Origin` pinned to the request's own origin. Browsers allow same-origin reads and block
  cross-origin ones, as before.
- **Only a real preflight is answered by CORS.** An `OPTIONS` request with an allowed `Origin` was answered with a
  `204` whatever it was. Now only one that also carries `Access-Control-Request-Method` is; any other `OPTIONS`
  reaches its endpoint.
- **Forwarding headers stop at the ingress.** Microservices no longer receive `X-Forwarded-*`, `Forwarded` or the
  headers in which common proxies pass the client's address or host (`X-Real-IP`, `CF-Connecting-IP`, `True-Client-IP`,
  `X-Original-Host` and the like), whatever the client or a proxy sent, and `Publish` no longer copies `X-Forwarded-*`
  to downstream calls. The client IP arrives in the `Microbus-Client-Ip` header instead, read with
  `frame.Of(ctx).ClientIP()`: the connection's peer, or, behind the proxies listed in the ingress's new `TrustedProxies`
  config, the client behind them, and absent when a listed proxy's client cannot be verified. A deployment that set
  `TrustedProxyHops` to get the visitor's address lists its proxies in `TrustedProxies` to keep getting it (step 17);
  until then it gets the proxy's address. Behind Cloudflare, list Cloudflare's published ranges
  (`https://www.cloudflare.com/ips/`).
- **The OpenAPI server URL** defaults to the relative `/` instead of `https://localhost/`, so a client resolves it
  against the URL it fetched the document from. A caller that sets `RemoteURI` on an `openapi.Service` still gets an
  absolute one.
- **`Microbus-` headers set by project middleware now reach the bus.** `InternalHeaders`, which strips inbound
  `Microbus-` headers, moved to the front of the chain, so a header that middleware at `Enter` or later sets, such as
  baggage, is no longer stripped. Middleware anchored to `Logger`, `Enter`, `SecureRedirect` or `CORS` keeps its
  place relative to them.
- **The ingress's trace** records the connection's peer as `network.peer.address` and `network.peer.port`, and the
  client as `client.address`, without `client.port`. Its `port` metric label and its span's name take the port of the
  listener the request arrived on, rather than the port in `Host`, and outside LOCAL and TESTING the span's name holds
  no path, which stays in `url.path`. Dashboards and trace searches by port or by span name may need adjusting.
- **A time budget that runs out behind the ingress is a `504`.** A request whose time budget ran out in a microservice
  behind the HTTP ingress reaches the client as `504 Gateway Timeout`, and forces its trace, where it was a `408`. The
  `408` remains for a request the client was slow to send. A client that retried on a `408` from the app should
  retry on the `504` too.
- **A handler's 4xx is not a failure.** An error a handler returns is logged as an error and forces its trace only
  with a 5xx or a `408` status. A `404` is logged as info, and any other 4xx as a warning, without forcing the trace.
  In PROD, where only forced traces are exported, client errors leave no trace, and alerts on
  `microbus_log_messages` with the `ERROR` severity no longer count them. A handler that counts a condition as a
  failure of its own returns a 5xx.
- **`SecureRedirect`** still redirects to HTTPS a `GET` that arrived without TLS and whose `Host` names port 80 or no
  port, when `:443` serves TLS. It reads no forwarding header. An ingress that serves TLS on `:443` behind a proxy that
  decrypts and forwards plain HTTP to any of its listeners, keeping the `Host`, such as Cloudflare in its "Flexible"
  SSL mode, redirects in a loop; forward to `:443` instead ("Full (strict)").
- **The ingress reads a request's body before its time budget starts.** A new `RequestBody` middleware, between
  `RootPath` and `Timeout`, reads the body into memory, so the upload no longer counts against `TimeBudget`. Middleware
  that a project inserted before `Timeout`, or around `Authorization` and `Ready`, now runs after the body is read; one
  that must refuse a request before its body is read moves before `RequestBody`, where the actor is not yet known. A
  body that such middleware replaces is no longer bounded by `RequestMemoryLimit`, so one that transforms the body as it
  streams, such as one that decompresses it, moves before `RequestBody`, where what it produces is counted, or bounds
  its own output. One that only reads the body takes the `Bytes()` of the `*httpx.BodyReader` that `RequestBody` leaves
  in `r.Body`, without a copy, checking the type assertion, since an empty body is `http.NoBody`. Reading the body no
  longer changes what is forwarded, which is always the whole body: one that drops part of the body replaces `r.Body`
  instead. A body cut short is refused with a `400` rather than forwarded truncated, and one still being read past
  `ReadTimeout` gets a `408` rather than a `500`. `WriteTimeout` now defaults to 5m20s. A deployment that sets it, or
  raises `ReadTimeout` or a time budget, keeps it at least `ReadTimeout` plus the longest time budget of any route, or a
  response after a long upload can be cut off.
- **The ingress compresses responses by the client's preferences.** `Compress` picks the coding the request's
  `Accept-Encoding` gives the highest quality, prefers `gzip` to `deflate` when both are accepted equally, and no longer
  uses a coding marked `q=0`. Its `deflate` is now the zlib format that RFC 9110 defines, where it was raw deflate, so a
  client that decodes the ingress's `deflate` responses as raw deflate, such as with Go's `flate.NewReader`, needs a
  zlib reader. A response the ingress can compress carries `Vary: Accept-Encoding`, whether or not it was compressed.
- **The egress bounds the responses it holds.** A new `ResponseMemoryLimit` config (4096 MB by default) bounds the
  bodies of the responses the egress relays at once, as `RequestMemoryLimit` does the ingress's requests: together they
  may take half of it. A response that does not fit, counted decoded when it is compressed, fails with a `502`. A
  deployment that relays very large responses raises it.
- **A failed request through the egress is a `502`.** A destination that cannot be resolved or connected to, or that
  sends no valid response, used to fail with a `500`. An unsupported URL scheme is a `400`. In LAB and PROD,
  the error names only the hostname of the URL, where it quoted all of it, with any key in its query, and the egress's
  trace span leaves out the path, in case a dashboard groups by it. Code that tells such failures apart by the status or
  the message needs to change.
- **A failed tool tells an MCP client or an LLM less in LAB and PROD.** The message of an error that is not a 4xx is
  replaced by the standard text of its status, such as `internal server error`, as the HTTP ingress does for its
  clients. The MCP portal and the tools of `Chat` and `ChatLoop` passed it on whole. If a model acts on the message of
  an error, such as invalid input, have the endpoint return the error with a 4xx.
- **An endpoint whose body is a list or a scalar is not a tool.** A function whose `httpRequestBody` is neither an
  object nor untyped is left out of the MCP portal's tools, and `Chat` and `ChatLoop` refuse its URL with a `400`. The
  arguments of a tool call are always an object, so such a tool could not work. To offer one to a model, add an
  endpoint that takes the value as a named argument.
- **The MCP portal does not answer an envelope without an `id`,** whatever its method, since JSON-RPC makes it a
  notification. It is acknowledged with an empty `200`, and a `tools/call` without an `id` does not run its tool. A
  client written for the portal sends an `id` with each request.
- **A metrics scrape that collects nothing is a `503`.** `Collect` of `metrics.core` used to return an empty `200`
  when no replica returned usable metrics. Prometheus now shows `up` as 0 for a scrape that names a microservice with
  no replica running, such as one scaled to zero, and for one of an application without
  `MICROBUS_PROMETHEUS_EXPORTER`.
- **The egress client refuses a request whose `Host` is not that of its URL**, with a `400`. The request used to go to
  its `Host` rather than to the URL. Code that changes the host of `req.URL` after `http.NewRequest` also sets
  `req.Host` to it, or to the empty string. The client also sends the user and password of a URL as basic
  authentication, where it dropped them.
- **The egress refuses responses that the bus cannot carry**, with a `502`: one with more than 32 KB of headers, and a
  `101 Switching Protocols`. Over NATS, both used to time out.
- **The egress keeps the headers of the bus to itself.** It removes the headers that begin with `Microbus-`,
  `Traceparent` and `Tracestate` from the requests it sends and the responses it returns. A project that passed
  `Traceparent` to a system of its own, to continue its traces there, can no longer do so.
- **A task refuses state of the wrong type.** A task whose input does not decode from the flow's state, such as the text
  `"abc"` in the state for an `int` input, now fails with a `400`, which fails the flow or takes the task's `onError`
  transition. It used to run with a zero value for that input. The mock of a workflow does the same. Fix the caller or
  the task that writes the field with another type.
- **`Cancel` and `Terminate` return before the flow stops.** Both now only record the request, and the flow stops on its
  own shortly after. Code that reads a flow's status right after `Terminate` and expects `terminated` calls `Await` for
  it first. A terminated flow no longer has a final state: its outcome's `State` is empty, and what its steps wrote is
  in its `History`. `Cancel` now lets a task that is running finish and keep its result, and the step after it receives
  the cancellation on its `onError` transition, so a flow whose last step is running completes. It also wakes a step
  that is sleeping or interrupted to receive the cancellation, where an interrupted flow used to stay so until resumed.
- **A fork holds only what re-running its step needs.** Its `History` starts at the forked step. Code that reads an
  earlier step from the fork reads it from the original flow.
- **Workflows have new limits.** Subgraphs nest at most 64 levels below the root flow, past which `flow.Subgraph`
  returns a `508`. A fan-out spreads to at most 1,000,000 branches, past which its step fails with a `413`.
- **The foreman keeps sending a step it could not deliver, for up to 96 hours.** A step whose task no microservice
  takes, or whose actor's token no `access.token.core` mints, was sent again for up to the step's time budget, and then
  failed. It is now sent again with a backoff that doubles from a second to an hour, for up to the foreman's new
  `RedeliveryHorizon` config, 96 hours by default, and so is a step whose microservice shut down or went away while it
  ran, once the step's deadline has passed. So a restart or a deploy of a microservice that shuts down in order no
  longer fails the flows whose tasks run on it. This holds once every microservice runs v1.52.0: an older one answers
  its shutdown with a `503` that the foreman does not recognize, and the step fails. A microservice that crashes, or a
  reply that is lost, is noticed by its heartbeats only for a step whose time budget is over 20 seconds, outside
  `LOCAL`; with a shorter budget the step fails at its deadline. A task may thus run long after its flow reached it, and
  run again after a first run that was cut off: tell the user to check that each task's work still makes sense when it
  runs, and is safe to repeat. A missing microservice, or a task URL that does not exist, now fails its flows after days
  rather than minutes: an alert on the `giveup` outcome of `microbus_foreman_timeout_requests` fires that late, so watch
  the age of the oldest pending step, `dwarf_steps_oldest_pending_age_seconds`, too.
- **The `ChatLoop` workflow retries a rate-limited provider for up to 96 hours.** Its `CallLLM` task waited out a
  provider's `Retry-After` for up to the step's time budget, 2 minutes by default, and then failed. It now backs off
  from a second, doubling to an hour, and waits for the `Retry-After` on top, for up to the new `RateLimitHorizon`
  config of `llm.core`, 96 hours by default. A flow that ran into a quota now finishes late rather than failing. `Chat`
  does not retry, as before.
- **The foreman's `dwarf_*` metrics lost labels.** The flow counters carry no `workflow` label, and
  `dwarf_steps_executed` and `dwarf_steps_write_failed` carry no `task_name`. A `priority` above 5 is recorded as
  `other`. A dashboard or an alert of the project that groups by them reads one series. Count tasks and workflows by
  `service` and `name` of `microbus_server_request_duration_seconds_count` instead, where `type` is `task` or
  `workflow`. If the project imported the Grafana dashboard `workflow-overview.json`, tell the user to import it again.
- **A startup has no deadline by default.** It had 2 minutes. The `MICROBUS_STARTUP_TIME_BUDGET` environment variable
  sets one, which now also stops the migrations of a SQL database, the foreman's own included. If the project sets it,
  tell the user to raise or remove it for a deployment that brings a long migration. While a microservice starts up, it
  logs `Still starting up` every 20 seconds.
  A request that `OnStartup` makes on its `ctx` to another microservice now has the default time budget, where it had
  what remained of the 2 minutes.
- **The default time budget is 15 minutes, and a responder that goes away, or a reply that is lost on the bus, is
  noticed within 20 seconds.** A request on a `ctx` without a deadline, such as one that `OnStartup`, a ticker or
  `svc.Go` makes, had 20 seconds. A request whose time budget is longer than 20 seconds now asks its responder to ack it
  again every 5 seconds while it works on it, outside `LOCAL`, and fails with a `503` and the fault code `severed` when
  the responder goes silent for 20 seconds after its ack, because its process went away or its reply was lost. The
  responder may still be running. Look for calls on such a `ctx` that relied on the 20 seconds to bound them, such as a
  ticker that must not run long, and give them a `pub.Timeout`, as in
  `myserviceapi.NewClient(svc).WithOptions(pub.Timeout(20*time.Second))`. An access token minted on such a `ctx`, such
  as for an actor that a ticker impersonates, lives as long as the time budget, so up to 15 minutes where it lived 20
  seconds.
- **A call ends with its `ctx`.** A call to another microservice whose `ctx` is cancelled used to wait for the reply or
  the time budget. It now returns an error that wraps `context.Canceled`, or the usual `404` ack timeout if no
  microservice took the request, within an ack timeout of the cancellation. One made on a `ctx` that is already
  cancelled is not sent, a multicast included. The `ctx` of a handler is cancelled when the handler returns, so a call
  that outlasts the handler on that `ctx` can be cut off. Look for two such patterns, and move each into `svc.Go`, whose
  `ctx` outlives the handler:
  - a call that a bare `go` statement makes on the handler's `ctx`, as in `go otherapi.NewClient(svc).Foo(ctx)`;
  - an event fired and forgotten in the handler, a trigger called without ranging over its responses, as in
    `myserviceapi.NewMulticastTrigger(svc).OnMyEvent(ctx, ...)`.

  ```go
  svc.Go(ctx, func(ctx context.Context) (err error) {
      myserviceapi.NewMulticastTrigger(svc).OnMyEvent(ctx, ...)
      return nil
  })
  ```

  A multicast whose responses are not all read before the handler returns is cancelled too. A responder that received
  the whole request may still run.
- **A multicast that times out returns an error for each responder that did not respond.** It returned a single `408`
  for all of them. The frame of the `HTTPResponse` of each error names its responder. One more error, without an
  `HTTPResponse`, stands for responders that did not get to ack, when the timeout comes while the multicast still waits
  for acks, as a timeout shorter than the ack timeout can. Look for loops over the responses of a multicast that count
  the errors, or expect one at most.
- **An error can come with the response of an ack.** The `*http.Response` that `Request` or `Get` returns beside the
  error of a responder that did not respond only identifies it, and its status is a `202` or a `100`. Look for code that
  reads the status or the body of a response before it checks the error.
- **A `time.Duration` metric is recorded in seconds.** The generated recorder of a `define.Metric` whose `Value` is
  `time.Duration(0)` used to record nanoseconds. If a `definition.go` of the project has one, check that its `Buckets`
  are in seconds, remove any conversion the code makes to compensate, and tell the user to adapt the dashboards and
  alerts that read the metric, whose values drop by a factor of a billion.
- **Manual subscriptions stay off the bus in TESTING.** The connector no longer activates them at startup in TESTING,
  so a test runs the same lifecycle as a deployment. A mock activates its own as it starts, so a test that calls a
  mocked endpoint over the bus needs no change, and a mock in LOCAL now serves them too. A test of the microservice
  itself that calls one of its manual endpoints without starting the resource behind it, such as a Python venv, now
  gets a 404: it starts the resource, such as with `svc.StartPyVenv(ctx)`, or activates the endpoint with
  `svc.ActivateSubscription(myserviceapi.MyEndpoint.Name)` after `app.RunInTest(t)`.
- **A response without a body keeps its `Content-Length`.** A handler that sets `Content-Length` and writes no body,
  as a handler of `HEAD` does, now sends the length it set, where it used to send 0, over both transports, and one
  that sets none sends none, where it used to send `Content-Length: 0`. The response's `ContentLength` field is still
  the length of the body it carries, 0. A 1xx, 204 or 304 response no longer carries the body its handler wrote, such
  as the `{}` a functional endpoint writes with a 204, which only callers in the same process received. The HTTP
  ingress passes a declared length on to a `HEAD` request only, and leaves it out when it would compress the `GET`. The
  egress no longer asks for a compressed response to `HEAD`, and its client's `Do` reports the declared length of a
  response to `HEAD` in `ContentLength`, or -1 when it declares none, as `http.Client` does. A response whose body
  does not match the length it declares is now refused by the connector that receives it over NATS, and its caller
  times out; the framework never sends one. A microservice on an earlier release cannot read a response to `HEAD`
  from a microservice on this one, so rebuild every microservice and redeploy them together, rather than rolling the
  release out across mixed versions.
- **Query and path arguments are read more strictly.** A functional endpoint answers a `400` to a query that cannot be
  parsed, such as `?discount=100%`, to a value that does not fit its argument, such as `?count=abc` for an `int`, and to
  keys that conflict, such as `a=1&a[b]=2`. It used to ignore the malformed arguments, or answer a `500`. A path
  argument wins over an argument of the same name in the body or the query, which used to override it. `?name=null` is
  the text `null` in a `string`, which used to arrive empty. A request between microservices whose URL has whitespace in
  its query, such as `pub.GET("https://x.example/search?q=red shoes")`, is refused with a `400`: pass the value with
  `pub.QueryArg`.
- **An element of a distributed cache counts for the memory that it takes** toward `maxMemory`: its key, its value and
  about 160 bytes more, where only its value counted. A cache of many small values now holds fewer of them, and needs a
  larger `maxMemory` to hold as many as before. A key longer than 16 KB is refused with a `400`: use a hash of it.
- **The egress follows a `307` or a `308` of a request with a body**, sending the body again to the new address, where
  it returned the redirect to its caller. Code that handles such a redirect on its own no longer sees it.
- **`Connection` and `Keep-Alive` stop at the ingress and the egress**, in requests and in responses. A handler can no
  longer close the external client's connection with `Connection: close`.
- **The SMTP ingress runs on go-smtp.** `smtp.ingress.core` replaces go-guerrilla with `emersion/go-smtp`, with the same
  `OnIncomingEmail` event. A sink of the event that returns an error now gets its sender a transient `451`, which the
  sender retries, rather than a permanent `554`, and every sink receives the message again: tell the user that the sinks
  must tolerate a message delivered twice, and that a sink that means to refuse a message for good logs it and returns
  nil. A new `MemoryLimit` config (256 MB by default) bounds the memory of the messages being received, and a message
  that does not fit, or whose declared `SIZE` does not, is deferred with a transient `452`. It processes up to 32
  messages at once by default, where it processed 8, so tell the user to set `Workers` if the sinks cannot take as many.
  A new `TimeBudget` config bounds the time of the sinks, 20 seconds by default, as before. A message has at most 100
  recipients. Four more new configs bound the lines and the structure of a message: `MaxLineLength` (100 KB by default),
  `MaxHeaderSize` (100 KB), `MaxParts` (100) and `MaxNesting` (10). A message past one of them is refused with a
  permanent `554`, and logged with the name of the config: tell the user to raise them if the application receives mail
  with more than 100 attachments and inline images, or with HTML on one line of more than 100 KB. A message whose
  address headers are malformed, such as `From: root`, is now delivered rather than refused, with the text as the `Name`
  of an address whose `Address` is empty: tell the user to check the sinks that read the `Address` without testing it.
  The new `microbus_smtp_refused_emails` metric counts the messages that are refused, by reason. A message now has 5
  minutes to arrive, which the new `ReadTimeout` config sets, rather than 30 seconds, and a client that sends nothing
  for 30 seconds is disconnected. A port in use now fails its startup, or the config change, with an error, where it
  could crash the process, and two SMTP ingresses in one process no longer share their mail. A `MaxSize` of 0 now
  refuses every message, where it meant the default of 10 MB. Stopping it, on shutdown or a config change, closes every
  connection at once, so the sender of a message in progress retries it. The `Received` header it prepends no longer
  carries an `id`, and names the protocol `ESMTP` even for a client that greeted with `HELO`. It advertises `CHUNKING`,
  and go-guerrilla's log lines are replaced by warnings for the errors of the SMTP server. Its `STARTTLS` serves
  certificates from the same certificate store as the HTTP ingress: it reloads a renewed certificate without a restart,
  matches a certificate to the name the client asks for, falls back to the server-wide `cert.pem`, and also takes a pair
  named `{port}-cert.pem` and `{port}-key.pem`. A pair that does not load is skipped with a warning, and a `tls` port
  left with no certificate that a sender without SNI is served does not start.

### 4. Adapt Calls to the Token Services' `JWKS` (Grep-Guided)

The `JWKS` endpoint of `access.token.core` and `bearer.token.core` gains a `maxAgeSeconds` output: the generated
`JWKS` client method returns `(keys, maxAgeSeconds, err)`, a multicast client's `JWKS` yields responses whose `Get()`
returns the same three values, and a `MockJWKS` handler returns them too. Find hand-written callers:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.JWKS\(|MockJWKS\(' . | grep -v '/mock.go:\|/mock_test.go:\|/client.go:'
```

A match on a `JWKS` of anything other than the two token services is unrelated: leave it. Add the output at each
call (`keys, _, err := ...JWKS(ctx)` where the max age is not needed, or `keys, _, err := r.Get()` on each response
of a multicast call), and return a max age from each `MockJWKS` handler, such as `int((15 * time.Minute).Seconds())`.

### 5. Take Tool Names From the Tools a Mock LLM Receives (Grep-Guided)

`llm.core` and the MCP portal name each tool after its endpoint name and a hash of its method and URL: the
`Arithmetic` endpoint of `calculator.example` is now the tool `Arithmetic_` followed by 12 hex digits, where it was
`Arithmetic`, or `Arithmetic_2` when another endpoint shared the name. Code that writes a tool's name out no longer
finds the tool: a test that mocks a provider's `Turn` and returns a tool call by the old name gets `tool not found`,
and code that looks for a tool call by name in a conversation finds none. Search every Go file that imports `llmapi`,
under any name:

```bash
grep -rlE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '"github.com/microbus-io/fabric/coreservices/llm/llmapi"' . \
  | xargs -r grep -HnE '(^|[^A-Za-z0-9_])ToolCall\{|\.Name *(==|!=) *"|switch [^{]*\.Name *\{'
```

It lists each `ToolCall` literal, with any package name or none, and each comparison or switch of a `.Name` with a
string. Read the name at each match. Most need no change: a provider that builds tool calls from a model's response,
and a mock that copies the `Name` of a tool it received, already use the new name, and a `.Name` that is not a
tool's, such as a parameter's, is unrelated.

In a test, take the name from the `tools` argument the mock `Turn` receives rather than writing it out: the `Name` of
the tool whose `URL` equals the URL the test passed to `Chat` or `ChatLoop`, e.g. `calculatorapi.Arithmetic.URL()`, and
whose `Method` equals that endpoint's method. Do not take `tools[0]`, even when the test passes one URL: a URL yields a
tool for every method at its route, sorted by method, so the first is not necessarily the one meant. Do not match on the
name's prefix either: same-named endpoints share it, and a long name is trimmed.

Outside a test, code that reads the tool calls of a finished conversation, for example to find the call to an
endpoint that collects the model's answer, has no tools to look the name up in. Compare the name without its last 13
characters, the underscore and the hash, with the endpoint's name cut to 24 characters, and tell the user that two
endpoints with the same name can no longer be told apart there.

The grep does not see a name built some other way, such as from a variable. A test that still uses an old name fails
with `tool not found` in the `go test` run that ends the upgrade.

Tell the user that MCP clients which refer to the portal's tools by name, such as a permission allow-list, need the
new names, and that `Chat` and `ChatLoop` now reject a tool URL with query arguments with a `400`.

### 6. Inline Named Constants in `definition.go` Fields, and Declare Metric Kinds (Grep-Guided)

`genservice` reads `definition.go` without evaluating it. It already rejected a `Method`, `Route` or `RequiredClaims`
set from a named constant or variable, but generated any other such field as if it were unset, so a config's
`Validation`, `Default` or `Secret` could be silently dropped. It now fails instead. Find those fields:

```bash
find . \( -path ./vendor -o -path ./.claude \) -prune -o -name definition.go -path '*api/definition.go' -print \
  | xargs -r grep -HnoE '\b(Default|Validation|OTelName|Secret|Callback|Manual|Observable|LoadBalancing|Kind|Tags|Labels|Buckets):\s*[A-Za-z_][A-Za-z0-9_.]*' \
  | grep -vE ': *(true|false|define\.[A-Za-z]+)$'
```

Replace the name at each match with its literal value, e.g. `Validation: rule` with `Validation: "int [1,]"` where
`const rule = "int [1,]"`. The grep misses some forms, such as a slice literal with a named element; Phase 1's
`genservice` names any field it still cannot read, so inline those the same way. `TimeBudget` and `Interval` are
left out of this grep: step 7 rewrites them as duration strings.

`genservice` also requires a metric's `Kind` now. A `define.Metric` without one generated code that did not compile,
so a working project has none.

A metric whose `Value` is a bare float literal, such as `Value: 0.0`, generated an `int` metric, and now generates a
`float64` one, the type Go gives the literal. A caller that passes an `int` variable to its recorder then fails Phase
1's `go vet`, with a message that does not point at `definition.go`. Find them:

```bash
find . \( -path ./vendor -o -path ./.claude \) -prune -o -name definition.go -path '*api/definition.go' -print \
  | xargs -r grep -HnE 'Value:\s*-?[0-9]+\.[0-9]*\s*[,}]'
```

At each match on a `define.Metric`, write `Value: int(0)` to keep the metric an `int`, unless the code records
fractions, in which case write `Value: float64(0)` and convert at the calls that pass an `int`.

Tell the user about each field that was a `Validation` or `Secret` setting, since the generated code was missing it
before this release: the microservice did not validate that config, or logged its value as a non-secret. Both now
take effect. A validation now enforced can reject a value already configured, which then refuses startup, or the
refresh that brings it (step 25).

### 7. Write `TimeBudget` and `Interval` as Duration Strings (Grep-Guided)

The `TimeBudget` field of `define.Function`, `Web`, `Task`, `Workflow` and `InboundEvent`, and the
`Interval` field of `define.Ticker`, are now duration strings such as `"5s"`, so a `definition.go` that sets them to a
`time.Duration` no longer compiles. `genservice` parses the string and writes the same duration into the generated
code, so nothing changes at run time, and the manifest shows the string as written. List the candidates:

```bash
find . \( -path ./vendor -o -path ./.claude \) -prune -o -path '*api/*.go' -name '*.go' ! -name '*_test.go' -print \
  | xargs -r grep -HnE '\b(TimeBudget|Interval):'
```

For each match that is a field of a `define.<Kind>` literal, write its duration as a string: `5 * time.Second` as
`"5s"`, `1.5 * time.Second` as `"1.5s"`, `time.Minute` as `"1m"`, `time.Second * 90` as `"90s"`, and a constant as
the string of its value. A zero or negative `TimeBudget` meant the framework default: remove the field. Leave every
other match alone, such as a field of the project's own types (`RetryPolicy{Interval: ...}`) or text in a string.
Check first that `time` in the file is the standard library's package: under another package named `time`, a unit
such as `time.Second` need not be one second.

A file whose only use of `time` was a duration now imports it unused, which Phase 1's `go vet` reports. Remove the
`"time"` import from each api file that no longer refers to `time.`:

```bash
find . \( -path ./vendor -o -path ./.claude \) -prune -o -path '*api/*.go' -name '*.go' -print \
  | xargs -r grep -L 'time\.' | xargs -r grep -l '"time"'
```

A constant that held a duration and is now unused can be deleted.

### 8. Fix What `genservice`'s Checks Report (Genservice-Guided)

`genservice` now checks a few more things, and imports each package that a copied type names (an In/Out field type,
or a config or metric value type) under the name its `definition.go` uses. Nothing needs doing ahead of it: Phase 1's
`genservice` stops with a message that says what to change, so fix each one it reports:

- **"declare a feature as var MyFeature = define.Function{...}"** or **"import github.com/microbus-io/fabric/define
  without an alias"**: a feature declared in another form, such as `&define.Ticker{...}`, two features in one `var`, or
  `d.Function{...}` under an alias. `genservice` used to leave it out of the generated code without an error. Rewrite
  the declaration, or the import and every use of its alias. If the feature should not run, delete it instead.
  Otherwise the microservice gains it, with a handler that `genservice` scaffolds if `service.go` has none: tell the
  user which features appear.
- **"declare poll as Poll"**: a feature declared with an unexported name. Every `var X = define.<Kind>` must be
  exported. The rename also renames its handler on `*Service` and its `MARKER` comments, and must be carried to
  references by name, such as `svc.StopTicker("poll")`.
- **"rename OnStartup: it is a lifecycle callback of a microservice"**: a feature named `OnStartup` or `OnShutdown`,
  the names of the lifecycle callbacks. Rename it, with its `Name`, its `MARKER` comments and its handler, and update
  the code that names it. Name an outbound event after its subject, such as `OnEngineStarted`, and keep its `Route`,
  so that nothing changes on the wire. Its sinks then report the next message. Tell the user, since the rename changes
  the microservice's API.
- **"rename the source event srcapi.OnStartup in its microservice"**: an inbound event whose source event is named
  `OnStartup` or `OnShutdown`. Rename the source event as the previous message says, then rename the inbound event as
  the next message says.
- **"rename config Plane"**: a config named `Deployment`, `Description`, `Hostname`, `ID`, `IsStarted`, `Locality` or
  `Plane`, whose getter and setter hid the microservice's own. Rename it, with its `Name`, its `MARKER` comments, its
  `OnChanged` callback and the code that reads or sets it, and rename the property in the project's config files. Tell
  the user, who must rename it in the configuration of each deployment too.
- **"rename inbound event OnX1 to OnX"**: a `define.InboundEvent` named differently from its source event, the name
  after the dot in its `Source`. The source's hook names the subscription after the event, so the sink's `Name` did
  not name it. First look for a declaration named `OnX` anywhere in the microservice's api package, not only among
  its inbound events. If there is none, rename the var and its `Name` to `OnX`, together with its `MARKER` comments
  and its handler on `*Service`, and update the code that names the old name, such as a test's `MockOnX1`, which
  Phase 1's `go vet` lists. `go vet` does not list the old name in comments and test function names, so search the
  microservice's directory for it (`grep -rn OnX1 <dir>`) and rename those too. If the earlier `genservice`
  scaffolded a test under the old name, such as `TestMyService_OnX1`, and one under the new name exists too, delete
  the scaffold. Nothing changes on the wire. If there is one, such as an outbound event `OnX` of the
  microservice's own, or an inbound event `OnX` of another source, the rename would declare `OnX` twice: stop and ask
  the user. The choices are to rename the other declaration, which changes the microservice's API for its callers or
  sinks if it is not an inbound event, or to move this sink to another microservice that fires the event again under
  another name.
- **"must be tagged json:"-""** on `HTTPRequestBody`, `HTTPResponseBody` or `HTTPStatusCode`: a magic HTTP field without
  the tag was also sent among the other arguments, in the URL or in the response body. Replace its `json` tag with
  `json:"-"`, or add it, and keep its other tags, such as `jsonschema_description`. The generated clients need no
  change.
- **"magic field HTTPRequestBody of ... is not sent with the method GET"**, or another method without a body: the
  generated client dropped the body, so the function always got an empty one. If nothing uses it, remove the field and
  the handler's argument. Otherwise ask the user whether to change the method to `POST`, which changes the API, or to
  pass the value as ordinary arguments, which go in the query.
- **"must be a positive duration"** or **"must be a duration string literal"**: a `TimeBudget` or `Interval` that
  step 7 missed, or that does not parse. Write it as a duration string.
- **"Interval field of ... is required"**: a ticker without an `Interval`, which failed with an opaque gofmt error
  before. Set it.
- **"Value field of ... which a config does not carry"**: a config whose `Value` is a predeclared type other than
  `string`, `int`, `float64`, `bool` or `time.Duration`, such as `int64(0)`, which the earlier `genservice` took for a
  JSON config that failed every startup. Use the nearest supported type, such as `int(0)`, and convert where the
  getter's value is used.
- **"Buckets field of ... is required for a histogram"**: a histogram metric without `Buckets`, which the connector
  refuses to describe. Set its upper bounds, such as `[]float64{0.1, 1, 10}`, choosing them for what it measures.
- **"Value field of ... must be numeric"**, **"... a pointer"** or **"... without the parentheses around its type"**:
  a metric whose `Value` is not a number, or a `Value` written as a pointer, such as `(*T)(nil)`, or as a conversion
  with its type in parentheses. Write a zero value of a numeric type for a metric, and a plain conversion or composite
  literal, such as `int(0)` or `T{}`, otherwise.
- **"Route field of ... is required"** or **"Method field of ... must be an HTTP method"**: a function, web handler,
  task, workflow or outbound event that leaves out its `Route` or `Method`, or misspells the method. Set the route it
  serves, which the subscription used to default to `:443/<kebab-name>` (`:417` for an outbound event, `:428` for a task
  or workflow), so that nothing changes on the wire, and the method, `ANY` if it was left out. `CONNECT` is refused
  too, as step 31 explains.
- **"does not apply to an outbound event"**: a `define.OutboundEvent` that sets `RequiredClaims`, `TimeBudget` or
  `LoadBalancing`. The fields are gone, since nothing ever applied them: each sink sets its own on its
  `define.InboundEvent`, and an event takes the deadline of the context that fires it. Remove the field. If it was
  `RequiredClaims`, tell the user that the event was never gated by it, and that a sink that must refuse unverified
  callers sets `RequiredClaims` on its inbound event.
- **"is unexported"** or **"... but it is a Go keyword"** or **"... a predeclared Go name"**: an In or Out field that
  the generated code cannot use as a parameter. Export or rename the Go field, keeping its json tag so that the wire
  name does not change, and update the handler on `*Service` and the code that calls it.
- **"becomes a parameter of its recorder"**: a metric label that is not a usable Go identifier, such as `http.method`
  or `type`. Rename it, such as to `http_method`, in `definition.go` and in the code that records the metric, and tell
  the user, since the label's name changes in the metrics exported.
- **"import the time package without an alias"** or **"under an alias other than time"**: the name `time` in an api
  file must mean the standard `time` package. Import `"time"` without an alias, and give any other package another
  name, including one whose path ends in `time`. If the message names an api package's generated `client.go` rather
  than a file you can edit, that file was written by the earlier `genservice` from the import you are fixing: delete
  it and run `genservice` again, which writes it anew from `definition.go`.
- **"no import binds ..."** or **"... all suggest the name ..."**: `genservice` names an unaliased import by the last
  element of its path, or the element before a major version element (`.../jwt/v5` is `jwt`). Import a package whose
  name differs from that under an alias, e.g. `trace "go.opentelemetry.io/proto/otlp/trace/v1"`, whose package is
  named `v1`.
- **"declare it as a named type"**: an In/Out field has a type `genservice` cannot write in generated code, such as an
  inline struct. Declare a named type in the api package and use it.
- **"In of F is required"** or **"Out of F is required"**: a function, task, workflow or outbound event without that
  carrier. Declare an empty struct for it in the api package, e.g. `type FIn struct{}`, and set `In: FIn{}`.
- **"... which is not declared in this api package"**, **"an alias of ..."**, **"a type defined as ..."** or **"must
  be a struct literal"**: an `In` or `Out` that is not a struct declared in the api package, such as another package's
  struct, an alias, or `&FIn{}`. `genservice` could not see its fields, so the feature was generated without those
  inputs or outputs and never received them. Declare a struct in the api package with the same fields and json tags,
  which keeps the wire format, and set `In: FIn{}`. The feature's generated signature then gains those fields: tell
  the user, since its handler and its callers change.
- **"name it FIn, after the feature"**: an `In` or `Out` struct named differently from its feature, or one that two
  features share. Rename it to the feature's name followed by `In` or `Out`, giving each sharing feature a struct of
  its own, and update the code that names the old type, which Phase 1's `go vet` lists. The wire format does not
  change, since it carries the fields, not the type's name.
- **"becomes the parameter ..."**: an In or Out field whose name, with its leading capitals lowered, is one the
  generated code declares (`ctx`, `err`, `svc`, `error`, `errors`, `t` and `assert` in every feature, `flow` in a task
  or workflow, `status` and `yield` in a workflow), or that another field of the feature also lowers to, such as an `In`
  and an `Out` both named `X`. Rename the Go field, keeping its json tag so the wire format does not change, and update
  the code that names the old field, which Phase 1's `go vet` lists.
- **"embeds ..."**: an In/Out struct with an anonymous member, whose fields `genservice` does not flatten, so they were
  missing from the generated signature. Replace the member with its fields, declared explicitly with the json names
  `encoding/json` gave them when flattening, and tell the user, since the signature gains them.

A wrong guess that `genservice` cannot see surfaces as a compile error in a generated file at Phase 1's `go vet`, such
as `undefined: v1`, or two packages under one name. Fix it in `definition.go` with an alias, and regenerate; never in
the generated file.

### 9. Handle the Error `flow.Retry` Returns (Grep-Guided)

`flow.Retry` returns `(yield bool, err error)`, as `flow.Interrupt` and `flow.Subgraph` do, where it returned a `bool`.
`err` is the flow's cancellation, when the step runs after its flow was cancelled, or a `400` for an invalid argument
(a negative delay, or a negative, NaN or infinite multiplier), where `Retry` used to return `false`. Either way it arms
nothing. A call whose result is read no longer compiles, and Phase 1's `go vet` reports it. A call made as a
statement still compiles, but drops the error. Find every call:

```bash
grep -rlE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.Retry\(' . \
  | xargs -r grep -L 'Code generated .* DO NOT EDIT' | xargs -r grep -HnE '\.Retry\('
```

A match on anything other than a `*workflow.Flow`, such as a project's own retry helper, is unrelated: leave it. At
each other site, return a non-nil `err` as it is, and let `yield` decide as the `bool` did:

```go
yield, err := flow.Retry(time.Second, 2.0, 30*time.Second, time.Hour)
if err != nil {
	return errors.Trace(err)
}
if yield {
	return nil // the retry is scheduled
}
```

Return the task's other outputs as zero values on both paths. Where the call sat inside a condition, such as
`if transient && flow.Retry(...) {`, move it into the body of `if transient {`. Inside a block where `err` already
holds the failure being retried, `yield, err :=` declares a new `err`, so the outer one still holds that failure
after the block. A statement call with an unlimited horizon, such as `flow.Retry(0, 1.0, 0, 0)`, becomes
`_, err = flow.Retry(0, 1.0, 0, 0)` followed by the error check.

### 10. Tell the User How to Upgrade the Foreman's Databases

The foreman embeds Dwarf v0.20.2, up from v0.16.0. A database it creates is ready. An existing one needs the statements
in the "Breaking" section of each of these release notes, in this order, for its live tables and for those of every
archive day. Dwarf v0.20 changes no schema:

1. https://github.com/microbus-io/dwarf/releases/tag/v0.17.0 adds the `deferrals` column.
2. https://github.com/microbus-io/dwarf/releases/tag/v0.18.0 renames it, adds columns, and converts the payload columns.
3. https://github.com/microbus-io/dwarf/releases/tag/v0.19.0 renames, adds and replaces columns and indexes.

The foreman of v1.51.0 cannot run against an upgraded database, nor that of v1.52.0 against an old one. A flow left open
across the upgrade can lose what its tasks wrote, since a write to a field with a reducer means something else now (35).
So the order is: stop creating flows, let the open ones finish or terminate them, stop every microservice, run the
statements on every shard, and start every microservice on v1.52.0. Converting the payload columns rewrites the tables,
which takes a while on a large database.

This is not a source edit, so do not run it. Find the project's foreman databases and tell the user what each needs:

- **LAB and PROD** take theirs from the foreman's `Shards` config, a secret, usually in `config.local.yaml` or the
  deployment's own configuration. Name the shards you find and their database engine, for which the release notes have
  the statements. Offer the alternative: a new, empty database for each shard needs no statements, at the cost of the
  history of past flows. Recommend a backup, and a trial on a copy, before the statements run on a database whose
  history matters.
- **LOCAL** without `Shards` uses the SQLite file `shard_1.local.sqlite` in the working directory of the process that
  runs `foreman.core`, typically the project root or `main/`. If one exists, tell the user to delete it, along with its
  `-wal` and `-shm` files, unless the local flows it holds matter.
- **TESTING** uses throwaway databases, and needs nothing.

### 11. Replace `AddAndStartup` With `Add` and `Startup` (Grep-Guided)

`Application.AddAndStartup` is removed. A microservice added to an application that is already running is started by
calling `Startup` again: it starts every microservice of the application that is not running, and leaves running the
ones that are. Find the calls:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.AddAndStartup\(' .
```

Rewrite each `err := app.AddAndStartup(ctx, a, b)` as `app.Add(a, b)` followed by `err := app.Startup(ctx)`, with the
same error check. A call that ignored the error returned by `AddAndStartup` should check the one `Startup` returns.

Where the code shut a microservice of the same application down on purpose before the call, for example a test that
simulates an outage, `Startup` would try to start that one again too, and fail, since a microservice that was shut
down cannot start again. There, start the added microservices with their own
`Startup` instead, after `app.Add` has given them the application's plane, e.g. `app.Add(a)` followed by
`err := a.Startup(ctx)`; the application still shuts them down with the rest.

### 12. Delete the Distributed Cache's Removed Settings and Options (Grep-Guided)

The distributed cache no longer moves elements between replicas when they join or leave, and each key has a single
owner, so `dlru.Cache` no longer has `SetOffloadDuration` or `OffloadDuration`, and the options
`dlru.ConsistencyCheck` and `dlru.Replicate` are gone. Find their uses:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.(SetOffloadDuration|OffloadDuration)\(|dlru\.(ConsistencyCheck|Replicate)\(' .
```

Delete each call to `SetOffloadDuration`, with the error check that follows it, such as
`err = cache.SetOffloadDuration(time.Second)` and its `if err != nil` block. A call to `OffloadDuration` read a value
that nothing used any more: delete the code that reads it, and tell the user if it fed anything other than a log line
or a test assertion. Delete each `dlru.ConsistencyCheck(...)` argument of a `Load` and each `dlru.Replicate(...)`
argument of a `Store`, which had no effect. A match on anything other than a distributed cache is unrelated: leave it.

### 13. Point Codex to Its Guide in `AGENTS.md` (Scripted)

This release ships `.claude/rules/codex.txt`, which tells Codex where a Microbus project keeps its `CLAUDE.md` files,
rules and skills. Codex reads `AGENTS.md` rather than `CLAUDE.md`, so `geninit` now starts a project's `AGENTS.md`
with a line pointing to the guide. Add that line to this project by running the script from the project root, the
directory that contains `go.mod`:

```bash
line='**CRITICAL**: This project uses the Microbus framework. '\
'Read `.claude/rules/codex.txt` before starting any task.'
if [ ! -e AGENTS.md ]; then
  printf '%s\n' "$line" > AGENTS.md
elif ! grep -qF "$line" AGENTS.md; then
  tmp=$(mktemp) && { printf '%s\n' "$line"; cat AGENTS.md; } > "$tmp" && cat "$tmp" > AGENTS.md
  rm -f "$tmp"
fi
```

The script creates `AGENTS.md` if the project has none, and otherwise keeps its content below the new line. It writes
through a symlink rather than replacing it, so a project whose `AGENTS.md` links to `CLAUDE.md` gets the line at the
top of `CLAUDE.md`.

### 14. Pass Only a Path and Query as a Web Client's Relative URL (Grep-Guided)

A generated web client's `relativeURL` argument, and `pub.RelativeURL`, now refuse a URL with a scheme or a host,
such as `https://other.host/x` or `//other.host:444/x`: the call returns an error. The code still compiles, so
`go vet` does not catch it. Find the calls that may pass one, as a literal or built in code:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  '\((ctx|[A-Za-z_]+\.Context\(\)), *(("[A-Z]*"|http\.Method[A-Za-z]+), *)?"(https?:)?//|pub\.RelativeURL\(' . \
  | grep -v '/client.go:'
```

A match on the connector's own `GET`, `POST`, `Request` or `Publish`, or on a `pub.URL`, `pub.GET` or similar option,
takes a full URL and is unrelated: leave it. For each call of a web client method, rewrite the URL by what it named:

- **The endpoint's own host and port:** drop the scheme and host, and keep the path and query, e.g.
  `client.MyWeb(ctx, "https://my.host/my-web?x=1")` becomes `client.MyWeb(ctx, "/my-web?x=1")`.
- **Another host:** move the host to `ForHost`, e.g. `client.MyWeb(ctx, "https://other.host/my-web?x=1")` becomes
  `client.ForHost("other.host").MyWeb(ctx, "/my-web?x=1")`.
- **Another port:** that is another endpoint. Call it through its own client method, or with `svc.Request` and a full
  `pub.URL`.
- **A test that passes a full URL on purpose**, to exercise it: the call now fails, so assert the error instead.

The grep cannot see a URL that arrives in a variable. Ask the user whether any web client call takes its relative URL
from input, such as a request or a config, that may hold a full URL, and rewrite those the same way.

### 15. Read a Request's Default Port With `httpx.EffectivePort` (Grep-Guided)

A request's URL and `Host` no longer name the scheme's default port, as with any HTTP server: a handler of
`https://my.host/x` sees `r.Host` as `my.host` rather than `my.host:443`, and `r.URL.Port()` as the empty string. A
request to another port, such as `:444`, still names it. The code still compiles, so `go vet` does not catch it. Find
the code that reads a port or expects a default port in a host:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.Port\(\)|:(443|80)\b' . | grep -v 'Route: *"'
```

Leave a match that is unrelated, such as a comment or a port of a server the code listens on. For each other match:

- **Code that reads a request's port** with `r.URL.Port()` and needs it when it is the default: read
  `httpx.EffectivePort(r.URL)` instead, which returns `443` for `https` and `80` for `http` when the URL names none.
- **Code that compares a host or URL** with `:443` or `:80` in it, such as a test asserting `r.Host` or
  `r.URL.String()`: drop the default port from the expected value.

### 16. Keep a Generated Client's Calls on Their Endpoint (Grep-Guided)

A generated client now checks each request against its endpoint before sending it, and returns an error for one that
leaves it:

- a `ForHost` host that is not a hostname alone, such as one with a port (`ForHost("my.host:444")`) or a path;
- an option passed to `WithOptions` that sets another host or port, or a path the route does not match, such as
  `pub.URL` or `pub.GET` with a full URL. An endpoint whose route is on `:0` still accepts another port;
- an option passed to `WithOptions` that sets another method, such as `pub.Method`, unless the endpoint's method is
  `ANY`;
- a web client's `relativeURL` whose path the route does not match, such as `/other` for an endpoint routed `/my-web`.
  A relative URL may still set the query, and the values of the route's path arguments.

The code still compiles, so `go vet` does not catch it. Find the calls that may do it:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  'ForHost\(.*[:/?#@]|pub\.(URL|Method|GET|HEAD|POST|PUT|PATCH|DELETE)\(|\((ctx|[A-Za-z_]+\.Context\(\)), *(("[A-Z]*"|http\.Method[A-Za-z]+), *)?"(\.\.?)?/[^/]' . \
  | grep -v '/client.go:'
```

The search finds the options that set a URL or a method wherever they are written, rather than every `WithOptions`.
Leave a match that is unrelated: such an option passed to a connector method such as `Request` or `Publish`, which
takes a full URL, rather than to a generated client's `WithOptions`. For each other match:

- **`ForHost` with a port:** drop the port if the endpoint's route already names it. A route that names no port is on
  `:443`, and so is a feature that sets no `Route`, which step 8 has the user set. Otherwise the port belongs to
  another endpoint: call that one through its own client method, or with `svc.Request` and a full `pub.URL`. A path
  in the host belongs to another endpoint too.
- **`WithOptions` that sets a URL or method:** move another host to `ForHost`, e.g.
  `client.WithOptions(pub.URL("https://other.host/my-func")).MyFunc(ctx)` becomes
  `client.ForHost("other.host").MyFunc(ctx)`. A URL with another port or path, or another method, names another
  endpoint: call that one through its own client method, or with `svc.Request` and a full `pub.URL`.
- **A web client call whose relative URL changes the path:** call the endpoint of that path through its own client
  method, or with `svc.Request` and a full `pub.URL`.

The grep cannot see a host, URL or option that arrives in a variable, nor a relative URL that starts with neither `/`
nor `.`, such as `other`. Ask the user whether any `ForHost` takes a host from input that may carry a port or a path,
any `WithOptions` takes options built elsewhere, or any web client call takes a relative path from input, and rewrite
those the same way.
A call that leaves its endpoint fails with an error that says `outside endpoint`, `may not name a port` or
`is not the method`, so a test that runs it finds it.

### 17. Stop Relying on the Forwarding Headers (Grep-Guided)

The HTTP ingress no longer trusts or forwards `X-Forwarded-*`, `Forwarded` or the single-IP headers, and the APIs
built on them change. Some uses fail to compile, which `go vet` reports, and others change silently. Find them:

```bash
grep -rniE --include='*.go' --include='*.yaml' --exclude-dir=vendor --exclude-dir=.claude 'ExternalizeURL|XForwarded|IsLocalhostAddress|IsPrivateIPAddress|TrustedProxyHops|InternalHeaders|X-Forwarded|X-Real-IP|Client-IP|CF-Connecting-IP|X-AppEngine-User-IP|X-Envoy-External-Address|X-Original-Forwarded-For|X-Original-Host|X-Host|"Forwarded|middleware\.Cors\(|middleware\.OnRoute(Regex)?\(' .
```

For each match, by what it is:

- **`ExternalizeURL`** returns a root-relative URL, such as `/my.host/my/path`, instead of an absolute one built from
  the forwarding headers. This changes silently. A link or redirect a browser follows within the site keeps working.
  A URL that must work outside the request, such as a link in an email, a webhook registered elsewhere or an OAuth
  callback, needs an absolute URL: add a config holding the app's public URL (or resolve it from the app's own list of
  tenant domains), and prefix the relative URL with it. Ask the user which uses need an absolute URL.
- **`frame.XForwardedBaseURL` / `XForwardedFullURL`** are removed. Use a configured public URL as above, or a relative
  URL.
- **`httpx.IsLocalhostAddress` / `IsPrivateIPAddress`** are removed. Read the client IP with
  `frame.Of(r).ClientIP()` and check it with `netip.ParseAddr` and `IsLoopback` or `IsPrivate`. It holds the proxy's
  address behind proxies not listed in `TrustedProxies`, so confirm with the user how the deployment is set before
  deciding anything on it.
- **A forwarding or client-IP header read by a microservice**, such as `X-Forwarded-For`, `X-Forwarded-Host`,
  `Forwarded`, `X-Real-IP` or `CF-Connecting-IP`, arrives no more. For the client IP, read `frame.Of(r).ClientIP()`
  instead, and handle it being empty. For the host or scheme, use a configured public URL, or a relative URL.
- **`TrustedProxyHops`** in a config file is no longer a config. Remove it. If it was above 0, ask the user for the
  addresses or CIDR ranges of the proxies in front of the ingress, and set them in `TrustedProxies` under
  `http.ingress.core`, naming the proxies' own subnets rather than whole private ranges. Behind Cloudflare, they
  include Cloudflare's ranges from `https://www.cloudflare.com/ips/`.
- **Middleware anchored to `XForwarded` or `InternalHeaders`** with `InsertBefore`, `InsertAfter` or `Replace`: both
  moved to the front of the chain (`CharsetUTF8 -> ErrorPrinter -> InternalHeaders -> ClientIP -> XForwarded ->
  BlockedPaths -> ...`), and `XForwarded` now deletes the forwarding headers. A middleware anchored to either now runs
  before `Hosts` and CORS, and after `XForwarded` it sees no forwarding headers. Ask the user where it belongs, and
  anchor it to another name if needed, such as `Enter` or `CORS`.
- **Middleware applied by route** with `OnRoute` or `OnRouteRegex`: the first segment of the path, the internal host, is
  now always in lowercase and without `:443`, as in `/my.example/path`. Write the host in the predicate or the regular
  expression in that form, or it silently no longer matches. Do the same in a middleware of the project that compares
  `r.URL.Path` itself, which the grep does not find. `OnRoutePrefix` and the `BlockedPaths` config need no change.
- **`middleware.Cors(...)`** with a custom callback fails to compile: the callback returns a third value, whether to
  refuse. Return `true` for it where the callback returned an empty value to refuse, and `false` elsewhere. An empty
  value with `false` now passes the request on with no CORS headers.
- **`middleware.XForwarded(...)`** takes no arguments, and deletes the forwarding headers.

Then ask the user whether the ingress is deployed behind a proxy that strips a path prefix, such as `/app`, which
nothing in the code shows. Root-relative links drop such a prefix, and prefix mounting is not supported: the ingress
should be served at the root of its host.

### 18. Set `AllowedHosts` for LAB and PROD (Ask the User)

In the LAB and PROD deployments, the HTTP ingress now refuses to start unless its `AllowedHosts` config lists the
hostnames it serves. An empty value applied while running serves no hostname, only IP addresses. A deployment is
PROD not only when `MICROBUS_DEPLOYMENT` says so, but also when it is unset and `MICROBUS_NATS` names a NATS server
that is not on the local machine, such as `nats://nats:4222` in a docker-compose setup. Nothing in the code shows the
hostnames, so ask the user:

- Which hostnames each LAB and PROD deployment of the ingress serves, such as `app.example.com`, or `*.example.com`
  for a family of names. Include every name browsers and clients use, including those of the proxy or CDN in front,
  and the names that internal callers use: `localhost` for a health check run inside the container, a docker-compose
  service name, or a Kubernetes Service DNS name. A request addressed to an IP address, or with no `Host`, always
  passes.
- Where the configuration of those deployments lives, such as `config.yaml`, a deployment-specific file, or the
  environment.

Set `AllowedHosts` under `http.ingress.core` there, as a list separated by commas or whitespace. The user can set it to
`*` to serve any hostname knowingly, which leaves an ingress that serves plain HTTP to browsers open to DNS rebinding.
LOCAL and TESTING need nothing: LOCAL serves `localhost` and `*.localhost` by default, and TESTING any hostname.

### 19. Adapt Implementations of the Subscriber Interface (Grep-Guided)

`ActivateSubscription(name string)` becomes `ActivateSubscription(names ...string)`, and waits for the transport to
confirm the subscriptions in every phase, including inside `OnStartup`. A new method,
`ActivateAutomaticSubscriptions()`, puts the microservice live from inside `OnStartup`. Calls to `ActivateSubscription`
compile as they are. What breaks is a type that implements `service.Subscriber`, or an interface that embeds it, such as
a wrapper or a fake in a test, and code that takes the method as a value. Find them:

```bash
grep -rlE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'func \([^)]*\) ActivateSubscription\(|\.ActivateSubscription([^(]|$)' . \
  | xargs -r grep -L 'Code generated .* DO NOT EDIT' \
  | xargs -r grep -HnE 'func \([^)]*\) ActivateSubscription\(|\.ActivateSubscription([^(]|$)'
```

Change each such method to take `names ...string`, and give the type an `ActivateAutomaticSubscriptions() error` method
if it must still satisfy `service.Subscriber`. A wrapper that delegates passes the names on with `names...`. Code that
held the method as a `func(string) error` holds it as a `func(...string) error`. A match in a comment needs no edit.

`ActivateSubscription` now refuses once shutdown begins, including from `OnShutdown`. If a match activates a
subscription from `OnShutdown`, or from a callback that can run during shutdown, tell the user: the activation now
fails, and the subscription stays off the bus.

### 20. Add `Name` to Every Declaration in `definition.go` (Scripted)

Every `define.*` declaration now sets `Name` to the name of its var, as in
`var MyFunction = define.Function{Name: "MyFunction", ...}`, and `genservice` rejects one that does not. The generated
code registers each subscription, ticker and config under the field, and code names a feature at run time by it, as in
`svc.ActivateSubscription(myapi.MyFunction.Name)`. Add the field with the program that ships beside this file, run
from the project root:

```bash
go run ./.claude/skills/microbus/upgrade-microbus/addnames.go .
```

It adds `Name: "X",` as the first field of every `var X = define.<Kind>{...}` in each `definition.go` under the
project, keeping comments and layout, and skips `vendor` and directories whose name starts with a dot. A declaration
that already has a `Name` is left alone, so a second run changes nothing. A file it cannot parse is reported and left
as it is: fix it and run the program again. The `genservice` step that follows the migration reports any declaration
still missing its `Name`, and says what to write.

Then find the code that names a feature of its own microservice by a string:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  '(ActivateSubscription|DeactivateSubscription|Unsubscribe|StopTicker)\("[A-Z]' . \
  | grep -v '/intermediate.go:\|/mock.go:'
```

Rewrite each string that is the name of a feature in the microservice's own `definition.go` as that declaration's
`Name`, such as `svc.ActivateSubscription("MyFunction")` as `svc.ActivateSubscription(myapi.MyFunction.Name)`. A
string that names a subscription the code registered itself with `Subscribe` stays as it is.

### 21. Pass a Context to `DeactivateSubscription` (Grep-Guided)

`DeactivateSubscription(name string)` becomes `DeactivateSubscription(ctx context.Context, names ...string)`. Once the
named subscriptions are off the bus, it waits for the requests in flight on them to complete, for as long as `ctx`
allows, so that the caller can release the resource behind them when it returns. It returns an error when `ctx` ends
first. Find the calls and the implementations:

```bash
grep -rn --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'DeactivateSubscription' . \
  | grep -v 'Code generated'
```

Pass each call the context in scope as its first argument: `OnShutdown`'s or a handler's `ctx`, or `svc.Lifetime()` in
a callback that has none, such as a `pyvenv.LivenessCallback`. Ask the user where no context is in scope. A loop that
deactivates one subscription per iteration can collect the names and make one call, which waits once. A call made
from a request on one of the subscriptions it deactivates would wait for itself until `ctx` ends: ask the user how to
restructure it.

A microservice scaffolded with `add-python-microservice`, which has a `python.go` beside its `service.go`, also takes
its Python endpoints off the bus before it closes the venv, so that the venv does not close under their calls in
flight. In `python.go`, `deactivatePythonSubs` takes `ctx context.Context` and passes it to `DeactivateSubscription`.
In `OnShutdown`, the block that closes the venv first calls it:

```go
if svc.venv != nil {
	err := svc.deactivatePythonSubs(ctx)
	if err != nil {
		svc.LogError(ctx, "Deactivating python subs", "error", err)
	}
	err = svc.venv.Close(ctx)
	if err != nil {
		svc.LogError(ctx, "Closing python venv failed", "error", err)
	}
}
```

A type that implements `service.Subscriber`, or a wrapper or fake of the connector, changes its method to the new
signature, as in step 19. Code that held the method as a `func(string) error` holds it as a
`func(context.Context, ...string) error`. A match in a comment needs no edit.

Manual subscriptions that `OnShutdown` leaves active are now taken off when it returns, and their names logged as a
warning. Tell the user that a microservice should take its manual subscriptions off in `OnShutdown` with
`DeactivateSubscription`, before it releases what they use. During the shutdown, the requests in flight on them have up
to half of the time left of the shutdown to complete before they are cancelled.

### 22. Adapt to the New Shutdown Order (Grep-Guided)

Shutdown now takes the microservice off the bus, waits for up to half of its budget for the requests in flight on its
subscriptions, its ticker invocations and the goroutines launched with `svc.Go` to complete, and cancels those that do
not, before it calls `OnShutdown`. The wait is bounded: a handler that does not return once its context is cancelled can
still be running when `OnShutdown` begins, and the connector logs it. A handler cancelled this way answers `503`.
Requests on manual subscriptions are the exception: they keep running through `OnShutdown` until the microservice takes
the subscriptions off. `svc.Go` refuses to launch once shutdown cancels its context, which includes `OnShutdown`.

Two patterns need an edit. Find the calls to `svc.Go`:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\bsvc\.Go\(' . | grep -v '_test.go:'
```

- **A call inside `OnShutdown`**, or in a function that only `OnShutdown` calls, now fails. Do the work inline, or
  launch a bare goroutine on `OnShutdown`'s `ctx` and wait for it before returning.
- **A long-lived loop launched from `OnStartup`**, such as a worker pool or a poller that `OnShutdown` stops, is now
  cancelled before `OnShutdown` runs, after the shutdown waited for it. Launch it as a bare goroutine on
  `svc.Lifetime()` instead, track it with a `sync.WaitGroup`, and have `OnShutdown` stop it and wait for it, as the
  "Goroutines" section of the rules describes. A `svc.Go` call whose work finishes on its own, such as a refresh or
  a fire-and-forget event, stays as it is.

Tell the user that `OnShutdown` normally no longer overlaps the requests on the automatic subscriptions, within the
bound above, and that guards against a request using a resource after `OnShutdown` closed it should stay. Also tell the
user that the application now gives each group of microservices half of what remains of the shutdown budget, and the
last group all of it, so the deadline on `OnShutdown`'s `ctx` is that share rather than the whole budget: the first
group to shut down, usually the HTTP ingress, gets half of `MICROBUS_SHUTDOWN_TIME_BUDGET`.

### 23. Exempt the Routes That Take Compressed Request Bodies (Grep-Guided)

A new `RequestEncoding` middleware of the HTTP ingress, between `RootPath` and `RequestBody`, refuses with a `415` a
request whose body has a `Content-Encoding` other than `identity`, such as `gzip`, before the body is read. A handler
that decoded compressed bodies on its own receives them no more. Find such handlers:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '(gzip|zlib|flate|brotli|zstd)\.NewReader\(r\.Body|\.Header\.(Get|Values)\("Content-Encoding"\)' . | grep -v '_test.go:'
```

Leave alone a match that reads the `Content-Encoding` of a response, such as one from the HTTP egress. For a handler
that decodes a request body, confirm with the user that its route takes compressed bodies, such as OTLP from an
OpenTelemetry collector or logs from a log shipper, which compress by default. Then, where `main/main.go` creates the
ingress, apply `RequestEncoding` to the other routes only, by external path:

```go
httpingress.NewService().Init(func(svc *httpingress.Service) (err error) {
	svc.Middleware().Replace(httpingress.RequestEncoding, middleware.OnRoute(func(path string) bool {
		return !strings.HasPrefix(path, "/"+ingest.Hostname+"/")
	}, middleware.RequestEncoding()))
	return nil
})
```

Tell the user that the handler is then the one to bound what it decodes, such as with an `http.MaxBytesReader` over
the decoder, since a few megabytes of gzip can decode to gigabytes. If nothing matches, there is nothing to do.

### 24. Create the Distributed Cache With `NewDistribCache` (Grep-Guided)

The connector no longer creates a distributed cache for every microservice, and `svc.DistribCache()` is gone. A
microservice that uses a cache creates it in `OnStartup` with `svc.NewDistribCache(ctx, name, maxMemory, maxAge)`,
keeps it in a field of its `Service` struct, and closes it in `OnShutdown`. The name is a letter followed by letters
or digits, used once regardless of case. `maxMemory` and `maxAge` have no default, and zero or less disables the
cache, as it does in the setters. Find the uses:

```bash
grep -rnw --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'DistribCache' . | grep -v 'Code generated'
```

For each microservice with a match:

1. Add a field to its `Service` struct, such as `cache *dlru.Cache`, importing `github.com/microbus-io/fabric/dlru`.
   Pick another name if the struct already has a field `cache`, and use it in place of `svc.cache` below.
2. In `OnStartup`, create the cache: `svc.cache, err = svc.NewDistribCache(ctx, "Cache", maxMemory, maxAge)`, followed
   by the usual error check. Name it after what it holds, such as `Orders`. Give it explicit sizes, taken from the
   microservice's code:
   - A `svc.DistribCache().SetMaxMemory(n)` or `SetMaxAge(d)` in `OnStartup`: pass its value to `NewDistribCache`,
     zero included, and delete the call. For `SetMaxMemoryMB(n)`, pass `n<<20`. Where only one of them is set, pass
     the default for the other: `32<<20` or `time.Hour`.
   - None: pass the sizes the cache had by default, `32<<20` and `time.Hour`.
   - A call outside `OnStartup`, such as one that resizes the cache when a config changes: keep it, on `svc.cache`.
   Max age now counts from when an element was stored, where loading an element used to renew it. If the microservice
   relies on loads to keep an element, such as a session that expires when it is idle, tell the user: it either needs a
   longer max age, or has to store the element again when it uses it. The same goes for an `lru.Cache` of its own.
3. In `OnShutdown`, close it: `if svc.cache != nil { err = svc.cache.Close(ctx) ... }`, with the usual error check.
4. Replace every other `svc.DistribCache()` with `svc.cache`. Code that held the method as a value, such as
   `getCache := svc.DistribCache`, reads the field instead.

A match in a test that uses a connector's cache directly, such as `con.DistribCache().Set(...)`, creates a cache on
that connector after it starts, with `con.NewDistribCache(ctx, "Test", 32<<20, time.Hour)`, and closes it at the end of
the test.

`dlru.NewCache` now takes a name rather than a path, and places the cache at `:888/dcache/<name>`, since a cache on
another port is denied by the NATS permissions that `gencreds` signs. Find the direct calls:

```bash
grep -rn --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'dlru\.NewCache(' .
```

In a microservice, replace each with `svc.NewDistribCache`, as above, naming the cache after the last segment of its
old path with the non-alphanumerics dropped, such as `MyCache` for `":444/my-cache"`. Elsewhere, such as in a test,
pass that name to `dlru.NewCache` in place of the path.

Tell the user that a microservice without a cache no longer subscribes to the cache's routes or joins its peers, and
that the cache's `microbus_cache_elements` and `microbus_cache_memory_bytes` gauges now carry a `cache` label, and are
recorded when the cache joins and once a minute rather than at each scrape.

### 25. Register Config Callbacks Per Config (Grep-Guided)

A config's callback is now registered with the config, with the `cfg.OnChanged` option, and `SetOnConfigChanged` is
removed from the connector and from the `service` interfaces, with `service.ConfigChangedHandler`. Phase 1's
`genservice` rewrites the generated registration, so only hand-written code needs an edit. Find it:

```bash
grep -rn --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  -e 'SetOnConfigChanged' -e 'ConfigChangedHandler' -e 'doOnConfigChanged' . \
  | grep -v '/intermediate.go:'
```

A config declared in `definition.go` is registered by the generated code, which cannot be edited. For such a config,
set `Callback: true` on its declaration, regenerate, and move the handler's body into the `OnChanged<Name>` method
that `genservice` then scaffolds on `*Service`. For a config the code defines itself with `DefineConfig`, rewrite
each call as `cfg.OnChanged(fn)` options on the `DefineConfig` calls of the configs its handler covered, where
`fn` is `func(ctx context.Context) error`. A handler that checked `changed("A")` for one config becomes that config's
callback. A handler for several configs is registered with each of them: it then runs once for each of them that
changed, in the order of their names, so it must tolerate running more than once for one refresh, and it reads the
values it needs with the getters rather than asking which configs changed. A handler that acted only when two configs
changed together has no direct equivalent: stop and ask the user how it should behave. A type that implemented the
`service.Configurable` interface drops its `SetOnConfigChanged` method. A call of the generated `doOnConfigChanged`,
which is removed, such as one in a test, calls the callback of each config it meant, `svc.OnChanged<Name>(ctx)`,
instead. If nothing matches, there is nothing to edit.

Tell the user about the changes in behavior, which need no edit:

- **An invalid config value is rejected, not replaced by the default.** A deployment whose configs hold a value that
  fails validation started on the default before, and now refuses to start, naming every invalid value. A refresh
  that brings one is rejected whole, and the microservice keeps its current values. Check the deployed configs before
  rolling out, for example by starting the new version in a staging environment first.
- **A failed config callback is called again** at every refresh, with the value committed, until it succeeds, and the
  refresh's error names the microservice, its replica and each config whose callback failed.
- **Generated callbacks run beside a hand-written one.** A hand-written `SetOnConfigChanged` replaced the handler of the
  generated code, so the `OnChanged<Name>` callbacks of the configs declared with `Callback: true` never ran. They run
  now.
- **Each config callback is measured on its own**: its samples of `microbus_callback_duration_seconds` are named
  `OnChanged<Name>` rather than `OnConfigChanged`. Two metrics are new: `microbus_config_rejections`, the values that
  failed validation by config, and `microbus_config_pending_callbacks`, the configs whose callback has not yet applied
  their value.

### 26. Register Metric Observers Per Metric (Grep-Guided)

A metric's observer is now registered with the metric, with the `mtr.OnObserve` option that `DescribeCounter`,
`DescribeGauge` and `DescribeHistogram` take, and `SetOnObserveMetrics` is removed from the connector and from the
`service` interfaces, with `service.ObserveMetricsHandler`. Phase 1's `genservice` rewrites the generated registration,
so only hand-written code needs an edit. Find it:

```bash
grep -rn --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  -e 'SetOnObserveMetrics' -e 'ObserveMetricsHandler' -e 'doOnObserveMetrics' \
  -e 'DescribeCounter' -e 'DescribeGauge' -e 'DescribeHistogram' . \
  | grep -v '/intermediate.go:'
```

A metric declared in `definition.go` is described by the generated code, which cannot be edited. For such a metric,
set `Observable: true` on its declaration, regenerate, and move the handler's part for it into the `OnObserve<Name>`
method that `genservice` then scaffolds on `*Service`. For a metric the code describes itself, rewrite each
`SetOnObserveMetrics` call as an `mtr.OnObserve(fn)` option, importing
`github.com/microbus-io/fabric/mtr`, on the describe call of the metric its handler records, where `fn` is
`func(ctx context.Context) error`. The connector calls each metric's function at every collection, so a handler that
records several metrics must not be passed to each of them, where it would run once per metric and record each value
that many times. Split it into one function per metric, or, when its metrics share work that should run once per
collection, pass it to the describe call of one of them only.

A call of `DescribeCounter`, `DescribeGauge` or `DescribeHistogram` compiles as it is, since the options are variadic,
but their signatures changed: a method value assigned to a function type with the old signature, and an interface that
declares the old methods, such as a type that implemented `service.MeterDescriber`, take the `...mtr.Option` parameter.
A type that implemented `service.MeterDescriber` also drops its `SetOnObserveMetrics` method. A call of the generated
`doOnObserveMetrics`, which is removed, such as one in a test, calls the observer of each metric it meant,
`svc.OnObserve<Name>(ctx)`, instead. If nothing but calls of the describe methods matches, there is nothing to edit.

Tell the user that each observer is now measured on its own: its samples of `microbus_callback_duration_seconds` are
named after its metric, rather than `OnObserveMetrics` for all of them, and a failed observer is logged with the name
of its metric. Tell the user too that a hand-written `SetOnObserveMetrics` replaced the handler of the generated code,
so the `OnObserve<Name>` callbacks of the metrics declared with `Observable: true` never ran, and they run now.

### 27. Pass the Reply to `pub.NewErrorResponse` (Grep-Guided)

`pub.NewErrorResponse` now takes the `*http.Response` of the reply an error was decoded from as its first argument,
before the error, as `Get` returns them, so that the error keeps the responder's frame. Find the calls:

```bash
grep -rn --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'NewErrorResponse' .
```

Add `nil` as the first argument of each call, as in `pub.NewErrorResponse(nil, err)`, or the `*http.Response` when the
error was decoded from one. Where the function is passed as a value of type `func(error) *pub.Response`, wrap it, as in
`func(err error) *pub.Response { return pub.NewErrorResponse(nil, err) }`. If nothing matches, there is nothing to
edit.

Tell the user about three changes in what a request returns, which need no edit:

- **An error that a responder returned carries the responder's frame**, so `frame.Of(res).FromHost()` and `FromID()`
  name it, and the `HTTPResponse` of a generated client's multicast response is set for an error too. A test that
  picks one responder's responses with `frame.Of(e.HTTPResponse).FromHost()` used to skip that responder's errors, and
  now checks them, which can bring a hidden failure to light.
- **The outputs of an error response are zero.** A generated client's multicast response that held an error returned
  the outputs of the previous response of the same multicast from `Get`.
- **A unicast request returns the reply with its error.** `Request`, and the generated client methods of web handlers
  that return its `*http.Response`, such as `httpegressapi.Client.Do`, return the reply of an error that a responder
  returned, not nil. Code that checks the error first, as is usual, is unaffected; code that checks the response
  before the error now finds the error's reply there.

### 28. Pass the Typed Values of the Ingress and Bearer Token Configs (Grep-Guided)

The HTTP ingress's `Ports`, `AllowedInternalPorts`, `AllowedCredentialedOrigins`, `AllowedUncredentialedOrigins`,
`AllowedOrigins` and `PortMappings`, and the bearer token's `PrivateKey` and `AltPrivateKey`, now carry named string
types of their api packages, such as `httpingressapi.PortsStr` and `bearertokenapi.PrivateKeyStr`, whose `Validate`
method checks a value before it is committed. Their getters return the type and their setters take it. The ingress's
`AllowedOrigins` and `PortMappings` also lost their callbacks, `OnChangedAllowedOrigins` and `OnChangedPortMappings`,
and the mocks of them. Find code that uses them:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  -e '\.(Set)?(Ports|AllowedInternalPorts|AllowedCredentialedOrigins|AllowedUncredentialedOrigins|AllowedOrigins|PortMappings)\b' \
  -e '\.(Set)?(Alt)?PrivateKey\b' -e 'OnChanged(AllowedOrigins|PortMappings)' . \
  | grep -v '/intermediate.go:\|/mock.go:\|/mock_test.go:'
```

The search also matches unrelated names, such as a field called `Ports`; skip those. A setter given a string variable
converts it to the type, as in `ingress.SetPorts(httpingressapi.PortsStr(port))` or
`tokens.SetPrivateKey(bearertokenapi.PrivateKeyStr(key))`; only an untyped string constant, such as `"8080"`, needs
no conversion. Code that uses a getter's value as a string reads it with `.String()`, as in `svc.Ports().String()`.
A getter or setter passed as a function value of a fixed type, such as `func(string) error`, is wrapped, as in
`func(v string) error { return ingress.SetPorts(httpingressapi.PortsStr(v)) }`. Remove the calls of the two
callbacks and their mocks. `go vet` reports what the search misses. If nothing matches, there is nothing to edit.

Tell the user that the values deployed are read as before, and that an invalid value of these configs, which already
refused startup, is now also rejected by a refresh, which keeps the current values, rather than committed and then
refused by a callback. A config of the project's own whose value is a named string type of its api package, as in
`type X string`, is now read and written as plain text rather than as JSON, so a value deployed as a quoted JSON
string would keep its quotes; this is unlikely, since such a config would have needed its value quoted. Tell the user
too that some values that used to be accepted are now refused, which refuses startup: an entry of either origin list
that is not an http or https origin, such as `app.example` or `https://*.example.com`, which matched no browser's
origin and so granted nothing; `null` in `AllowedCredentialedOrigins`; a `Ports` marker other than `tls`, such as
`443 tsl`, which served the port in plain HTTP; and a port in `Ports` that is listed twice or not written as a plain
number, such as `08443`.

### 29. Tell the User How Microservices Read Config Files

Nothing needs editing. A microservice now reads the `config.yaml` and `config.local.yaml` files of its working
directory and its ancestors with the same code as the configurator, `cfg.ConfigStore`, so a file means the same to
both. Tell the user what changes for a value that a microservice reads from such a file, as in local development:

- **A list or a mapping value** is read as JSON text, as the configurator serves it. It used to make the microservice
  skip the whole file.
- **A null**, written as nothing, `~` or `null`, lets a value set for a broader domain, or the config's default,
  apply. It used to set the config to the empty string. An empty string, written as `""`, still sets the empty value.
- **A domain key** is matched regardless of its case and surrounding spaces, as the configurator matches it. A file
  that writes one domain two ways, such as `example.com` and `EXAMPLE.COM`, or one property name two ways within a
  domain, is now an error.
- **A file that cannot be read, does not parse, or holds a second YAML document that is not empty** fails the startup of
  a microservice that defines configs, and of the configurator, naming the file. Both used to log it and go on without
  it, and a second YAML document was ignored. A microservice that defines no configs no longer reads config files. In
  LAB and PROD, the error names the file without the reason, which can quote a secret: parse the file locally to find
  it.
- **A string that begins with `!` must be in quotes**, such as a password. YAML reads `Password: !abc` as a tag on an
  empty value, which used to lose the value silently, and now fails the startup. So does a word that begins with `&`.
- **An edit of a file** takes effect when the configurator, or the microservice that reads the file itself, restarts. A
  microservice used to read its files again at every refresh. After removing a property from a file that both read,
  restart both, or the microservice keeps the removed value.

### 30. Tell the User About Empty Config Values and Optional Rules

Nothing needs editing. Tell the user:

- **`Name: ""` sets an empty value.** In a config file that the configurator serves, `Name: ""` or `Name: ''` used to
  remove the entry, so that a value set for a broader domain, or the config's default, applied. It now sets the
  config to the empty string, which a validation rule that rejects the empty value refuses: the microservice fails to
  start, or keeps its current values on a refresh. Write `Name:`, `Name: ~` or `Name: null` to remove an entry. Check
  the project's config files, and the production `config.yaml`, which lives outside the repository.
- **A validation rule may be prefixed with `optional`**, as in `optional url`, to admit the empty value beside the
  values the rule admits; the empty value then skips the config's custom validation too. A config whose rule rejects
  the empty value, such as `url`, `int` or `json`, is required, and fails to start without a value. The getter of an
  `int`, `float`, `dur` or `bool` config reads the empty value as zero, and that of a structured config as `{}`.

### 31. Fix the Smaller API Changes (Grep-Guided)

Find the uses of what changed:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.(Values443|Refresh443|Sync443)\(|Accept-Encoding|MethodConnect|"(CONNECT|connect)"' . \
  | grep -v '_test.go:\|/client.go:'
grep -rlE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '^package main$' . \
  | xargs -r grep -HnE '\.Set[A-Z][A-Za-z0-9]*\(|SetConfig\('
grep -rnE --include='*.go' --include='*.yaml' --exclude-dir=vendor --exclude-dir=.claude \
  'Hostname *= *"ext-|"(https?:)?//ext-|ForHost\("ext-|^ext-[^ ]*:' .
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude \
  '\.Set(Plane|Deployment|Locality|Version)\(|OTelName: *"microbus_|Describe(Counter|Gauge|Histogram)\("microbus_' . \
  | grep -v '/intermediate.go:\|/mock.go:\|/mock_test.go:'
```

- **`Values443`, `Refresh443` and `Sync443`**, client methods of `configurator.core`, are removed. Call `Values`,
  `Refresh` or `SyncRepo` instead.
- **`SetPlane`, `SetDeployment`, `SetLocality` and `SetVersion`** return an error in `OnStartup`, where they used to be
  accepted although the microservice had already connected. Call them before the microservice starts, such as in an
  `Init` callback.
- **A metric of the project under a name of the framework's**, such as `microbus_callback_duration_seconds`, fails the
  startup of its microservice with "already defined", where it replaced the framework's. Rename it.
- **An `HTTPStatusCode` below 200** fails the request, where it reached the caller as a `200`. Return a status that a
  response can have.
- **The `CONNECT` method** is not accepted by microservices: a subscription to it fails to register, and a request with
  it is answered with a `501`, also by the HTTP ingress and on an `ANY` route. Ask the user what the endpoint is for,
  and give it another method, such as `POST`, in its declaration and in its callers. A `CONNECT` that does not go over
  the bus is unrelated.
- **Overlapping routes** of one microservice, where a request matches two of its subscriptions, fail its startup with
  "route of subscription ... overlaps with that of ...". Look for them in the routes of each `definition.go` and in
  direct calls of `Subscribe`: a path argument matches any value, so `/orders/{id}` overlaps with `/orders/search` for
  the same method or `ANY`, and `:0/{path...}` overlaps with the built-in endpoints on `:888`. Such a request used to
  run one of the handlers at random, or both when they are in different queues or in none. Ask the user how to tell the
  two apart, then change the path of one and its callers, handle both in one endpoint, or replace `:0` by the port that
  the endpoint is called on.
- **A route that repeats the name of a path argument**, such as `/compare/{name}/with/{name}`, fails the startup of its
  microservice with "path argument ... is repeated", and `genservice` refuses it. A client filled only the first of the
  two, so the route did not work. Look for it in the routes of each `definition.go` and in direct calls of `Subscribe`.
  Give each path argument its own name, and the function an argument for each.
- **A path argument without a name**, `{}` or `{...}`, is refused in the same two places, with "must have a name". Such
  an argument was named `path1`, `path2` and so on, by its position among the path arguments of the route. Give it a
  name in the route, and use that name in place of `path1` in the In struct, in `r.PathValue("path1")` and in the
  callers.
- **A query or a fragment in a route**, such as `/search?q=x` or `/page#top`, is refused in the same two places. It was
  dropped, and the endpoint took every request to the path. Remove it from the route.
- **A hostname whose first segment begins with `ext-`** is reserved, as `id-` and `loc-` were, for segments that carry
  data past routing. A microservice whose hostname starts with `ext-`, such as `ext-stripe.api`, fails to start, and
  a request to such a host is routed to the host after it. Ask the user for a new hostname, and change the `Hostname`
  const and every reference to the old one, including config files, where configs are keyed by hostname.
- **`Accept-Encoding` on a request sent through the HTTP egress.** The egress used to replace the header and decode
  the response. It now asks for and decodes a compressed response only when the request sets neither
  `Accept-Encoding` nor `Range`, and otherwise returns the response as the server sent it. A request that sets
  `Accept-Encoding: gzip` and reads the body as plain text now gets gzip: remove the header, and let the egress decode.
  Keep it where the code decodes the body itself. A match on a request that does not go through the egress, or on a
  response, is unrelated.
- **A config set in code before startup**, such as a `Set<Config>` setter or `SetConfig` in an `Init` callback in
  `main.go`, now fails the startup outside TESTING. It used to be accepted and then replaced by the value from the
  configurator, so it never took effect. Move the value to `config.yaml`, under the microservice's hostname, creating
  the file at the root of the project if there is none, and remove the call. A setter in a test is unaffected.

Phase 1's `go vet` reports two more, which the search does not look for:

- **`cfg.Config` has no `Set` field.** Remove the code that read it.
- **A `sub.Subscription` copied by value** is reported by `copylocks`, since the type now holds atomic counters. Keep a
  pointer to it instead.

### 32. Make a Microservice of an Api Package That Has None (Grep-Guided)

`genservice` runs only on a microservice's directory, which holds the `service.go` of a microservice beside its api
package, and no longer generates the `client.go` of an api package on its own. Find the api packages without a
microservice beside them:

```bash
find . \( -path ./vendor -o -path ./.claude \) -prune -o -name definition.go -path '*api/definition.go' -print \
  | while read -r def; do
      svcdir=$(dirname "$(dirname "$def")")
      [ -e "$svcdir/service.go" ] || echo "$def"
    done
```

If nothing prints, there is nothing to do. Phase 1's generation would otherwise write a microservice's generated files
beside each one, which fail `go vet` without a `service.go`, or stop with an error. Make each a microservice that does
nothing, as `control.core` is for the connector's `:888` endpoints: create its `service.go` and its
`resources/embed.go`, which the generated code imports, following the `add-microservice` skill, keeping the api
package's `definition.go`. Skip the rest of that skill, such as its `CLAUDE.md`. `genservice` then scaffolds a handler
for each feature, which returns zero values. Tell the user that the microservice is for its client, its mock and its
manifest, and is not added to `main.go`, since a deployed instance would answer the calls meant for what implements the
API.

### 33. Drop the Workflow Runner of the Executors in Tests (Grep-Guided)

The generated `Executor` runs a workflow without a runner: it calls the foreman itself. `WithWorkflowRunner` and the
`WorkflowRunner` interface are removed from the generated clients. Find their uses:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'WithWorkflowRunner\(|\bWorkflowRunner\b' . \
  | grep -v '/client.go:'
```

If nothing prints, there is nothing to do. At each match:

- **`NewExecutor(tester).WithWorkflowRunner(foremanClient)`** becomes `NewExecutor(tester)`. Delete the foreman client
  and the `foremanapi` import if nothing else in the test uses them. Keep `foreman.NewService()` in the test's app.
- **A runner with options**, such as `WithWorkflowRunner(foremanClient.WithOptions(pub.Actor(claims)))`: set the options
  on the executor, `exec.WithOptions(pub.Actor(claims))`. The options of an executor were ignored when it ran a
  workflow, and now apply, so remove any that a test set there to no effect.
- **A `WorkflowRunner` of the project's own**, such as a fake: mock the foreman with `foreman.NewMock()` and its
  `MockRun`, or the workflow with the `Mock<Workflow>` method of its microservice's mock.

### 34. Keep Callers' Credentials From Remote APIs (Grep-Guided)

The `import-openapi-microservice` skill generated a `makeWebRequest` that copied every header of the incoming request to
the request for the remote API. The remote API got the cookies of the application's users, and their access token. The
egress now removes the access token, but it cannot tell a cookie that was meant for the remote API from one that was
not. Find the copies, and code of the project's own that does the same:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'Header *= *[A-Za-z0-9_.]+\.Header(\.Clone\(\))?$' .
```

Ignore a match that does not copy the headers of an incoming request to one that is sent outside the application. If
nothing else prints, there is nothing to do. At each other match, replace the line with a loop that copies only the
headers that the remote API needs, and declare the list beside the function:

```go
// forwardedHeaders are the headers of a web call that makeWebRequest passes to the remote API. They must not
// include headers that carry the caller's credentials to this application, such as Cookie or Authorization.
var forwardedHeaders = []string{
	"Accept", "Accept-Language", "Content-Disposition", "Content-Encoding", "Content-Language", "Content-Type",
	"If-Match", "If-Modified-Since", "If-None-Match", "If-Range", "If-Unmodified-Since", "Range",
}
```

```go
	for _, h := range forwardedHeaders {
		for _, v := range r.Header.Values(h) {
			req.Header.Add(h, v)
		}
	}
```

Add to the list the header parameters of the web endpoints in the microservice's `openapispecs.json`. If a caller sets
another header on purpose for the remote API, ask the user whether to add it. Tell the user which remote APIs received
the cookies and tokens of the application's users, so that they can decide whether to end those sessions.

### 35. Write Whole Values to Reduced State Fields (Grep-Guided)

A task's write to a state field now replaces the field, whatever reducer the graph sets for it. A reducer combines only
the values that parallel branches hand their fan-in, and the additional state of `Continue`. Until now, a write to a
field with a reducer was folded into the field at every step, so a task outside a fan-out wrote only what it added. That
code still compiles, and now drops what the field held. Find the fields that have a reducer, and the uses of
`Overwrite`, which is removed:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.SetReducer\(|\.Overwrite\(' .
```

If nothing prints, there is nothing to do. For each field, find every task of the graph that writes it: an output of
that JSON name, with or without the `Out` suffix on its Go name, or a `flow.Set` or a typed setter such as
`flow.SetInt`. Decide by where the task stands in the graph:

- **Outside a fan-out, or past its fan-in**, write the whole value. Read the field, as an input of the task or with
  `flow.Get`, add to it, and write it back:

  ```go
  // Before: the reducer appended the reply
  return []llmapi.Item{reply}, nil
  // After
  return append(items, reply), nil
  ```

  On a path that changes nothing, such as the `yield` path of `flow.Interrupt`, `flow.Subgraph` or `flow.Retry`, return
  the input unchanged. A nil used to add nothing, and now deletes the field.
- **In a branch of a fan-out**, keep writing only the branch's own value. If the branch has several steps that write the
  field, only the last value reaches the fan-in: have each step after the first read the field, add to it and write it
  back.
- **A node used in both positions** needs a task for each, or a check of which one it is in.

Then, at each `Overwrite`, replace `flow.Overwrite(name, value)` with `flow.Set(name, value)`. A `Del` of a field with a
reducer inside a branch no longer fails the step: it withdraws the branch's value.

A read-modify-write made before `flow.Interrupt` or `flow.Subgraph` in the same task is made twice, since the task runs
from the top again. Move it after the call returns with `yield` false.

A field whose reducer served only tasks outside a fan-out needs no reducer any more, unless the flow is continued with
`Continue`, which still adds to it. Remove the `SetReducer` of such a field only if nothing calls `Continue` for the
workflow.

`workflow.StatusCreated` is removed, since no flow or step is in that status. Drop it from a `switch` or a comparison.

The compiler reports only `Overwrite` and `StatusCreated`. List for the user each workflow that has a reducer, and what
you changed in it, and ask for a test of it that checks the whole value of the field, not only its last element.

### 36. Pass a Context to `Migrate` (Grep-Guided)

The `Migrate` method of a `*sequel.DB` takes a context as its first argument. Find each call:

```bash
grep -rnE --include='*.go' --exclude-dir=vendor --exclude-dir=.claude '\.Migrate\(' .
```

In `OnStartup`, pass its `ctx`: `svc.db.Migrate(ctx, "myservice", migrations)`. The migration then stops when the
startup is cancelled or runs out of time, as step 3 tells the user. In a test, pass `t.Context()`.

### 37. Move the Foreman to a Group of Its Own

The foreman goes in a group of its own in `main/main.go`, after the microservices of the solution and before the
ingresses. The application starts its groups in order and shuts them down in reverse, so the foreman then starts once
the microservices that host its tasks are up, and stops before them, so that the tasks in flight finish while their
hosts are still up. Find where the project adds it:

```bash
grep -rn --include='*.go' --exclude-dir=vendor --exclude-dir=.claude 'foreman.NewService()' main/
```

Remove `foreman.NewService()` from the group it is in, and add it alone, in a group just before the one of the HTTP
ingress, or the SMTP ingress if there is no HTTP ingress:

```go
app.Add(
	// The foreman starts once the microservices that host tasks are up, and stops before them
	foreman.NewService(),
)
```

Leave a project that does not add the foreman as it is. A microservice that calls the foreman in its `OnStartup` no
longer finds it up: find such calls, `foremanapi.NewClient` in an `OnStartup`, and tell the user, since the call fails
with an ack timeout until the foreman starts. In production, tell the user to consider running the foreman in a process
of its own, with a shutdown budget (`MICROBUS_SHUTDOWN_TIME_BUDGET`) and a termination grace period long enough for its
longest task, so that a deployment of the other microservices does not restart it.
