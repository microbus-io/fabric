## HTTP Egress Core Service

Create a core microservice at hostname `http.egress.core` that proxies outbound HTTP requests from the bus to the internet.

Expose one endpoint:

- `MakeRequest` on `POST :444/make-request` - receives a raw HTTP request serialized in binary RFC 7231 wire format in the POST body, executes it against the target URL, and writes the response (headers + body) back to the caller, decoded when the egress asked for the compression.

### Configuration

- `ResponseMemoryLimit` (int, megabytes, default `0`, validation `int [0,]`) - the memory capacity used to relay responses. The bodies of the responses being written may together take what `mem.BodiesLimit` gives for it, a quarter, since relaying a body takes up to four times its size. The default of 0 stands for a quarter of the memory that the process may use.
- `MaxResponseSize` (int, megabytes, default `4`, validation `int [1,]`) - the size of the largest response body to relay, decompressed, for a request that does not set its own limit.

### MakeRequest Logic

1. Refuse with a 500 a request whose context has no deadline; the outbound call is bounded only by the caller's deadline.
2. Read the proxied request from the bytes of `r.Body` using `http.ReadRequest`, set its `GetBody` to parse the same bytes again when it has a body, so that a `307` or `308` is followed with the body, refuse a malformed request with a 400, whose message quotes it only in `LOCAL` and `TESTING`, refuse a scheme other than `http` and `https` with a 400, clear `req.RequestURI` (required by Go's HTTP client), set a missing `User-Agent` to blank, so that Go does not send its own, remove the `Microbus-*`, `Traceparent` and `Tracestate` headers, and attach the caller's context. Take the limit on the size of the response from the header `Max-Response-Size`, in bytes, of the proxied request, or else of `r`, or else from `MaxResponseSize`, refuse one that is blank, repeated or not a positive number with a 400, and remove the header from the proxied request. When the request is not a `HEAD` and sets neither `Accept-Encoding` nor `Range`, set `Accept-Encoding: br;q=1.0,gzip;q=0.8,deflate;q=0.6` and decode the response; otherwise leave the request as it is and return the response as the server sent it.
3. Create a client span named after `req.URL.Hostname()` with `trc.Client()` and `trc.Request(req)`, leaving out the path of the URL other than in `LOCAL` and `TESTING`.
4. Execute the request with the client of the current lifetime, and defer closing the response body as soon as the round trip succeeds. A refusal from the destination guard is a `TracedError` with a 403 inside the client's error, which `errors.Trace` keeps. Any other failure to get a response is a 502, unless the request's context ended. Other than in `LOCAL` and `TESTING`, the URL in the client's error is reduced to its hostname, since its path and query can carry credentials.
5. Write the response with `writeResponse`:
   - Refuse a `101` with a 502, since the bus cannot relay the connection.
   - Refuse with a 502 ("insufficient memory") a response whose declared `Content-Length` would take the memory counted for the responses being written past their share of `ResponseMemoryLimit`, before reading it. Refuse one whose declared length is over the limit of its request the same way ("response is larger than N bytes"), unless the body is to be decoded. A response to a `HEAD` request, a `204` and a `304` have no body, so they skip this check and their body is not read, since Go's client fails to read that of a `304` that declares a length over HTTP/2.
   - When the egress asked for the compression, and the response has a single `Content-Encoding` line naming `br` (via `github.com/andybalholm/brotli`), `gzip` or `x-gzip`, or `deflate`, matched regardless of case, decode the body as it is read, and drop `Content-Encoding` and `Content-Length`. Read `deflate` as zlib when it begins with a zlib header and as raw deflate otherwise. Create the decoder only once a byte of the body has arrived, so an empty body reads as empty. A list of codings, in one line or several, or any other coding, is passed on as it arrived.
   - Copy the headers other than `Connection` and `Keep-Alive`, which are about the connection to the remote server, and `Microbus-*`, `Traceparent` and `Tracestate`, which only the bus sets, to `w`, write the status code, and stream the body into `w`, counting each byte read against the shared memory, and against the limit of the request, and failing the read that passes either with a 502. An error reading or decoding the body is a 502, unless it is the end of the body or of the request's context. Release the bytes counted when `writeResponse` returns.
6. Record the error, or the status of the response, on the span. Do not force the trace: the connector does, for the errors that are failures.

### Client Lifecycle

`OnStartup` creates an `http.Client` with its own transport, cloned from `http.DefaultTransport`, or with its settings if the application replaced it with another type, without its `DialTLS` and `DialTLSContext`, which would bypass the egress's own dialer, and of which `OnStartup` logs a warning when either is set, with `MaxIdleConnsPerHost` raised to `MaxIdleConns`, or without a limit if that has none, and `MaxResponseHeaderBytes` of 32KB, the same as the HTTP ingress, which fits the 64KB that the connector sets aside for headers in each message, whose `Proxy` function comes from `httpproxy.FromEnvironment()` (`golang.org/x/net/http/httpproxy`), read at startup. In any deployment other than `LOCAL` and `TESTING` the transport is guarded, and `OnStartup` logs the proxy hosts, without credentials, when the environment names any:

- A request dialed directly is checked by its dialer's `Control` callback, which refuses non-public destination IPs: loopback, private, link-local, multicast and unspecified addresses, the shared address space `100.64.0.0/10`, Azure's platform endpoint `168.63.129.16`, the reserved ranges `0.0.0.0/8`, `192.0.0.0/24`, `198.18.0.0/15`, `240.0.0.0/4`, the site-local `fec0::/10`, the local-use NAT64 range `64:ff9b:1::/48`, and an IPv6 address whose embedded IPv4 address is any of these (NAT64 `64:ff9b::/96`, 6to4 `2002::/16`, IPv4-compatible `::a.b.c.d`).
- A request sent through a proxy is checked in the `Proxy` function by the host of its URL. A non-public IP literal, `localhost` or a name under it, or anything that is not a standard IP address or lowercase LDH hostname is refused, including a hostname whose last label is a decimal or `0x` number (a decimal, octal or hexadecimal IPv4 spelling). The dial to the proxy itself skips the `Control` check, since the proxy is responsible for the rest of the policy.
- A direct request to a configured proxy's own address is refused, because the proxy config never proxies loopback destinations and a loopback proxy would otherwise be reachable unchecked. Both this check and the dial exemption compare the address the transport dials: a non-ASCII host converted by IDNA, lowercased, with the scheme's default port.
- `OnStartup` fails on a non-empty `HTTP_PROXY` or `HTTPS_PROXY` that cannot be parsed, naming the setting but not its value, since the proxy config would otherwise ignore it and send requests directly.

The client follows up to 10 redirects, and removes the `Referer` that Go adds to one that leads to another host, unless the caller set it.

The client wraps the transport's dialer to track every connection it dials. Each request acquires the client before the round trip and releases it after closing the response body.

`OnShutdown` retires the client. Once a retired client has no requests in flight, it closes its idle connections and then every tracked connection that is still open, so requests that overlap or outlive shutdown leave no connection in the retired transport.

### Usage Pattern

Callers use the generated `httpegressapi.NewClient(svc).Do(ctx, req)` helper, which serializes the `*http.Request` into wire format and posts it to `:444/make-request`. The client refuses with a 400 a request whose `Host` is not that of its URL, and sends the user and password of the URL as basic authentication, unless the request sets `Authorization`. It closes the body of the request, also of one that it refuses. Only use this microservice for outbound internet requests - Microbus-internal calls should use the bus directly.
