## HTTP Egress Core Service

Create a core microservice at hostname `http.egress.core` that proxies outbound HTTP requests from the bus to the internet.

Expose one endpoint:

- `MakeRequest` on `POST :444/make-request` - receives a raw HTTP request serialized in binary RFC 7231 wire format in the POST body, executes it against the target URL, decompresses the response, and writes the decompressed response (headers + body) back to the caller.

### MakeRequest Logic

1. Read the proxied request from `r.Body` using `http.ReadRequest(bufio.NewReaderSize(r.Body, 64))`.
2. If the URL has no explicit port, append `:443` for `https` or `:80` for `http`.
3. Clear `req.RequestURI` (required by Go's HTTP client).
4. Set `Accept-Encoding: br;q=1.0,deflate;q=0.8,gzip;q=0.6` to accept all common compression formats.
5. Create a child OpenTelemetry span named after `req.URL.Hostname()`. In `LOCAL` deployment, attach the full request to the span for debugging; in other deployments, only add request attributes on error.
6. Execute the request with the client of the current lifetime, and defer closing the response body as soon as the round trip succeeds. A refusal from the destination guard is a `TracedError` with a 403 inside the client's error, which `errors.Trace` keeps.
7. Decompress the response body if the `Content-Encoding` header indicates `br` (brotli, via `github.com/andybalholm/brotli`), `deflate`, or `gzip`. After decompression, remove the `Content-Encoding` header and set `Content-Length` to the decompressed size.
8. Copy all response headers and the body to `w`. Write the response status code.
9. On any error, attach the request to the span, record the error, and call `svc.ForceTrace`.

The service has no config properties. It is a pure proxy.

### Client Lifecycle

`OnStartup` creates an `http.Client` with its own transport, cloned from `http.DefaultTransport`, whose `Proxy` function comes from `httpproxy.FromEnvironment()` (`golang.org/x/net/http/httpproxy`), read at startup. In `PROD` and `LAB` deployments the transport is guarded, and `OnStartup` logs the proxy hosts, without credentials, when the environment names any:

- A request dialed directly is checked by its dialer's `Control` callback, which refuses non-public destination IPs: loopback, private, link-local, multicast and unspecified addresses, the shared address space `100.64.0.0/10`, the reserved ranges `0.0.0.0/8`, `192.0.0.0/24`, `198.18.0.0/15`, `240.0.0.0/4`, the site-local `fec0::/10`, the local-use NAT64 range `64:ff9b:1::/48`, and an IPv6 address whose embedded IPv4 address is any of these (NAT64 `64:ff9b::/96`, 6to4 `2002::/16`, IPv4-compatible `::a.b.c.d`).
- A request sent through a proxy is checked in the `Proxy` function by the host of its URL. A non-public IP literal, `localhost` or a name under it, or anything that is not a standard IP address or lowercase LDH hostname is refused, including a hostname whose last label is a decimal or `0x` number (a decimal, octal or hexadecimal IPv4 spelling). The dial to the proxy itself skips the `Control` check, since the proxy is responsible for the rest of the policy.
- A direct request to a configured proxy's own address is refused, because the proxy config never proxies loopback destinations and a loopback proxy would otherwise be reachable unchecked. Both this check and the dial exemption compare the address the transport dials: a non-ASCII host converted by IDNA, lowercased, with the scheme's default port.
- `OnStartup` fails on a non-empty `HTTP_PROXY` or `HTTPS_PROXY` that cannot be parsed, naming the setting but not its value, since the proxy config would otherwise ignore it and send requests directly.

The client wraps the transport's dialer to track every connection it dials. It is held in an atomic pointer, and each request acquires the client it loaded before the round trip and releases it after closing the response body.

`OnShutdown` retires the client. Once a retired client has no requests in flight, it closes its idle connections and then every tracked connection that is still open, so requests that overlap shutdown, or outlive it through a restart, leave no connection in the retired transport.

### Usage Pattern

Callers use the generated `httpegressapi.NewClient(svc).Do(ctx, req)` helper, which serializes the `*http.Request` into wire format and posts it to `:444/make-request`. Only use this service for outbound internet requests - Microbus-internal calls should use the bus directly.
