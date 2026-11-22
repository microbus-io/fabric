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
6. Execute the request with the client of the current lifetime, and defer closing the response body as soon as the round trip succeeds.
7. Decompress the response body if the `Content-Encoding` header indicates `br` (brotli, via `github.com/andybalholm/brotli`), `deflate`, or `gzip`. After decompression, remove the `Content-Encoding` header and set `Content-Length` to the decompressed size.
8. Copy all response headers and the body to `w`. Write the response status code.
9. On any error, attach the request to the span, record the error, and call `svc.ForceTrace`.

The service has no config properties. It is a pure proxy.

### Client Lifecycle

`OnStartup` creates an `http.Client` with its own transport, cloned from `http.DefaultTransport`. In `PROD` and `LAB` deployments, the dialer's `Control` callback refuses non-public destination IPs. The client wraps the transport's dialer to track every connection it dials. It is held in an atomic pointer, and each request acquires the client it loaded before the round trip and releases it after closing the response body.

`OnShutdown` retires the client. Once a retired client has no requests in flight, it closes its idle connections and then every tracked connection that is still open, so requests that overlap shutdown, or outlive it through a restart, leave no connection in the retired transport.

### Usage Pattern

Callers use the generated `httpegressapi.NewClient(svc).Do(ctx, req)` helper, which serializes the `*http.Request` into wire format and posts it to `:444/make-request`. Only use this service for outbound internet requests - Microbus-internal calls should use the bus directly.
