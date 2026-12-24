# http.ingress.core

## Agent Instructions

This microservice uses authentication APIs. See `.claude/rules/auth.txt` for the conventions.

This microservice does not maintain a `PROMPTS.md`. Skip the prompts step when running housekeeping.

## Design Rationale

### Token exchange copies verified bearer claims verbatim

`exchangeToken` verifies the external bearer token's signature, pins its issuer to `bearer.token.core` (an external
identity provider must wrap through that service; it cannot drop a token straight through the ingress), and then
calls `access.token.core`'s `Mint` with the verified claims passed through unchanged. The exchange transfers claims,
it does not vet what they grant, and it deliberately cannot: an access token is enriched relative to the bearer (via the access
service's claims transformers), so its claims are not a subset of the bearer's. What each token may carry is
application policy - the authenticator's mint call and the registered transformers - not something the ingress or the
framework enforces. The exchange is therefore not a safer mint than a direct `:666` call.

### A refused actor is an anonymous one

A claims transformer that returns a `401` or a `403`, such as for a user who was deleted, leaves the request anonymous, as a
bearer token that is not valid does. Do not fail the request: the browser sends its cookie for every page, so the user could
open none until it expires, not even the login page. An `ErrorPageRedirect` before `Authorization` would redirect the login
page to itself without end, which it refuses to do whatever the cause. Two redirects can still send a browser back and forth
between their error pages, if each page fails with the status of the other.

A bearer token whose claims `Mint` would refuse, such as for a number of 2^53 or more, leaves the request anonymous too, for
the same reason. `bearer.token.core` issues no such token, so this is for one that a version without its check issued, which
lives for `AuthTokenTTL`. `exchangeToken` checks the claims itself (`utils.NormalizeClaims`), rather than take a `400` of
`Mint` for a refusal, since a claims transformer can fail with a `400`, which fails the request.

### The internal host is written in one form before the middleware runs

The first segment of an external path is the internal host, which a client can write in several ways:
`/MyService/path` and `/myservice:443/path` are both the `myservice` microservice, whose identity is in lowercase, and
browsers do not always preserve case in a path. `ServeHTTP` writes it in lowercase, without an empty port or `:443`
(`normalizeInternalHost`), before the checks, the span and the middleware see the path. Do not leave it to
`resolveInternalURL`, at the end of the chain: middleware that a project applies by route, such as a rate limit, would
then match only the spelling it was written for, and a client would get around it by another
(`TestHTTPIngress_InternalHostSpellings`). The hosts of `BlockedPaths` and of the prefix of `OnRoutePrefix` are written
in the same form, so an entry such as `/CSS/style.css` still matches. A port other than 443 stays in the path, since
it names another endpoint.

`resolveInternalURL` answers `404` for any host that is not a lowercase name of letters, digits, hyphens, underscores
and dots, with an optional port, as a hostname that no microservice has is. So are these:

- A host with user info, and names that cannot be published. Some fail in `Publish` with an error that has no status,
  such as `/%7D@x`, whose brace `pub.URL` decodes, or `/%EF%BF%BD/a`, which cannot be written as a `Host` over NATS. A
  client could then cause a `500` at will, and with it a forced trace, a broadcast to every microservice
  (`TestHTTPIngress_InvalidInternalHostname`). The characters are fewer than a route's absolute hostname may hold, such
  as `$` or `~`, and the ingress does not reach an endpoint on such a hostname.
- A host with a port written with leading zeros, such as `:0443`. The firewall reads the port as a number, and an endpoint
  on port `:0` takes any port, so it would be one more spelling of the host.
- A host with an escape, which the normalization leaves as it is. Do not lowercase it here: a letter such as the Kelvin
  sign becomes an ASCII one in lowercase, so the host would change after the middleware saw it.
- A host that starts with `id-`, `loc-` or `ext-`. The connector drops these segments to route a request, so they are
  more spellings of the hostname after them. They address a replica, a locality, or something inside a microservice, and
  are for calls between microservices.

### A path argument in an external URL is refused

`Publish` fills a path segment such as `{name}` from the query argument `name`, or empties it, and `pub.URL` turns `%7B`
and `%7D` back into braces, so `/svc.host/%7Bp%7D?p=secret` would reach `https://svc.host/secret` after the middleware,
`BlockedPaths`, the log and the span saw `{p}`. `resolveInternalURL` answers a `400` for a path with such a segment
(`TestHTTPIngress_EncodedBraces`). It asks `httpx.FillPathArguments`, which `Publish` uses, whether it would change the
path, so the two agree on what a path argument is. Other braces, as in `/svc.host/a%7Bb%7D`, reach the microservice as
the client wrote them.

Do not fill the path here instead: a filled value can be a path argument itself, as in `?p=%7Bq%7D&q=secret`, which
`Publish` would fill in turn.

The query reaches the microservice as the client wrote it, so that one that checks a signature over it can. `Publish`
encodes a query again only when it fills path arguments, and an external URL has none.

A `..` in a path is not cleaned, since the ingress serves through no `ServeMux`. Routing does not resolve it: each path
segment is escaped into the subject, so the request stays on the subscription its path names.

### TLS certificates come from `httpx.CertStore`

Cert loading, SNI matching, resolution order, and the periodic reload all live in `httpx.CertStore`; the rationale is
documented in `httpx/CLAUDE.md`. This microservice constructs the store with `httpx.NewCertStore("", svc)` and uses the
package's filename convention directly: `{token}-cert.pem` / `{token}-key.pem` for paired files, `{port}-cert.pem`
(numeric token) as a per-port default, and bare `cert.pem` / `key.pem` as the server-wide default. The token is the
substring after the last `-` in the prefix portion, so `httpingress-{port}-cert.pem` is a port's default as
`{port}-cert.pem` is.

A port is TLS only when `Ports` marks it `tls`; a bare port is plain HTTP, whatever certificate files are on disk. A
`tls` port that the store holds no certificate for (`CertStore.ServesPort` or `ServesNames`) does not start, as a port
that cannot be bound does not: at startup the ingress fails, and on a config change the background retry starts it once
a certificate arrives. This keeps a port from serving plain HTTP, or failing every handshake, because of a missing or
unreadable file. A certificate matched only by its SAN counts: every client that addresses the ingress by name sends
SNI, and only one that addresses it by IP address cannot be served. The ingress reads no certificate file names itself;
the naming convention belongs to the store.

A port starts with a certificate for any name, not necessarily one that `AllowedHosts` lists. `warnHostsWithoutCert`
logs a warning for each listed name that gets no certificate on a TLS port, at startup and whenever the certificates,
`AllowedHosts` or `Ports` change. Do not refuse to start instead: a name can rightly have none, such as one reached only
over plain HTTP. Nothing else tells an operator, since `logWriter` drops `net/http`'s handshake errors, which scanners
cause all the time. For the same reason it logs as info what an HTTP/2 client does wrong, so that a client cannot set
off the alerts that watch error logs. The text of `net/http` is an attribute of the log entry and not its message, which is a
label of `microbus_log_messages`: the text holds the client's address, so each connection would be a series of its own. The
check skips a wildcard, which names no single host to look up, and a port with
a default certificate, which is served to every client, whatever names it holds.

When a config change marks a port `tls` right after its certificate was added, the store may not have indexed it yet: it
polls once a minute. `updateHTTPServers` therefore refreshes the store before it takes `mux`, and so does each attempt
of the background retry, so the port starts with the new certificate at once rather than at the next poll
(`TestHTTPIngress_TLSPortAddedByConfigChange`, `TestHTTPIngress_TLSPortStartedByRetry`). `OnShutdown` cancels the
retries and the store's `Watch`, stops the servers, and only then waits for those goroutines, for as long as its context
allows, since a scan observes the cancellation only once it completes and a stalled read of a network filesystem would
otherwise keep a listener accepting connections.

### Two port states, with redirect derived rather than declared

A port is either TLS or plaintext. There is no third "serve plaintext vs redirect" state because redirect is a function
of the configuration, not a property of a port: `:80` redirects to `:443` only when `:443` is open and TLS. Modeling
redirect as derived avoids a latent trap in the alternative "a plaintext port redirects when any TLS port exists" rule,
which would redirect a development `:8080` to HTTPS in a prod-like config. The upstream-TLS-termination topology
(something in front terminates TLS and forwards plaintext) remains expressible: a bare `443` stays plaintext and does
not redirect.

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
`WriteTimeout`, which already bounds every request it serves. Requests in flight on it complete, within the drain of
the shutdown if `OnShutdown` begins while it is still draining. Stopping the servers likewise closes each listener
itself before it shuts its server down. `http.Server` closes only the listeners `Serve` has registered, and `Serve`
runs on a goroutine of its own, so a server stopped right after it started would otherwise keep its port bound until
that goroutine ran, and an immediate restart would fail to bind it (`TestHTTPIngress_StopReleasesPorts`).

The connector commits a new value before it invokes the change callback, and calls a callback that failed again only at
the next refresh, which the configurator sends within 5 minutes of a failed one, so a port that fails because it is
still in use would stay down that long after it frees up. `retryHTTPServers` applies the configs again in the
background, every second and backing off to every 30 seconds, until every port listens or the microservice shuts down;
the connector's retry is a backstop. Each attempt reads the current configs, so a newer change replaces the target.
Startup still fails when a port cannot be bound (`TestHTTPIngress_PortInUse`): there are no working listeners to protect
yet, and the platform's restart is the retry.

`SecureRedirect` reads whether `:443` is actually listening with TLS, not whether the config asks for it, so `:80`
does not redirect to a `:443` that failed to bind.

### Shutdown lets the requests in flight complete

`OnShutdown` closes every listener at once, so nothing new is accepted, and then shuts down every live server
gracefully, in parallel (`stopHTTPServers`), and cuts short the drains of the retired ones at the same deadline. A
server that still has requests in flight when the shutdown budget, less its reserve (`shutdownReserve`, 4 seconds, or
half of what remains if that is less), runs out is closed, which cuts them off
(`TestHTTPIngress_ShutdownCompletesRequestsInFlight`, `TestHTTPIngress_ShutdownCutsOffRequestsAtDeadline`). Closing the
servers outright would reset the connection of every request in flight, though nothing keeps them from completing:
during `OnShutdown` the transport is still connected and outbound calls work, and the ingress is added to the
application last, so it shuts down first, while the microservices it forwards to still run.

A retired server is already draining on its own, within its `WriteTimeout`. `stopHTTPServers` cancels that drain at
the shutdown's deadline less the reserve rather than starting a second one, so the server closes then
(`TestHTTPIngress_StopCutsRetiredDrainsShort`). A second `Shutdown` of the same server would wait for the first one's
next check for idle connections, which `net/http` makes up to half a second apart, and that wait would come out of the
reserve.

The budget is the application's, `MICROBUS_SHUTDOWN_TIME_BUDGET`, rather than a config of the ingress, since it bounds
the shutdown of every microservice in the process and an application has no configs of its own. The application
gives each group half of what remains of it, and the ingress, added last and so shut down first, gets the first half.
The groups after it have shares of their own, so the reserve is for the ingress's own shutdown after `OnShutdown`: the
last drain, of up to 2 seconds, and the teardown, of up to 2 seconds. It is capped at half of what remains, because
the ingress's share can be short, such as 4 seconds of an 8-second budget, and a fixed 4 seconds would then leave the
drain nothing, cutting off every request in flight. It covers the ingress's telemetry flush. The drain returns once the
last request completes, so it takes the budget only when a request outlasts it.

A shutdown context with no deadline, which only code that calls `Shutdown` itself passes, bounds the drain at 1
minute (`drainTimeoutNoDeadline`, `TestHTTPIngress_DrainContext`).
An unbounded drain would wait forever on a request stuck on something that ends only after `OnShutdown` returns, such
as the microservice's lifetime context. The connector's drains likewise fall back to fixed durations without a
deadline.

`http.Server.Shutdown` does the rest. It closes idle keep-alive connections at once, answers the requests in flight
with `Connection: close`, and sends HTTP/2 connections a `GOAWAY`, so their clients reconnect elsewhere. It does not
cancel the requests' contexts, so their bus calls complete. A connection that has sent no request yet, such as a
browser's preconnect, counts as idle only after 5 seconds, so a drain can take that long with no request in flight,
and a drain shorter than that closes it and logs a server closed with connections still open. `Shutdown` does not wait
for hijacked connections, so the drain of the WebSocket connections is apart from it.

### Requests read config-derived state through atomic pointers

A config's change callback runs while requests are in flight. So the state it derives for requests to read (the
origin sets, the host policy, the trusted proxies, the allowed internal ports and the blocked paths) is built whole
and stored in an `atomic.Pointer`, and a request loads it once. A request then sees the old value or the new one,
never a map being replaced under it. A callback that assigns a plain field instead is a data race, which
`go test -race` reports for the tests that change a config while reading it.

`SecureRedirect` redirects a `GET` that arrived without TLS, and whose `Host` names port 80 or no port, while `:443`
serves TLS. It reads no forwarding header, since the ingress trusts no proxy for the scheme, and it reads the port from
`Host`, not from the listener the request arrived on. A request without a `Host`, as some health checks send, names no
host to redirect to, so it is served. Behind a proxy that redirects to HTTPS itself and forwards to `:443`, requests
arrive over TLS and are left alone. Behind a proxy that decrypts, forwards plain HTTP to any listener of an ingress that
also serves TLS on `:443`, and keeps a `Host` without a port, every request is redirected and the browser loops;
Cloudflare's "Flexible" SSL mode is the well-known case. The deployment guide says to forward to `:443` (Cloudflare's
"Full (strict)" mode), or not to serve TLS on the ingress.

### Configs that need parsing are validated by their own parser

`Ports`, `AllowedInternalPorts`, `AllowedCredentialedOrigins`, `AllowedUncredentialedOrigins`, `AllowedOrigins` and
`PortMappings` carry named string types of the api package (`PortsStr` and so on), whose `Validate` method the connector
calls on every value before it commits it. A value that fails is handled by the connector's uniform rule: a refresh that
holds it is rejected whole, and startup refuses to start. The parsing is a method of the type, `PortsStr.Entries` and
`AllowedInternalPortsStr.Ports`, and `Validate` calls the same method, so the check that admits a value and the code
that applies it parse alike. The values stay plain strings: every deployed value is a plain list, and a JSON value
would invalidate all of them. Do not check such a value with a regular expression that mirrors its parser: the two
drift apart unless a test pins them together, which the method makes unnecessary.

`PortsStr.Entries` splits the list on commas, takes an optional ` tls` suffix off each entry, and reads the rest as a
port: a plain number from 1 to 65535 (not `08443`, `+8443` or `8443.0`), listed once, and not `80` with `tls`.
Anything else is refused rather than read leniently, so a typo such as `443 tsl` fails the config rather than serve
the port in plain HTTP. It checks only the syntax, since a validation runs on any replica and must not read files.

### Internal-port firewall is default-deny with a tunable allowlist

The ingress is a generic forwarder whose source-derived NATS ACL collapses to a wildcard `safe.*` grant by construction,
so the ACL layer cannot constrain which internal ports it reaches. That makes the ingress's own port filter the
load-bearing structural control for the framework's claim-less ACL-only admin endpoints. The implementation is the
`AllowedInternalPorts` config plus a hard floor for `:666` and `:888`:

- Hard floor: `:666` (trust-root) and `:888` (management) are blocked in every deployment mode, regardless of config.
  They cannot be allowlisted; operators cannot opt them in. The framework places its claim-less admin endpoints there
  precisely so this single structural control protects them.
- Implicit allow: `:443` is always reachable. It is the actor-facing surface and the framework's default endpoint port.
- Operator allowlist: `AllowedInternalPorts` is a comma-separated list of ports or ranges (`N` or `N-M`) added to the
  allow set. Every entry must satisfy `1024 <= port <= 65535`; anything outside that window causes the microservice to
  refuse to start, rather than fail closed silently or expose a port the operator didn't actually intend. The `<1024`
  floor on config values is the same axis as the framework's port-as-trust-tier convention - the low-port range is
  reserved for the framework's internal-only and trust-root tiers and is not operator-tunable.
- LOCAL deployment: the firewall does not consult `AllowedInternalPorts`, though its value is still validated, so a bad
  one refuses startup in LOCAL too. Every port except the hard floor is reachable, for dev
  ergonomics. Production-grade safety only applies in non-LOCAL modes; demanding an explicit allowlist for every
  local-dev port would be a constant papercut and would not improve security on a developer's laptop.
- A request for a disallowed internal port returns 404, with no rewrite. Rewriting it to `:443` would be a footgun: a
  request for `:888` could quietly become a different endpoint at `:443`. The per-endpoint `requiredClaims` enforced at
  the connector is the second, authoritative layer of defense regardless.

### `PortMappings` refuses any value

The `PortMappings` config, an `x:y->z` port rewrite, is defined but does nothing: the validation of its type,
`PortMappingsStr`, rejects any non-empty value, which makes the ingress refuse to start, and a refresh that sets it be
rejected. Failing closed is deliberately stricter than "warn and ignore": a prod operator who
set `PortMappings` to enforce a posture should see their configuration take effect or see a hard failure that points
them at `AllowedInternalPorts`, never silent erosion of the posture they thought they were running.

### CORS splits origins by credential trust

CORS origins are configured in two lists rather than one: `AllowedCredentialedOrigins` (reflected origin +
`Access-Control-Allow-Credentials: true`) and `AllowedUncredentialedOrigins` (origins, or `*`, that may read responses
but never with credentials). The split exists to make the classic CORS vulnerability - reflecting an arbitrary caller's
origin while granting credentials - *inexpressible*: the credentialed list rejects `*` at config time, and the wildcard
lives only in the uncredentialed list, where the browser itself blocks credentials against a literal
`Access-Control-Allow-Origin: *`. Naming an origin in the credentialed list is an explicit trust statement, greppable in
config as the credentialed attack surface. The credentialed list is checked first, so `AllowedCredentialedOrigins:
https://app.example` plus `AllowedUncredentialedOrigins: *` gives the app credentialed access and everyone else public
uncredentialed access. The `AllowedOrigins` config, which would conflate the two postures, reflecting any allowed origin
with credentials, is defined but does nothing; like `PortMappings`, its type's validation refuses any value, which
refuses startup rather than silently ignoring an operator's intended posture. The validation of
`AllowedCredentialedOrigins` refuses the wildcard origin too, and the `null` origin, which any sandboxed iframe, `data:`
page or cross-origin redirect sends, so trusting it with credentials is the same vulnerability. The validations of both
lists refuse an entry that is not a scheme and a host, with an optional port, such as `https://*.example.com`, and one
that no browser would send, such as with a hostname that is not in ASCII, or the port `0443`. These would match no
origin and so silently grant nothing. The uncredentialed list admits `*` besides. Both check entries with one function,
`checkOrigin`.

The browser keeps an uncredentialed origin from reading a response with credentials, but not from posting a plain form,
which takes no preflight, and to which the browser attaches the cookies of the ingress's site unless their `SameSite`
forbids it. The form would run as the visitor. `Cors` therefore removes the `Authorization` cookie from the request of an
origin that is allowed without credentials (`TestHTTPIngress_CookieOfUncredentialedOrigin`). The `Authorization` header
stays, since a page can send it only after a preflight, and only with a token of its own. The other cookies are the
application's concern. The callback recognizes a page's own origin before the uncredentialed ones, since `*` names it
too, and its forms must stay logged in. A page served over plain HTTP, whose origin the ingress cannot verify outside
`LOCAL`, has to be in the credentialed list for that. When both lists are empty, no origin is told apart, and `SameSite`
is what protects the cookie: whoever sets it is to use `Lax`, as the rules for authentication say, since not every browser
does so by default.

Origins are compared as a browser writes them in the `Origin` header: the scheme and host in lowercase, with the
scheme's default port omitted (`browserOrigin`). Configured origins are stored in that form, so
`https://app.example:443` in the config matches the `https://app.example` a browser sends.

Within the `Cors` middleware, header emission follows the credential mode. Uncredentialed responses use the true
wildcards (`Allow-Methods: *`, `Allow-Headers: *, Authorization` - the `Authorization` header is carved out of the
wildcard by the Fetch spec and must be named, `Expose-Headers: *`). Credentialed responses cannot use wildcards
(a `*` is matched literally in credentialed mode), so the preflight's own `Access-Control-Request-Method` and
`Access-Control-Request-Headers` are reflected instead - safe because the origin gate has already passed and the
connector enforces methods and `requiredClaims` downstream. A preflight, answered with `204` and nothing else, is an
`OPTIONS` request with both `Origin` and `Access-Control-Request-Method`; any other `OPTIONS` goes on to its
endpoint.

Every response carries `Vary: Origin`, one to a request without an `Origin` included. A page can load a file with a
plain tag, which sends no `Origin`, and then with `fetch`, which does. Without the `Vary`, the browser's own cache would
answer the second with the response to the first, which has no CORS headers, and the read would fail. The middleware
cannot tell from its callback whether the policy depends on the origin, so it does not try to leave the header out when
it does not.

The headers are set after the rest of the chain returns, in place of those of a microservice that sets its own: browsers
refuse a response with two `Access-Control-Allow-Origin` values, and an `Access-Control-Allow-Credentials` of a
microservice must not grant credentials to an origin that the config lists as uncredentialed. An origin that gets no
CORS headers from the ingress, as all do when both lists are empty, gets those of the microservice.

When both lists are empty, the callback answers with no CORS headers and refuses nothing. Browsers allow same-origin
reads, which never consult `Access-Control-Allow-Origin`, and block every cross-origin read. A fixed value would not
do: `Host` leaves out a default port, so a value such as `https://` and `Host` can equal the origin of an HTTPS page on
the same hostname that calls the ingress over plain HTTP, and grant that page a read. The callback says so by
returning an empty value without refusing, which is why it returns whether to refuse separately. When either list is
set, a page's own requests are admitted without its origin being listed, under the rules in "CORS recognizes a page's
own origin from the browser".

### `AllowedHosts` guards against DNS rebinding

In DNS rebinding, an attacker serves a page on their own domain and then points the domain's DNS record at the
ingress. The browser treats the page's requests to the ingress as same-origin and lets its script read the
responses. `GET` and `HEAD` carry no `Origin`, so CORS never sees them. HTTPS stops the attack, since the browser
rejects a certificate that does not name the attacker's domain, and so does a proxy in front that routes by `Host`.
What remains is a plain-HTTP ingress the attacker cannot reach directly, LOCAL on a developer's machine above all,
with the victim's browser as the bridge. The `Hosts` middleware closes it by checking the host of every request
against `AllowedHosts` and refusing others with `421`. It is a middleware of its own rather than part of CORS because
CORS sees only requests that carry `Origin`. It sits after `Logger`, so a refused request is logged as a warning and a
name missing from the list shows in the logs, where deployed modes redact the response. It sits before `Enter`, so
nothing after it, including middleware a project inserts there, sees an unknown name.

The host checked is the request's `Host`, which page script cannot set, so a rebound page cannot name a listed host.
`X-Forwarded-Host` is never read: the ingress trusts no proxy for the host, and the `XForwarded` middleware deletes
it before `Hosts` runs. Proxies in front are expected to preserve `Host`, as Cloudflare, AWS ALB, Google Cloud,
Traefik, Caddy, Kubernetes ingress-nginx and Envoy do by default. A proxy that rewrites it to an upstream name needs
that name listed, unless it is an IP address, and hides the browser's host from the check, so the deployment guide
asks for `Host` to be preserved.

A host that is an IP address always passes. Rebinding needs a name, a load balancer's health check sends the instance's
IP as `Host` and often cannot be told otherwise, and in LOCAL a phone on the network reaches the ingress by IP. So does
a request with no `Host`, which HTTP/1.0 allows and some health checks send, and which no browser sends. The ingress
passes no host downstream and links are relative, so no microservice builds a URL from a `Host` a client forged.

An empty `AllowedHosts` serves `localhost` and `*.localhost` in LOCAL, the plain-HTTP deployment that any page a
developer visits can target. No one can register a name under `localhost`, so those names cannot be pointed elsewhere.
TESTING serves any name, unlike the internal-port firewall, which relaxes LOCAL only, so tests that send public
hostnames keep working.

In LAB and PROD, `AllowedHosts` is required: the ingress refuses to start unless it has a usable entry (a hostname, a
wildcard, an IP address, or `*` to serve any name knowingly). The requirement covers every listener, HTTPS included,
rather than plain HTTP alone, because the ingress cannot tell the two cases that matter apart: plain HTTP from a proxy
that terminates TLS, where the browser used HTTPS and the certificate already stops rebinding, and plain HTTP straight
to a browser, the classic rebinding target. Telling them apart would take the proxy trust the ingress gave up. Refusing
plain-HTTP requests instead was considered and dropped: it would break every deployment behind a TLS-terminating proxy,
and fail per request rather than at startup. The cost is one line of config in every LAB and PROD deployment, the
hostnames it already knows.

A live change cannot fail (see below), so an empty value applied while running serves no hostname in LAB and PROD, only
IP addresses, and logs an error: the ingress fails closed, with requests refused with `421`, rather than open.

The callback that applies `AllowedHosts` never fails. The connector commits a value that passes validation before it
invokes the callback, and a callback's error only reports it and calls it again at the next refresh, so a callback
that rejected a value on a live update would leave the old policy active while the config reports the new one, and the
next restart would then refuse the value.
Instead, an entry's scheme, port and path are dropped, since only its hostname counts, and an entry that still names no
hostname is skipped with a warning while the others apply. A refresh and a restart build the same policy from the same
value, and an operator who tightens the list gets it tightened, less the bad entry. Only a value with no entries takes
the default: one whose every entry is skipped names no host. Cleanup never widens or replaces an entry, so `*.` is
skipped rather than read as `*`, an entry with user info (`user:pass@app.example`) is skipped rather than read as
`user`, and brackets count only around an IPv6 address, so `[*]` and `[app.example]` are skipped rather than read as `*`
and a name, and a `://` counts as a scheme separator only after a scheme, so `app.example/x?to=https://evil.example`
allows `app.example`.

### CORS recognizes a page's own origin from the browser

Browsers send `Origin` on same-origin requests other than `GET` and `HEAD`, and on WebSocket upgrades, so with an
origin list set, a page's own writes would be refused unless its origin were listed too. The CORS callback admits a
request whose `Origin` is the page's own (`sameOrigin`):

1. **`Sec-Fetch-Site` present: admit when it is `same-origin`.** Browsers set this Fetch Metadata header, page script
   cannot, and the value means the browser found the scheme, host and port equal across every URL of the redirect
   chain. It covers HTTPS behind any TLS-terminating proxy, since the browser compared the scheme itself. DNS
   rebinding cannot produce it: browsers send it only to potentially trustworthy URLs, which are HTTPS, where an
   attacker's name fails the certificate, and loopback names and addresses, which an attacker cannot own. A name
   rebound to `127.0.0.1` is still not trustworthy, since the check is on the name.
2. **Absent, `https` `Origin`: admit when it names the host the request addressed** (its host and port equal `Host`,
   with port 443 as the default).
3. **Absent, `http` `Origin`: admit only in LOCAL, on a plain HTTP request (`r.TLS` nil) from a loopback peer
   (`r.RemoteAddr`), to a loopback host (`localhost`, a name under `.localhost`, `127.0.0.0/8`, `::1`), with `Origin`
   equal to `http://` and `Host`.**
4. **Anything else is refused unless listed**, including a plain-HTTP page's own requests outside LOCAL or from a LAN
   address, such as a page opened from a phone.

Rules 2 and 3 matter for browsers from before 2023, and for requests that browsers send without Fetch Metadata: Chromium
sends none on WebSocket handshakes, for one, while Safari does.

An admitted same-origin request passes on with no CORS headers. A same-origin read does not need them, and sending
none means that a request of another scheme admitted by mistake (below) still cannot read the response: reflecting its
`Origin` in `Access-Control-Allow-Origin` would have granted the read. A listed origin, by contrast, gets the headers.

The destination's scheme is the part the ingress cannot see behind a TLS-terminating proxy, and a page can call the
other scheme on its own host, which is a different origin. An admitted request still runs, with whatever credentials
the browser attaches, even though its response cannot be read, and a WebSocket handshake carries cookies with no CORS
check at all. So each rule's residual risk is the writes and WebSocket upgrades of a page of the other scheme on the
same host. Rule 2 admits an `https` page calling the ingress over plain HTTP on the same hostname, which browsers allow
for plain-HTTP loopback destinations and, at their discretion, for top-level form submissions. Such a page must be
served over HTTPS for the ingress's own hostname, so in practice it is one of the app's own pages, or a server on a
developer's machine. Behind an HTTPS proxy the destination is HTTPS and the rule is exact. Refusing this case unless
the ingress terminated TLS itself was considered, and dropped: every Chromium WebSocket behind a proxy would need its
origin listed. Rule 3's risk is a page served by another process on the developer's machine, which already has local
access; requiring plain HTTP keeps an `http` page from an ingress that serves TLS on the same name.

Rules 1 and 3 rule out DNS rebinding on their own. Rule 2 does when the ingress serves HTTPS, but not over plain HTTP:
an attacker's page on its own HTTPS name can rebind that name to the ingress and post a form to it over `http://`, and
the request then carries an `https` `Origin` naming its `Host`. The `Hosts` check refuses it, since LAB and PROD require
`AllowedHosts` to name the ingress's hosts, unless it is `*`. Such a deployment is open to rebinding reads in any case,
which carry no `Origin`. The rule reads the socket peer in `r.RemoteAddr`, which the `ClientIP` middleware leaves alone.

### The middleware chain is customizable, and each job is done once

A project can insert, replace, remove or reorder the ingress's middleware through `Middleware()`. That flexibility
carries its own risk, and the ingress does not guard against it. Each job is done once, by the middleware that owns
it: a header one middleware strips is not stripped again by another, and nothing at the handoff to the bus re-checks
what a middleware is responsible for. A project that removes or replaces a middleware takes on its job. Second,
defensive copies would make each job harder to find and to change, and still would not cover every way a chain can be
edited.

WebSocket upgrades are checked by a middleware of their own, `WebSocket`: an upgrade is admitted only from the request's
own origin or from `AllowedCredentialedOrigins`. The other answers rely on the browser, and a browser enforces none of
them on a WebSocket. It applies no CORS to the handshake and sends the user's cookies whatever page opened it, so the
default of sending no CORS headers, which counts on the browser to block the cross-origin read, and an uncredentialed
origin, which counts on it to withhold credentials, would both let any page open a socket authenticated as the user
(cross-site WebSocket hijacking). The defaults stay lax for REST, where the browser does enforce them.

The check is its own middleware rather than a branch of the CORS callback, because a CORS policy fails safe for REST
and open for WebSockets. A replaced or loosened CORS middleware still leaves the browser blocking cross-origin reads,
but nothing blocks a socket except the server's check of its origin. With the check inside the CORS callback, an
application that replaced CORS to suit its REST API, say with an `*` for a public API, would have let any site open a
socket as the user without choosing to. `Cors` therefore passes upgrades through, and the `WebSocket` middleware,
which follows it in the chain, decides them. An application that needs another rule for upgrades, such as a webview
that sends an unusual `Origin`, replaces `WebSocket` by name. The edge does not repeat the check, so that the chain
stays the one place to customize it.

Same-origin for an upgrade is decided by `sameOrigin`, as for a page's own requests in CORS ("CORS recognizes a page's
own origin from the browser"): the browser's `Sec-Fetch-Site` when it sends one, otherwise an `https` origin naming the
host the request addressed, or, in `LOCAL`, an `http` origin naming a loopback host on a request from a loopback peer.
The forwarding headers are not read. Behind a TLS-terminating proxy the request reaches the ingress over plain HTTP,
but the origin is compared with `https` and the `Host` the proxy keeps, so no proxy needs to be listed for the check to
admit the page.

### `ServeHTTP` recovers panics and forces traces on server errors

`ServeHTTP` is the only place that recovers a panic. A panic in the middleware chain unwinds past `ErrorPrinter`
and the `Logger` middleware, so `ServeHTTP` logs it and writes the `500` itself, through an `ErrorPrinter` made for
the purpose, so the client gets the same JSON and the same redaction as for any other error. It writes only when its
own call panicked: a returned error has already been answered, by `ErrorPrinter`, by the endpoint's answer to an
upgrade, or by `websocket.Accept`, and a second write would add a response to it.

It also replaces a response whose status is outside 200 to 999 with a `500`, such as the `0` of a failed call that a
microservice passed on. `net/http` panics on most of those, after the point where `ServeHTTP` recovers one, so the
client would get a closed connection and the metrics would miss the request (`TestHTTPIngress_InvalidStatusCode`).
`ErrorPrinter` does the same for the status of an error.

The trace is forced on a panic and on any 5xx from the middleware chain or the WebSocket edge, which covers the server
errors the ingress answers itself, such as a failed token exchange or the edge's refusals of an upgrade. It is not
forced on a 4xx: the ingress's requests come from outside, and a client could otherwise set off a broadcast to every
microservice at will, for instance with ack timeouts to hostnames that do not exist. A microservice that fails
downstream forces its own trace, which brings in the ingress's spans. The `error` attribute of the request metrics stays
`OK` for an error that `ErrorPrinter` answered, as the connector's does for a status a handler wrote, so a downstream
failure is counted once, by the microservice that failed, and `ERROR` marks a failure of the ingress itself.

### A time budget that runs out behind the ingress is a `504`

The framework answers a time budget that ran out on the bus with a `504`, as a gateway whose upstream did not answer in
time, whether it was the ingress's own `TimeBudget` or a microservice's further in, so the ingress passes it on as it is
(`TestHTTPIngress_DownstreamTimeoutIs504`). A `408` reaches the client only as an answer about the client: a request
that it was slow to send, which `RequestBody` refuses, or a `408` that a microservice returns as its own answer. To an
external client, a `408` means that the server did not receive the complete request in time, which is the client's
doing, and RFC 9110 lets the client send the request again. As a 5xx, the `504` forces the trace, which covers the one
timeout that no microservice forces: a microservice that ignores its context and answers after the ingress has given
up.

### A missing microservice is a `404` only when the client addressed it

A request of the ingress that no microservice acks stays a `404`: nothing is at the URL that the client requested. The
ingress cannot tell a hostname that does not exist from a microservice that is down, nor from a path that a running one
does not serve. Do not answer it with a 5xx for the sake of the second: a client could then cause one, and with it a
forced trace, with any made-up URL.

A microservice missing further in arrives as a `502`, with which the connector of its caller replies
(`connector/CLAUDE.md`). `exchangeToken` gives its call to `Mint` that no handler took, marked `undelivered`, the `502`
itself, since the ingress makes that call, and the client did not choose its URL. Left a `404`, it would tell the client
that the resource does not exist, and show it the internal URL, as `ErrorPrinter` prints the message of a 4xx in every
deployment. A middleware of a project that calls a microservice does the same for its own calls
(`TestHTTPIngress_MissingMicroservice`).

### The body is read before the time budget starts

The chain reads `... -> RootPath -> RequestEncoding -> RequestBody -> Timeout -> Authorization -> Ready -> ...`.
`RequestBody` reads the whole body into memory before `Timeout` starts the time budget, so the budget is the time a
request gets once it has arrived, and a slow upload takes none of it from the microservice
(`TestHTTPIngress_RequestBody`). The upload is bounded by `ReadTimeout` instead, and a body still being read past it is
the client's `408`. `serveHTTP` forwards `r.Body` as it finds it. Reading the body and bounding the memory it takes are
`RequestBody`'s job, and a middleware after it that replaces the body bounds what it puts there; the middleware
package's `CLAUDE.md` gives the rules of the read.

`RequestEncoding` refuses a body with a `Content-Encoding` other than `identity` with a `415`, so no compressed body
reaches a microservice. Nothing in the framework decodes a request body, so a compressed body reached only a handler
that decoded it on its own, and a decoder there is bounded by nothing: a few megabytes of gzip can decode to gigabytes,
and stacked codings (`gzip, gzip`) multiply the ratio to about a million to one. A functional endpoint failed to parse
such a body anyway, with a `400` that hid the cause. Clients rarely compress a request, since they cannot know whether
the server accepts it, but some senders do by default, such as OpenTelemetry collectors exporting OTLP over HTTP and
log shippers. A project that receives them exempts their routes by replacing `RequestEncoding` with one wrapped in
`OnRoute`, and the handler that decodes takes on bounding what it decodes.

`RequestEncoding` sits before `RequestBody`, so the body is refused before it is read, and a client that sent
`Expect: 100-continue` is not told to send it. A request without a body passes whatever its `Content-Encoding`, since
there is nothing to decode. The message is fixed rather than naming the coding, as `ErrorPrinter` shows a `4xx`'s
message in every deployment and the coding is the client's text. The `415` sets `Accept-Encoding: identity`, as RFC
9110 suggests for an unsupported coding.

Do not decode the body at the ingress instead, in a middleware before `RequestBody`. A few megabytes of gzip can decode
to fill the memory shared by the requests in flight, so that every other body is refused until it is, or be forwarded to
a microservice at nearly that size. A brotli decoder allocates a window of up to 16 MB, sized by the stream's header,
before it decodes anything, so a client that sends a few bytes and stalls holds that much, uncounted, until
`ReadTimeout`. Decoding is not worth that risk for the few clients that compress.

`Authorization` comes after `Timeout`, so the access token is minted under the deadline of the request it is
forwarded with, and outlives it: `Mint` takes the token's lifetime from the budget left when it is called.

The cost is that everything from `Ready` on runs after the upload. A middleware there that refuses a request by its
claims refuses it after the body is read and `100 Continue` is sent. That protects little: the ingress refuses nothing
by claims itself, `requiredClaims` are checked downstream, after the upload whatever the order, and an anonymous client
can make the ingress read a body up to the limit by sending it to any URL, including one on a hostname that does not
exist. What protects the memory shared by the requests in flight is `RequestMemoryLimit` and `ReadTimeout`, not
claims. `mem.BodiesLimit` gives how much of it the bodies may take, and why. A middleware that must refuse before the upload goes before `RequestBody`, where the actor is not yet known.
Likewise, the internal-port firewall in `serveHTTP` runs after the upload, so a request to a blocked port has its body
read before its `404`, as one to a hostname that does not exist does.

`WriteTimeout` runs from before the upload: HTTP/1.1 starts it when the header is read, and HTTP/2 when the stream
opens. A request can be forwarded at the end of an upload that took up to `ReadTimeout`, so `WriteTimeout` should be
at least `ReadTimeout` plus the longest time budget of any route, or the microservice may do its work after the
connection is cut and the client never sees the result. The default of 5m20s covers the default `ReadTimeout` of 5m
and `TimeBudget` of 20s. Keeping the two timeouts apart also lets an HTTP/2 upload that stalls get its `408` before the
stream's write deadline resets it. The ingress does not raise `WriteTimeout` to `ReadTimeout` plus `TimeBudget` on its
own. That would read the config of `Timeout`, which a project's own `Timeout` that gives some routes a longer budget
does not follow, and a change to `TimeBudget` would replace every listener, since `net/http` reads its timeouts once
per server.

Three other designs were tried and dropped:

- **The budget covering the upload,** with the body read in `serveHTTP`. An upload that took most of the budget left a
  sliver for the microservice and failed downstream with a `504`. `serveHTTP` had to tell a budget spent during the
  read, the client's `408`, from one spent before it, a `504`, and it could not end a stalled read at the budget without
  `ServeHTTP` reading the `TimeBudget` config.
- **Pausing the clock.** `serveHTTP` pushed the deadline back by the time the read took. That moves the context's
  deadline, but not what was set from it before the read: the access token, minted with the budget then left, expired
  during a long upload and the request was refused with a `401`, and a middleware's own deadline, which a pause cannot
  tell from the budget's, was pushed back with it.
- **Reading the body after `Authorization`** (`... -> Authorization -> Ready -> RequestBody -> Timeout -> ...`), so
  that middleware at `Ready` could refuse by claims before the upload. `Authorization` then ran with no deadline, so
  `Mint` got the connector's default budget, and the token expired during an upload of more than a few seconds,
  or during the request after it.

### Request headers fit a message

The connector refuses a request whose headers do not fit the 64KB that each message sets aside for them. The ingress
limits the headers it reads to half of that, 32KB (`MaxHeaderBytes`), and Go answers a `431` past it, before the request
reaches the ingress, so that nothing is spent on it. The request line counts as a header, and so does the query in it,
which is why `Publish` must not make a query longer (`TestHTTPIngress_LongQuery`). The other half is for what is added
after the check: 4KB of slack that Go allows, the actor's token, and the headers of the bus.

### A declared length goes out only in response to `HEAD`

`ResponseRecorder.Result` keeps a `Content-Length` that a handler set without writing a body, so a microservice's
response to `HEAD` reaches the client with the length a `GET` would return. `ServeHTTP` removes it from a response
without a body to any other method, and `net/http` then sends the length of the empty body it writes, or none where
the status has no body. Sent as declared, the length would make `net/http` end the response without a body and close
the connection, and the client would get an unexpected end of the response (`TestHTTPIngress_DeclaredContentLength`).
`net/http` also leaves out the `Content-Length` of a `304`, whatever the handler set.

The length must be what the `GET` would send, which RFC 9110 requires of a response to `HEAD`, so `Compress` removes it
when it would compress the `GET`, whose compressed length only the body can tell, and the response goes out without
one.

### Spans and metrics are named from what the client cannot choose

`ServeHTTP` names the root span and labels the request metrics itself, before and after the middleware chain, so a
client must not be able to give them unbounded values (`TestHTTPIngress_RequestSpanName`):

- The `port` label, the span's `server.port` and the port in the span's name are the port of the listener the
  request arrived on, from `http.LocalAddrContextKey`, which the `Ports` config bounds. The port in `Host` is the
  client's to choose, and a client sending `Host: x:1`, `x:2`, ... would create a series per port. The listener port
  is the container's behind a port mapping, which is the port the config names.
- The `method` label is the method in uppercase, or `OTHER` for one that `httpx.IsStandardMethod` refuses, since
  `net/http` accepts any token as a method. The label is Microbus's own, not OpenTelemetry's `http.request.method`,
  whose `_OTHER` guards against a clash with methods an instrumentation is configured to know; the set here is fixed,
  so every other method, `OTHER` included, falls into the same value. A request with such a method is refused before
  its span starts (below), so the span's `http.method` is always a standard method.
- The span's name is the listener port, followed by the path only in the LOCAL and TESTING deployments. A
  span-metrics pipeline turns each span name into series, and the path is the client's to choose. Its routes are known
  only to the microservices downstream, so the ingress has no template to fold it into. The path stays in the span's
  `url.path` in every deployment. LAB is held to PROD's rule because it exports every span, where PROD exports only
  the traces it selects.
- The span's path, in `url.path` and in its name, needs no cutting or cleaning, since a request whose path is too long
  or not valid UTF-8 is refused before the span starts (below). The path is percent-decoded, so `/%FF` would put a
  byte in it that is not UTF-8, and the protobuf encoding of OTLP refuses such a string, failing the export of the
  whole batch of spans it belongs to.
- `server.address` is recorded by `Hosts`, once the host is known to be served, so the span of a refused request does
  not carry a name the client made up. It is recorded without a trailing dot, so a fully qualified `app.example.`
  groups with `app.example`, as `Hosts` and the certificate store already treat them alike.

Before the span starts, `ServeHTTP` refuses a malformed request (`admitRequest`,
`TestHTTPIngress_MalformedRequests`):

- a method other than those the connector serves (`httpx.IsStandardMethod`), such as `CONNECT`, with `501`;
- a `Host` that is not well formed, with `400`;
- a request target with a scheme and no slash after it, such as `GET x:echo.example/secret`, with `400`. `net/http`
  puts all of it in `URL.Opaque` and leaves the path empty, so `BlockedPaths`, middleware applied by route, the log and
  the span would see `/` while `resolveInternalURL` forwarded to `https://echo.example/secret`;
- a path longer than 960 bytes, with `414`, since it goes into the subject on the bus and into the span. The connector
  limits the subject to 1024 bytes, and the rest is for its other parts, such as the plane and the method. This is an
  early check, and the connector's own `414` is the exact one: a character such as a dot or an underscore takes three
  bytes in the subject. The path is measured as escaped in a URL, which is never shorter than decoded;
- a decoded path that is not valid UTF-8 or holds a control character, such as `%00` or `%0A`, with `400`.

A refused request gets no span and reaches no middleware, so it is not logged and nothing downstream sees it. It is
still counted in the request metrics, with the method label `OTHER` when its method is not standard, so malformed
traffic stays visible. Middleware can still rewrite the path after the check, and the `Logger` middleware can run in a
chain outside the ingress, so the `Logger` makes the path it logs valid UTF-8 before it cuts it to its own lengths
(`utils.TruncateString`). The query and the headers are not checked: neither is recorded in spans or logs, and handlers
decode them safely. The query does not count against the length of the path, since it is not part of the subject. A
client that percent-encodes a path in a legacy charset, such as Latin-1 `%E9`, is refused; browsers encode it in UTF-8.

A `Host` is not well formed with a port outside 1 to 65535 or one written with a sign or leading zeros, brackets around
anything but an IPv6 address, a port with no hostname, an empty label such as in `x..y` or `.x.y` (a trailing dot is
allowed), or a `%` escape that the URL parser refuses, which is any escape of an ASCII character outside an IPv6 zone.

The checks are not middleware because the chain is customizable and what they protect is read throughout it:
`SecureRedirect` and the same-origin rules of CORS read the port in `Host`, the `Logger` and the span read the path,
and an unknown method would otherwise reach the token exchange and the bus. A method in lowercase is uppercased, as
`Publish` does, so the middleware sees the method the microservice will.

`501` is what RFC 9110 gives a method that the server supports for no resource. A `405` must carry an `Allow` header
listing the methods of the target, which only the microservice downstream knows. A refused request does not force a
trace, whatever its status, since the error is the client's. In the deployed modes `ErrorPrinter` replaces the message
of any 5xx with the standard text of its status, so the client sees `501` with "not implemented".

`Host` is checked, not rewritten. Its readers need the host and port the client addressed, which differ from the
listener's behind a proxy or a port mapping: a page at `https://app.example` sends `Origin: https://app.example`,
whatever port the ingress listens on.

### Bearer keys come from the key store

`exchangeToken` resolves an external bearer token's `kid` to a public key through `bearerKeys`, an `internal/keystore`
store, which caches the keys of `bearer.token.core` until their max age and fetches them one at a time, with a pause of
a second after a fetch that did not find its key, under the rules in `internal/keystore/CLAUDE.md`. The ingress is the
internet-facing verifier, so the pause is what keeps tokens with made-up kids from turning into a bus call each.

Any replica of `bearer.token.core` answers for the keys of all. The fetcher names the key of the token at hand, and a
replica that does not hold it collects it from the others, so that a user whose token was signed by another replica is
not signed out while a new key rolls out (`TestHTTPIngress_BearerKeyOfAnotherReplica`,
`TestHTTPIngress_BearerKeyRollout`).

Bearer keys are rotated by hand, in steps that the bearer token service's notes give, and the last withdraws the
outgoing key. Bearer tokens live 720 hours by default and keep presenting the withdrawn key's `kid`, so what ends their
use is the max age of the key. The fetcher reports the keys as not ephemeral, so that the store does not trust one any
longer (`TestHTTPIngress_WithdrawnBearerKeyExpires`). A key that the response marks as compromised is refused at once,
which the first token of the new key brings about (`TestHTTPIngress_CompromisedBearerKey`).

The lookup's outcome decides the exchange (`TestHTTPIngress_ExchangeTokenOutcomes`). An unknown or withdrawn key, and
a 404 from the fetch, which means no bearer token service is running, leave the request anonymous, as an invalid
signature does, so endpoints that require claims reject it and public ones serve it. Any other failure is returned
with its status, including the 504 of a request whose deadline passes while it waits for the keys; reporting it as
anonymous would hide an outage behind a stream of 401s. The fetch timeout is a fixed 2s, since the ingress cannot read
the connector's round-trip time. It leaves time for a replica to collect the keys of the others.

### The ingress trusts no proxy, except to attribute the client IP

The forwarding headers (`X-Forwarded-*`, `Forwarded`, and the headers in which common proxies pass the client's address
or host, such as `X-Real-IP`, `CF-Connecting-IP` and `X-Original-Host`) are client input that the ingress does not use
for any decision, and does not pass downstream. The list the `XForwarded` middleware deletes covers the common proxies,
matched regardless of case and of hyphens or underscores, but no list can name every header some proxy uses, so a
microservice should read the client IP from `Microbus-Client-Ip` and nothing else. Trusting the address that connected
says that a request came through a proxy, not that the proxy wrote each header: Cloudflare, AWS ALB and Google Cloud
keep `Host` and pass a client's `X-Forwarded-Host` and `Forwarded` through, a proxy that writes no `X-Forwarded-For`
passes the client's own list through, and a proxy that strips a prefix may pass a client's `X-Forwarded-Prefix` through
on a route where it strips none. Designs that trusted them by hop count, and then by proxy address with per-header
opt-ins, each turned into a contract with every proxy, header by header, where any misconfiguration let the client
choose its own address, scheme or host. Nothing needs them: `Hosts` reads `Host`, CORS asks the browser,
`SecureRedirect` needs only TLS, links are relative (the connector's `ExternalizeURL`), the OpenAPI server URL is
relative, and links that must work outside the request, such as in emails, need an address the app configures, since
building them from the request is how password-reset poisoning happens.

The chain begins `CharsetUTF8 -> ErrorPrinter -> InternalHeaders -> ClientIP -> XForwarded -> ...`:

- `InternalHeaders` runs right after `ErrorPrinter`. It strips inbound `Microbus-` headers, so the client cannot send
  `Microbus-Client-Ip`, and runs before anything that sets one: `ClientIP`, project middleware at `Enter` setting
  baggage, and `Authorization` setting the actor. It also strips `Connection` and `Keep-Alive` both ways, since
  they are about one connection. `net/http` closes the client's connection over a response's `Connection: close`, or
  sends a `GOAWAY` on HTTP/2, and that connection carries the client's requests to every microservice, so one of them
  must not end it. HTTP/2 allows neither header in a response, and `net/http` removes only `Connection`. Nor does it
  allow `Upgrade` and `Proxy-Connection`, which are stripped from a response, such as the `Upgrade: h2,h2c` of Apache
  that a microservice passes on. Go's client overlooks them, but curl, for one, fails the response. Do not strip the
  headers that `Connection` names, which RFC 9110, section 7.6.1, asks of a proxy: the client writes that list, and with
  `Connection: X-Forwarded-For` it would have the ingress drop what a trusted proxy recorded, which leaves its IP
  unknown to `ClientIP`.
- `ClientIP` resolves the client IP, before `BlockedPaths`, `Hosts` and CORS, so requests they refuse are attributed
  too.
- `XForwarded` deletes the forwarding headers right after `ClientIP` has read `X-Forwarded-For`. Nothing after it,
  middleware or microservice, sees them. It keeps its name so that project middleware anchored to it still finds it.

The client IP is for attribution only: traces, logs, audit trails, and rate limits an app chooses to keep. Nothing in
the framework decides on it, so the one place the ingress trusts proxies is narrow, and a wrong `TrustedProxies`
mislabels the client and opens no hole. `ClientIP` takes the client to be the connection's peer, unless the peer is in
`TrustedProxies`; then it walks `X-Forwarded-For` from the right and takes the first address that is not in it, which
the trusted proxy to its right wrote. When the walk finds none (every entry trusted, an entry not an IP address, or no
header), the client is unknown rather than the proxy's address, which would group unrelated users into one bucket of an
IP rate limit. The walk relies on every listed proxy appending the address it observed, and the listed addresses must
belong to proxies only: a client inside a listed range is taken for a proxy. No proxy gets special treatment, Cloudflare
included; its operator lists Cloudflare's published ranges. Entries are separated by commas or whitespace, so a list
pasted one range per line, as Cloudflare publishes them, works. An entry that names an IPv6 zone is skipped: matching is
by address alone, and the zone would be ignored, matching the same link-local address on any interface.

`ClientIP` records the client in the `Microbus-Client-Ip` header and as the span's `client.address`, the same value in
both, and neither when the client is unknown. It leaves `r.RemoteAddr` alone, since other middleware and CORS rule 3
expect the socket peer there, and `ServeHTTP` records that peer as `network.peer.address` and `network.peer.port` when
the span starts. `client.port` is not recorded: a client's port behind a proxy is unknown, and the peer's port beside
the visitor's address would mislead. `Publish` carries `Microbus-Client-Ip` downstream, where `frame.Of(ctx).ClientIP()`
reads it. It is mutable mesh metadata, like baggage: a microservice can set it on the calls it makes. It suits
attribution where the calling path is trusted; a security-sensitive IP rate limit belongs at the ingress, or at the edge
proxy.

### WebSocket upgrades and connection identity

`WebSocketsEnabled` turns on HTTP/1.1 upgrades on the same listeners that serve REST. The edge, `serveWebSocket`, owns
the upgrade from start to end, because only the edge holds the client's connection: the middleware chain writes into a
recorder. It assigns the connection ID and runs the client's `GET` through the middleware chain like any other request,
to the endpoint the client dialed, adding a fresh random `nonce` argument. That endpoint is a functional endpoint of the
application, e.g. `Connect(ctx, nonce string, clientKey string) (nonceEcho string, labels httpingressapi.SocketLabels, err
error)`. It accepts by echoing the nonce in `nonceEcho`, assigns the initial labels, and declines with an error, such as
a `401` from its `requiredClaims`. The edge reads the recorded answer: an answer that echoes the nonce completes the
handshake, a 1xx becomes a `502`, and anything else reaches the client as it is, so the client's handshake fails on a
status other than `101`. An upgrade that already carries a `nonce` argument, in any case, is refused with a `400`, so
the argument is reserved on upgrades only, and endpoints that are not dialed for one may use the name freely. The
middleware chain logs the request and the error that the endpoint returned, but not what the edge makes of the answer,
so the edge logs that itself: an answer of `200` that does not echo the nonce as info, since a client sets it off by
dialing any page, as with every request it sends, and its own failures after the chain, such as labels that are not
valid, as errors, with the label in their `cause`. The refusals before the chain, of a malformed handshake and of a
replica that is draining, are not logged, as other malformed requests are not.
The upgraded connection and label index belong to the ingress replica. With `WebSocketsEnabled` off, an upgrade
request is served as an ordinary request, as it was before the ingress supported WebSockets, and the client's handshake
fails on the answer. Turning it off drains the open connections, as a shutdown does, but leaves the catalog open, so
that upgrades work again when it is turned back on. They take calls for their grace, and the catalog lists them then, as at
a shutdown: a relay that refused every call at once would disagree with a catalog that lists them. An upgrade checks the switch again after it adds its connection to
the catalog: one whose endpoint was still answering when the switch went off is not yet in the catalog that the drain
walks, so it would otherwise be accepted after the switch is off.

The edge adds the connection to the catalog before it accepts the upgrade, and attaches the accepted connection to the
entry once `websocket.Accept` returns. A client acts on a connection as soon as it receives the `101`, for example by
calling a handler that finds the connection by its labels, so an entry added after the `101` could be missing when the
handler looks. Until the connection is attached, calls to it wait in its queue, since its writer has not started. A
close through the catalog in that window is carried out as the connection is attached: with its close frame and status
if `CloseSockets` asked for one, or at once if a failure did. Until `run` owns the connection, a deferred
cleanup removes the entry, closes its `done` channel and closes the accepted connection if the handshake fails or
panics, so `ServeHTTP`'s recovery of a panic cannot leave a dead connection in the catalog for the drain to wait on.

The window between the `101` and the attachment is instrumented with `seamster`: a checkpoint lets a test hold the
handshake there, and a fault panics there. The ingress creates its `Seamster` in `OnStartup` with
`testing.Testing()`, not `utils.Testing()` as the connector does, because `utils.Testing()` looks for the test runner
on the calling goroutine's stack, and `OnStartup` runs on the application's goroutine rather than the test's. A test that
holds the startup itself sets one before, since `NewService` is generated.

The endpoint answers `200` with a JSON body rather than `101`. The bus parses responses as HTTP/1.1, which gives a 1xx
response no body, so labels in the body of a `101` would survive within one process, where the response passes by
pointer, and be lost between processes over NATS. The echoed nonce is the opt-in that `101` would have been. Without
one, every `GET` endpoint that answers `200` would accept an upgrade: `requiredClaims` on the upgrade endpoint would
control nothing, since a client could dial any public endpoint instead, and turning on `WebSocketsEnabled` would open
sockets across the whole application.

The opt-in must be bound to the one upgrade, which a fixed field such as `acceptWebSocketUpgrade: true`, an earlier
design, was not. Any endpoint that serves content a client controls, a file download or a document store, could serve
a body that accepts, with labels the client chose, so a client could catalog its connection as another user's and
receive that user's pushes. The client never sees the nonce: the edge adds it only to the request it runs through the
chain, after the client's own `nonce` was refused. An endpoint that echoes its query string could repeat the nonce,
but only under the query's own key, not in the field the edge reads, since that takes knowing the value in advance.

`ServeHTTP` traces and meters an upgrade like any other request, with the status the client gets: `101` for an
accepted upgrade, or the edge's own refusal. `serveWebSocket` runs the chain on a clone of the request, because the
middleware strips the upgrade's headers that `websocket.Accept` still reads from the original, and it gives the clone
a context with the clone's own frame.
`ServeHTTP` puts the original request's frame in the context, and `Publish` copies the actor, the baggage and the client
IP from the context's frame, so a clone left with that context would carry the client's own headers past the middleware
that strips and rewrites them.

The answer is read at the edge rather than translated into a `101` by a middleware. The edge, outside the chain,
needs the labels, and a middleware can hand them out only through a side channel in the context or by re-encoding
the answer as headers, a second form of the same contract. The edge removes `Accept-Encoding` from the request it
runs through the chain, because it reads the answer itself and the compression middleware would otherwise encode it.
A 1xx becomes a `502` because a web handler behind the bus could answer `101` itself, which must not be copied to
the client's connection. The headers of an answer that accepts reach the client with the `101`, such as a cookie that a
middleware refreshed, other than those of the handshake, which `websocket.Accept` sets, the hop-by-hop ones, and those of
the body, which the edge reads rather than forwards. The headers of the body are those that `ErrorPrinter` replaces, its
digests included, and `copyUpgradeHeaders` keeps a copy of the list. The `WebSocket` middleware recognizes the upgrade by its `Upgrade` header, which the edge
leaves on the request it runs through the chain, and once it admits the upgrade it strips `Connection`, the headers
that `Connection` names, `Upgrade` and `Sec-WebSocket-*`, so the endpoint sees a plain `GET`. It follows `CORS`, which
passes upgrades through, since a middleware after it can no longer tell that the request is an upgrade.

The order matters for admission, not for safety. With `WebSocket` placed before `CORS`, a cross-origin upgrade is still
refused, but `CORS` then sees the admitted upgrade as a plain `GET` with an `Origin` and judges it by the REST rules.
The default rules admit every origin that `WebSocket` admits, but a stricter CORS policy that a project substitutes
would refuse sockets that `WebSocket` admitted. The order can only add refusals, never admissions.

The connection ID is 20 random lowercase letters and digits, about 100 bits. It identifies nothing but the connection:
the replica is named by the `id-` segment of the connection's host. It must never collide but need not be secret, since
a gateway lists connections through the catalog anyway. The upgrade endpoint does not need it, and assigns labels by
which gateways find the connection later.

### A socket carries requests from the ingress only

The socket carries the ingress's requests to the client and the client's replies, and nothing else. A client makes
its own calls over HTTP, as any client of the ingress does, with keep-alive or HTTP/2 to keep them cheap. The ingress
drops any message from a client that is not a reply to a call pending on its connection, a request, a malformed
message or a text frame included, rather than closing the socket, since a reply can arrive after its call gave up.

Requests from the client went over the socket in an earlier version, and were dropped because they made the socket a
second entry point into the middleware chain. It had to be kept aligned with REST on header limits, `Content-Length`,
origin checks, credentials and time budgets, and the socket path carried the upgrade's host, TLS state and forwarded
headers into every request. Each was a place for the two to drift apart, and a second channel into the chain is more
to secure. It bought little: a browser page that authenticates with an `HttpOnly` cookie cannot put the cookie in a
message, so it sent its authenticated calls with `fetch` anyway. Without it, a client is a small server that answers
requests by their ID, with no map of its own calls awaiting replies.

A call over HTTP does not say which connection its client holds. A handler that must reach that one connection selects it by
two labels that the ingress gives every connection at the upgrade. `clientKey` is the argument of that name that the client
passes, a random key that it makes up when it starts and keeps in memory, the same at every upgrade, and that it also passes
with the calls that act on its connection. A client that passes none is a client of its own, keyed by its connection ID. A key is 16 to 64 letters and digits, the form of
a connection ID: an anonymous client has no `sub`, so only a key that no one can guess keeps another client from being grouped
with it, and the minimum rules out keys such as `1`, though it cannot prove that a key is random.
`sub` is the subject of the actor that the middleware set on the upgrade, if any. A handler selects on both, `clientKey` from
the call and `sub` from its actor, so a page that passes the key of another user's client reaches none of that user's
connections. The edge reads the key from the query whatever the case of its name, refuses two of them, and passes the key
that labels the connection to the upgrade endpoint as `clientKey`, so the two agree. Neither label can be assigned by the
upgrade endpoint, which fails the upgrade with a `502`, nor added or removed through the catalog, which answers a `400`:
The routers rely on them to tell clients apart. The labels are reserved rather than fields of `Socket`, so that a selector
can name them like any other. The edge reads `sub` from the actor header that the chain left on the request it ran, which
every authentication middleware sets through the frame, and leaves it out when it is not a valid value of a label.

The `WebSocket` middleware admits an upgrade only from same-origin or from `AllowedCredentialedOrigins`, because a
handshake carries the user's cookies whatever page opened it.

The bus-only relay, `RelayToSocket` on `//*:435/{path...}`, and the catalog are manual subscriptions
(`socketSubscriptions`), activated in `OnStartup` and deactivated after the drain. `OnStartup` puts the ingress live,
the relay and the catalog included, before it opens the listeners: a client acts on its connection as soon as it has the
`101`, for example by calling a handler that looks for it, so the connection must be reachable on the bus by then
(`TestHTTPIngress_WebSocketFindableOnceListening`). The connector takes automatic subscriptions off the bus before
`OnShutdown`, waits for the requests in flight on them for half of the shutdown budget, and then cancels them. An
automatic relay would hold back the `go-away` until its calls in flight complete, while clients keep opening
connections, and would cancel those calls when half of the budget is spent rather than let them finish within the drain.
An automatic catalog would be off the bus for the whole drain, so a router, which looks the connections up on every
call, would find none of the replica's, neither those yet to get their `go-away`, spread over the drain, nor those in
their grace, and pushes would be lost at every deploy.

A connection that is draining takes calls for a grace of 4 seconds from when its `go-away` is written
(`socketGoAwayGrace`), while its client opens another. A grace counted from when the `go-away` was queued could end
before a writer held up by a slow client sent it, and the connection would then close as soon as the client got it.
During the grace, the `:444` catalog, `FindSockets`, `AddSocketLabels`, `RemoveSocketLabels` and `CloseSockets` on
`:444`, treats it as any other. `FindSockets` reports the end of the grace as `Socket.DrainDeadline`, so that a gateway
can pass over a connection that is about to stop taking calls. A client that has already opened another connection gets
the calls of a router on the newer one, and one that has not yet gets them on the old one. After the grace, the
connection takes no new calls, `FindSockets` leaves it out, and the writer closes it with `1001` once no call is
pending, which it checks as each call completes, so no timer polls it. Without the grace, every push between the
`go-away` and the client's next connection was lost, and an idle connection closed about 1 ms after its `go-away`. Do
not close a connection at the end of its grace whatever is pending: the reply of a worker's long task comes back on the
connection that sent it, so the call would fail with `severed`, and the foreman would run the step again, for every long
task at every reconnect. After the grace, a caller that still holds the old host gets `socket_gone`, and looks the
client up again, so the connection drains rather than takes calls for as long as it lives. The grace is a constant,
since no deployment is expected to tune it.

A connection is addressed by a host of its own, `ext-<conn>.id-<ingress>.http.ingress.core`, which the catalog
reports as `Socket.Host`. The connector routes the request to the ingress replica by its `id-` segment and
drops the `ext-` segment, and the relay reads the connection ID from that segment of the `Host`
(`connector/CLAUDE.md`, "`ext-` segments carry data past routing"). The whole path and query are the client's, so a
request needs no subscription per connection, and a `..` in the path cannot reach another connection, since the
connection is not in the path.

The relay owns port `:435` on every host, without a queue, so each replica receives every request to the port, whichever
microservice's host it names. A request to a connection names the replica by its `id-` segment, and reaches it alone.
One whose host has no `ext-` segment is a `400` from each replica, such as an event of a wrapper that is fired without a
router. Do not answer it with nothing instead: the event would reach no one, and its sender would not know. The cost is
that a function or a web handler on `:435` does not work beside the ingress, since the `400` of a replica often comes
before its answer, and a unicast takes the first.

A call to remote clients is an outbound event of the microservice that wraps them, a wrapper, on port `:435`: it is
declared where it is fired and served elsewhere, and so has no handler, no required claims and no time budget of its
own. Who may send it is for the wrapper's own endpoints to say, such as a function with required claims that fires the
event through a router. The port marks the event as one for remote clients, and keeps its traffic apart on dashboards. A
function or a web handler on `:435` is an ordinary endpoint of its microservice, which the routers never reach, but the
relay receives its requests too. The path that a client serves is the event's route as declared, with nothing rewritten,
so an event `OnAreYouBusy` that is to reach `/are-you-busy` declares that route. A request to one connection whose host
is known goes through the generated `RelayToSocket`, with `ForHost(host)`.

The wrapper fires an event with its generated multicast trigger, given a router of `httpingressapi` rather than `svc`:
`AllSockets`, which sends to every matching client, or `AnySocket`, which sends to one of them at random, such as a step to
one of many workers. Returning after the first reply of a multicast is not a unicast: every client got the request, and does
the work. A router is a `service.Publisher`, which is all that a generated trigger needs, so the call is typed as any other.
It runs in the process of its caller, finds the connections with `FindSockets`, and sends to each at its own host,
`ext-<conn>.id-<ingress>.http.ingress.core:435/<path>`, through the relay, so the replies come back per client. An envelope to
every replica, with the selector, was considered and dropped: it would cost a few messages per replica rather than three per
client, but its replies would come back per replica, a replica's together once its slowest client answered. Do not move the
routers into the connector, such as by having `Publish` recognize port `:435`: every connector would then know of the ingress
and its labels, and with the relay on `:888`, where a control endpoint has to be, every microservice could send to every
user's browser.

- **A router is granted the relay of the ingress alone,** `pub.Grant(RelayToSocket)`, whose host a grant compares
  without the `ext-` and `id-` segments, rather than `:435` on any host. A request to a connection whose host is not the
  ingress's is refused before it is sent. So a test of a wrapper mocks the ingress: its `FindSockets` to return a
  connection on the ingress's host, and its `RelayToSocket` to answer as the client.
- **The path is sent as the options left it.** Going through `pub.URL` or `pub.RelativeURL` again would fill the path arguments
  twice, and resolve a `..` in one of them, so that a room named `..` would reach another endpoint of the client.
- **`AnySocket` tries another connection only if the first is gone,** told by `socket_gone`, or by the `undelivered` of a
  relay that is gone with its replica, or that was shutting down. After `severed`, the first may have done the work. When
  no connection is left, it returns `undelivered` itself, a `404`, as a unicast that no microservice took does, so the code
  reaches only its caller.
- **`AllSockets` is sent to none if a replica fails to look,** so that a caller does not take the replies of some for those
  of all. `AnySocket` makes do with the connections that the other replicas found. The `Publish` of `AnySocket` yields its one
  reply, which is how a generated trigger calls it. The `Request` of `AllSockets` returns an error rather than one reply of
  many: it would also return before it had sent to every client, whose sends end with the caller's context.
- **Only port `:435`.** A request to another port is refused, so that passing a router to the generated client of an endpoint
  that the microservice serves itself, such as on `:443`, does not send that endpoint's arguments to the remote clients.
- **A selector that is not valid fails the constructor of a router,** which returns an error, rather than the first call, where
  a multicast that no one iterates would hide it.
- **One request per client.** A client that reconnects holds two connections for a moment, so a multicast would reach it
  twice. The router groups the connections that the replicas found by `clientKey` and `sub`, and sends to the newest of
  each group, or to the next if that one is gone. It groups only the connections that match the selector, and by `sub` too,
  so that a page that connects with the key of another user's client does not take the place of that client's connection: its
  own `sub` puts it in a group of its own. An anonymous client has no `sub`, and is grouped by its key alone. A connection
  without a `clientKey`, as a mock of `FindSockets` returns, is a client of its own. The newest is by `ConnectedAt`, which the
  replicas' clocks set, so a skew between them can pick the older connection, which still takes calls until its client
  closes it.
- **A router is made of closures over the `svc` that it is given,** and not a struct with it in a field. `gencreds` follows
  a parameter into a closure, and so grants the caller the lookup and the relay. It does not follow a field, and would grant
  nothing (`cmd/gencreds/testdata/weird` pins it).

The catalog acts by selector, never by connection, since an application knows the labels of its clients rather than
their connections, which can be gone by the time it acts. Every replica subscribes to the catalog without a queue, and
acts on its own connections, so a gateway calls it with the multicast client to wait for all of them, and treats a
replica that fails to answer as an incomplete list rather than as missing connections. The unicast client returns once
the first replica answers, while the others may still be at work. A selector that names no label is refused, since every
connection would match it, and `CloseSockets` with it would close them all. Nothing reports the number of connections
changed: a replica that does not answer in time is left out of it, and the two connections of a client that reconnects
count twice, so it would be a lower bound that callers took for an exact count.

The catalog's routes carry no path arguments: the selector goes in the body. Path arguments make a route readable to
external REST clients, and the catalog is reachable only on the bus, where a functional endpoint's arguments travel in
the query or body anyway. Each route is its handler's name in kebab-case. The WebSocket parts of the API are named after
the socket, one capital to a word, as `FindSockets` and `SocketSelector`, rather than with a prefix of capitals such as
`WS`, and so is the fault code `socket_gone`. The configs, which operators read, keep "WebSocket" in full.

`SocketLabels` are a connection's labels and `SocketSelector` picks connections. They are two types over the same
`map[string]any`, so that the compiler catches one passed for the other, as in `AddSocketLabels(ctx, selector, labels)`.
A value is one value of any scalar type, or a slice for several, so that the common case of one value needs no list. On
a connection, several values of a label are all of them, and in a selector any one of them. Both marshal to JSON as a
list of strings per label, and read back one value as well as a list, so an upgrade endpoint that returns
`map[string]string` still works. A value is any text in UTF-8, not empty, without control characters: text that is not
UTF-8 would not survive JSON, which replaces its bytes, and a control character would reach the logs. Values match byte
for byte. The ingress does not normalize them, which would change values that the application compares, so an
application normalizes the text that users type. Their `Validate` method is the one place that the rules of names and
values live: `dv8` calls it on the input of every catalog endpoint, and the routers and the edge call it themselves.
Inside the ingress, labels are `map[string][]string`, indexed by name and value, and a lookup starts with the smallest
bucket of the selector's names.

The ingress announces no connects or disconnects. A client is treated like a microservice, which does not
announce going online or offline either, and the catalog is the source of truth for which connections exist.

### WebSocket wire protocol

Clients offer the `microbus.v1` subprotocol at the upgrade. Each binary WebSocket message carries a complete
HTTP/1.1 start line and header block separated by CRLF, a blank line, and a body. Requests use origin-form
paths. Responses carry status codes 200 through 599. Transfer encodings and folded headers are invalid. A message is
at most 96 KiB, of which the header block is at most 32 KiB. The ingress sends bodies in chunks of at most 64 KiB, and
a client may chunk at any size within the limit.

The limit bounds the memory of one message, however it divides between header and body, so a body over 64 KiB in a
message with a short header costs nothing the limit does not allow, and is not refused. The header block has its own
cap because it is parsed into a map. The chunk size sets how finely the ingress interleaves the messages it sends: its
writer rotates through its queue a chunk at a time, so a large message holds up the others for one chunk at most.

The read loop holds each message to the limit itself, with the WebSocket library's own limit turned off, since the
library closes the connection on a message over its limit, which fails every call in flight on it with `severed`, and
the foreman would send the step of a reply that is too large to one worker after another, closing each. The loop reads
up to the limit, discards the rest of a message over it without holding it, so that the limit still bounds the memory of
a message, and fails only the call that it replies to (`refuseOversized`). The call fails as soon as the limit is
passed, before the rest is discarded, so that a client that holds an oversized message open does not hold the call until
its time budget runs out. That failure is a `502` with no fault code: the caller did nothing wrong, the reply was not
valid, and the foreman does not send it again. A client that sends a message without end only keeps its own connection
busy. Raising the limit would only move the point at which a client has to chunk, and raise the memory that each
connection may hold.

The body is the rest of the message after the blank line, and `Content-Length` is optional. A value that is present
must be a valid number, since HTTP's parser rejects one that is not, but it is not compared with the body: the ingress
replaces it with the length of the body it received, so a client, such as a page's JavaScript, need not count the
bytes of its payload, and a wrong count does not close the socket. The ingress sets `Content-Length` on
the messages it sends. The socket checks only what its framing needs, and what HTTP says of a reply's content is left
to the bus and the caller, as for any reply, so that no check is made twice. The relay drops the body of a reply to a
`HEAD`, and of a `204` or `304`, as the bus's own parser does when the reply crosses NATS, so a caller gets the same
reply whether or not it shares a process with the ingress.

The writer checks an outgoing message against the cap once, before its first chunk, on the header blocks it will
actually write: after `Microbus-Time-Budget` is set, with each chunk's `Microbus-Fragment` and `Content-Length`. A
check before queuing, on the headers alone, would pass messages that the writer then cannot encode. Chunks differ only
in the digits of those two headers, so the check measures the last two, the largest. A message that fails the check
fails only its own call, with `431`, or `400` for a start line that does not parse. Closing the socket instead would
fail every other call in flight on it.

The writer encodes each chunk into a block from the `mem` pool, sized to its header block and body, and frees it once
the write returns, which the WebSocket library allows since it does not keep the slice. A full chunk with its headers
exceeds 64 KiB and takes a 128 KiB block, held only while it is written. Incoming replies are not pooled: a reply's
body passes on to the waiting caller and from it onto the bus, where an in-process receiver reads it by pointer, and
nothing marks when the last reader is done, so a freed block could be overwritten while still in use.

- Every request and response has `Microbus-Msg-Id`. A reply echoes the request's ID. IDs are scoped to the
  request sender. An ID is 1 to 64 ASCII letters, digits, periods, underscores, or hyphens.
- Every reply has `Microbus-Op-Code`, as one of a microservice does: `Res` for a response, or `Err` for an error, whose
  body is `{"err":{"error":"message","statusCode":404}}`. The ingress drops a reply without one, or with another, which
  leaves room for a client to send others later, such as `Ack`. The call then times out, so what it drops and why is in
  the debug log, for whoever writes a client.
- A message split across multiple chunks repeats its HTTP start line and headers, with
  `Microbus-Fragment: index/count` and a `Content-Length` for that chunk, as bus fragments do. Indexing starts
  at one. Chunks for different IDs can be interleaved. Reassemble the full body before invoking the handler or
  completing the reply. A partial reply is released when its call ends.
- Ingress-originated requests carry `Microbus-Time-Budget` as the remaining milliseconds at the first chunk.
  The worker applies the budget locally. Ingress uses RFC WebSocket ping and pong frames for liveness.
- A request's `Host` is the connection ID. An application request names no port, meaning the default, as HTTP
  leaves out a default port. A control request names port 888, where Microbus keeps its control endpoints:
  `POST /go-away` with `Host: <conn>:888` means the connection is draining. The client opens another connection at
  once, keeps reading and serving the old one, which takes calls for a few seconds and then only completes those
  pending, and closes it once it has the new one and has answered every request of the old one, or the ingress closes
  it. The ingress spreads its `go-away`s over time itself, so that the clients of a replica do not reconnect at once.
  It sends `go-away` ahead of requests already queued, which can therefore arrive after it, and awaits no reply to it. A client sends only
  replies, and the ingress drops any other message.
- Requests are not cancelled, as on the bus. A call whose time budget expires fails at the ingress, which drops
  the client's late reply, and the client applies the same budget to the request.

Chunks are split and reassembled by the `httpx` fragmentors the bus uses, so a chunk is framed exactly as a bus
fragment is, and the reassembled message takes its start line and headers from the first chunk. The ingress
keeps only what the bus does not need: the round-robin order of writes. The writer rotates across ready messages
after every chunk, and puts `go-away` ahead of them.

`go-away` is a request rather than a message type of its own, so a client receives one kind of message and handles
control requests with the router it uses for the application's. The port is in `Host` rather than in the path
because only the ingress sets `Host`, while the path of an application request comes from the gateway that sent it,
so a gateway cannot send a control request through the relay. The name follows HTTP/2's and gRPC's `GOAWAY`, which
means the same: start nothing new on this connection, open another, and let what is in flight finish.

A client serves only those two ports, which keeps remote clients simple. A caller reaches the default one through the
`:435` relay, which passes on the path but never a port, and only the ingress sends to `:888`. A control action that an
application wants on a connection is an endpoint of the ingress, as `CloseSockets` is, rather than a request a
gateway relays to the client.

The ingress does not limit the load a connection brings. Nothing caps the connections, the requests in flight on a
connection, or the bytes it queues and reassembles, and socket messages do not count against `RequestMemoryLimit`
as REST request bodies do.

The heartbeat tells a client that is gone from one that is slow. A client reads its socket in order, so the pong to a
ping waits behind the data already on its way, and a client that reads steadily on a slow link answers late while a
large transfer drains: one at about 90 KB/s with a megabyte in the buffers takes more than the pong timeout. So a
connection that took a chunk since the previous ping is not pinged, and one that took none is closed unless it answers
the ping (`socket.ping`), which a client that takes less than a chunk in the ping interval and the pong timeout, 40
seconds, fails. The ping is skipped rather than its failure forgiven: the library closes the connection itself when the
write of a ping times out behind a full buffer, so a ping on a slow link would close it regardless. A writer that is
stuck holds the library's lock for writes, so the ping then waits for the lock, which times out without closing
anything, and the heartbeat closes the connection. A client that stops reading makes no progress once the buffers are
full, so the heartbeat still closes it. Whether a call is too slow is its time budget's to say, not the heartbeat's.

The chunk size (64 KiB), the ping interval (30 seconds), the pong timeout (10 seconds) and the handshake timeout (10
seconds) are constants rather than configs, because no deployment is expected to tune them.

A close the ingress means, a drain that has finished or a gateway's `CloseSockets`, sends a close frame with a status:
`1001` going away for a drain, which asks the client to reconnect, and `1000` normal closure for `CloseSockets`, which asks
it not to. A failure, a missed heartbeat or a drain forced at its deadline closes without one, which the client sees
as `1006`, a dropped connection. The close runs on a goroutine of its own, because the WebSocket library waits up to
five seconds for the client's own close frame, and the client sends it only while it reads. The connection's context
is canceled only once the frame is sent, since a read whose context is canceled closes the connection without it. So
the start of a close is marked apart from the context: a `closing` flag, by which the catalog stops reporting the
connection, and a `closed` channel, which ends the calls pending on it, both set at once. The writer writes nothing
after that, not even a queued chunk behind the close frame. A forced close, `terminate`, is not held back by a
deliberate one already under way: it keeps the first reason but always cancels and closes the connection, so the
drain's deadline cuts short a client that never answers its close frame.

A connection stays open at most `WebSocketMaxLifetime`, an hour by default, at the end of which the ingress drains it alone,
as it drains them all at shutdown. A timer of each connection, started as it opens, sends the `go-away`, and the drain
starts another that ends the grace. The lifetime is from 1 second to 24 hours, and at least a minute outside `LOCAL` and
`TESTING` (`socketLifetime`), since a lifetime of seconds is only for trying out reconnects, and in production it would
have every client reconnect all the time. The rule of a config is the same in every deployment, so the minute is applied
rather than validated. There is no setting for "no limit". Without a limit, a connection could outlive what authorized it: the upgrade's credentials authenticate the
upgrade only, and the labels it assigned, often from the user's claims, would keep delivering pushes to a user whose
access was revoked. Long connections also stay on the replicas they opened on, so new replicas after a scale-out or a
deploy get no share of them until they reconnect. Each connection's lifetime is shortened by up to a tenth at random,
or the connections opened together, say during a deploy, would expire and reconnect together. A connection takes the
value in effect when it opens.

During the drain of a shutdown the ingress refuses new upgrades with a `503`, checking before it calls the upgrade endpoint and again when it adds the connection to the catalog, before
accepting it, since the drain may start while the endpoint is answering, and accepting the upgrade then would only close
it again.

The connections drain beside the HTTP servers, to the same deadline (`drainContext`): the shutdown budget less
`shutdownReserve`, or `drainTimeoutNoDeadline` when the shutdown context has no deadline. One after the other, the two
drains would split the budget, and the listeners would keep accepting requests for the whole drain of the connections.
Neither waits on the other: `http.Server.Shutdown` does not wait for hijacked connections, and an upgrade still waiting
on its endpoint is an ordinary request in flight, which the catalog refuses once the drain has started. The drain sends
each connection its `go-away` at a random moment of the first half of the time left after the grace, rather than all at
once, which would have every client reconnect to the replicas that are left at the same moment, and also when a `go-away`
of the connection's lifetime is due later. The spreading is the ingress's, rather than a moment that each client picks,
so that a shutdown can bring a `go-away` forward. The first half leaves the connections told last time to complete
their calls. The drain ends `shutdownReserve` before the shutdown's budget, so the shutdown's context does not end with
it. A connection still open at the deadline is closed without a close frame, so a deploy cuts off a call to a client
that runs longer.
Set `MICROBUS_SHUTDOWN_TIME_BUDGET` and the process termination grace period to accommodate longer drains.

A call that the client does not answer fails with a fault code that tells the caller, the upstream microservice, whether
the work may have run:

- `socket_gone`, a `410`: the request did not reach the client. The connection is unknown, closed, or closed before
  the ingress started writing the request's last chunk. A connection's host never comes back, since a client that
  reconnects gets another, so sending the request to it again cannot succeed: the caller looks for the client's new
  connection, or for another client. It is the ingress's own code, which its routers read.
- `severed`, a `410`: the connection closed once the ingress had started writing the last chunk, before the reply. The
  client may have done the work, and may still be doing it, which is what the code means anywhere else.
- A `504`, with no fault code: the budget ran out while the ingress waited for the reply.

A `410` without a fault code is the client's own answer. The code, and not the status, is what a caller can rely on, so
the relay must never pass on one that a client sends: a client that could raise `severed` would have the foreman send
its step again.

Do not give the first two a 5xx status, `severed` included, which is a `503` elsewhere. The connector logs a 5xx as an
error and forces a trace, a broadcast to every microservice, so a client could set off both at will by disconnecting, and
every deploy and every connection that reaches its maximum lifetime would. Nor `undelivered` to the first: the relay is
a handler, and the connector clears that code from the error a handler returns.

When the ingress replica that holds the connection is gone, no relay is there to answer, and the caller gets
`undelivered` from its own connector, which means the same as `socket_gone`, and the routers treat the two alike.

The foreman reads neither `socket_gone` nor the `undelivered` of a router, which a task's handler cannot pass on, so
whether a client that is gone fails a step is up to its task (`coreservices/foreman/CLAUDE.md`).

Headers over the protocol's limit fail with a `431` and no fault code, since the same request would fail every time.

A client says itself that its reply is an error, with the op code `Err`, and the relay returns that error, so the caller
gets it as it does that of a microservice: from a typed call, and passed on by a gateway to the foreman. Do not infer an
error from the status or the body of a reply. A `404` can be the answer that a caller asked for, and every caller would
have to guess alike. A reply with the op code `Res` is an ordinary response, whatever its status.

The relay builds the error from what the client sent rather than return it as it is (`socketReplyError`), since the client is
not trusted. It leaves out the fault code, for the reason above, and the properties whose names end with a bang, which the
ingress would show to an external client of the caller. `encoding/json` ignores the case of names, so a property named
`FaultCode` would be read as the fault code by the caller's connector, and is left out too. The status is a 4xx or a
5xx, and the size is bounded, to that of the errors which Dwarf reads over HTTP. The status comes from the body alone, and
is a `500` when the body has none, as on the bus, where the caller's connector reads an error's status from its body and
not from the status line. Falling back to the status line would make two places to look for it.

A client's 5xx is logged as an error and forces a trace, as that of a microservice does. It tells of a failure, and PROD
exports the spans of a failed step only if its trace is forced. A client cannot set it off on its own, since it can only
answer a call that it was sent.

Clients do not acknowledge requests, so the attempt to write the last chunk is the ingress's boundary between "did not
reach the client" and "may have run". The call is marked once the chunk is encoded and before it is written, since a
client can reply before the write returns. It is marked under the lock that marks the connection closing, and no chunk is
written once the connection is closing: the close frame goes out in the background, so a chunk written before it would
reach the client after its call was reported as `socket_gone` (`TestHTTPIngress_WebSocketClosedWhileWriting`). A close
that comes after the mark finds the call sent, and reports it as `severed`, whether the chunk then goes out before the
close frame or not. The boundary is not exact in either direction: a write that fails may still have delivered some of
its bytes, and one that succeeds does not prove that the client read them, so both are reported as "may have run". Asking
clients for acks, as bus responders send, would make it exact, at the cost of an ack timer and its state in every client
library.

### What a WebSocket client implements

A client library, in any language, is a small HTTP server on a socket it dialed. What it must do, all of it described
above:

- Dial the upgrade endpoint with the `microbus.v1` subprotocol, authenticating as the upgrade endpoint requires. Make up
  a random `clientKey` of 16 to 64 letters and digits when it starts, keep it in memory only, since tabs can share storage, and pass it as the `clientKey` argument at every upgrade, the same across reconnects, and
  with the calls of the application that act on its connection. Do not pass a `nonce` argument, which the ingress
  reserves on upgrades.
- Reconnect when the connection closes with `1001` going away or drops without a close frame, but not after `1000`
  normal closure, which a gateway sends to end the connection on purpose.
- Read continuously. The WebSocket stack answers the ingress's pings only while the client reads, and a client that
  stops is closed by the heartbeat.
- Serve requests on two ports: the default one, which `Host` names with the bare connection ID, for the
  application's requests, and `:888`, which `Host` names as `<conn>:888`, for the ingress's control requests. The
  only control request is `POST /go-away`: open another connection at once, keep reading and serving the old one,
  including requests that first arrive after `go-away`, and close it once the new one is open and every request of
  the old one is answered. The ingress stops sending to the old connection a few seconds after `go-away`.
- Reassemble a request sent in chunks (`Microbus-Fragment: index/count`), whose chunks may interleave with other
  requests' chunks.
- Answer each request with exactly one HTTP/1.1 response carrying the request's `Microbus-Msg-Id`, and `Microbus-Op-Code`:
  `Res`, or `Err` for an error, with the error in the body as `{"err":{"error":"message","statusCode":500}}`. Send a body over
  64 KiB in chunks, each WebSocket message at most 96 KiB with a header block of at most 32 KiB. A reply in a message over
  that fails its call with a `502`. `Content-Length` is optional.
- Apply `Microbus-Time-Budget`, in milliseconds, to the request. A reply after it has run out is dropped.
- Send nothing over the socket but replies, and make its own calls over HTTP. The ingress drops anything else.
