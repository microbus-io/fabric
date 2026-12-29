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

### Path arguments are filled once, after every option

`Apply` fills the path arguments of the URL, such as `{id}`, from the query arguments once it has run every option, so
that `QueryArg` may come before or after the URL. An option must not call `Apply` to run another: it would fill the URL
with the arguments set so far, and empty the ones that a later option sets. `GET`, `POST` and the other method helpers
therefore call `URL` directly.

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

`RelativeURL` itself leaves the path open, since a raw request may resolve a reference to any path on its host. A
generated client holds the path to its route with `Confine`.

### `Confine` holds a generated client's request to its endpoint

`gencreds` grants a typed client call the host named by `ForHost` (a literal, or `*` for a variable), and the port,
method and path of the endpoint's route. `Confine` is the last option of every request a generated client makes, and
refuses the request unless it is still within that grant after all the options before it, the caller's
`WithOptions` included, have run. It checks the outcome rather than looking for particular options, because an
option is a function value that cannot be told apart from another: `pub.URL`, `pub.GET` and the other method helpers,
`pub.Method`, `pub.Options` nesting, and a hand-written option that sets `req.URL` are all caught the same way. Without
it, a call outside the grant fails across processes, where the broker denies it, and goes through between
microservices in one process, where the short-circuit transport never reaches the broker.

Each part of the URL has one source that `gencreds` reads:

- **Host** comes from `ForHost`, and must be a hostname alone: without a port, path, query, fragment or user. A route
  without a port then always means `:443`, as it does for a subscription. Granting a variable `ForHost` any port
  instead would have widened every such grant to `:444`, `:417` and `:428` on any host, to cover a value that names a
  port. The expected URL is joined from the same host as the request's, so a host such as `x.example/admin?` would
  add its path to both and the two would still agree; refusing anything but a hostname is what keeps the path the
  route's. `gencreds` makes the same check on a literal `ForHost`, through `Confine`, and grants no rule for a
  literal it refuses. Hosts are compared lowercased, and methods uppercased, as the connector writes them into the
  subject: `strings.EqualFold` would also equate names that lowercase apart, such as the long s (U+017F) and `s`,
  whose subjects differ.
- **Port** comes from the route. A route on `:0` admits any port but `:127` and `:666`, which is what `gencreds` grants it
  (`safe.*`): its caller chooses the port, as the MCP portal does for the OpenAPI portal's aggregate document.
- **Method** comes from the route. `ANY`, or an empty method, admits any method. A method changed by an option would
  otherwise reach the other half of a REST pair on the same path.
- **Path** must be one the route's subscription receives. `grant.MatchPath` follows the subject encoding in
  `connector/subjects.go`: a `{name}` or `*` segment takes one segment, a trailing `{name...}` takes one or more, and
  any other segment must be equal, case included. A relative URL may therefore set the query, the fragment and the
  values of path arguments. `Confine` runs before `Apply` fills path arguments from the query, so it fills them
  itself, as `Apply` will, and checks the filled path. The subject is built from the decoded path, so a value with a
  `/` in a non-greedy argument adds a segment and is refused, and so is a `{name...}` placed in the request's path
  by a relative URL. `TestConnector_ConfineAgreesWithSubscription` checks `Confine` against the subject match, for
  literal paths and filled arguments alike.

A typed client cannot be pointed at an arbitrary URL to reuse its marshaling. A call to any other URL goes through
`svc.Request` with `pub.URL`, which `gencreds` scans: a literal URL is granted exactly, and a variable one is granted
any host, port and path of the `safe` tier. `Confine` has no status code, as `RelativeURL`'s refusal has none: what
it refuses is a fault of the caller's code, even when the value came from input.

### `Grant` declares the endpoints of a request, and holds it to them

`gencreds` grants a request whose URL is not a literal any URL of the `safe` tier, with a warning. `Grant` and `GrantURL` name
the endpoints that such a request may go to instead, and `gencreds` grants those. The request is refused unless it matches
them, so the grant is what the request can do, and a declaration that is too narrow fails in development and in tests, where
nothing else would refuse it, rather than in production.

- **The check runs once, at the end of `Apply`**, after every option and after the path arguments are filled, so a grant may
  come before or after the URL. `Confine` checks where it stands, which is why it must be last.
- **Each `GrantURL` must admit the request**, while the endpoints within one admit it if any does. A grant passed to a
  generated client with `WithOptions` can then only narrow its call, which `Confine` holds to the endpoint, and a function that
  adds a grant to the options it is given cannot widen what its caller declared.
- **Its matching follows the subject** that the broker authorizes, as `Confine`'s does: the host as the connector routes it,
  without the segments of an instance ID, a locality or an extension in front, port `0` for any but `:127` and `:666`, and the path by
  `grant.MatchPath`. A grant that admitted what its ACL rule does not would pass in one process and be denied across processes.
  Its path arguments are those of a route, a whole segment each and a greedy one only at the end, since the subject has no
  other form for them. `TestGrant_AgreesWithRule` in `cmd/gencreds` checks the match against the rules that it writes.

A refused request has no status code, as with `Confine`: it is a fault of the caller's code. The parsing and the matching are
in `internal/grant`, which `gencreds` parses grants with too, so that a grant the run time refuses fails `--check`.
