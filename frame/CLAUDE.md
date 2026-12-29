## Design Rationale

### Frames are a thin façade over `http.Header`

A `Frame` is just a wrapper around an `http.Header`. There is no separate state - every getter and setter reads/writes the underlying headers directly. This is why a frame obtained from a request, response, or context modifies the *same* underlying header map: there is no "snapshot" or "view" behavior.

The wire representation *is* the in-memory representation. Microbus control headers (`Microbus-*`) ride on the same `http.Header` as ordinary HTTP headers, so a frame on an outbound request modifies the same map that's about to be serialized onto the wire.

### Nil frames silently no-op on writes

`Of(x)` returns a frame whose internal `h` is nil when:

- The input is `nil`.
- A `context.Context` is passed but it has no frame attached.
- An unsupported type is passed (the type switch falls through).

A nil frame is "read-only" - getters return empty values, setters silently do nothing. There is no error or panic. `IsNil()` reports the state. This means a typo or wrong-type argument to `Of` produces a working-looking frame that drops writes on the floor.

### Four context variants - pick the right one

There are four ways to attach or copy a frame to a context. The differences are subtle and the wrong choice is a footgun:

- **`ContextWithFrame(parent)`** - idempotent: if `parent` already has a frame, returns it unchanged; otherwise attaches a fresh empty frame. Use when you need to *guarantee* a frame is present without disturbing existing state.

- **`ContextWithFrameOf(parent, x)`** - copies the parent context but attaches `x`'s underlying header *by reference*. Mutations to the returned context's frame flow back to `x`. The HTTP ingress proxy uses this to build an `http.Request` whose context's frame points at the exact same memory as the request's `Header`, so headers and frame don't drift apart, and the key store uses it to give a fetch an empty frame. Don't reach for this in normal code.

- **`ContextWithClonedFrameOf(parent, x)`** - copies the parent context and attaches a deep clone of `x`'s header. Mutations are isolated.

- **`CloneContext(parent)`** - convenience for "give me a context with a fresh isolated frame derived from `parent`'s frame (or a new empty one if `parent` has none)."

The default in user code should be `CloneContext` or `ContextWithClonedFrameOf`.

### `SetActor` vs `SetToken` - unsigned vs signed JWT

`SetActor(claims)` constructs an *unsigned* JWT with `alg=none` and the claims as the payload. `SetToken(token)` accepts a pre-signed JWT string from the access-token service. Both write to the same `Microbus-Actor` header.

The split exists because the connector's `verifyToken` accepts `alg=none` only when the deployment is `TESTING`. Production code calls `SetToken` with a real signed token; tests call `SetActor` to skip the signing dance. Outside `TESTING`, an unsigned actor token is rejected as `401 Unauthorized` even though it parses syntactically. The same `Microbus-Actor` wire format covers both cases - what changes is whether the receiver enforces the signature.

### `ParseActor` ignores non-JWT actors silently

If `Microbus-Actor` is present but doesn't `LooksLikeJWT` (i.e. not three base64url segments separated by dots), it's treated as if no actor were attached. `ParseActor` returns `(false, nil)`, and no error.

This is the framework's "the actor header is for JWTs only" boundary - anything else is dropped. If you stash a plain string in `Microbus-Actor` expecting `Get(HeaderActor)` to round-trip it, `ParseActor` will not see it.

### No expression over the claims

The frame has no method that evaluates a boolean expression over the claims of the actor. A handler parses them into a struct
and checks them in Go, which the compiler checks too. An expression that is put together at run time from a value of the request
could be made always true by the caller, as SQL can. The expressions of `requiredClaims` are fixed in `definition.go`.

### `Microbus-Time-Budget` wire format

`Microbus-Time-Budget` is a whole number of milliseconds, rounded down: a finer budget means nothing over the network.
A budget of zero or less deletes the header, which the receiver reads as no budget and replaces with its default of 15
minutes, so a positive budget under a millisecond is written as 1, never rounded down to 0. The connector refuses to
send a request with no more than its time budget margin left, so none goes out in practice.

The reader accepts a Go duration string too (`"5ms"`, `"1h30m"`), as releases before v1.52 write it, so that replicas on
either side of the change work together during a deployment. It tries the integer first, since `strconv.ParseInt`
allocates when it fails.

### `Microbus-Heartbeat` wire format

`Microbus-Heartbeat` is a whole number of milliseconds. On a request it is the interval of the heartbeats that the
caller asks for, and on the first ack the interval that the responder will send them at, which the connector reads to
tell whether heartbeats will come. A header that is absent, or that does not parse as a positive whole number, reads as
no heartbeats.

### `Fragment()` returns `(1, 1)` on any parse failure

A missing, malformed, or partially-numeric `Microbus-Fragment` header yields `(1, 1)` - i.e. "this is the sole fragment." This defensive default lets the defragger treat any malformed input as a complete message, but it also means the connector can't distinguish "header missing" from "header garbage." A function that returned an error would make this obvious; the current shape silently swallows it. If the distinction matters for your case, read `Get(HeaderFragment)` directly.

### `Microbus-Answer` wire format

`Microbus-Answer` is the index of a reply, a slash, and the number of replies that its responder sends to the request, or
`?` until the responder knows it, for which `Answer()` returns `-1`. The reply whose index is the number is the last one
(see "A handler can send several answers" in `connector/CLAUDE.md`). A header that is absent, or that does not parse,
reads as `(1, 1)`, an only reply, so that a caller does not wait for others.

### `Microbus-On-Behalf-Of` names the client of a proxy

A reply comes from the microservice that `FromHost` names, which the connector verifies. A proxy that answers for remote
clients, such as the HTTP ingress for those on its WebSockets, says in `Microbus-On-Behalf-Of` which of them the reply is
from. It is the proxy's word. Do not set `FromHost` to the client instead, which is not a microservice.

### Baggage prefix convention

Baggage entries land in headers named `Microbus-Baggage-<name>`. Because HTTP headers are case-insensitive, baggage names are too - `SetBaggage("UserID", ...)` and `Baggage("userid")` access the same value. This also means baggage names are reserved against the control namespace by prefix: a baggage entry named `Time-Budget` does *not* collide with `Microbus-Time-Budget` because the storage is `Microbus-Baggage-Time-Budget`.

`Publish` in the connector copies all `Microbus-Baggage-*` headers across hops by prefix match - that's how baggage propagates downstream without an explicit allowlist of names.

### Op codes are short wire constants

`OpCodeError` (`Err`), `OpCodeAck` (`Ack`), `OpCodeRequest` (`Req`), `OpCodeResponse` (`Res`), `OpCodeNop` (`Nop`) are the five control-message types carried in `Microbus-Op-Code`. A `Nop` is a reply with nothing to say, which its caller does not see (`connector/CLAUDE.md`). They're three-letter strings to keep header overhead low; new op codes should follow the same pattern.

### `ClientIP` is attribution, not identity

`Microbus-Client-Ip` holds the IP address of the client of the request the HTTP ingress received, without a port. The
ingress's `ClientIP` middleware sets it: to the connection's peer, or, behind the proxies listed in the ingress's
`TrustedProxies`, to the client behind them, and leaves it out when that client cannot be verified. `Publish` copies it
to every downstream call. A microservice can set it on the calls it makes, as it can baggage, so it is as trustworthy
as the calling path: fine for traces, audit trails and rate limits keyed by client, not for authentication, which the
signed actor carries.

The frame has no accessors for the `X-Forwarded-*` headers. The ingress deletes them before a request reaches the bus,
and links are relative, so there is no external base URL to compose.
