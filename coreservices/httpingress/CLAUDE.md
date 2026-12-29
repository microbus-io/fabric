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

### Our bearer token never crosses the bus

`Authorization` removes every token of `bearer.token.core` from the request, header and cookie, whether it was accepted or not,
and sets the actor in its place. The middleware package's `CLAUDE.md` gives the rules and the reasons.

### A refused token fails the request in the header, and not in the cookie

A token is refused when it is not valid, such as for having expired, and when a claims transformer refuses its user with a
`401` or a `403`, such as one who was deleted. In the header, the ingress answers a `401`. In the cookie, the request goes on
as an anonymous one. Do not fail that one: the browser sends its cookie for every page, so the user could open none until it
expires, not even the login page. An `ErrorPageRedirect` before `Authorization` would redirect the login page to itself without
end, which it refuses to do whatever the cause. Two redirects can still send a browser back and forth between their error
pages, if each page fails with the status of the other.

A bearer token whose claims `Mint` would refuse, such as for a number of 2^53 or more, is refused too.
`bearer.token.core` issues no such token, so this is for one that a version without its check issued, which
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
holds it is rejected whole, and startup refuses to start. The parsing is a method of the type, such as `PortsStr.Entries`
and `AllowedCredentialedOriginsStr.Origins`, and `Validate` calls the same method, so the check that admits a value and the code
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
`AllowedInternalPorts` config plus a hard floor for `:127`, `:666` and `:888`:

- Hard floor: `:127` (private), `:666` (trust-root) and `:888` (management) are blocked in every deployment mode, regardless of config.
  They cannot be allowlisted; operators cannot opt them in. The framework places its claim-less admin endpoints there
  precisely so this single structural control protects them. The ingress has private endpoints of its own, for its replicas,
  such as `ClaimSocket`. The connector would take a request that it forwards to them for one of a replica, so the floor is
  all that keeps a client out, in `LOCAL` too.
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
CORS sees only requests that carry `Origin`. It sits after `Logger`, so a refused request is logged and a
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

WebSocket upgrades need no origin check of their own, beyond what `Cors` does for any request. A browser applies no CORS
to a handshake, and sends the user's cookies with it whatever page opened it, so an ingress that authenticated the
handshake by its cookies would let any page open a socket as the user (cross-site WebSocket hijacking). The handshake is
not authenticated by them, but by the allocation of a connection ("WebSocket upgrades and connection identity"). The
allocation is in the response to an ordinary request, which a page of another origin cannot read. Do not have an upgrade
read the actor, or anything else that the browser attaches by itself.

### `ServeHTTP` recovers panics and forces traces on server errors

`ServeHTTP` is the only place that recovers a panic. A panic in the middleware chain unwinds past `ErrorPrinter`
and the `Logger` middleware, so `ServeHTTP` logs it and writes the `500` itself, through an `ErrorPrinter` made for
the purpose, so the client gets the same JSON and the same redaction as for any other error. It writes only when its
own call panicked: a returned error has already been answered, by `ErrorPrinter` or by `websocket.Accept`, and a second
write would add a response to it.

It also replaces a response whose status is outside 200 to 999 with a `500`, such as the `0` of a failed call that a
microservice passed on. `net/http` panics on most of those, after the point where `ServeHTTP` recovers one, so the
client would get a closed connection and the metrics would miss the request (`TestHTTPIngress_InvalidStatusCode`).
`ErrorPrinter` does the same for the status of an error.

The trace is forced on a panic and on any 5xx other than `503` from the middleware chain or the WebSocket edge, which
covers the server errors the ingress answers itself, such as a failed token exchange. A `503` forces none, as in the
connector (`connector/CLAUDE.md`, "Trace sampling"), or the ingress would force the trace of every `503` that a
microservice returns (`TestHTTPIngress_ForcedTraces`). It is not forced on a 4xx: the ingress's requests come from outside, and a client could otherwise set off a broadcast to every
microservice at will, for instance with ack timeouts to hostnames that do not exist. A microservice that fails
downstream forces its own trace, which brings in the ingress's spans. The `error` attribute of the request metrics stays
`OK` for an error that `ErrorPrinter` answered, as the connector's does for a status a handler wrote, so a downstream
failure is counted once, by the microservice that failed, and `ERROR` marks a failure of the ingress itself.

### A time budget that runs out behind the ingress is a `504`

The framework answers a time budget that ran out on the bus with a `504`, as a gateway does when the server behind it did not answer in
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
the client's `408`. `serveInternal` forwards `r.Body` as it finds it. Reading the body and bounding the memory it takes
are `RequestBody`'s job, and a middleware after it that replaces the body bounds what it puts there; the middleware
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
exist. What protects the memory shared by the requests in flight is `RequestMemoryLimit` and `ReadTimeout`, not claims.
`mem.BodiesLimit` gives how much of it the bodies may take, and why. A middleware that must refuse before the upload
goes before `RequestBody`, where the actor is not yet known. Likewise, the internal-port firewall in `serveInternal`
runs after the upload, so a request to a blocked port has its body read before its `404`, as one to a hostname that does
not exist does.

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

- **The budget covering the upload,** with the body read in `serveInternal`. An upload that took most of the budget left
  a sliver for the microservice and failed downstream with a `504`. `serveInternal` had to tell a budget spent during
  the read, the client's `408`, from one spent before it, a `504`, and it could not end a stalled read at the budget
  without `ServeHTTP` reading the `TimeBudget` config.
- **Pausing the clock.** `serveInternal` pushed the deadline back by the time the read took. That moves the context's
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
  byte in it that is not UTF-8.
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
a 404 from the fetch, which means no bearer token service is running, refuse the token, as an invalid signature does. Any other failure is returned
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

A client connects in two steps. It calls a function of the application over HTTP, e.g. `Connect(ctx) (allocation string,
err error)`, which checks who the client is, and has the ingress allocate a connection
(`AllocateSocket`). Then it opens the connection at `/sockets/connect?alloc=`, with the allocation that it got.

- **A refusal is the answer of an ordinary function,** with its status and message. A browser does not tell a page why a
  WebSocket failed. If the handshake itself asked the application, the page would have to ask again with a plain request to
  learn that it is signed out, and the function would run twice.
- **Only a function that allocates a connection can open one.** If an answer of the application accepted the upgrade, the
  ingress would have to tell it from that of any other endpoint that a client names, such as a file that the client uploaded.
- **The allocation is a bearer secret.** It is random, is claimed once, and lasts for 30 seconds
  (`socketAllocationTimeout`). It travels in a query, so a proxy may log it, by which time it was used.
- **An allocation has no labels.** The client asks for them once it is connected, with a call that
  labels its connection in the catalog, or has those of the connection that it replaces. Labels in the allocation would
  be out of reach of the functions that change labels, both while it waits and while a replica claims it from another,
  so a user who lost access in between would keep them.
- **The hostname is an argument** rather than that of the microservice that calls `AllocateSocket`, which a wrapper may do
  through another microservice.
- **A replica keeps 65,536 allocations at most** (`socketAllocationsMax`), and drops the oldest, since anyone may be
  able to call a function that allocates one, and need not open it. A client whose allocation was dropped starts over.
- **Any replica can take the connection,** so the load balancer need not be sticky. The allocation stays on the replica
  that made it, whose ID is in it, and the replica that the client connects to claims it from there over the bus
  (`ClaimSocket`), also when it is itself. When that replica is gone, so is the allocation, with a `404`, and the client
  starts over. `ClaimSocket` is a manual subscription, so that the allocations of a replica that shuts down can be
  claimed until it has drained.

An upgrade comes to the same listeners that serve REST, and goes through the middleware chain as any request, so that
the logs, `Hosts` and what a project adds, such as a rate limit, see it. The chain says only whether it may go on.
`WebSocketConnect` ends it there with a `101`, and is the one place that tells an upgrade from other requests. It looks
for the key of the handshake too, since a proxy can add the `Upgrade` header to every request. On a `101`,
`serveRequest` leaves the rest to `serveSocketUpgrade`, which checks the handshake, claims the allocation and opens the
connection, since only the edge holds the client's connection: the chain writes into a recorder. Any other answer goes
to the client. Do not claim the allocation in the chain, which has no way to hand what it got to the edge other than a
value in the context, against the rules of the middleware package.

`WebSocketsEnabled` is on by default, as only an application that calls `AllocateSocket` lets anyone connect. It is for
an operator to turn WebSockets off. An upgrade is then served as an ordinary request, so the client's handshake fails on
the answer.

The ingress takes an upgrade on any path, since it is the allocation that lets a client connect. Clients use
`/sockets/connect`, by which a proxy or a log can tell them. A microservice that answers with a `101` opens nothing, as
its client gets a `400` for having made no handshake, or sent no allocation.

`WebSocketConnect` comes right after `CORS`, since nothing after it is of use to an upgrade, which has no body and gets
no response of a microservice. `Authorization` in particular would exchange the user's cookie for a token that no one
reads. So middleware that a project adds at `Enter` sees upgrades, while middleware at `Ready`, or appended to the
chain, does not. One that is to see them goes before `WebSocketConnect`. It sees a `101` also if the allocation then
turns out not to be good.

The connection and its labels belong to the replica that took it. Turning `WebSocketsEnabled` off drains the open
connections, as a shutdown does, but leaves the catalog open, so that upgrades work again when it is turned back on. A client
cannot open another connection then, so its connection takes calls until its time to do so is up (`socketReplaceTimeout`). An
upgrade checks the switch again after it adds its connection to the catalog: one that was in the middleware chain when the
switch went off is not yet in the catalog that the drain walks, so it would otherwise be accepted after the switch is off.

The edge adds the connection to the catalog before it accepts the upgrade, and attaches the accepted connection to the
entry once `websocket.Accept` returns. From then on, a drain that starts meanwhile finds the connection, and one that
started before refuses it with a `503`, which the edge can no longer answer after the `101`. A connection that has the
labels of the one that it replaces is found by them, so that it misses no event: its client drops a repeat that comes on
both. One without is not found by a selector until the application labels it, for which its client needs the address, in
the first message after the attachment. Until the connection is attached, calls to it wait in its queue, since its
writer has not started. If it is dropped in that window, such as by `KillSockets`, it is closed as it is attached. Until
`run` owns the connection, a deferred cleanup removes the entry, closes its `done` channel and closes the accepted
connection if the handshake fails or panics, so `ServeHTTP`'s recovery of a panic cannot leave a dead connection in the
catalog for the drain to wait on.

The window between the `101` and the attachment is instrumented with `seamster`: a checkpoint lets a test hold the
handshake there, and a fault panics there. The ingress creates its `Seamster` in `OnStartup` with
`testing.Testing()`, not `utils.Testing()` as the connector does, because `utils.Testing()` looks for the test runner
on the calling goroutine's stack, and `OnStartup` runs on the application's goroutine rather than the test's. A test that
holds the startup itself sets one before, since `NewService` is generated.

`ServeHTTP` traces and meters an upgrade like any other request, with the status the client gets. `serveRequest` puts
back the `Connection` header, which `InternalHeaders` strips, for the handshake. The call that claims the allocation has a
frame of its own, without the headers of the client.

The connection ID is 20 random lowercase letters and digits, about 100 bits. It identifies nothing but the connection:
the replica is named by the `id-` segment of the connection's address. It must never collide, and no one may guess it,
since whoever has the address of a connection that was allocated without an actor can label it, and take over its
labels. It need not be kept from the application, which lists connections through the catalog anyway.

### A socket carries requests from the ingress only

The socket carries the ingress's requests to the client and the client's replies, and nothing else. A client makes
its own calls over HTTP, as any client of the ingress does. The ingress
drops any message from a client that is not a reply to a call pending on its connection, a request, a malformed
message or a text frame included, rather than closing the socket, since a reply can arrive after its call gave up.

Do not carry requests from the client over the socket. The socket would be a second entry point into the middleware chain,
to be kept aligned with REST on header limits, `Content-Length`, origin checks, credentials and time budgets, and to carry
the upgrade's host, TLS state and forwarded headers into every request. Each is a place for the two to drift apart, and a
second channel into the chain is more to secure. It would bring little: a browser page that authenticates with an
`HttpOnly` cookie cannot put the cookie in a message, so it has to send its authenticated calls with `fetch` anyway.
Without it, a client is a small server that answers requests by their ID, with no map of its own calls awaiting replies.

The address, `Socket.Address`, names one connection, and not its client, which can have several, one after the other and
two for a moment. The ingress has no name for the client. An application that is to reach one page, whichever connection
it has by then, gives it a label with a key that the page makes up. The connection that takes the place of another has
that label too.

The address is for labeling, with `LabelSocket`. A call over HTTP does not say which connection its client holds, so the
client passes it. The ingress posts it to the client as the first message on a connection (`/connected`). Any replica
takes the call, checks that the address is that of a connection, and passes the call on to the replica in the address,
which labels the connection or fails.

- **The call says whether the connection has the labels.** Do not have a client get its labels by a selector instead,
  such as by a key of its own that the ingress would keep with the connection. That is a multicast, to which a replica
  that has no such connection answers as one that labeled it, and one that misses the call does not answer at all. A
  page would then join a room with success, and get none of its messages. The multicast would also reach every replica
  for every new connection of every client.
- **The application never calls `ForHost` with an address that a client gave.** It would let the client choose the microservice
  that is called, and `cmd/gencreds` would have to grant every hostname. The ingress makes that call, to a replica of its own.
- **The connection of a user is labeled for that user.** The replica that holds the connection compares the `sub` claim
  of the actor of the call with that of the actor to whom it was allocated, so an address that leaks is of no use to
  another user, and an application can trust a label for the user that it gives. A connection without an actor is
  protected by its address alone, which has the 100 random bits of the connection ID, and so is one whose actor has a
  `sub` that is not a string, which RFC 7519 does not allow. The functions that take a selector have no such check,
  since they are for the backend, which acts on the connections of others.
- **Labels are flat.** Every microservice can give, change and select every label of every connection. Do not take the
  hostname that the client acts as for an argument, here or in the functions that take a selector, nor keep the labels
  of each hostname apart. The caller would state the hostname itself, so it would keep no one from anything, and only
  look as if it did. A prefix in the name of a label does the same, in plain sight, and an application can leave it out
  of a label that its microservices are to share.
- **A connection that its client replaced is gone** for `LabelSocket` 2 seconds later, as for any new call (`socket_gone`).
  Until then, the call labels the new one too.

A client is not told of its labels. It knows those that it asked for, and an application that changes one on its own tells its
clients with a function that they serve. Do not have the ingress tell them of the labels, for a page to go by these rather than by
what it asked for. The page then learns the outcome of a call twice, over HTTP and over the WebSocket, in any order, and each page
has to reconcile the two.

The ingress gives a connection no labels of its own, so that all of them are the application's, and none is reserved.
What the ingress goes by itself is kept in the connection, and `FindSockets` does not tell it: the hostname that the
client acts as (`socket.hostname`), which picks the events that it gets, and the `sub` of the actor (`socket.sub`).

The `sub` is there to make an address safer, and not for an application to find its users by. Do not make it a label,
nor a hash of it: an application would come to rely on it, though a `sub` need not be the ID by which it knows the user,
and `FindSockets` would tell it to every microservice. An application that is to reach a user gives a label of its own,
such as `user`.

The bus-only relay, `RelayToSocket` on `//*:435/{path...}`, and the catalog are manual subscriptions
(`socketSubscriptions`), activated in `OnStartup` and deactivated after the drain. `OnStartup` puts the ingress live,
the relay and the catalog included, before it opens the listeners: a client acts on its connection as soon as it has its
address, by calling a handler that labels it, so the connection must be reachable on the bus by then
(`TestHTTPIngress_WebSocketFindableOnceListening`). The connector takes automatic subscriptions off the bus before
`OnShutdown`, waits for the requests in flight on them for half of the shutdown budget, and then cancels them. An
automatic relay would hold back the `go-away` until its calls in flight complete, while clients keep opening
connections, and would cancel those calls when half of the budget is spent rather than let them finish within the drain.
Off the bus for the whole drain, they would reach and find none of the replica's connections, neither those yet to get
their `go-away`, spread over the drain, nor those whose clients are yet to reconnect, and events would be lost at every
deploy.

A connection that is draining takes calls until its client replies to the `go-away`, which the client does once it has
another one, and for 2 seconds more (`socketOverlap`). Do not end it a few seconds after the `go-away` instead: when
the client takes longer to reconnect, events reach neither connection, and the client, which has had a connection open all
along, cannot tell. Only the op code `Res` counts as the reply, since a client that does not know `go-away` may answer it
with an error.

The new connection has the labels of the old one by the time that it opens, so its client goes on as if nothing
happened, and does not ask the application for them again. The client names the old one as it opens the new one, at
`/sockets/connect?alloc=<allocation>&replaces=<address>`. Before the replica that it connects to accepts the upgrade
(`takeOverSocketLabels`):

1. It asks the replica that holds the old connection to hand it over (`HandOverSocketLabels`).
2. That one gives the labels to the new connection (`InheritSocketLabels`), which has them once it answers.
3. If the labels of the old connection changed meanwhile, it gives them again. If not, it has the new connection get later changes too,
   under the same lock, and answers.

`/connected` then tells the client that the new connection has them, with the address.

- **They go to whoever has the address, if the user is the same.** The address is as secret as the ID in it, and the
  ingress tells it to the client alone. Do not ask the client for a key of its own besides. A page has both in its
  memory, so whoever gets one gets the other. The address goes in a query, which a proxy may log, but the connection
  that it names is soon gone. A page whose user signed in since starts over.
- **No one else knows the new connection until it has the labels** (`socketCatalog.awaiting`). `FindSockets` does not
  list it, and events and changes of labels do not reach it, other than those that the replica of the old one passes on.
  Do not catalog it before: a label that the application sets on it would be replaced by those of the old one. Nothing
  is missed, as the old one has every change in the labels or passes it on, and gets the events. With the labels, it is
  cataloged under the lock under which it ceases to be awaiting, so that no change that is passed on misses it.
- **`KillSockets` misses it.** Do not have it look among the connections that are being opened, or among the
  allocations, or have the replicas pass it on. An allocation has no labels, and a connection that
  waits for its labels has them only in part, so this would work for some selectors and not for others, and each of
  these lists adds an order of events in which it fails. An application that is to end the connections of a user calls
  the clients with an event, and they close. An event also reaches a client on its old connection, for the 2 seconds
  after it moved. A connection grants nothing by itself: a client makes its calls over HTTP, and is accepted anew each
  time that it connects.
- **The new connection has the labels before the old one passes a change on.** So no change arrives ahead of them. Do not return
  the labels as the answer to a request for them instead. The old one then does not know when the new one has them, and a change
  that it passes on can arrive first. To make those changes later, the new one has to tell which of them the labels include, and
  an older change that it makes again undoes a newer one.
- **A change by a selector is passed on whether or not it changed the old connection.** A multicast reaches the two replicas at
  different moments: that of the new connection can have handled it before the connection had the labels, and that of the old one
  after it handed over. So a replica that gets such a change has those that hold the successors of its connections make it too, with
  the same selector (`RelabelSockets`). They judge by the labels that the new connections have by then, and not by those of the old
  ones, which can name a room that the client has left. It is one call to each such replica, and not one for each connection, of
  which a replica that shuts down has many. It is only for connections that took over from the replica that calls.
- **Whom to pass a change on to is remembered for 12 seconds after the handover** (`socketCatalog.handedTo`), whatever becomes of the old
  connection, which can drop at any time. This covers the handshake of the new one and a replica that lags by the overlap. A change
  that is passed on without need does no harm.
- **The old connection goes on to change its own labels as well.** The new one can fail to reach the client, which then stays on the
  old one.
- **Changes of which each is made once the one before it was answered by every replica take effect in this order,** also while a
  connection is being replaced (`TestHTTPIngress_HandOverSocketLabels`, `changes_in_order`). Changes that overlap can take effect in any
  order, and one that a connection gets both ways can be made again after another one, so that each label has the value of one of
  them. A change is lost only if one replica lags the other by more than the time that a handover is remembered.
- **A change that cannot be passed on is an error,** other than by `socket_gone`, which tells that the attempt to replace the
  connection failed. A replica that does not take the call may hold the new connection all the same, and the caller can make the
  change again. This is about what a replica passes on. Of the replicas that a multicast is to reach, the caller does not learn
  which one did not get it.
- **A call to `LabelSocket` with the old address labels the new connection too,** for as long as the old one takes calls. The
  client may have sent it just before it moved.
- **Nothing else depends on the handover.** The old connection goes on as before, whether or not the new one opens, and the next
  attempt gets the labels anew. An attempt that the client gave up can go on after the next one, so the old connection keeps the
  addresses of all of them and passes changes on to each. The client gives up the old connection only once it heard of the new
  one.
- **A connection that cannot have the labels opens without them,** such as when the old one is gone, and `/connected` says so
  (`hasTakenOver`). Its client then takes itself for disconnected, and starts over. Do not refuse the upgrade instead: a browser
  does not tell a page why a WebSocket failed, so a client whose old connection is dead, but that did not notice, would try for
  as long as it does not.
- **It has another address then** (`socketCatalog.giveUpLabels`). The old one can have it as a successor all the same,
  if only the answer was lost, and would pass changes on to it, whose client starts over and does not know of them.

Events are not passed on. The new connection has the labels before it opens, so it gets its own.

After a drop there is no old connection to ask, and the client has the application label the new one. If it cannot, it closes it and
connects again. Do not have a client keep a connection without its labels on trial beside another one: either could turn out to be the
client's, and the client could not tell whose labels it goes by.

The 2 seconds are for an event that is under way as the client moves. A replica picks the connections of an event when it
gets it, and two replicas get it at different moments. Without the overlap, the client's new replica could handle an event
before the client connected, and its old one after the client left. The bus waits less for a replica to take a request, an
ack timeout of 300 milliseconds by default, so a replica that lags by more has missed the event as far as its sender can
tell. The client drops the repeat of an event that reaches it on both. This makes a loss unlikely rather than impossible,
as a message can also be lost on the bus.

Until the end of the overlap, the catalog treats the connection as any other. `FindSockets` marks it as `Socket.Draining`,
so that a gateway can pass over a connection that a shutdown may cut off in the middle of a long call. After it, the
connection takes no new calls, `FindSockets` leaves it out, and the writer closes it with `1001` once no call is pending,
which it checks as each call completes, so no timer polls it. Do not close it while calls are pending: the reply of a
worker's long task comes back on the connection that sent it, so the call would fail with `severed`, and the foreman would
run the step again, for every long task at every reconnect. A caller that still holds the old address gets `socket_gone`, and
looks the client up again.

A client that does not reply within a minute (`socketReplaceTimeout`), or by the deadline of a shutdown if that is sooner,
such as a page that is frozen, loses the connection, with the calls pending on it. The minute keeps a client that ignores
`go-away` from staying connected longer than its credentials are good for. Once the client has replied, only a shutdown
cuts off the calls that are pending.

A connection has an address of its own, the host `ext-<conn>.id-<ingress>.http.ingress.core`, which the catalog
reports as `Socket.Address`. The connector routes the request to the ingress replica by its `id-` segment and
drops the `ext-` segment, and the relay reads the connection ID from that segment of the `Host`
(`connector/CLAUDE.md`, "`ext-` segments carry data past routing"). The whole path and query are the client's, so a
request needs no subscription per connection, and a `..` in the path cannot reach another connection, since the
connection is not in the path.

The relay owns port `:435` on every host, without a queue, so each replica receives every request to the port, whichever
microservice's host it names. A request to a connection names the replica by its `id-` segment, and reaches it alone.
Any other is an event, which each replica relays to its own connections that match the event's selector. An event
without a selector, or whose selector names no label, is a `400` from each replica. Do not answer it with nothing
instead: the event would reach no one, and its sender would not know. The cost is that a function or a web handler on
`:435` does not work beside the ingress, since the `400` of a replica often comes before its answer, and a unicast takes
the first.

A call to remote clients is an outbound event of the microservice that wraps them, a wrapper, on port `:435`: it is
declared where it is fired and served elsewhere, and so has no handler, no required claims and no time budget of its
own. Who may send it is for the wrapper's own endpoints to say, such as a function with required claims that fires the
event. The port marks the event as one for remote clients, and keeps its traffic apart on dashboards. The path that a
client serves is the event's route as declared, with nothing rewritten, so an event `OnAreYouBusy` that is to reach
`/are-you-busy` declares that route. A request to one connection whose address is known goes through the generated
`RelayToSocket`, with `ForHost(address)`.

The wrapper fires an event with its generated multicast trigger, and the option `httpingressapi.Select` names the labels
of the clients that it is for. The selector travels in a header, encoded as a query, since a header holds only ASCII and
the value of a label is any text. The ingress strips the header, as it does every one of the bus, before it relays the
event (`relayEvent`). Each replica relays the event to all its matching clients in parallel, and answers with the reply
of each as soon as it has it (`connector/CLAUDE.md`, "A handler can send several answers"), so a slow client holds up
only its own reply. Do not move the selection into the connector, such as by having `Publish` recognize port `:435`:
every connector would then know of the ingress and its labels, and with the relay on `:888`, where a control endpoint
has to be, every microservice could send to every user's browser.

- **Every reply names its client,** by `Microbus-On-Behalf-Of`, the address of the connection, an error included, since an
  error of one client says nothing of the others. The caller can call that address. The header is set by the ingress, whose
  reply it is, and one that a client sends is stripped.
- **A client that is gone is left out,** told by `socket_gone`, since the event did not reach it. After `severed`, the
  client may have done the work, so the caller gets the error. A replica whose clients all do not match, or are gone,
  answers with nothing.
- **A client drops the repeat of an event itself.** One that replaces its connection holds two for a moment, and gets
  the event on both, on one replica or on two. Do not have a replica pick the newer of the two that it holds. It does
  not see those of the other replicas, so the client has to tell repeats apart anyway, and the newer one may have opened
  at the ingress and not at the client, which would then miss events until it gives up on it. The copies have the same
  `Microbus-Msg-Id` (`socket.relay`), and the client answers the second copy with a `Nop`, which the caller skips.
  The ID is a hash of the sender's host, instance ID and message ID, which are the same in every replica's copy, while
  one that each replica made up would tell the client of two events. The message ID alone would not do, since it is
  short and unique only among the requests in flight of the instance that sent it, and the hash keeps hostnames of the
  application from the client. Do not have the replicas tell each other of a client's connections instead: an event
  could reach the old connection while the word was on its way.
- **The ingress does not pick one of many clients,** such as a worker for a step. A caller that sends work to one finds
  them with `FindSockets`, picks one, and calls its address. Returning after the first reply of an event is not that: every
  client got the event, and does the work.
- **An event is for the clients that act as its host,** whatever its selector. This is what keeps a microservice from
  pushing to the pages of another one, by a label that they have: NATS lets it publish events under its own hostname,
  and under that of another only if its source code fires them (`cmd/gencreds`). A client also serves paths that mean
  something to its own wrapper only, and a page can be connected to several. The catalog has no such filter, since any
  microservice can call it for any connection.
- **A name or a value that is not valid fails the event before it is sent,** in the caller, by `Select`. That a selector
  names no label is for the ingress to refuse, whoever wrote the header.

Other than `LabelSocket`, the catalog acts by selector, never by connection, since an application knows the labels of
its clients rather than their connections, which can be gone by the time it acts. Every replica subscribes to the
catalog without a queue, and acts on its own connections, so a gateway calls it with the multicast client to wait for
all of them, and treats a replica that fails to answer as an incomplete list rather than as missing connections. The
unicast client returns once the first replica answers, while the others may still be at work. A selector that names no
label is refused, and matches nothing (`matchesSelector`). Do not have it stand for all: `KillSockets` would drop them
all by a mistake. Nothing reports the number of connections changed: a replica that does not answer in time is left out
of it, and the two connections of a client that reconnects count twice, so it would be a lower bound that callers took
for an exact count.

The catalog's routes carry no path arguments: the selector goes in the body. Path arguments make a route readable to
external REST clients, and the catalog is reachable only on the bus, where a functional endpoint's arguments travel in
the query or body anyway. Each route is its handler's name in kebab-case. The WebSocket parts of the API are named after
the socket, one capital to a word, as `FindSockets` and `SocketSelector`, rather than with a prefix of capitals such as
`WS`, and so is the fault code `socket_gone`. The configs, which operators read, keep "WebSocket" in full.

`LabelSocket` and `SetSocketLabels` replace the values of the labels that they name, so that a page moves to another room in one
step, and the caller need not know the room that it leaves. An empty list removes the label. Do not offer one call that takes labels to add and labels to
remove instead: the caller would have to know the old room, and the two arguments are of one type, so the compiler would not
catch one passed for the other.

`SocketLabels` are a connection's labels and `SocketSelector` picks connections. They are two types over the same
`map[string][]string`, so that the compiler catches one passed for the other, as in `AddSocketLabels(ctx, selector,
labels)`. On a connection, several values of a label are all of them, and in a selector any one of them. A value is text,
and nothing else: labels match by text, so a number, a bool or a type that writes itself as text would only add ways to
write one value, such as `1e+21` for a large float, or a `String` and a `MarshalText` that differ. Do not take `any`
for a value to spare a caller the braces of a single value or a call to `strconv`. `Select` takes names and values as
strings in pairs, and a name given more than once takes any of its values, as `url.Values` adds them.

A value is any text in UTF-8, not empty, without control characters: text that is not UTF-8 cannot be written in JSON, and
a control character would reach the logs. Values match byte for byte. The ingress does not normalize them, which would
change values that the application compares, so an application normalizes the text that users type. Their `Validate`
method is the one place that the rules of names and values live: `dv8` calls it on the input of every catalog endpoint,
and the relay and the edge call it themselves. Inside the ingress, labels are indexed by name and value, and a lookup
starts with the smallest bucket of the selector's names.

The metrics of the connections have the hostname that the client acts as for a label, which the application gives to
`AllocateSocket`, and no other label of the application, whose values can be without number, such as `room`. A gauge keeps
its last value, so the ingress goes on recording a `0` for a hostname whose clients are all gone (`countByHostname`), and
once more after the drain of a shutdown. A counter that appears with a `1` shows no increase in Prometheus, so the ingress
has each reason for which a connection can close start from `0`. The dashboard `setup/grafana/dashboards/websocket-overview.json`
reads these, and for the calls to clients, the requests that the connector counts on port `:435`.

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
a message, and fails only the call that it replies to (`socket.receive`). The call fails as soon as the limit is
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
- Every reply has `Microbus-Op-Code`, as one of a microservice does: `Res` for a response, `Err` for an error, whose
  body is `{"err":{"error":"message","statusCode":404}}`, or `Nop`, without a body, for a request that the client got
  already on another of its connections. The ingress drops a reply without one, or with another, which leaves room for a
  client to send others later, such as `Ack`. The call then times out, so what it drops and why is in the debug log, for
  whoever writes a client.
- A message split across multiple chunks repeats its HTTP start line and headers, with
  `Microbus-Fragment: index/count` and a `Content-Length` for that chunk, as bus fragments do. Indexing starts
  at one. Chunks for different IDs can be interleaved. Reassemble the full body before invoking the handler or
  completing the reply. A partial reply is released when its call ends.
- Ingress-originated requests carry `Microbus-Time-Budget` as the remaining milliseconds at the first chunk.
  The worker applies the budget locally. Ingress uses RFC WebSocket ping and pong frames for liveness.
- A request's `Host` is the connection ID. An application request names no port, meaning the default, as HTTP
  leaves out a default port. A control request names port 888, as `Host: <conn>:888`, where Microbus keeps its control endpoints.
- `POST /connected` is the first message on every connection, ahead of a `go-away` too. Its body is
  `{"address":"...","hasTakenOver":true}`: the address of the connection, and whether it has the labels of the
  connection that it replaces. It needs no reply.
- `POST /go-away` means the connection is draining. The client opens another connection, as below, keeps reading and
  serving the old one, and replies to the `go-away` with a `Res` on the old one once it has the new one. Shortly after, the ingress sends no new requests on the old one, and closes it with `1001`
  once those pending are answered. The ingress spreads its `go-away`s over time itself, so that the clients of a replica
  do not reconnect at once. It sends `go-away` ahead of requests already queued, which can therefore arrive after it. A
  client sends only replies, and the ingress drops any other message.
- Requests are not cancelled, as on the bus. A call whose time budget expires fails at the ingress, which drops
  the client's late reply, and the client applies the same budget to the request.

Chunks are split and reassembled by the `httpx` fragmentors the bus uses, so a chunk is framed exactly as a bus
fragment is, and the reassembled message takes its start line and headers from the first chunk. The ingress
keeps only what the bus does not need: the round-robin order of writes. The writer rotates across ready messages
after every chunk, and puts `go-away` ahead of them. `/connected` is written before the writer looks at its queue, rather than
queued, since a drain that starts during the handshake puts its `go-away` in front.

`go-away` is a request rather than a message type of its own, so a client receives one kind of message and handles
control requests with the router it uses for the application's. The port is in `Host` rather than in the path
because only the ingress sets `Host`, while the path of an application request comes from the gateway that sent it,
so a gateway cannot send a control request through the relay. The name follows HTTP/2's and gRPC's `GOAWAY`, which
means the same: start nothing new on this connection, open another, and let what is in flight finish.

A client serves only those two ports, which keeps remote clients simple. A caller reaches the default one through the
`:435` relay, which passes on the path but never a port, and only the ingress sends to `:888`. A control action that an
application wants on a connection is an endpoint of the ingress, as `KillSockets` is, rather than a request a
gateway relays to the client.

The ingress does not limit the load a connection brings. Nothing caps the connections, the requests in flight on a
connection, or the bytes it queues and reassembles, and socket messages do not count against `RequestMemoryLimit`
as REST request bodies do.

The heartbeat tells a client that is gone from one that is slow. A client is there if something was read from it since
the previous ping. Do not take a chunk that was written for such a sign: it only reached a buffer of the kernel or of a
proxy, so a client that lost power would stay connected for as long as it gets an event now and then, and `FindSockets`
would offer it for work.

A ping can do harm, though. A client reads its socket in order, so the pong waits behind the data already on its way,
and a client that reads steadily on a slow link answers late while a large transfer drains: one at about 90 KB/s with a
megabyte in the buffers takes more than the pong timeout. And the library closes the connection itself when the write of
a ping times out behind a full buffer. So the ping is left out if a chunk was written since the previous one
(`socket.ping`), for as long as there is more to write, and after that twice in a row, which gives the buffers a minute
to drain. A client that is gone is found after about 100 seconds, whatever it is sent. While there is more to write, a
client that stops reading takes no chunk once the buffers are full, and is pinged. A writer that is stuck holds the
library's lock for writes, so the ping then waits for the lock, which times out without closing anything, and the
heartbeat closes the connection. Whether a call is too slow is its time budget's to say, not the heartbeat's.

The chunk size (64 KiB), the ping interval (30 seconds), the pong timeout (10 seconds) and the handshake timeout (10
seconds) are constants rather than configs, because no deployment is expected to tune them.

A connection that its client has replaced is closed with a close frame, of the status `1001` (`closeDrained`). Any other
close comes without one, which the client sees as `1006`, a dropped connection: a failure, a missed heartbeat, a drain
forced at its deadline, or `KillSockets`. The closing handshake runs on a goroutine of its own, because the WebSocket
library waits up to five seconds for the client's own close frame, and the client sends it only while it reads. The
connection's context is canceled only once the frame is sent, since a read whose context is canceled closes the
connection without it. So the start of a close is marked apart from the context: the phase `phaseClosing`, by which the
catalog stops reporting the connection, and a `closed` channel, which ends the calls pending on it, both set at once. The
writer writes nothing after that. A forced close, `terminate`, is not held back by a closing handshake under way: it keeps the
first reason but always cancels and closes the connection, so the drain's deadline cuts short a client that never
answers the close frame.

`KillSockets` does not tell a client whether to come back. The client connects again, and the function of the
application that accepts it decides, as it does each time. Do not have a status, such as `1000`, tell the client to stay
away: one that is dropped by a label which it has just left would be gone for good. Nor send a `go-away` first, by which
a client keeps its labels, and goes on as if nothing happened.

A connection stays open at most `WebSocketMaxLifetime`, an hour by default, at the end of which the ingress drains it alone,
as it drains them all at shutdown. A timer of each connection, started as it opens, sends the `go-away`, and the drain
starts another that drops the connection if its client does not replace it. The lifetime is from 1 second to 24 hours, and at least a minute outside `LOCAL` and
`TESTING` (`socketLifetime`), since a lifetime of seconds is only for trying out reconnects, and in production it would
have every client reconnect all the time. The rule of a config is the same in every deployment, so the minute is applied
rather than validated. There is no setting for "no limit". Without a limit, a connection could outlive what authorized it: the application checks
the user when it allocates the connection only, and the labels that it assigned would keep
delivering pushes to a user whose access was revoked. They are a means to find a connection, and not a
security boundary, as the rules tell an application. Long connections also stay on the replicas they opened on, so new replicas after a scale-out or a
deploy get no share of them until they reconnect. Each connection's lifetime is shortened by up to a tenth at random,
or the connections opened together, say during a deploy, would expire and reconnect together. A connection takes the
value in effect when it opens.

During the drain of a shutdown the ingress refuses new upgrades with a `503`. It checks before it claims the allocation,
and again when it adds the connection to the catalog, since the drain may start in between, and accepting the upgrade
then would only close it again.

The connections drain beside the HTTP servers, to the same deadline (`drainContext`): the shutdown budget less
`shutdownReserve`, or `drainTimeoutNoDeadline` when the shutdown context has no deadline. In `LOCAL` they have only a
second (`socketDrainTimeoutLocal`), since there is no other replica for the clients to move to, and a page left open
would hold up every restart of the application. One after the other, the two drains would split the budget, and the
listeners would keep accepting requests for the whole drain of the connections.
Neither waits on the other: `http.Server.Shutdown` does not wait for hijacked connections, and an upgrade still in
the middleware chain is an ordinary request in flight, which the catalog refuses once the drain has started. The drain sends
each connection its `go-away` at a random moment of the first half of the time left before the overlap, rather than all at once, which would have every client reconnect to the replicas that are left at the same moment, and also when a `go-away`
of the connection's lifetime is due later. The spreading is the ingress's, rather than a moment that each client picks,
so that a shutdown can bring a `go-away` forward. The second half leaves the clients told last time to reconnect
and to complete their calls. A client that never replies, such as a page that is frozen, or any if no other replica is
there to take it, holds the drain up to the deadline, or until its minute is over. The drain ends `shutdownReserve` before the shutdown's budget, so the shutdown's context does not end with
it. A connection still open at the deadline is closed without a close frame, so a deploy cuts off a call to a client
that runs longer.
Set `MICROBUS_SHUTDOWN_TIME_BUDGET` and the process termination grace period to accommodate longer drains.

A call that the client does not answer fails with a fault code that tells the caller, the upstream microservice, whether
the work may have run:

- `socket_gone`, a `410`: the request did not reach the client. The connection is unknown, closed, or closed before
  the ingress started writing the request's last chunk. A connection's address never comes back, since a client that
  reconnects gets another, so sending the request to it again cannot succeed: the caller looks for the client's new
  connection, or for another client. It is the ingress's own code.
- `severed`, a `410`: the connection closed once the ingress had started writing the last chunk, before the reply. The
  client may have done the work, and may still be doing it, which is what the code means anywhere else.
- A `504`, with no fault code: the budget ran out while the ingress waited for the reply.

A `410` without a fault code is the client's own answer. The code, and not the status, is what a caller can rely on, so
the relay must never pass on one that a client sends: a client that could raise `severed` would have the foreman send
its step again.

Do not give the first two a 5xx status, `severed` included, which is a `503` elsewhere. The connector logs a 5xx as an
error, a `503` included, in each microservice that returns it, so a client could fill the error log at will by
disconnecting, and every deploy and every connection that reaches its maximum lifetime would add to it. Nor `undelivered` to the first: the relay is
a handler, and the connector clears that code from the error a handler returns.

When the ingress replica that holds the connection is gone, no relay is there to answer, and the caller gets
`undelivered` from its own connector, which almost always means the same as `socket_gone`.

The foreman does not read `socket_gone`, so whether a client that is gone fails a step is up to its task
(`coreservices/foreman/CLAUDE.md`).

Headers over the protocol's limit fail with a `431` and no fault code, since the same request would fail every time.

A client says itself that its reply is an error, with the op code `Err`, and the relay returns that error, so the caller
gets it as it does that of a microservice: from a typed call, and passed on by a gateway to the foreman. Do not infer an
error from the status or the body of a reply. A `404` can be the answer that a caller asked for, and every caller would
have to guess alike. A reply with the op code `Res` is an ordinary response, whatever its status.

The relay builds the error from what the client sent rather than return it as it is (`socketReplyError`), since the
client is not trusted. It leaves out the fault code, for the reason above. The public properties, whose names end with a
bang, are kept, though the ingress shows them to an external client of the caller: that one sees the message of a 4xx of
the client too, and none of them can pose as the message, the status or the fault code of the error. The status is a 4xx
or a 5xx, and the size is bounded, to that of the errors which Dwarf reads over HTTP. The status comes from the body
alone, and is a `500` when the body has none, as on the bus, where the caller's connector reads an error's status from
its body and not from the status line. Falling back to the status line would make two places to look for it.

A client's 5xx is logged as an error and, unless it is a `503`, forces a trace, as that of a microservice does. It tells of a failure, and PROD
exports the spans of a failed step only if its trace is forced. A client cannot set it off on its own, since it can only
answer a call that it was sent.

Clients do not acknowledge requests, so the attempt to write the last chunk is the ingress's boundary between "did not
reach the client" and "may have run". The call is marked once the chunk is encoded and before it is written, since a
client can reply before the write returns. It is marked under the lock that marks the connection closing, and no chunk is
written once the connection is closing, since it could reach the client after its call was reported as `socket_gone`
(`TestHTTPIngress_WebSocketClosedWhileWriting`). A close that comes after the mark finds the call sent, and reports it as
`severed`, whether the chunk then goes out or not. The boundary is not exact in either direction: a write that fails may still have delivered some of
its bytes, and one that succeeds does not prove that the client read them, so both are reported as "may have run". Asking
clients for acks, as bus responders send, would make it exact, at the cost of an ack timer and its state in every client
library.

### What a WebSocket client implements

A client library, in any language, is a small HTTP server on a socket it dialed. What it must do, all of it described
above:

- Connect in two steps: call the function of the application that accepts the client, authenticating as it requires, and
  open a WebSocket at `/sockets/connect?alloc=` of the ingress with the `allocation` that it returns, and the
  subprotocol `microbus.v1`. An allocation opens one connection, so start over at every attempt. Stop when the function
  refuses the client with a `4xx`, other than a `404`, a `408` or a `429`. The ingress answers a `404` while the
  microservice is down, so do not take it for final, or a page is lost for good over a restart. If the WebSocket fails,
  or anything else, try again after a while.
- Wait for the `POST /connected` of the new connection, and take its address from it. The connection is the client's from then
  on. Pass the address with each call of the application that is to label the client.
- Reconnect when the connection drops, whatever the status. The function that accepts the client decides whether it may
  come back. How a connection closes that was replaced does not matter. The application can drop it by a label that the
  client has left.
- To replace a connection, add `&replaces=<address>` with its address to the URL of the WebSocket. If `/connected` says
  `hasTakenOver`, the new connection has the labels of the old one, and the client goes on. If not, or after a drop,
  close the old one if it is still open, have the application label the new one, and load what is new. If that fails,
  close the connection and connect again after a while, which grows until the client is labeled. If a new connection
  cannot be opened, stay on the one that it was to replace.
- Read continuously. The WebSocket stack answers the ingress's pings only while the client reads, and a client that
  stops is closed by the heartbeat.
- Serve requests on two ports: the default one, which `Host` names with the bare connection ID, for the application's
  requests, and `:888`, which `Host` names as `<conn>:888`, for the ingress's control requests: `POST /connected`,
  above, which needs no reply, and `POST /go-away`. A control request has no time budget. On a `go-away`, replace the
  connection, once the client is done asking for its labels. Keep reading and serving the old one, including requests
  that first arrive after the `go-away`, and reply to the `go-away` on the old one, with the op code `Res`, once
  `/connected` arrived on the new one. The ingress sends requests to the old one until shortly after, and closes it once
  every request on it is answered. It drops one that has no reply to its `go-away` within a minute, or by the deadline
  of a shutdown if that is sooner.
- Leave a connection that was replaced open until the ingress closes it, also if the one that replaced it drops, or is
  replaced in turn: the client may have to reply on it to a long call. So a client can have more than two for a while,
  as many as it has calls from before. While it is disconnected, it answers new requests on these with a `Nop`.
- Reassemble a request sent in chunks (`Microbus-Fragment: index/count`), whose chunks may interleave with other
  requests' chunks. Do so for each connection apart, since another connection can bring the chunks of the same request.
- Claim the `Microbus-Msg-Id` of each request once its last chunk is in, before handling it, in a cache that the sockets
  of the client share. A client that reconnects can get the same request on its old connection and on its new one, under
  the same ID. Handle the one that is complete first, and answer the other with `Microbus-Op-Code: Nop`, whether or not
  the first is done. Do not answer before the last chunk, since the ingress drops a reply to a request that it is still
  sending. Remember the IDs of the last requests, such as 1,000. Do not remember them for a time, since a page that is
  suspended between the two copies gets the second one whenever it resumes, nor only while one connection replaces another:
  the first copy can come before the `go-away`, and the second after the next.
- Answer each request with exactly one HTTP/1.1 response carrying the request's `Microbus-Msg-Id`, and
  `Microbus-Op-Code`: `Res`, `Nop` for a repeat, or `Err` for an error, with the error in the body as
  `{"err":{"error":"message","statusCode":500}}`. Send a body over 64 KiB in chunks, each WebSocket message at most 96
  KiB with a header block of at most 32 KiB. A reply in a message over that fails its call with a `502`.
  `Content-Length` is optional.
- Apply `Microbus-Time-Budget`, in milliseconds, to the request. A reply after it has run out is dropped.
- Send nothing over the socket but replies, and make its own calls over HTTP. The ingress drops anything else.
