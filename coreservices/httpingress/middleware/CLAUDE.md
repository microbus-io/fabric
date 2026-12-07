## Design Rationale

### Each middleware stands alone, because any of them can be replaced

A project can insert, replace, remove or reorder the ingress's middleware, and can replace one with its own that
depends on the route, such as a `Timeout` that gives `/upload/` a longer time budget than the rest. So no code may
depend on how another middleware does its job, or on it being in the chain at all. That holds for every middleware
in this package, for the ingress's `ServeHTTP` and `serveHTTP`, and for middleware that projects write.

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

A design that needs to break one of these rules is the wrong design. Two such designs came up for reading the
ingress's request bodies, and both were dropped. One read the body in a middleware and again at the end of the chain,
in case a middleware in between had replaced it, which took a marker in the request's context to tell the two bodies
apart. Now `RequestBody` bounds the bodies it reads, and a middleware after it that replaces the body bounds its own.
The other ended the read when the time budget ran out, which took reading the `TimeBudget` config ahead of `Timeout`.
Now the body is read before `Timeout` starts the budget. For the same reason, the ingress does not derive its
`WriteTimeout` from `TimeBudget`.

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
`Bytes()` as they are, where it reads any other reader into a copy, so `serveHTTP` forwards `r.Body` without copying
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
what it puts there. A middleware that transforms the body as it streams, such as `Decompress`, goes before `RequestBody`
instead, so that the limit counts the bytes it produces.

### `Decompress` decodes a body before `RequestBody` counts it

`Decompress` comes just before `RequestBody`, so the bytes that `RequestBody` holds and counts against its memory limit
are the decoded ones, and a body that decodes past the limit is refused with a `413` however small it was sent. It
decodes as the body is read, and passes the request on with an unknown length and without `Content-Encoding`, so a
microservice gets the body it would have got had the client sent it uncompressed. Its decoder is created on the first
read, so an error in the coding's header surfaces, like any other decoding error, as a read error of `RequestBody`'s,
and is answered as the client's: a `400`, or a `408` past the read timeout.

It decodes `gzip`, and `x-gzip`, which RFC 9110 asks recipients to treat as `gzip`, `deflate` and `br`: the codings
`Compress` writes, from the standard library and the brotli package that `Compress` already uses. RFC 9110 defines
`deflate` as the zlib format, which `Compress` writes, but many servers and clients send raw deflate instead, so a body
that begins with a zlib header is read as zlib and any other as raw deflate. A coding it does not decode is refused with
a `415`, as RFC 9110 gives for an unsupported content coding, rather than passed on to a microservice that would take
the encoded bytes for the body. So is a list of more than one coding: stacking codings multiplies how far a body
expands, a gzip of a gzip of zeros reaching about a million to one, and no client needs it. The codings it decodes are
named in the error's message rather than in an `Accept-Encoding` header, which RFC 9110 suggests, because `ErrorPrinter`
writes an error's response afresh, without the headers that the middleware after it set.

`Decompress` has no limit of its own on how far a body expands. A body that decodes past `RequestBody`'s limit, which is
shared by every request in flight, is refused, but while it decodes it can take the whole limit, so the other requests
with a body get a `413` until it is refused, and one that decodes to just under the limit is forwarded at that size,
from a few megabytes sent. A cap of its own, from a config of the ingress, was considered and left out for now. A
project that wants one inserts a middleware between `Decompress` and `RequestBody` that wraps `r.Body` in an
`http.MaxBytesReader`, which `RequestBody` answers with a `413`.

### `Compress` picks a coding by its quality

`Compress` compresses with the coding of `br`, `gzip` and `deflate` that the request's `Accept-Encoding` gives the
highest quality, and prefers them in that order when the qualities are equal. A coding with `q=0` is refused, and a
`*` stands for any coding the header does not name. `gzip` comes before `deflate` because servers and clients disagree
on what `deflate` is, though RFC 9110 defines it as the zlib format, which is what `Compress` writes. A compressed
response carries `Vary: Accept-Encoding`, so a shared cache does not serve it to a client that did not accept the
coding.
