## Design Rationale

### `Body` and `CopyHeaders` take ownership of what they are given

`Body` wraps a `[]byte`, or the bytes of an `httpx.BodyReader`, without copying them, and `CopyHeaders` reuses the
caller's `[]string` header values. Every other body type is copied or freshly encoded: an `io.Reader` is read to the
end, a string is converted, and structs and `url.Values` are marshaled. From the call on, the borrowed storage belongs
to the request, and the caller must not modify or reuse it, even after the call returns.

The caller cannot tell when the framework and its receivers are done with the bytes, so "after the call returns" is
not a safe point. Sending over NATS serializes an unfragmented body before the call returns, but two paths keep
reading the caller's bytes afterwards:

- A single in-process recipient is handed the caller's live `*http.Request`, and reads the caller's bytes from its
  own goroutine for as long as its handler runs. A unicast that times out, and a multicast or event whose caller does
  not wait for the responses, return while that handler may still be reading, or has yet to start.
- A body too large for one message is sent in fragments, and fragments after the first are views of the caller's
  bytes, sent only when the recipient asks for them after its ack.

Copying in `Body` would remove the hazard at the cost of a copy, and with it a second copy of the body in memory, on
every request. Generated clients and the framework's own callers marshal or read a fresh buffer for each call and
never touch it again, so for them the copy would be pure waste. The hazard needs a caller that reuses a buffer, which
can opt out with `bytes.Clone` at its own cost.

The receiving side has the matching rule: `httpx.BodyReader.Bytes()` may be shared with the sender and with other
recipients, and must not be modified (`httpx/CLAUDE.md`).

### `RelativeURL` changes only the path, query and fragment

`RelativeURL` refuses a reference with a scheme or an authority, such as `https://other.host/x` or
`//other.host:666/x`, though RFC 3986 resolution would follow one to another host or port. Every generated web client
passes its `relativeURL` argument through it, and that argument is a value at run time, often taken from a request,
while the endpoint's host and port come from its declared route. `gencreds` grants a microservice `PUB` rights for the
hosts and ports its code names, read from routes and from literal `ForHost` arguments, so a call that a relative URL
sends elsewhere is outside the grant. Across processes the broker denies it. Between microservices in one process the
short-circuit transport never reaches the broker, and the call goes through. The same code would then work or fail
depending on where its target is deployed, and a caller that forwards a relative URL it was given could be steered to
any microservice in its process, on any port, including `:888` and `:666`, which the ingress firewall blocks. A call
to another host goes through `ForHost`, which `gencreds` reads.

The check is on the reference, not on where it resolves, so a full URL that names the request's own host is refused
too. One rule that needs no comparison is easier to state and to rely on, and such a call can drop the host.

The path stays open. A changed path also leaves the grant, since `gencreds` pins a route's path apart from its path
arguments, but it stays on the same host and port, and so reaches another endpoint of the same trust tier, which its
own required claims still protect. Holding the path to the route's pattern would close that as well, at the cost of
matching every relative URL against the route.
