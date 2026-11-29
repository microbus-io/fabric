## Design Rationale

The `dlru` cache is a distributed LRU cache segmented across the replicas of a microservice. Each key is owned by
exactly one replica, chosen by rendezvous (HRW) hashing over the current membership set, and every operation is routed
to that single owner rather than multicast to all peers. It sits on top of the single-node [lru](../lru) cache (one
per replica) and is tied to the connector lifecycle: the connector constructs it during `Startup`, closes it during
`Shutdown`, and exposes it as `DistribCache()`.

These notes cover the *why*. The load-bearing idea throughout: **only the peer set must be agreed on (which is O(N)
and cheap); the key-to-owner map is never agreed on** - each peer computes it locally from the set.

### Owner-routed, not multicast

`owner(key)` is `argmax` over the members of `hash(key, memberID)` (rendezvous / highest-random-weight hashing). It is
a deterministic function of the membership set, so any peer that holds the same set computes the same owner with no
coordination. A `Store` or `Load` is therefore a single unicast to `id-<owner>.hostname/one`, not a broadcast to every
peer followed by an ack window. Ownership is inherently O(N) in the replica count - a map cannot make an `argmax`
O(1) - but N is small, so the per-operation cost is negligible next to a network hop.

Capacity still scales linearly with replica count, since each key lives on one replica - that was the original cache's
rationale too. The difference is that this design does not pay a cluster-wide fan-out on every operation to achieve it.

### The generation is a hash of the membership set, so there is no coordinator

The generation is `sha256` of the sorted member IDs. Any two peers that agree on the set derive the same generation
with zero coordination: no leader, no election, no version service. A membership change is observable as a generation
change. This is the entire consensus surface of the cache - peers agree on *who is present*, and ownership and routing
are pure functions of that agreement.

### The generation gate tolerates disagreement instead of preventing it

Owner routing is correct only when caller and owner share the same view, and during a membership change they briefly
will not. Rather than block or coordinate, each request is stamped with the caller's generation and the owner runs a
gate: accept if the stamp equals the owner's current generation, or, within an overlap window, the owner's
immediately-previous generation; otherwise reject with `417 Expectation Failed`. The gate governs loads and soft
stores: a rejected `Load` is a miss, a rejected soft store is dropped (it never overwrites, so dropping it cannot
leave a stale value), and a genuine `Load` miss is `404`. Hard stores and deletes are placed differently, below. The
gate is enforced at request time off the cache-level generation. Values are stored as bare `[]byte` with no
per-element version stamp; an earlier per-element generation/monotonic pair was write-only dead code and was removed.

The caller reads the owner, the generation, and the previous owner and generation from one snapshot of the
membership sets. For a load, that pairs the owner with a hash of the very set it was computed from, so a recipient
that accepts the stamp owns the key under the stamped view. That view can be one the recipient has since left: a
reader that has not yet processed a join still reaches the previous owner, which serves its copy until it sheds it,
even after a newer store at the new owner has returned.

### Writes use the recipient's view and broadcast a single-key invalidation when needed

The gate cannot fence writes. A routing decision can go stale before it is acted on - the membership changes between
routing and dispatch, or the caller simply has not yet processed a join - and the old owner still accepts the
previous generation, so it would take a write for a key it has already shed. Rejecting the write is no better: a
dropped overwrite leaves the earlier value serving on the new owner, which is a stale serve, not a miss.

The recipient checks ownership and writes a hard store under the membership lock. The local fast path uses the
same check, and keeps the route it took before the lock if the membership sets have not changed since. A recipient
that no longer owns the key clears its local copy under the write lock and forwards the value once to the owner in
its view. The owner applies it as a hard store, which wins over an earlier soft store in
either order. If the forward reaches a replica that also lacks ownership, or an addressed store gets no ack, a
single-key broadcast invalidates the key on the responding replicas. A hard store's `417` asks the caller to
rediscover membership after the request has been handled.

That `417` carries a `Dlru-Applied` header, because an owner on a release before this placement rejects a
stale-generation hard store with a `417` and does not apply it. A caller that gets a `417` without the header
invalidates the key, as it does when an owner does not ack. Taking every `417` as applied would bring back, for the
length of a rolling upgrade, the stale serve that placing writes by the recipient's view removes, and an upgrade is
when membership changes most. The header covers only that rejection. An owner on an earlier release accepts a hard
store stamped with its previous generation without checking ownership, so until every replica runs a release with
this placement, such an owner can still keep a write for a key it has already shed.

A caller that sees a handoff for the key broadcasts a `Delete` immediately. Otherwise it sends the delete to the
owner. The recipient uses its current view and broadcasts if it sees a handoff or no longer owns the key. It makes
that decision under the same membership lock as a local delete. Each receiver applies the broadcast locally once.
A refill at the current owner can survive while another receiver is still applying the same invalidation.

When the caller and recipient share a stale view, neither sees the handoff. A hard store lands on the old owner,
and its later shed yields to whatever the newcomer already holds. A delete removes the old owner's copy and misses
the newcomer's. The newcomer can then keep serving an older value after the store or delete returns. A recipient
that receives a generation it does not recognize re-derives membership itself (below), so a replica that missed a
join stays stale only until the first request from a replica that saw it.

The broadcast is best effort, and the replicas that matter are confirmed. The broadcasting replica checks the
responses for the key's owner and previous owner in its own view. It sends each one that did not confirm an
addressed delete marked as forwarded, which the recipient applies locally with a tombstone and does not broadcast
again. That covers an owner that missed the broadcast, and one running a release that predates `invalidateKey`,
which rejects the action but handles an addressed delete. Failures at other replicas are logged at debug level rather
than failing the operation, so one unhealthy or older replica cannot fail every invalidation during a rolling deploy. A
replica that is neither owner nor previous owner and misses the broadcast keeps no tombstone. It can hold a copy
only if the key changed owners twice within the window, the depth limit below.

An owner that applied the broadcast but whose confirmation was lost gets the addressed delete too, and applies the
invalidation a second time. A value refilled in between is erased. That is a miss, not a stale serve: the refill is
newer than the invalidation, and nothing older comes back. Applying each invalidation once would take an ID that
every replica remembers for the window, which is state kept to save one miss.

### Previous-generation retry covers the ownership handoff

When a key's owner changes, the key is a miss on the new owner until it is shed there. Within the overlap window, a
`Load` miss triggers one retry against the *previous* generation's owner, stamped with the previous generation, which
that owner still accepts because its own gate honors its recent-previous generation. First hit wins. It is a single
sequential retry (depth 1), not a parallel multi-generation gather. This is the read-side safety net for the handoff
window; the write side is handled by offload plus soft store, below.

If a hard store at the new owner expires before the shed finishes, the retry can still read the retained copy
from the previous owner. The new owner's tombstone prevents the shed from restoring that copy there.

### Two subscriptions: control broadcasts vs. addressed data

`/all` is a no-queue multicast (`sub.NoQueue`) reached by every peer. It carries `ping` (discovery), `join`,
`leave`, `clear`, `deletePredicate`, and `invalidateKey`, plus the cluster-wide aggregates `weight` and `len`.
`/one` is addressed directly to one replica through the `id-<owner>` hostname prefix; it carries the data plane -
`store`, `load`, `delete` - to exactly the owning replica. Splitting them keeps the hot data path a unicast to one
peer, while the rare control operations that genuinely need every peer stay a broadcast. Both dispatch on a `do` query
argument, and both reject any message whose `FromHost` is not this microservice's hostname, so only same-microservice
peers participate.

Unlike the original cache, there is no `FromID` self-filter: discovery, join, and leave broadcasts deliberately reach
the sender too. A replica counts itself among the responders to its own `ping`, and its own `leave` on `Close` removes
itself from the set through the same handler that removes any other peer.

### Membership is learned by broadcast, and startup convergence is synchronous

A replica discovers peers by broadcasting `ping` on `/all` and collecting responder IDs. It re-discovers periodically
(default one minute) and immediately when a request to an owner times out (see below). The discovery loop starts
inside `NewCache`, so it is already waiting out the default minute when a caller sets a shorter interval;
`SetPingInterval` therefore wakes the loop to re-arm its timer, or the new interval would apply only after that minute.
On startup a replica announces itself with `join`. The subtle part is that a freshly-started cluster must converge
*without* waiting for the periodic ping, or replicas would disagree on ownership for up to a minute. Two invariants
make convergence complete by the time every `NewCache` returns:

1. **The join exchange is two-way.** `broadcastJoin` both announces this replica (peers add it in their join handler)
   and absorbs each responder's ID into its own set. For any pair of replicas, at least one broadcasts after the other
   has activated, and that single broadcast teaches both directions, so a join that races ahead of a peer's activation
   can no longer leave the two permanently unaware.
2. **The owner sub is activated before the broadcast sub, and the join is broadcast after both.** A peer only ever
   answers a ping or join through its `/all` handler, so activating `/one` first guarantees that any replica another
   node learns about is already able to serve store and load - nothing routes to an owner whose data handler is not
   yet up. The join must be broadcast *after* `/all` is active, not between the two activations, because a node must
   be able to receive joins (not only send them) for the two-way exchange to reconcile both directions.

`TestDLRU_ConcurrentStartupConvergence` pins this at the default one-minute ping interval, so a regression cannot hide
behind periodic re-discovery.

### One offload serves both shutdown and join; soft store makes it safe

When ownership moves, the old owner must ship the displaced keys to the new owner. A single `offload` pass covers both
triggers: on `Close` this replica has already removed itself from the set, so every key moves; on a `join` only the
keys the new peer now owns move. It snapshots the membership and generation, then, for each key it no longer owns,
fires a **soft** store (`?do=store&soft=true`) to the new owner and deletes the key locally.

Soft store is the conflict-safety mechanism, and it is why the cache needs no versions. A soft store is store-if-absent
(the lru's atomic `LoadOrStore`): it fills the key on the new owner only if nothing is there. Combined with
delete-on-shed (a replica never keeps a key it no longer owns), this resolves the shed race - old owner leaves
rotation, an upstream write of V2 lands on the new owner, the old owner then offloads its stale V1 - in favor of the
live write, in either interleaving. The offloaded V1 cannot overwrite V2 (soft store yields), and a subsequent hard
write of V2 always wins over a soft-stored V1. `TestDLRU_ShedInFlight` freezes the shed mid-pass, via a checkpoint, to
pin both this no-clobber property and the read liveness the previous-generation retry provides during the window.

### Per-key tombstones fence late sheds

Each invalidation broadcast recipient records a per-key tombstone for twice its offload duration, even if its own
membership has yet to change. A routed local delete records one during its local transition window. An owner also
records a tombstone when it accepts a forwarded hard store or sees that the key changed owners. This keeps an old
shed from refilling the key if the hard-stored value expires or is evicted before the shed arrives. The write and its
tombstone share the membership write lock. A soft store holds the read lock from its tombstone check through its
fill. A hard store can refill a tombstoned key.

A hard store that stays on its owner and records no tombstone takes only the read lock, which already keeps out
membership changes, deletes and tombstones. A soft store that runs beside it needs no ordering: the local `lru`
cache serializes the two writes, and the hard store wins in either order. Taking the write lock for every hard store
would make each local store block the routing of every concurrent operation. Anything that removes the key instead
of replacing it needs the write lock, because a soft store's read lock keeps out only writers: a removal under the
read lock could run between the soft store's tombstone check and its fill, and the fill would bring back the earlier
value after the operation returned. That covers a recipient that clears its copy for another owner, and a value too
heavy for the local cache, whose store keeps nothing and so acts as a delete. The weight limit is mirrored under the
membership lock by `SetMaxMemory`, so the check needs no lock of the `lru` cache.

`Clear`, `DeletePrefix`, and `DeleteContains` cannot tombstone the keys they must suppress by name: a key mid-shed
sits on no replica, so no walk can match it. They instead record a blanket "accept no soft stores until" timestamp
covering the window - heavier, but these are rare invalidation events, and a rejected shed is just a miss.
Tombstones live in a side map, so `Len` and `Weight` count cached entries. Peer discovery removes expired tombstones.

### Offload fires and drains within a bounded budget

The soft stores are fired without waiting for each response (throughput), then *all* responses are drained once at the
end. Draining is what makes it safe: it waits roughly one round trip in total rather than one per key, and it ensures
the fire-and-forget response goroutines have settled before `offload` returns, since otherwise they would outlive
`Close` and race the connector's teardown. The whole pass is bounded by `OffloadDuration` through a context timeout,
so `Close` cannot linger. Nor does it wait past its context for the discovery loop: the connector's wait for replies
does not observe cancellation, so a ping in flight whose peer has acked but not yet replied would hold `Close` for the
default time budget of 20 seconds. That ping ends on its own afterwards and only updates the membership of a cache that
is being discarded. The loop then starts no other: it checks for cancellation after every wakeup, because `select`
picks at random between a ready cancellation and a queued discovery, and a discovery on a cancelled context with no
deadline would still publish. `Close` skips the departure broadcast and the offload pass altogether when its context is
already done: a cancelled context with a deadline still in the future would otherwise let the broadcast go out, and the
offload would copy the cache and hash every key only to ship none of them. A join's offload always runs, because it is
what drops the keys the replica no longer owns. The connector sets its own cache's `OffloadDuration` to 1 second, and
closes it on a context that has already ended, skipping the departure broadcast and the offload, when little of its
shutdown budget remains. That same knob defines the overlap window used by the gate and the previous-generation retry:
the window is `2 x OffloadDuration` (8s by default), enough for an offload to drain plus margin for the change to
propagate.

### A dead owner is a 404, and it coalesces into one re-discovery

If an addressed request gets no ack, the connector reports a 404. A `Load` treats it as a miss. A `Store` or
`Delete` broadcasts a single-key invalidation because the unavailable owner might have already handed the key off.
The unavailable owner itself is taken to have left, with its copy, which holds for a crash but not for a replica
that was only cut off (see the failure boundary below).
The caller signals the discovery loop to re-derive membership immediately. The signal is coalesced
through a capacity-1 channel, so a burst of timeouts to a departed owner queues at most one re-derivation. A 417
gen-mismatch triggers the same signal: mid-transition it is redundant (the caller converges through the join and
leave broadcasts anyway, and re-derivation is a no-op once views agree), but a caller that missed a membership
broadcast would otherwise keep stamping a stale generation until the next periodic ping. The recipient of a
generation it does not recognize signals its own discovery loop for the same reason: either view may be the stale
one, and a recipient that missed a join would otherwise keep accepting writes for keys it no longer owns.

### The failure boundary: crash is safe, partition is lossy

A crashed replica takes its share of the cache with it; those keys become misses and are recomputed, which is safe for
a cache. A network partition is the hard case: each side sees a different membership set, derives a different
generation, and computes different owners, so the same key can be written independently on both sides (a lossy
split-brain). The cache does not attempt to prevent this - preventing it would require the coordination the design
deliberately avoids - and it is CAP-unavoidable for an available cache. Cache only what you can afford to lose and
recompute.

A replica that is alive but unreachable for a while is a small partition, and the cache treats it as a crash. An
addressed store, delete, or invalidation that gets no ack counts as done, on the assumption that the replica is gone
and its copy with it. A replica that was only cut off, for example while its NATS connection was down, missed the
operation and keeps the earlier value. Once it is reachable again, every replica that still lists it routes the key
to it, so a `Store` or `Delete` that returned without error is followed by the earlier value. Dropping the replica
from the caller's membership does not prevent this, since the other replicas keep listing it. Failing the operation
instead would not tell a crash from a cut-off either, and would fail every store and delete of a crashed or
restarted replica's keys until the transition window passes, through every rolling deploy.

### Subscriptions are owned by the cache; Close unsubscribes before offloading

`start` registers `/all` and `/one` with `sub.Manual()` so the connector's automatic activation passes skip them, then
activates them itself so the cache is reachable from inside `OnStartup`. `Close` symmetrically ends the discovery loop,
announces departure, drops itself from the set, `Unsubscribe`s the subs (a full unsubscribe, not just a deactivate),
then offloads and clears. Unsubscribing before the offload guarantees the offloaded stores route only to peers, and a
full unsubscribe rather than a deactivate is what makes connector restart safe: the connector resets
`distribCache = nil` after `Close` and constructs a fresh cache on the next `Startup`, which would fail on a duplicate
subscription name if the prior subs were left registered. The restart contract covers both a clean
`Shutdown`-`Startup` cycle and the case where the first `Startup` failed inside `OnStartup` and the connector still ran
`Shutdown` to clean up.

### Options that do not fit the single-owner model are no-ops

For API compatibility with callers of the original cache, `Store` and `Load` accept the same option set, but two are
deliberate no-ops. `ConsistencyCheck` is moot: with a single owner there is no second copy to disagree, so the
generation gate replaces the original's checksum broadcast entirely. `Replicate` (write-to-all) contradicts the
single-owner model and its capacity rationale, so it is accepted and ignored rather than silently changing routing.
`Compress` (brotli behind a four-byte magic-word prefix, so compressed and uncompressed values coexist) and the load
options `Bump` / `NoBump` / `MaxAge` are honored, threaded through to the owner's local lru. The magic-word scheme
has a known collision: an uncompressed value that happens to begin with the prefix bytes is misread as compressed on
load and fails to decode. At roughly 2^-32 per arbitrary binary value this is an accepted trade-off of coexistence;
callers storing adversarial or high-volume raw binary should compress uniformly.

### Compute fills hand each caller its own bytes

`LoadOrCompute` runs one maker per key per process through `singleflight` and hands its result to every caller that
waited on the key. A caller may edit the slice it gets, as it may the one `Load` returns, which clones a local hit and
reads a remote one into a new buffer. A result that `singleflight` reports as shared is therefore cloned for each
caller. An unshared result is the maker's own slice going back to the caller that made it, and is not copied.

`marshalValue` turns a string into a read-only view of its memory. That is safe for `Set`, because `Store` clones a
local value and serializes a remote one. It is not safe for `GetOrCompute`, whose bytes can reach a `*[]byte` value
unshared, where a write would fault or change the string. `GetOrCompute` copies a string instead.

### Weight and Len sum disjoint shards

Because each key lives on exactly one owner, cluster-wide `Weight` and `Len` are a broadcast over `/all` that sums each
replica's disjoint local total, with no de-duplication needed (unlike a replicated cache). `Hits` / `Misses` and the
`microbus_cache_operations` counter are per-replica; the counter carries `op` (`store` / `load` / `delete`) and, for
loads, `hit` (`local` / `remote` / `miss`).

### Where the design deliberately stops

This is the minimal lossy design, and several natural extensions were considered and intentionally left out because
the simpler machinery already keeps every failure in the miss bucket (safe) rather than the stale-serve bucket
(dangerous). Recorded here so they read as chosen scope, not oversights:

- **Eager delete-on-shed, not retain-then-delete or migrate-on-read.** An old owner deletes each key the instant it
  ships it, and ships every value it no longer owns. A brief retain window plus pull-on-read would avoid shipping the
  cold tail that is never read again, at the cost of per-transition bookkeeping. It was not built because eager shed
  plus the previous-generation retry is simpler and a transient miss is cache-tolerable.
- **Depth-1 previous-generation retry, not a parallel multi-generation gather.** Two topology changes inside the
  overlap window can strand a key, which degrades to a miss, never to a stale serve. Surviving deeper churn would
  need a parallel gather across several generations' owners (reconciled by version), which in turn would need the
  per-key version stamps below.
- **No cross-owner version reconciliation.** There is no per-key version (node-ID-tiebroken counter, wall-clock LWW,
  or HLC). It would only matter if concurrent writes to the same key landed on two different owners and had to be
  ordered by value; soft store plus delete-on-shed makes that unnecessary in the single-owner steady state.
- **404 re-derive is local, not a coalesced cross-node broadcast.** A tagged, de-duplicated broadcast would shorten
  the post-crash miss window cluster-wide, but it is an availability optimization, not a correctness one (a crash only
  ever produces misses), and a naive version risks an N-squared ping burst.

These become worth revisiting only at large N with a hot cache; the correctness machinery (gate, soft store,
delete-on-shed, prev-gen retry) does not change if they are added.

### Test seams: faults and checkpoints

The cache embeds a `seamster.Seamster` (inert in production). Faults make a site misbehave: `skipLeave` (drop the
departure announcement, exercising periodic rediscovery), `staleGen` (stamp a mismatching generation, exercising the
gate), `skipOffload` (skip shedding, parking a stale copy on the old owner for previous-generation tests), and
`legacyStore` (reject a stale-generation hard store as an earlier release does, for rolling-upgrade tests).
Checkpoints pause a precise interleaving. `offloadBeforeStore` pauses a shed just before a displaced key ships.
`afterRoute` pauses a `Store` or `Delete` after choosing its owner. `beforeSend` pauses a hard store before
it is sent, including a forward. `beforeInvalidateKey` pauses a broadcast recipient before its local delete.
`beforeSoftFill` and `afterSoftFill` pause a soft store after its tombstone check and after its fill, while it holds
the read lock. `beforeWriteLock` pauses a hard store that needs the write lock after it has left the read lock.
Tests use the `Seams()` accessor and exported checkpoint constants. The seams are disabled in production.
