# http.egress.core

## Design Rationale

### The handler releases each connection

`MakeRequest` closes the body of the remote server's response as soon as the round trip succeeds, by `defer`, so every path
releases the connection: a full read, a decoder that fails early, and a writer that fails part way. The connector
cancels the handler's context once the handler returns, which also tears down an unread connection, but egress
cleanup should not depend on when or whether that happens. A body read to EOF returns its connection to the pool
for reuse. A body closed early is drained by the transport, within its own small limits, and is either pooled or
closed.

### A retired client closes every connection it dialed

`OnStartup` builds the client, on a transport cloned from Go's default, unless the application replaced it, so that its
timeouts are Go's and the transport is the egress's to extend with the dial guard and the proxy check. It sets no
`Client.Timeout`: a request is bounded by its caller's deadline, which `MakeRequest` attaches. Go keeps only 2 idle
connections per host, which suits a client of many hosts. The egress is the one client of the whole application, and is
often busy with one host, so it lets a host take all the idle connections: with 2, and 80 concurrent HTTP/1.1 requests,
45% of the requests dialed.

The connector drains the handlers in flight, and cancels those that outlast the drain, before it calls `OnShutdown`. A
canceled request's connection can still be busy when `OnShutdown` runs, and a handler that ignores the cancellation can
outlive the drain and `OnShutdown` too. Closing the idle connections when the shutdown hook runs, or when each request
completes, does not bound this. Go's HTTP/2 transport closes only the connections that are idle at the moment of the
call, and when a request is canceled `Do` returns before the transport resets and forgets the stream, so the connection
is still busy when the caller looks and becomes idle later with nothing to close it.

The client therefore owns its connections rather than inferring their state. It wraps the transport's dialer to
track every connection it dials, and counts the requests in flight between `acquire` and `release`. `OnShutdown`
retires the client, and once a retired client has no requests in flight it closes its idle connections and then
closes every tracked connection that is still open. No request can be using them at that point, so the close does
not depend on the transport's internal bookkeeping, and it also covers a peer that never acknowledges a stream reset.
Closing the idle connections first keeps the transport's pool consistent for a request that starts on the retired
client right after, and it cancels dials that no request still waits for, so a dial left over from a canceled
request does not add a connection after the close.

The check that no request is in flight and the closing happen under one lock. Checking first and closing after releasing
it would let a handler accepted before shutdown acquire the client in between and be handed one of the connections about
to be closed, failing its response part way. A request that acquires the client meanwhile waits for the close to finish,
and finds only live connections or dials new ones. The tracked connections are the raw dialed sockets, with TLS layered
above them, so closing them under the lock does not block on the network.

The dialers are always the egress's own. Go dials a direct https request with the `DialTLSContext` or `DialTLS` of the
transport, when it has one, and not with its `DialContext`, which would leave the connection neither checked by the guard
nor tracked. The transport therefore drops those that an application gave Go's default transport. An application can rely
on such a dialer, such as to pin certificates, so `OnStartup` logs a warning rather than drop it silently. It is not an
error, since the certificates are still verified.

### Errors leave out the URL outside LOCAL and TESTING

An error of Go's HTTP client quotes the URL of the request, whose query, and sometimes path, carries a credential in
many APIs. The error is logged, recorded on spans and returned to the caller, from where it can leave the application,
such as in the reply of a failed tool. Errors therefore name only the hostname, and the span of the request leaves out
the path. In LOCAL and TESTING they keep the URL, which a developer needs to see what failed.

The errors of parsing a proxied request or the `Location` of a redirect quote them too, so `readProxiedRequest` and
`remoteError` follow the same rule. Only the text of Go's error tells the latter apart, and
`TestHttpegress_FailedRequest` fails if Go rewords it.

The client refuses a URL that does not parse in the caller's process, with a `400`, whose message the HTTP ingress shows to
external clients. It cannot tell the deployment, so its error leaves out the URL in all of them. It does not wrap Go's
error either, whose reason can quote part of a password, as in `invalid port ":secret" after host`. The hostname is there
only if it is well formed and the URL has no `@`: where a password holds a `/`, what precedes it looks like a hostname.

A request that fails before there is a response is a `502`, as is a body that fails to read, so that a caller can tell
a remote server that is down from a failure of the egress. An error with a status of its own, such as the `403` of a
refusal, keeps it, and one that ends the request's context stays without a status, so that the connector gives it the
`504` of a time budget that ran out.

`MakeRequest` does not force the trace of an error. The connector does, for those that are failures, and a refusal is not
one: a client can cause it at will, by the URL that it gives to a microservice that fetches it.

### The headers of the bus stay on the bus

A microservice that forwards the headers of its incoming request would send the caller's access token, in
`Microbus-Actor`, to the remote party. In the other direction, a server that sends `Microbus-Fragment` would have the
caller's connector wait for fragments that never come. `MakeRequest` removes the headers of the bus from both. It cannot
do the same for `Cookie` or `Authorization`, which a caller also sets on purpose for the remote party.

### A redirect to another host carries no `Referer`

Go's HTTP client gives each redirect a `Referer` with the whole URL that led to it, other than its user and password. An
API can take its key in the query and redirect to another party, such as a file host, so `checkRedirect` removes the
`Referer` when the host changes. One that the caller set is kept, since the caller chose what it tells.

### The client refuses what it cannot pass on

`Do` serializes a request with `WriteProxy`, which loses two things that `http.Client` honors. It writes the request's
`Host` in place of the URL's, so the egress would connect to another server than the one the URL names, with the
request's credentials. The client returns an error for such a request: it has no way to reach one host while naming
another. It also leaves out the user and password of the URL, which the client therefore sends as basic authentication.

### Response headers fit a message

The connector sets aside 64KB of each message for headers, and repeats a response's headers in each of its fragments. A
response with more would fail to publish over NATS, and its caller would wait out its time budget. The egress limits the
headers it reads to 32KB, over either transport, so that the caller gets a `502` at once. The HTTP ingress has the same
limit for requests, so headers that came in through one can go out through the other. A `101` is refused
for the same reason: the bus cannot relay the connection, which would be read until the deadline.

### Redirects are followed with the body

Go's HTTP client follows a `307` or a `308` of a request with a body only if the request has a `GetBody`, and returns
the redirect itself otherwise. `http.ReadRequest` sets none, so `readProxiedRequest` adds one that parses the proxied
request again from its bytes, which happens only when a redirect needs it. A request that arrived in fragments is first
read into one buffer of its size. `httpx.ReadRequest` would hand back a body that can be read again, but it refuses
trailers and gives a chunked body a length, and the egress sends a request as its caller framed it.

### Compressed responses are decoded

The egress asks for `br`, `gzip` and `deflate`, in that order of preference, and decodes a response sent in any of them,
so its callers get a plain body without `Content-Encoding`. It prefers `gzip` to `deflate`, whose format servers
disagree on. The coding is matched regardless of case, and `x-gzip` is read as `gzip`, as RFC 9110 asks of recipients. A
`deflate` response is read as zlib when it begins with a zlib header, the format RFC 9110 gives `deflate`, and as raw
deflate otherwise, which many servers send instead. A response with any other coding, or a list of codings, in one
header line or several, is passed on as it arrived, with its `Content-Encoding`. A body that fails to decode is the
server's error, a `502`.

The egress asks for compression, and decodes, only when the caller did not set `Accept-Encoding` or `Range` itself, and
the method is not `HEAD`, as `http.Client` does. A caller that set `Accept-Encoding` asked for the coding it gets, so
its response is passed on encoded. A response to a `Range` request is a slice of the representation, and of a
compressed one when the server compresses, which no decoder can start in the middle of, and whose `Content-Range`
would count compressed bytes. A `HEAD` request is sent without `Accept-Encoding`, so that a server that compresses
only when asked declares the length of the uncompressed body, which is what a caller asking for a file's size usually
wants. A response without a body, to `HEAD` or with a `204` or `304`, is not decoded and keeps its `Content-Encoding`
and `Content-Length`, which describe a body that is not there. Its length is therefore that of the representation the
server selected, which is compressed when the caller set `Accept-Encoding` itself, or when the server compresses
unasked, as RFC 9110 lets it. The body of such a response is not read: over HTTP/2, Go's client gives a `204` or a `304`
that declares a length a body that fails with an unexpected end.

### A request limits its response

The egress holds every response it relays in memory, since the connector buffers a handler's response to publish it, and a
destination is not trusted to keep its responses small. No one size fits all requests: an application can mean to
download hundreds of megabytes from one API, and never expect more than a few kilobytes from another. Only the caller
knows, so the request sets its limit, in the header `Max-Response-Size`, and `MaxResponseSize` is what a request that does
not say gets. It can therefore be low, so that a request that gets much more than its author expected fails instead of
filling the memory. A microservice that wraps one API sets the header on its requests, which makes the limit one per
destination.

The header is read from the proxied request, or else from the message to the egress, which is the only one that the
callers of `Get` and `Post` can add to. It is in bytes, as `Content-Length` is, where the config is in megabytes, as the
other sizes that operators set. One that is not a single positive number, a blank one included, is a `400`, rather than
the default that its caller wanted to change.

A body is counted as it is read, decoded when the response is compressed, so a few megabytes of gzip that decode to
gigabytes are refused once they reach the limit. A response that declares a length over the limit is refused before it is
read, unless it is to be decoded, since its length is then the compressed one. A response to a `HEAD` request, a `204` and a
`304` have no body, so the length they declare is not checked. A refusal is a `502`, as from a gateway that got a response
it could not relay; a `413` would tell the caller its own request was too large.

### Responses share a memory limit

What keeps the process from running out of memory, whatever limits its requests set, is `ResponseMemoryLimit`. It bounds
the bodies of all the responses being read, as the ingress's `RequestMemoryLimit` bounds the bodies of requests, and by
the same rule, `mem.BodiesLimit`: a quarter of the capacity, which by default depends on the memory of the process. A
response that does not fit is refused as one over its own limit is, but the error says that memory is insufficient, since
it may fit later.

The count covers less than the memory it stands for. It is released when `writeResponse` returns, but the connector
still holds the response after the handler returns, while it publishes it, so responses being published are not
counted at all. A brotli decoder allocates a window of up to 16 MB, sized by the stream's header, which is not counted
either. These are known gaps, not design choices.

The body is decoded straight into the response, with no buffer of its own between them. A decoding error, or a refusal,
part way through leaves a partial response behind, but the connector discards whatever a handler wrote when it returns
an error. The decoder is created once a byte of the body has arrived, so an empty body reads as empty whatever its
`Content-Encoding`: the deflate and brotli decoders take an empty stream for a truncated one.

### Destinations are checked where the connection is made, or by the proxy

In any deployment other than LOCAL and TESTING, the egress refuses non-public destinations, to keep a caller from using it to reach internal systems or
the cloud metadata endpoint. A connection it dials directly is checked in the dialer's `Control` callback, on the exact
IP being dialed, which also covers DNS rebinding and redirect targets.

Which addresses count as non-public goes beyond the `net.IP` predicates (loopback, private, link-local, multicast,
unspecified). `isBlockedIP` adds the shared address space of carrier-grade NAT (`100.64.0.0/10`), which Tailscale and
some cloud and Kubernetes networks use internally, and reserved ranges that are never public destinations. It adds
`168.63.129.16` too, a public address by its range, at which Azure serves each machine its platform agent. It also reads
the IPv4 address that some IPv6 addresses carry, and judges the IPv6 address by it: NAT64 under `64:ff9b::/96`, 6to4
under `2002::/16`, and the deprecated IPv4-compatible form `::a.b.c.d`. On an IPv6-only network with NAT64,
`64:ff9b::a9fe:a9fe` reaches the metadata endpoint, yet blocking NAT64 outright would cut such a network off from every
IPv4 site. The local-use NAT64 range `64:ff9b:1::/48` is blocked whole instead, because its operator chooses where the
IPv4 address sits. Reading the embedded address is a few byte comparisons on the destination, no lookup.

An HTTP proxy changes what that check sees. When the environment routes a request through a proxy (`HTTP_PROXY`,
`HTTPS_PROXY`, `NO_PROXY`), the transport dials the proxy, not the destination, and the proxy resolves and connects to
the destination itself. Checking the proxy's IP would refuse every request through a proxy on a private address, which
is the usual place for one, and approve every request through a proxy on a public one, whatever it then reached. The
transport therefore decides per request, in its `Proxy` function, which runs before every request it sends, redirect
hops included. A direct request keeps the dial check. A request sent through a proxy is checked by the host in its URL
instead, and its dial to the proxy skips the dial check: the proxy is trusted to enforce the policy on whatever its
hostname resolves to. Proxy settings come from the operator's environment, not from callers, and `OnStartup` logs the
proxy hosts so an operator can see that the guarantee has moved to the proxy.

The check on a proxied request refuses what can be decided without resolving the hostname: an IP literal that is not
public, `localhost` and names under it, and any host that is not a standard IP address or hostname. That last rule
closes the alternative IPv4 spellings that a proxy or its resolver may accept, such as `2852039166`, `0177.0.0.1` or
`0x7f.0.0.1`: a hostname whose last label is a decimal or `0x` number is read as an IPv4 address by URL parsers, and is
refused. An `http` request also carries its `Host` header to the proxy, and a proxy that routes by it rather than by the
URL could be steered to an internal name behind a public URL, so a `Host` that names another host is checked the same
way. This is a precaution: `http.ReadRequest` gives a proxied request the host of its URL, so the two do not differ. An
`https` request sends the proxy only its `CONNECT` target, and its `Host` header travels inside the tunnel. A hostname
that resolves to an internal address passes, and is the proxy's to refuse. Resolving it here first was considered and
rejected: the proxy resolves on its own and can get a different answer, through split DNS or a record changed between
the two lookups, so the check would cost a lookup per request and guarantee nothing.

The proxy config never proxies loopback destinations, and a sidecar proxy often listens on loopback. Because the dial to
a proxy skips the dial check, a direct request to the proxy's own address would reach it unchecked, so the `Proxy`
function refuses a direct request to any configured proxy address. Both decisions compare one canonical form,
`dialAddr`: the host as the transport dials it, a non-ASCII host converted by IDNA as the transport converts it,
lowercased, with the scheme's default port. Comparing the raw hostname in one place and the transport's converted
address in the other would let a fullwidth spelling of a proxy named by hostname, sent directly by `NO_PROXY`, pass the
request check and then match the dial exemption (`TestHttpegress_DirectRequestToProxyIsRefused`). The proxy addresses
are parsed from the config the same way the config parses them.

The config silently ignores a proxy address it cannot parse, and sends requests directly instead, so a typo in
`HTTPS_PROXY` would quietly drop the policy the operator expected the proxy to enforce. Other than in LOCAL and TESTING, `OnStartup`
therefore fails on a non-empty proxy setting that does not parse. The error names the setting but not its value, which
can carry credentials.

The config is read with `httpproxy.FromEnvironment` at startup rather than through `http.ProxyFromEnvironment`, which
reads the environment once per process, so a restart picks up a change and tests can supply their own config. A refusal
is a `TracedError` with a 403, which the dialer and the HTTP client wrap in a `*net.OpError` and a `*url.Error`.
`MakeRequest` returns it with `errors.Trace`, which keeps the 403 because the errors package inherits the status of a
`TracedError` wrapped further down a chain.
