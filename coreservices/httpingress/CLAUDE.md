# http.ingress.core

## Agent Instructions

This microservice uses authentication APIs. See `.claude/rules/auth.txt` for the conventions.

This microservice does not maintain a `PROMPTS.md`. Skip the prompts step when running housekeeping.

## Design Rationale

### Token exchange copies verified bearer claims verbatim

`exchangeToken` verifies the external bearer token's signature, pins its issuer to `bearer.token.core` (an external
identity provider must wrap through that service; it cannot drop a token straight through the ingress), and then
calls `access.token.core`'s `Mint` with the verified claims passed through unchanged. The exchange transfers claims,
it does not vet them, and it deliberately cannot: an access token is enriched relative to the bearer (via the access
service's claims transformers), so its claims are not a subset of the bearer's. What each token may carry is
application policy - the authenticator's mint call and the registered transformers - not something the ingress or the
framework enforces. The exchange is therefore not a safer mint than a direct `:666` call.

### `resolveInternalURL` lowercases but does not validate

The hostname segment of an external URL is lowercased before publishing because Microbus identities are canonical lowercase, but external URLs may arrive with uppercase characters (browsers don't always preserve case in path segments). Without normalization, requests for `/MyService/path` would fail to route despite a perfectly valid `myservice` subscription on the bus.

The hostname is not otherwise validated here. A malformed or unknown hostname surfaces as a no-responder ack-timeout (404) from `Publish`, which is the same shape as any other unresolved internal target. Validating up front would shift the error to a different layer for marginal benefit - the ingress is gated by network position, not by hostname legality.

### TLS certificates come from `httpx.CertStore`

Cert loading, SNI matching, resolution order, and the periodic reload all live in `httpx.CertStore`; the rationale is documented in `httpx/CLAUDE.md`. This microservice constructs the store with `httpx.NewCertStore("", svc)` and uses the package's filename convention directly: `{token}-cert.pem` / `{token}-key.pem` for paired files, `{port}-cert.pem` (numeric token) as a per-port default, and bare `cert.pem` / `key.pem` as the server-wide default. The token is the substring after the last `-` in the prefix portion, so legacy `httpingress-{port}-cert.pem` files are still picked up - their token resolves to the port number and they continue to work without renaming.

The bare-port TLS auto-detection in `parsePorts` checks for both the new `{port}-cert.pem` / `-key.pem` form and the legacy `httpingress-{port}-cert.pem` / `-key.pem` form via an `os.Stat`, so existing single-cert-on-443 deployments need no file or config change to keep terminating TLS on 443.

### Two port states, with redirect derived rather than declared

A port is either TLS or plaintext. There is no third "serve plaintext vs redirect" state because redirect is a function of the configuration, not a property of a port: `:80` redirects to `:443` only when `:443` is open and TLS. Modeling redirect as derived avoids a latent trap in the alternative "a plaintext port redirects when any TLS port exists" rule, which would 301 a development `:8080` to HTTPS in a prod-like config. The upstream-TLS-termination topology (something in front terminates TLS and forwards plaintext) remains expressible: a bare `443` with no marker and no cert stays plaintext and does not redirect.

### `Ports` keeps its name and bare-port legacy semantics

The config name and the meaning of a bare port number are unchanged, and old values parse byte-identically. This is deliberate: the config lives in the production deployment (possibly via env or operator overrides outside the repo), while any migration tooling runs on a developer's checkout. A rename or a silent semantic change to an existing config would therefore be an unmigrate-able silent failure. The `tls` marker is purely additive opt-in; a bare port still enables TLS only when its legacy `httpingress-{port}-cert.pem` and `-key.pem` files are present.

### Live changes to the listeners move toward the config, port by port

`Ports`, `ReadTimeout`, `WriteTimeout` and `ReadHeaderTimeout` can change while the ingress runs. A valid config is
the target even when the ingress cannot fully act on it. The ingress never falls back to an earlier config that
worked: that would leave the running ingress disagreeing with the configuration, with only a log line to show it, and
the next restart would apply the config anyway, at a time nobody connects with the change. A valid config that breaks
things should break them now.

`applyHTTPServers` compares each port's desired spec (TLS and the three timeouts) with the server running on it. An
unchanged server keeps running. A removed or changed one is retired, and a missing one is started. A port that cannot
be bound does not stop the others, and the error names every port that failed. `net/http` reads its timeouts from
plain struct fields on each connection, so a timeout change cannot be applied to a running server and replaces every
server. The gap on a port is the time between closing the old listener and binding the new one.

A retired server closes its listener at once, so the port can be rebound, and then shuts down gracefully within its
`WriteTimeout`, which already bounds every request it serves. Requests in flight on it complete, and `OnShutdown`
closes it outright if it is still draining. Stopping the servers likewise closes each listener as well as its server.
`http.Server.Close` closes only the listeners `Serve` has registered, and `Serve` runs on a goroutine of its own, so a
server stopped right after it started would otherwise keep its port bound until that goroutine ran, and an immediate
restart would fail to bind it (`TestHTTPIngress_StopReleasesPorts`).

The connector commits a new value before it invokes the change callback, and does not invoke the callback again for a
value it already holds, so a port that fails because it is still in use would otherwise stay down after it frees up.
`retryHTTPServers` applies the configs again in the background, every second and backing off to every 30 seconds,
until every port listens or the microservice shuts down. Each attempt reads the current configs, so a newer change
replaces the target. Startup still fails when a port cannot be bound (`TestHTTPIngress_PortInUse`): there are no
working listeners to protect yet, and the platform's restart is the retry.

`SecureRedirect` reads whether `:443` is actually listening with TLS, not whether the config asks for it, so `:80`
does not redirect to a `:443` that failed to bind.

### `Ports` is validated by a rule that mirrors the parser

The `Ports` config has a `str` validation rule that accepts exactly the values `parsePorts` accepts, so a value that
passes validation never fails in the change callback. `TestHttpingress_PortsValidation` compares the two on edge
cases and on random strings, so a change to either one must be made in both. A value that fails validation is
handled by the connector's uniform rule: a refresh logs a warning and applies the default, and startup does the same
rather than refusing to start. A port listed more than once is a single listener, with TLS if any of its entries asks
for it, because a duplicate is redundant rather than contradictory.

The rule is a regular expression rather than a structured config value (`[]PortSpec`) because of the compatibility
commitment above: every deployed value is a plain list, and a JSON value would invalidate all of them. The parser
splits fields on the same ASCII whitespace as `\s` and compares the marker with `strings.EqualFold`, which folds case
the way the rule's `(?i)` does, so the two agree on every input rather than only on typical ones.

### Internal-port firewall is default-deny with a tunable allowlist

The ingress is a generic forwarder whose source-derived NATS ACL collapses to a wildcard `safe.*` grant by construction, so the ACL layer cannot constrain which internal ports it reaches. That makes the ingress's own port filter the load-bearing structural control for the framework's claim-less ACL-only admin endpoints. The implementation is the `AllowedInternalPorts` config plus a hard floor for `:666` and `:888`:

- Hard floor: `:666` (trust-root) and `:888` (management) are blocked in every deployment mode, regardless of config. They cannot be allowlisted; operators cannot opt them in. The framework places its claim-less admin endpoints there precisely so this single structural control protects them.
- Implicit allow: `:443` is always reachable. It is the actor-facing surface and the framework's default endpoint port.
- Operator allowlist: `AllowedInternalPorts` is a comma-separated list of ports or ranges (`N` or `N-M`) added to the allow set. Every entry must satisfy `1024 <= port <= 65535`; anything outside that window causes the microservice to refuse to start, rather than fail closed silently or expose a port the operator didn't actually intend. The `<1024` floor on config values is the same axis as the framework's port-as-trust-tier convention - the low-port range is reserved for the framework's internal-only and trust-root tiers and is not operator-tunable.
- LOCAL deployment: `AllowedInternalPorts` is ignored entirely. Every port except the hard floor is reachable, for dev ergonomics. Production-grade safety only applies in non-LOCAL modes; demanding an explicit allowlist for every local-dev port would be a constant papercut and would not improve security on a developer's laptop.
- A request for a disallowed internal port returns 404, with no rewrite. The previous `PortMappings` model silently coerced disallowed ports to `:443`, which was a footgun (a request for `:888` could quietly become a different endpoint at `:443`). Reject-don't-rewrite is more honest, and the per-endpoint `requiredClaims` enforced at the connector is the second, authoritative layer of defense regardless.

### `PortMappings` is removed; setting it refuses startup

The previous `x:y->z` port-rewrite mechanism is gone. The `PortMappings` config name is still defined, but `OnChangedPortMappings` returns an error if it has any non-empty value, which makes the ingress refuse to start. Failing closed is deliberately stricter than "warn and ignore": a prod operator who set `PortMappings` to enforce a posture should see their configuration take effect or see a hard failure that points them at `AllowedInternalPorts`, never silent erosion of the posture they thought they were running.

### CORS splits origins by credential trust

CORS origins are configured in two lists rather than one: `AllowedCredentialedOrigins` (reflected origin +
`Access-Control-Allow-Credentials: true`) and `AllowedUncredentialedOrigins` (origins, or `*`, that may read
responses but never with credentials). The split exists to make the classic CORS vulnerability - reflecting an
arbitrary caller's origin while granting credentials - *inexpressible*: the credentialed list rejects `*` at config
time, and the wildcard lives only in the uncredentialed list, where the browser itself blocks credentials against a
literal `Access-Control-Allow-Origin: *`. Naming an origin in the credentialed list is an explicit trust statement,
greppable in config as the credentialed attack surface. The credentialed list is checked first, so
`AllowedCredentialedOrigins: https://app.example` plus `AllowedUncredentialedOrigins: *` gives the app credentialed
access and everyone else public uncredentialed access. The predecessor config `AllowedOrigins` conflated the two
postures (any allowed origin was reflected with credentials); like `PortMappings`, setting it now refuses startup
rather than silently ignoring an operator's intended posture.

Origins are compared as a browser writes them in the `Origin` header: the scheme and host in lowercase, with the
scheme's default port omitted (`browserOrigin`). Configured origins are stored in that form, so
`https://app.example:443` in the config matches the `https://app.example` a browser sends. This form differs from the
framework's canonical URL, which always spells out the port, because on the bus the port selects the subject and the
trust tier, while an origin is the browser's string, which CORS must reflect exactly as the browser sent it.

Within the `Cors` middleware, header emission follows the credential mode. Uncredentialed responses use the true
wildcards (`Allow-Methods: *`, `Allow-Headers: *, Authorization` - the `Authorization` header is carved out of the
wildcard by the Fetch spec and must be named, `Expose-Headers: *`). Credentialed responses cannot use wildcards
(a `*` is matched literally in credentialed mode), so the preflight's own `Access-Control-Request-Method` and
`Access-Control-Request-Headers` are reflected instead - safe because the origin gate has already passed and the
connector enforces methods and `requiredClaims` downstream. Every reflected (non-`*`) origin adds `Vary: Origin` so
a shared cache never serves one origin's ACAO to another. When both lists are empty, ACAO is pinned to the request's
own `scheme://host`, permitting only same-origin reads.

### `ServeHTTP` recovers panics and forces traces on server errors

`ServeHTTP` is the only place that recovers a panic. A panic in the middleware chain unwinds past `ErrorPrinter`
and the `Logger` middleware, so `ServeHTTP` logs it and writes the `500` itself, through an `ErrorPrinter` made for
the purpose, so the client gets the same JSON and the same redaction as for any other error, rather than an empty
`200`. It writes only when its own call panicked: an error that the chain returns has already been answered.

The trace is forced on a panic and on any 5xx, which covers the server errors the ingress answers itself, such as a
failed token exchange. It is not forced on a 4xx: the ingress's requests come from outside, and a client could
otherwise set off a broadcast to every microservice at will, for instance with ack timeouts to hostnames that do not
exist. A microservice that fails downstream forces its own trace, which brings in the ingress's spans. The `error`
attribute of the request metrics stays `OK` for an error that `ErrorPrinter` answered, as the connector's does for a
status a handler wrote, so a downstream failure is counted once, by the microservice that failed, and `ERROR` marks a
failure of the ingress itself.

### Bearer keys come from the key store

`exchangeToken` resolves an external bearer token's `kid` to a public key through `bearerKeys`, an
`internal/keystore` store, which caches the bearer token service's keys until their max age and fetches them one at a
time, at most once a second; the store's `CLAUDE.md` explains its rules. The ingress is the internet-facing verifier,
so the one-a-second limit is what keeps tokens with made-up kids from turning into a bus call each.

A `bearer.token.core` response is the complete key set of the replica that answers, so the fetcher reports it as
complete and the store drops a key the moment a fetch omits it. Bearer keys are rotated by hand: the operator sets
`AltPrivateKey` to the outgoing key and `PrivateKey` to the incoming one, then drops the outgoing key. Bearer tokens
live 720 hours by default and keep presenting the dropped key's `kid`, so no new `kid` ever prompts a fetch, and it is
the store's refresh before each key's max age that evicts the dropped key
(`TestHTTPIngress_BearerKeyRotationEvictsStaleKey`).

The lookup's outcome decides the exchange (`TestHTTPIngress_ExchangeTokenOutcomes`). An unknown or withdrawn key, and
a 404 from the fetch, which means no bearer token service is running, leave the request anonymous, as an invalid
signature does, so endpoints that require claims reject it and public ones serve it. Any other failure is returned
with its status, including a 408 when the request's deadline passes while it waits for the keys; reporting it as
anonymous would hide an outage behind a stream of 401s. The fetch timeout is a fixed 2s: the ingress cannot read the
connector's round-trip time, and a bearer fetch is a single round trip with no multicast behind it.

### X-Forwarded trust is positional, and the ingress is the single trust boundary

`TrustedProxyHops` (default 0) states how many reverse proxies in front of the ingress are trusted. The count
exists because `X-Forwarded-For` is an append-only chain: each proxy appends the peer address it accepted the
connection from and faithfully relays the rest, so even a fully-trusted CDN forwards whatever fabricated prefix
the client sent, with the real client IP appended after it. Trust is therefore positional - the last N entries
were authored by trusted proxies; everything to their left is client input - and a boolean cannot express "which
entry is the real client" once there is more than one tier. At 0, the edge posture, all inbound `X-Forwarded`
headers are ignored and rewritten from the actual request, so a directly-internet-facing ingress cannot be spoofed.

The `XForwarded` middleware sanitizes as well as derives: whatever the posture, it deletes every inbound
`X-Forwarded-*` header and emits exactly one canonical set downstream - `-For` truncated to the trusted subset
(client leftmost), `-Host`/`-Proto` from the end user's perspective (first value wins, since the outermost proxy
writes first; appending stacks like Apache produce comma lists), `-Prefix` combining the routing prefixes stripped
by each proxy tier into one (outermost first, so `/x` and `/y` become `/x/y`), and `-Path` always ingress-authored
as the external path after prefixes were stripped. Downstream microservices consume these via
`frame.XForwardedBaseURL` / `ExternalizeURL` with zero trust logic of their own; concentrating the trust decision
in the ingress is the point, since the connector's `Publish` allowlist propagates `X-Forwarded-*` mesh-wide.

The operator's side of the contract is not verifiable by the framework: the edge proxy must record the client-facing
host and proto (or preserve the `Host` header through the chain), and interior hops must pass them through. That
is standard reverse-proxy configuration and belongs in the deployment guide.
