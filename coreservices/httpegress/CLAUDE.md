# http.egress.core

## Design Rationale

### The handler releases each upstream connection

`MakeRequest` closes the upstream response body as soon as the round trip succeeds, by `defer`, so every path
releases the connection: a full read, a decoder that fails early, and a writer that fails part way. The connector
cancels the handler's context once the handler returns, which also tears down an unread connection, but egress
cleanup should not depend on when or whether that happens. A body read to EOF returns its connection to the pool
for reuse. A body closed early is drained by the transport, within its own small limits, and is either pooled or
closed.

### A retired client closes every connection it dialed

The connector calls `OnShutdown` after it deactivates the subscriptions but before it drains in-flight handlers.
Requests can therefore complete on the transport after `OnShutdown` returns, and a handler accepted before
deactivation can even begin its upstream call then. A request can also outlive the drain, and a restart then builds
a new client while the old transport still holds connections. Closing the idle connections when the shutdown hook
runs, or when each request completes, does not bound this. Go's HTTP/2 transport closes only the connections that
are idle at the moment of the call, and when a request is canceled `Do` returns before the transport resets and
forgets the stream, so the connection is still busy when the caller looks and becomes idle later with nothing to
close it.

The client therefore owns its connections rather than inferring their state. It wraps the transport's dialer to
track every connection it dials, and counts the requests in flight between `acquire` and `release`. `OnShutdown`
retires the client, and once a retired client has no requests in flight it closes its idle connections and then
closes every tracked connection that is still open. No request can be using them at that point, so the close does
not depend on the transport's internal bookkeeping, and it also covers a peer that never acknowledges a stream reset.
Closing the idle connections first keeps the transport's pool consistent for a request that starts on the retired
client right after, and it cancels dials that no request still waits for, so a dial left over from a canceled
request does not add a connection after the close.

The check that no request is in flight and the closing happen under one lock. Checking first and closing after
releasing it let a handler accepted before shutdown acquire the client in between and be handed one of the
connections about to be closed, failing its response part way. A request that acquires the client meanwhile now waits
for the close to finish, and finds only live connections or dials new ones. The tracked connections are the raw
dialed sockets, with TLS layered above them, so closing them under the lock does not block on the network.

The client lives in an atomic pointer, and each request acquires and releases the client it loaded. A request from a
previous lifetime that is still running after a restart therefore releases the retired client, whose connections it
closes as the last request, and leaves the new client's pool alone.
