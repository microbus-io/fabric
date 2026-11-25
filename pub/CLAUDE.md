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
