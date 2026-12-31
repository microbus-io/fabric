## Design Rationale

### NATS connections are pooled by credential hash

Multiple `Conn.Open` calls in the same process share one underlying `*nats.Conn` if their full configuration - URL,
user/pw, token, JWT+seed, `ca.pem`, `cert.pem`+`key.pem`, `nats.creds` - hashes to the same key (sha256 of all fields
concatenated with `|` separators). Reference counts on `refCountedNATSConn` track how many connectors are using it; the
underlying connection closes only when the last reference goes away.

The motivation is twofold and the same mechanism handles both:

- **Bundled executables with shared creds.** When several microservices in one process all use the same `nats.creds` (or
  no creds at all), they hash identically and share one NATS connection. This is the common path for development bundles
  and `application.RunInTest`.
- **Bundled executables with per-service creds.** When each microservice ships its own `<hostname>_nats.creds`, the
  resolved file paths and contents differ per microservice, so the hash differs and each connector gets its own
  connection. This is the path that gives broker-pinned per-service identity in production.

The hash is an exact-match key - different credentials, even if functionally equivalent, will not share.

The pool lock covers lookup, reference counts, and insertion. Dials run outside the lock so a slow broker
cannot block opens for unrelated configurations. A successful dial rechecks the key before publishing its
connection. If another open already installed a live connection, the later open borrows it and closes its own
dial. A permanently closed connection can be replaced, while a connection that is reconnecting stays shared.
The last release removes the pool entry only when it still points to that connection.

Each transport serializes its open, close and subscribe operations and owns at most one pool reference. A repeated
open keeps the current transport, and a failed open can be retried. Close disables delivery and detaches the
reference before removing subscriptions, then releases it once. A subscribe that ran alongside Close could link a
subscription after Close had taken off the others, leaving a route in the process-wide short-circuit trie that
delivers to a closed connector, so it takes the same lock. Publishes that already obtained the connection can still
be in flight while Close runs.

### Per-service auth artifact lookup

`Open` resolves four optional auth artifacts via `resolveArtifact(hostname, artifact)`. For each, the per-service form
`{hostname}_{artifact}` in CWD wins, falling back to the bare `{artifact}` form:

| Artifact      | Per-service form              | Shared default form |
| ------------- | ----------------------------- | ------------------- |
| NATS creds    | `{hostname}_nats.creds`       | `nats.creds`        |
| TLS cert      | `{hostname}_cert.pem`         | `cert.pem`          |
| TLS key       | `{hostname}_key.pem`          | `key.pem`           |
| TLS root CAs  | `{hostname}_ca.pem`           | `ca.pem`            |

The forward construction is `{hostname}_{artifact}`; the reverse is "trim trailing `_{artifact}`." The last `_` in the
filename is always the separator. A hostname cannot hold `_` (`httpx.ValidateHostname`), so the rule is unambiguous.

Cert/key are paired - both must resolve (per-service or default) for a client cert to be configured. Mixing per-service
cert with default key, or vice versa, works because each is resolved independently; the pair is just that both must
exist.

Only artifact **contents** (not their paths) feed the pool hash. Two connectors that resolve to byte-identical creds -
same file or distinct files with identical contents - share a NATS connection, since they present the same identity to
the broker. Per-service identity isolation is enforced by the JWT contents at the broker, not by the framework's pool
key.

### TLS is required before connecting, or it is up to the server

nats.go uses TLS when the server requires it, even if nothing in the options asks for it, but only for that one
connection: at the next, it goes by what that server says, and connects in plaintext to one without TLS. An impostor
that takes the place of the server would so get the messages. It is enforced on every connection only if it is asked for
before the first: by `nats.Secure`, which `requireTLS` sets and the connector asks for in PROD, by a `tls://` URL, or by
a `ca.pem` or a client certificate. nats.go then also refuses a server without TLS before it presents the credentials.

Do not try to keep TLS on for a connection that turned out to use it. nats.go has no safe way to change `Opts.Secure` on
a live connection, and to find out how a connection started, and then connect again, leaves gaps in which it drops and
comes back without TLS. An operator who wants TLS enforced outside PROD uses a `tls://` URL. `Secure` therefore reports
whether TLS is enforced, and not whether it is in use, and the connector warns in LAB if it is not.

The flag is part of the pool key, since a transport that requires TLS must not borrow a plaintext connection, and stands
apart from the hash, in which a credential could be taken for it. Despite its godoc, `nats.Secure` without a
configuration verifies the certificate (`TestTransport_RequireTLS`).

### Env-var auth options are deprecated

`MICROBUS_NATS_USER`, `MICROBUS_NATS_PASSWORD`, `MICROBUS_NATS_TOKEN`, `MICROBUS_NATS_USER_JWT`,
`MICROBUS_NATS_NKEY_SEED` remain functional but are not documented. The file-based lookup chain covers every shape
they expressed, and the env-var form can't carry per-service identity (env is process-scoped). New deployments should
use `<hostname>_nats.creds` (per-service) or `nats.creds` (shared default).

When any of these env vars is set at `Open` time, the transport emits a single `LogInfo` deprecation line listing the
offending names. Active enough to surface in production startup logs and in deploy-canary log scrapes; non-fatal because
the env-var path still works for backward compatibility.

### Two transports in one: short-circuit and NATS, registered together

When `shortCircuitEnabled` is true (default; toggle via `MICROBUS_SHORT_CIRCUIT=0`), `Subscribe` / `QueueSubscribe`
register the handler on *both* the process-global short-circuit trie and (if connected) NATS. A single `*Subscription`
wraps both registrations. This is what makes co-located service-to-service calls bypass NATS entirely while still being
reachable from remote peers via NATS.

The short-circuit trie is a **process-global** singleton - `var shortCircuit trie` at package level. All connectors in
one process share one trie. This is intentional: short-circuit only works between connectors in the same process, so a
process-wide trie is the right granularity.

### Routing rules differ between unicast and multicast

The three send paths - `Request` (unicast), `Response` (unicast), `Publish` (multicast) - make different choices:

- **`Request` and `Response` (unicast)**: Try short-circuit first; if at least one matching handler is found locally,
  deliver and return. Otherwise fall back to NATS. This is the path that spares co-located microservices the round
  trip through NATS.
- **`Publish` (multicast)**: Use NATS *only* when NATS is connected. Short-circuit is used only when NATS is not
  connected. The reason is correctness: short-circuit cannot reach remote peers, and a multicast must reach *all*
  subscribers (local and remote). Sending only locally would silently drop remote subscribers. The rule is universal -
  there is no opt-in to short-circuit-only multicasts when NATS is up.

### Single-handler short-circuit is zero-copy

When `deliverWithShortCircuit` finds exactly one matching handler, it passes the *live* `*http.Request` (or
`*http.Response`) inside the `Msg` directly to the handler - no serialization. The handler can read the live object
as-is.

With multiple handlers (e.g., a no-queue subscription with several subscribers), the message is serialized once into
`Msg.Data` bytes, and each handler gets a separate `Msg{Data: ...}`. The handler receives serialized bytes in this case
because mutating the live request mid-fan-out would corrupt other handlers' views.

The single-handler path is what spares the short-circuit any serialization. If you add subscriptions
that always fan out (e.g., a non-queue subscriber on a hot path), you lose the zero-copy benefit.

### Trie wildcards mirror NATS, intentionally

The short-circuit's subscription matcher is a custom prefix trie that supports `*` (single segment) and `>` (greedy
suffix) wildcards - the same syntax NATS uses. This is what allows short-circuit and NATS to handle the same subject
patterns interchangeably. The trie matcher is custom-built rather than reused from a library because it also has to
support queue-group round-robin and unsubscribe-with-trim, which most prefix-tree libraries don't.

`Handlers(subject)` walks segments left-to-right BFS-style, expanding the nodes matched so far into their
literal/`*`/`>` children at each step. Greedy `>` matches are collected separately and processed last. The walk
double-buffers: it reads the current segment's nodes from one slice and appends their children to another, then swaps
them, so neither slice drifts and an array grows only when one segment matches more nodes than it holds. A queue that
pops from the front and appends at the back drifts instead whenever two or more nodes match per segment, and on a long
subject it outgrows its array and keeps reallocating. The slices, the greedy list included, are reused via `sync.Pool`,
which keeps any array that grew, so high-volume publishers don't churn allocations. The pooled arrays are not cleared on
return: the stale node pointers they hold are capped by the array size, overwritten by the next walk, and point at
long-lived handlers, so clearing them on every lookup is not worth its cost.

### Queue group semantics: named = one member, unnamed = broadcast

Each trie node has a `map[string]*ringList` keyed by queue name. The empty queue name `""` is the broadcast bucket.
`Handlers` selects:

- **One handler from each named queue**, across every node that matches the subject.
- **All handlers from the unnamed queue** of every matching node (every subscriber receives a copy).

A queue group is the set of subscriptions with one queue name whose subjects match the message, wherever they sit in the
trie. `a.b.>` and `a.b.c.>` under queue `q` form one group for `a.b.c.d`, as do `a.b.*` and `a.b.c` for `a.b.c`. This is
how NATS groups queue subscribers (`addNodeToResults` in nats-server's `sublist.go`), and the trie has to match it, or a
request to overlapping routes in one queue runs every one of them when delivered over the short-circuit and only one
over NATS. Neither transport picks the most specific subscription: among overlapping members of one queue the pick is
uniform.

The common case is one matching node, and `appendNodeHandlers` rotates each named queue's ring, a deterministic
round-robin. When several nodes match, `appendMergedHandlers` walks each node's queues and, for a queue it has not met
at an earlier node, looks the same queue name up in the later nodes' maps. It picks one of the rings it finds with
probability `len(ring) / members`, then rotates that ring, so every member is equally likely and the members at one node
keep their round-robin. The cost is linear in the number of queues, times the number of matching nodes, which is small.
Grouping by comparing queue names pairwise instead would be quadratic, and it runs under the process-wide trie lock,
while a subject can carry hundreds of queues in a large bundle (every microservice subscribes to the `//all:888` control
routes in its own queue).

NATS starts its pick from a random index rather than rotating, so the two transports agree on who is eligible and on the
distribution, not on the sequence.

### Trie self-trims on unsubscribe

When a subscription is removed, `unsub` deletes its handler from its `ringList`. If the ring becomes empty, the queue
entry is removed from the leaf node. If the leaf becomes empty (no queues, no children), it's removed from its parent.
The trim recurses up the trie until a non-empty node or the root is reached. This keeps the trie minimal under heavy
churn - long-lived subscribers don't accumulate stale internal nodes.

### Unsubscribe delivers what already arrived

The NATS server hands a queue's message to one member, and forgets it. `nats.Subscription.Unsubscribe` discards the
messages that the client received and has not dispatched yet, so they are lost though another member could have taken
them, and their senders wait out an ack timeout. `unsubscribe` calls `nats.Subscription.Drain` instead, which stops new
messages the same way and delivers those. In a test with 64 concurrent callers of two replicas, one of them restarting,
`Unsubscribe` lost about 1 request in 400 and `Drain` none.

`Drain` returns at once, and nats.go removes the subscription in the background once its messages are dispatched, so
a handler can be called after `Unsubscribe` returns, as it can over the short-circuit. The connector counts and drops
such a delivery as it needs to ("Manual subscriptions" in its notes). nats.go does not subscribe again to a draining
subscription when it reconnects, so a drain that a reconnect interrupts leaves no interest behind on the server.

### Unsubscribe detaches locally even when NATS is gone

The transport sets `nats.MaxReconnects(-1)`, so a connection survives a broker outage of any length and resumes
when the broker returns. nats.go's default would give up after 60 attempts, 2 seconds apart, leaving every
connector on that connection dead until restarted, because a transport keeps its connection until `Close`.
`nats.IgnoreAuthErrorAbort` goes with it: without it, nats.go closes a connection for good once a server returns the
same authentication error twice, whatever the reconnect policy. nats.go reads `nats.creds` anew at each attempt, so a
connection whose credentials expired resumes once the file is replaced
(`TestTransport_ReconnectsAfterRefusedCredentials`). Until then, each refusal is logged as an error, about every 2 seconds
for each server, which is what tells an operator that the microservice is off the bus. The first connection does not
retry, so a microservice whose credentials are refused at startup still fails to start.

On a connection that is closed all the same, `nats.Subscription.Drain` returns `ErrConnectionClosed`, or
`ErrBadSubscription` for a subscription nats.go already closed. Either way the broker no longer holds the interest, so
`unsubscribe` treats both as success. It always finishes the local detach - drop the
NATS handle, remove the short-circuit route, unlink from the `Conn`'s list, mark done - and returns any other error
only afterwards. `Close` joins those errors; the transport never drains a connection, so none is expected.

The detach runs under the subscription's own mutex. `Close` and a concurrent `Unsubscribe` can reach the same
subscription, and both would otherwise run the detach and race on its fields. The second caller waits for the
first, then finds the subscription done. It must wait rather than return early: `Close` keeps unsubscribing the head
of the list, so returning while the subscription is still linked would make it spin until the first caller
finishes. `Close` reads the head under the list mutex and releases it before calling `unsubscribe`, so the two
locks are never held in opposite orders.

Detaching only on success would be a liveness bug, not a leak. `Close` unsubscribes the head of the list until the
list is empty, so a subscription left linked after a failed unsubscribe is retried forever, and the connector's
mandatory teardown never returns, skipping the final telemetry flush and ignoring its deadline. A failed
deactivation would also leave the subscription's in-process route live, so callers in the same process could still
reach a handler the connector considers off.

### Nothing is held back to send after an outage

By default, nats.go buffers up to 8MB of messages while it reconnects, and sends them once it is back. A request would
then run long after its sender got an ack timeout, with a full time budget, since the budget is relative, and a sender
that tried again would have the work done twice. So the buffer is off (`ReconnectBufSize(-1)`), and nats.go rejects a
publish while it reconnects. A publish that is already blocked inside nats.go, such as on the lock that it holds during
the handshake, can still succeed once it is connected. The buffer has a limit in bytes only, and none in time. Do not
check the status of the connection before a publish instead: it can go down in between, and the request would be
buffered all the same.

The error is a `503` with the fault code `undelivered`, since the message was not sent. Without the fault code, the
foreman would fail a step for good rather than send it again.

A response is lost too if it is ready during an outage, and its caller waits out its time budget or takes the responder
for gone. That is the price of a transport that holds nothing. Do not have a send wait for the connection to come back,
for a moment or for as long as the caller may wait: replies that wait hold their bytes without a limit, and hold up a
shutdown. If lost replies prove costly, a queue for replies alone, with a limit in bytes and an expiry, is the way.

### `Latency()` drives the connector's ack timeout

The connector calls `Latency()` after `Open` and uses the result as its `ackTimeout`. The transport returns:

- **10 ms** for short-circuit-only deployments (no NATS).
- **NATS RTT x 2 + 50 ms, rounded up to the nearest 100 ms** for single-server NATS.
- **250 ms** when the RTT measurement fails on a single server.
- **300 ms default** for multi-server NATS.

The 100 ms minimum is what was observed necessary on localhost under high load - anything below that over-fires on
transient hiccups. The `x 2 + 50` shape lets the formula scale up for world-wide deployments where RTT itself is large.
A single RTT measurement at startup is a weak basis for predicting steady-state ack latency, so this formula is
best-effort and may need adjustment as deployments evolve. Multi-server NATS just gets the conservative 300 ms default
because RTT to the connected server doesn't predict cluster-wide latency.

### `WaitForSub` flushes the connection

NATS subscription registration is asynchronous: `Subscribe` returns before the server has processed the `SUB`, and until
it has, messages published to the subject do not reach the subscriber. `WaitForSub` flushes the connection with
`FlushWithContext`, which sends a `PING` and waits for the server's `PONG`, for at most a second and no longer than the
caller's context allows, so a shutdown whose budget is spent does not wait on a broker that is down. The server
handles each connection's protocol in order, so the `PONG` confirms it has processed every `SUB` and `UNSUB` sent
before it. The connector announces new subscriptions to its peers only after that, so a peer that relearns its
responders is not told before the new subscription can answer. `TestTransport_WaitForSubConfirmsRegistration`
publishes from an independent client right after `WaitForSub`; with no wait at all, the message was lost in about a
third of runs.

Do not replace the flush with a fixed sleep: 20 ms was usually enough, but confirmed nothing, and cost 20 ms even on a
broker that answered at once.

The flush confirms only the server this connection is attached to. In a NATS cluster or supercluster, interest spreads
to the other servers asynchronously, and no client API waits for that, so a publisher attached to another server can
still briefly miss a new subscription. The wait is bounded by `waitForSubTimeout` (1 second), because the connector
calls it on every activation and deactivation, during startup and shutdown included, and plain `Flush` would wait 10
seconds on a broker that is down. A failure is returned, and the connector logs it and carries on: the subscription
stays registered, and nats.go replays it after a reconnect.

It's a no-op when NATS isn't connected (short-circuit subscriptions are synchronous).

### `SetPendingLimits(-1, -1)` is "no arbitrary limit"

NATS subscriptions default to bounded pending-message and pending-byte limits - when exceeded, NATS *drops* messages and
the subscription stays alive. The framework calls `SetPendingLimits(-1, -1)` to disable both limits.

The reasoning is not "memory pressure is fine," it's "any cap we pick would be arbitrary." Microbus consumes from the
bus quickly enough that hitting a finite limit in normal operation would imply something is already wrong - and at that
point silently dropping messages is worse than the symptoms of unbounded queues. If you observe memory growth on a slow
handler, the right response is to fix the handler, not to re-enable the cap.

### `mem.Alloc` / `mem.Free` for publish buffers

`Publish` / `Request` / `Response` allocate a 2KB-minimum buffer via `mem.Alloc` to serialize the HTTP message before
handing it to NATS, then `mem.Free` it. This is a per-process buffer pool to reduce GC pressure on the publish hot path.
The buffer is sized as `1KB + ContentLength`, so most small requests fit in the minimum 2KB block and small-payload
publishes don't trigger any allocation at all.

`mem.Alloc` returns the pool's own `*[]byte`, and `mem.Free` takes that pointer back, so an `Alloc`/`Free` pair
allocates nothing (`TestMem_NoAllocations`). A `Free` that took a slice would have to hand the pool a pointer to it, and
taking the address of the parameter moves it to the heap, one 24-byte slice header per call. A buffer that outgrows its
block, as `bytes.Buffer` does by moving to an array of its own, leaves the block untouched, so `Free` returns the
original to its pool.

### `Msg` carries one of three forms

`Msg` has three nullable payload fields - `Data`, `Request`, `Response`. Exactly one is populated:

- **`Request` / `Response`**: live HTTP object, used by the single-handler short-circuit zero-copy path.
- **`Data`**: serialized bytes, used by NATS receive, multi-handler short-circuit fan-out, and the connector's
  defragmenter.

Handlers that only handle one form will need to call `httpx.ReadRequest` / `httpx.ReadResponse` themselves on `Data` if
Request/Response is nil. The connector's `onRequest` does this - it lazily parses `Data` when needed and caches the
result on the `Msg`.

### `Msg.Subject` is populated by every delivery path

Every `*Msg` handed to a `MsgHandler` carries the NATS subject the message was delivered on. The transport sets
`Subject` where `Publish`, `Request` and `Response` build the `Msg` they deliver over the short-circuit transport, in
the fan-out branch of `deliverWithShortCircuit`, which builds a `Msg` per handler, and in the callbacks of `Subscribe`
and `QueueSubscribe` for NATS. The contract is unconditional: receivers can rely on `Msg.Subject` being non-empty for
any normally-delivered message.

This exists because NATS `PUB` ACLs in production pin each NATS user to publish only under their own source-segment
prefix. The framework's connector reads the source segment off `Msg.Subject` to recover an ACL-verified sender identity,
then overwrites the `Microbus-From-Host` header with that value before dispatch - see "Verified source on receive" in
`connector/CLAUDE.md`. Without `Msg.Subject`, the connector would have no transport-side handle for the verified
context, since the subject doesn't survive into the parsed `*http.Request` on its own.

The short-circuit transport carries `Subject` even though there is no broker to enforce ACLs in-process. This is by
design: the connector's verified-source path runs uniformly across both transports, and short-circuit's `Msg.Subject` is
the same string the publisher addressed (constructed by the publisher's connector from its own hostname). In-bundle
traffic gets the same observability as cross-bundle traffic without a separate code path.
