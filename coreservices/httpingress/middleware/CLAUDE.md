## Design Rationale

### Each middleware stands alone, because any of them can be replaced

A project can insert, replace, remove or reorder the ingress's middleware, and can replace one with its own that depends
on the route, such as a `Timeout` that gives `/upload/` a longer time budget than the rest. So no code may depend on how
another middleware does its job, or on it being in the chain at all. That holds for every middleware in this package,
for the ingress's `ServeHTTP`, `serveRequest` and `serveInternal`, and for middleware that projects write.

- **Only a middleware reads the settings of its own job.** A middleware takes what it needs as arguments of its
  constructor, which the ingress fills from its configs, such as `Timeout`'s budget from `TimeBudget`. Nothing else
  reads those configs to act on the same job. Code that needs the time budget reads the deadline of the request's
  context, which is whatever the `Timeout` that ran set, and never the `TimeBudget` config, which a project's own
  `Timeout` may not follow.
- **Middleware communicate only through the request and the response.** What one middleware leaves for the rest is
  in the method, URL, headers and body of the request, the deadline and cancellation of its context, and the status,
  headers and body of the response. A custom value in the request's context, set by one middleware for another to
  read, couples the two, and breaks without a sign when a project replaces either one.
- **Each job is done once, by the middleware that owns it.** A middleware does not check that a job before it was
  done, or redo it in case it was not. A project that removes or replaces a middleware takes on its job.

A design that needs to break one of these rules is the wrong design. Two designs for reading the ingress's request
bodies break them. Reading the body in a middleware and again at the end of the chain, in case a middleware in between
replaced it, takes a marker in the request's context to tell the two bodies apart; instead, `RequestBody` bounds the
bodies it reads, and a middleware after it that replaces the body bounds its own. Ending the read when the time budget
runs out takes reading the `TimeBudget` config ahead of `Timeout`; instead, the body is read before `Timeout` starts the
budget. For the same reason, the ingress does not derive its `WriteTimeout` from `TimeBudget`.

### `Authorization` takes the framework's own tokens, and only these

`Authorization` handles the tokens whose `iss` claim is `bearer.token.core`, and no other credentials:

| | Accepted | Refused, such as for having expired |
| --- | --- | --- |
| Own token in the header | Removed, and the actor is set | Removed, and the request fails with a `401` |
| Own token in the cookie | Removed, and the actor is set | Removed, and the request goes on without an actor |
| Any other credentials | Left in the request | Left in the request |

- **An own token never goes past the middleware, accepted or not.** It is good from outside, for 30 days by default, so a
  microservice that logs its headers, or copies them to a remote server, would give away the session of the user. Do not make
  it depend on whether the token was accepted: a token can be refused and still live, such as that of a user whom a claims
  transformer refuses, and a microservice could not rely on what it gets.
- **The issuer is read before the signature is verified** (`utils.TokenIssuer`), since a token that cannot be verified has to be
  recognized too. Whoever forges the issuer only has their own request refused. A token that is accepted always names it.
- **All else goes through,** since it is for a microservice to authenticate: the token of an outside identity provider, the
  credentials of a webhook, the secret key of `metrics.core`. These do not hide an own token beside them: a request with
  another issuer's token in the header is authenticated by its cookie, as one with `Basic` credentials is.
- **A refused token in the header is a `401`,** with a `WWW-Authenticate` of `invalid_token`, by which its client learns to get
  another. Nothing downstream could tell it, since the token is gone. A client chooses to send the header, and can leave it
  out of a request to a public endpoint. It is a `401` also if the cookie holds a good token.
- **A refused token in the cookie is not,** since a browser attaches the cookie by itself, also to the request of the login page.

A project that wants the token in a microservice inserts a middleware before `Authorization` that copies it to another header.

### `RequestBody` reads a body to its end, and holds it until the chain returns

`RequestBody` ends a read only at `io.EOF`. `net/http`'s body reader returns `io.ErrUnexpectedEOF` when the connection
closes before the declared `Content-Length` or in the middle of a chunk, and taking that for the end of the body would
pass a truncated body on as complete, with `ContentLength` set to its length, so that nothing after could tell.

A read error is answered as the client's, so the ingress does not force a trace for it: `408` when the read ran past
the server's read timeout (`os.ErrDeadlineExceeded`), `413` from an `http.MaxBytesReader` that a middleware before it
installed, the status of an error that already has a 4xx, and `400` otherwise. Each gets a fixed message of the
middleware's own, which leaves out the read error. `ErrorPrinter` shows a 4xx's message as it is in every deployment,
and the read error's text can name the server's address (`read tcp 10.0.0.5:443->...`), even when it comes with a 4xx
of its own, so wrapping it would show the address to the client.

The limit covers the bodies held by the requests in flight through one `RequestBody`. Bytes are counted as they are
read, and a declared length that would not fit is refused before the read. A body is held until the rest of the chain
returns, since the ingress forwards it from memory, and it is released on every path: an error, a panic in `Read` or
`Close` of a reader that a middleware installed, or a panic further down the chain, any of which would otherwise
shrink the limit for good. A declared empty body is not read and is passed on as `http.NoBody`, which matters on
HTTP/2, where a request without a body still has a body reader.

The body is passed on in an `httpx.BodyReader`, a value held in memory rather than a stream. `pub.Body` takes its
`Bytes()` as they are, where it reads any other reader into a copy, so `serveInternal` forwards `r.Body` without copying
it, and without knowing which middleware read it, or whether one did. Reading the body does not use it up: the whole
body is forwarded however much of it a middleware read, and a middleware changes what is forwarded only by replacing
`r.Body`. That is what `BodyReader` is for, and it makes a middleware that reads the body to check it, and does not put
it back, harmless. Forwarding only what middleware left unread was tried and dropped: it took changing `pub.Body` for
every caller in the framework, and breaking code that reads a body twice, for a middleware that drops bytes by reading
them.

A middleware after `RequestBody` that processes the body takes the `Bytes()` of the `*httpx.BodyReader` in `r.Body`,
rather than reading the body into a copy of its own, which takes no memory. The assertion must be checked: an empty
body is `http.NoBody`, and a project that removed or replaced `RequestBody` leaves a reader of another type, which is
read like any other and put back if it is to be forwarded. An unchecked assertion panics, and turns a request without a
body into a `500`.

```go
var body []byte
if bodyReader, ok := r.Body.(*httpx.BodyReader); ok {
	body = bodyReader.Bytes() // Shared and read-only
} else if r.Body != nil && r.Body != http.NoBody {
	body, err = io.ReadAll(r.Body)
	if err != nil {
		return errors.Trace(err)
	}
	r.Body = httpx.NewBodyReader(body)
}
```

The bytes are shared and read-only. A middleware that transforms the body writes the result to a buffer of its own, and
one that drops part of it takes a slice of the bytes, and either puts the result in `r.Body` in a new
`httpx.BodyReader`. Bounding the body is `RequestBody`'s job, so a middleware after it that replaces the body bounds
what it puts there. A middleware that transforms the body as it streams goes before `RequestBody` instead, so that the
limit counts the bytes it produces. Decompressing is not one to add: a few megabytes of gzip can decode to fill the
memory shared by the requests in flight, so the ingress refuses compressed bodies instead (the ingress's notes, "The
body is read before the time budget starts").

### `ErrorPrinter` shows a client only the properties that are marked for it

Properties are mostly added for the logs, such as a URL or a file name, and an error takes on those of every error that it
wraps, so whatever a microservice down the chain attached would reach the client unless its author thought of it. A name
that ends with a bang is an opt-in instead, which fails closed, and crosses the bus with the error as any other name does.
The mark is part of the name for whoever reads the property in code, so a property that both code and clients read is set
twice, as the providers of LLMs do with `retryAfter`.

In `LOCAL` and `TESTING` all properties are printed, the public ones without their bang too, so that a name is the same in
every deployment. A frontend that relies on a property that is not marked therefore works there, and fails once deployed.

### `ErrorPrinter` keeps the headers that middleware set

`ErrorPrinter` gives the rest of the chain a recorder, and when the chain returns an error it writes the error in place
of whatever the recorder holds. It keeps the recorder's headers, so that what a middleware set reaches the client with
the error: `Cors`'s `Access-Control-Allow-Origin`, without which a page on another origin cannot read the error at all,
a `415`'s `Accept-Encoding`, or a project's `Retry-After`, `WWW-Authenticate` and security headers. It drops only the
headers that describe a body (`bodyHeaders` and `digestHeaders`), which the error replaces, by an explicit list rather
than a `Content-` prefix, which would also drop `Content-Security-Policy`. Nothing internal leaks: `InternalHeaders`,
right after it, removes the `Microbus-` headers from the response, and a downstream microservice's error carries no
headers across the bus. A middleware that gives the rest of the chain a recorder of its own, as `Compress` and
`ErrorPageRedirect` do, adds the recorder's headers to the response before it returns the error. An allowlist of headers
to keep would miss those of a project's own middleware.

### `Compress` picks a coding by its quality

`Compress` compresses with the coding of `br`, `gzip` and `deflate` that the request's `Accept-Encoding` gives the
highest quality, and prefers them in that order when the qualities are equal. A coding with `q=0` is refused, and a `*`
stands for any coding the header does not name. `gzip` comes before `deflate` because servers and clients disagree on
what `deflate` is, though RFC 9110 defines it as the zlib format, which is what `Compress` writes. Every
`Accept-Encoding` line is read. A response that `Compress` can compress carries `Vary: Accept-Encoding`, whether or not
the request accepted a coding, so a shared cache does not serve one variant to a client that asked for the other.
`Compress` sets the response's headers before its status code, so it works with a `ResponseWriter` that sends them with
the status, and not only behind `ErrorPrinter`'s recorder.

A response to `HEAD` has no body, so `Compress` decides by the `Content-Length` it declares, and gives it the headers
of the `GET` it would compress: `Content-Encoding` and `Vary`, and no `Content-Length`, since the compressed length is
known only once the body is compressed, and RFC 9110 lets a response to `HEAD` leave out what it cannot match. It
writes no body: a compressor writes its header and trailer even for an empty input.

`Compress` leaves alone a response whose content it must not change (`transformable`): one with `Cache-Control:
no-transform`, one with a digest of its content, and part of a range, whose `Content-Range` states positions in the
original.

The compressed and the original response are different representations, so they cannot share a strong `ETag`: a client
that got the start of a compressed response and resumes with `If-Range` would be sent the rest of the original.
`Compress` names the coding in the tag (`codedETag`) and takes it out of `If-None-Match` and `If-Match`, so a handler
only ever sees the tags it gave (`TestCompress_ETag`). It leaves `If-Range` as it is, so the handler finds no match and
sends the whole response. Do not weaken the tag instead, as nginx does: handlers that compare `If-None-Match` with their
tag as text, such as `ServeResFile`, would never find a match, and one that holds a request until its tag changes, such
as the embedder example's `DemoStatus`, would answer at once, each time, and its client would call it in a loop.
