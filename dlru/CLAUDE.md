## Design Rationale

The `dlru` cache is a distributed LRU cache segmented across the replicas of a microservice. Each key is owned by
exactly one replica, chosen by rendezvous (HRW) hashing over the replica's view of the membership, and every operation
is routed to that owner. It sits on top of the single-node [lru](../lru) cache (one per replica). A microservice
creates one with the connector's `NewDistribCache` in `OnStartup`, which calls `NewCache`, and closes it in
`OnShutdown`.

### The contract

A value never rolls back during normal operation, rolling deploys and the ownership changes they cause included. A
`Load` never returns a value older than one that a `Store` wrote, or that a `Delete` removed, when that `Store` or
`Delete` returned before the `Load` began, and once a `Load` has returned a value, no later `Load` returns an earlier
one. Misses are always allowed. Where the contract cannot be guaranteed, a violation takes a rare failure, and the
cache heals itself afterwards. "Where the guarantee ends" below lists those failures.

Guaranteeing the contract under every failure would take an authority that says which replica may serve a key, and
leases, so that a silent replica stops serving on its own. Core NATS offers no such authority, and running Paxos or
Raft among replicas that autoscale, keep their data only in memory and take a fresh ID on every start fits poorly.
The cache instead makes ownership moves safe in the normal case, and turns every failure it can detect into misses.

### No values move between replicas

A replica that loses keys to a joiner drops them, and a replica that leaves drops its own. Nothing is shipped, so a
key's value is only ever one that its current owner accepted, and the whole class of hand-off races (a shipment that
arrives after a newer write, a copy that outlives its sender's authority) does not exist. The cost is misses after
every membership change: a join drops about 1/(N+1) of the cache, a leave about 1/N, and a full rolling restart keeps
none of the entries present when it began. An application whose performance depends on the cache's warmth rolls out
slowly, or uses an external cache.

### Views, attempts and states

A replica's view maps each member's ID to the member's latest known attempt. An attempt is a number from a counter that
only increases within a process, taken anew by every announce. A replica's ID is its connector's, which a cache closed
and created again under the same name on the same connector shares, in the same process, so a later announce under an
ID always carries a higher attempt, and a message about an earlier attempt (an announce, a goodbye, a probe result, a
reset prompt) is recognized and ignored. Random attempts would not do: a replica that sees two attempts of one ID could
not tell which came later. The attempt of a member that said goodbye is remembered for two ping intervals, so that
neither a late announce of that attempt nor a late answer from it to a joiner brings it back.

A replica is pending from its announce until it activates, active after that, and leaving from the start of `Close`.
Only an active replica serves or accepts, and only the keys it owns in its own view.

### Join: a joiner waits for its peers to agree on the view

A joiner subscribes, broadcasts an announce, and stays pending. Each member, on the announce, adds the joiner under
the membership write lock, drops the keys that move to it (a key moves only if the joiner's hash for it beats the
member's own, so one hash per key), and answers with the digest of its view. The joiner adds every member that
answers to its own view, and activates once they agree: every member in its view has answered this attempt, with the
digest of the joiner's own view. In the common case that is the first broadcast and its answers.

This is what makes the hand-off safe. Until an old owner has processed the announce, it is the only replica that
accepts the key; once it has, it drops the key and refuses writes to it. Two active replicas that are both alive have
each other in their views: whichever announced later waited for the other's answer, which taught it the other, and
the other added it on receiving the announce. Both views then rank the two the same way, so at most one of them owns
any key.

When the views disagree, the joiner waits rather than activate beside a member it does not know of. A disagreement
means that a member's view is behind, such as one that still lists a replica that crashed, or that an answer went
unheard, such as one whose ack was late. Both heal by themselves, so the joiner repeats its announce by broadcast:
the first repeat a few milliseconds later, with jitter, since replicas that start together disagree at first and
their repeats would otherwise cross, and later ones every second. A repeat carries the joiner's digest. A member
that already handled the announce only answers it, without scanning its shard again, and a member whose view differs
from the joiner's also rediscovers its peers in the background, which removes a crashed member within a probe
delay. It answers at once rather than after rediscovering, since the joiner's next repeat sees the healed view
anyway. A member rediscovers only on a repeat, and only when its view differs, so a join whose views agree costs one
broadcast.

A joiner never activates while an answer reports a view other than its own, however long its repeats go on. Two
joiners that each activated beside a view they knew to differ could both own some keys, and once their late announces
made every view agree, nothing would be left for rediscovery to find, so the stale value at the key's owner would
survive. A pending joiner only costs misses on the keys that move to it, and `NewCache` returns after one retry
interval whatever the join's state, so a long join does not hold up a microservice's startup.

Every member in the joiner's view must answer this attempt, even one whose own announce the joiner has processed: that
announce may have been delivered after its sender activated, so its sender is not necessarily waiting for the joiner. A
member of the joiner's view that leaves the last few broadcasts unanswered is taken to be gone and removed from the
view, as a broadcast takes a silent member to be gone. Without this, a crashed replica that the joiner had learned of
would stay in its view, which pending replicas do not rediscover, and keep it pending forever. A member that the joiner
learned of from its announce, rather than from an answer, counts as silent only from the tally that first finds it: its
announce may have arrived while the joiner's latest broadcast was out, before it could answer one. Counting it from
the join's first broadcast instead drops it at that tally from the third broadcast on, and the joiner activates beside
a live replica that it does not list. The stress tests showed this.

A member refuses an announce of an attempt that has ended, as its sender's goodbye or a later announce shows, and one
of a member that it dropped, unless the announce clears the cache ("One way back", below). Either refusal makes the
joiner rejoin. Answering a refused announce as if it had been applied would let the joiner activate while that member
still owns the keys that move to it.

A join that heard from no peer at all, or dropped a silent member, may have left a live replica out. Outside a
testing app, whose replicas all share one transport, such a joiner rediscovers a few seconds after it activates.

Rediscovery finds a replica left out only while the views still disagree. Two replicas that each activated alone,
and handle each other's announces late, end up with agreeing views, and each kept the keys it owns among the two,
whichever replica wrote them last. So a replica that activated alone, outside a testing app, rejoins when the first
peer joins it within two ping intervals, which clears every shard. It cannot tell a late announce from a genuine
joiner, so when a second replica joins one that started alone shortly before, the young cache is cleared once.

A recipient that has not processed a pending joiner's announce handles the joiner's requests normally: the joiner
routes a key to the recipient only when the recipient outranks it for that key, so adding the joiner changes nothing
about that key.

### One way back: a rejoin clears the cache

Two replicas that are alive but have been apart, since one dropped the other or never learned of it, may both have
owned the same keys, so any replica may hold a value that another superseded. Nothing tells which, so the one way back
together is a rejoin: the replica that was left out resets, and its announce has every member clear its shard before it
answers. The whole cache starts over.

A member that fails its probes is dropped, and remembered in `dropped`, since it may be alive. From then on, the two
come together only with a join that clears the cache, whichever of them announces: a member refuses any other announce
of one it dropped, and a clearing one of the attempt that it dropped, which is a late one whose sender has not cleared
its shard since, and a joiner that hears from one it dropped starts over as a rejoin. Without this, a replica that was
cut off, and is prompted to reset before it finds that its peers no longer list it, would come back with an announce
that clears nothing. Every view would then agree, and the values superseded in the meantime would be served again. A
replica that activates also records the members that it knew before, in this join or an earlier view, and that are
neither in its view nor said goodbye: it may have been cut off while it was joining, and have activated alone. The
record is deleted once the member says goodbye, or a join has cleared both shards. It does not expire, since a replica
can be cut off for any length of time, and a member that crashed leaves its ID behind, which no later replica has.

A crash therefore clears nothing: a replica that crashed never comes back, and the survivors keep their keys. Nor does
a slow reply: a write that is not answered resets its owner alone. Do not clear the whole cache on a timeout. A system
that is overloaded times out, and the misses that follow add to its load.

### Leave: refuse, goodbye, unsubscribe

`Close` makes the replica leaving under the membership write lock, which waits out the writes it is applying, and
drops its shard. From then on its loads miss and it refuses writes and announces. It then broadcasts a goodbye naming
its attempt, and unsubscribes. A member that processes the goodbye removes the leaver, if its attempt matches, and the
leaver's keys start empty at their next owners. A joiner that subscribed after the goodbye went out never hears it,
and its announce can reach the leaver before the leaver unsubscribes, so the refusal is what keeps the leaver out of
the joiner's view. A write that reaches the leaver after the goodbye is refused, and its sender's invalidation removes
whatever the next owner accepted since. When the context given to `Close` is done, the leaver skips the goodbye, and
its peers treat it as crashed.

### Writes: applied, refused, or unanswered

- **Applied.** An active owner applies a store or delete that names its current attempt.
- **Refused.** A recipient refuses a write when it is pending or leaving, does not own the key in its view, the write
  names another attempt, or the sender is neither on its list nor pending. A refused write was not applied. Its
  sender broadcasts a single-key invalidation and returns as though the value had been evicted. A recipient never
  forwards a write: a forwarded write that stays in flight cannot be fenced by its sender.
- **Unanswered.** A write that gets no ack, or no answer within its budget, has an unknown outcome, because a recipient
  runs a handler whether or not its caller is still waiting. The sender broadcasts an invalidation and prompts the
  recipient to reset the attempt the write named. The reset fences the write: a write already applied is cleared with
  the shard, and one applied later names the old attempt and is refused. The write returns as evicted if the prompt is
  answered with a 200, which confirms that the attempt has ended, or if the recipient has since said goodbye or reset,
  since then the write can no longer take effect. Otherwise it returns an error, and the sender rediscovers. The prompt
  is not repeated: it is lost only when the recipient is cut off, and one that is cut off for long enough to be dropped
  comes back with a rejoin, on a new attempt.

A recipient also refuses a write that reaches the point of applying it after its own deadline, which the time budget
puts no later than its sender's: the sender has stopped waiting and treats the write as unanswered, so the write is
dropped rather than applied late. This fences a write held up after it arrived, whatever becomes of its sender.

A dispatched `Store` or `Delete` that returns an unknown-outcome error may still apply, even after a later
successful write. Once a reset prompt reaches the recipient, the value is cleared, and the key becomes a miss; the
later write's value is not restored. A reset prompt to a connected recipient is never lost, since the transport sets
no pending limits: it arrives late, if the recipient is stalled, and still fences the write. It is lost only when the
recipient is cut off, or when the sender dies between giving up on the write and sending the prompt, which "Where the
guarantee ends" covers.

Once sent, a write resolves on a budget of its own, detached from the caller's context and at least a second, and its
fallback runs on another, so that a caller with less than a round trip left (which `Publish` refuses to send for)
still learns the outcome or fences it.

A load is served by an active owner and misses otherwise, including when the owner does not ack or refuses it.
Lagging readers that reach a former owner miss rather than being forwarded.

### Broadcasts complete on explicit answers

A cache broadcast (an invalidation, `Clear`, a predicate delete) is one multicast. A member of the sender's view that
does not answer it is taken to be gone, and the sender rediscovers, which removes a crashed member within seconds. A
member that answers with an error makes the operation fail. There is no retry and no addressed follow-up: the cache
relies on a broadcast reaching, and hearing, every connected member, and where it does not, the fix belongs in the
connector's multicast rather than in a workaround here. A connected member never drops a message, since the transport
sets no pending limits, so a live member misses a broadcast only when it is cut off from NATS ("Where the guarantee
ends"). The multicast can still go without a live member's answer: one whose ack is later than the ack timeout, or one
that joined moments before the connector learned of it. Such a member applies the broadcast anyway, but possibly after
the operation returned, when a load can still read the old value from it. Failing the operation on a missing answer
would make every `Clear` and invalidation fail for the seconds between a crash and the crashed member's removal.

Answers carry the digest of the answerer's view, and include the view's members only when the request's digest
differs. In the steady state every view agrees, so pings and broadcasts carry no member lists: at 256 replicas, a
round of pings that each carried a list would move tens of millions of entries.

### Rediscovery, disagreement, and self-healing

Each replica pings its members on an interval (one minute by default), a few seconds after a join that may have left
a replica out, and promptly when a request shows that a view may be behind (no ack, a refusal for route, attempt or
sender, a request from an unknown peer). A member that does not answer gets an addressed probe a few seconds later
and is removed only if that fails too, and only if its attempt is still the one probed. Rediscovery never adds a
member: a replica joins only by announcing.

When the lists of two active replicas disagree about one of them, the replica that its peer's list lacks rejoins: it
resets, and its announce asks every member to clear its whole shard before answering. A disagreement means a live
replica was left out of a view, and both sides, and any third replica that accepted a write from one of them, may hold
values the others superseded, so the whole cache is cleared. The view that rediscovery took before its ping can be
behind by the time the answers are in, if either replica reset and rejoined in between, so it looks again at the
current view before it asks for a rejoin. Every reset that follows from something a replica observed names the attempt
that it was observed on, and does nothing once the replica has moved on from it.

A replica that no peer answers is treated like any other: each silent member is probed, and removed only if the probe
fails. Rejoining at once when no peer answered the broadcast ping would spare a cut-off replica's own process the
values it holds, but it misfires when the only other members merely miss the broadcast, such as one whose
subscription interest has not reached the pinging replica's NATS server: the rejoin empties the replica's view in the
middle of another replica's join, whose answers can then agree on a view that lacks the deaf member, and both own its
keys. The stress tests reproduced this. The survivor of a two-replica cache also keeps its keys when the other crashes.

Membership messages (announces and their repeats, goodbyes, pings, probes and reset prompts) each run on the fallback
budget, two seconds, rather than on the cache's lifetime, which has no deadline. A member that acks and then crashes
would otherwise hold a join, a `Close`, or the whole rediscovery, for the silence that the connector tolerates before it
presumes a responder gone, 20 seconds, or for the default time budget of 15 minutes in `LOCAL`, where no heartbeats are
sent. The cost is that a member that acks a probe but takes longer than the budget to answer it counts as failed, which
is the stall "Where the guarantee ends" lists.

### Where the guarantee ends

- **A live replica removed from a view**, after it failed two probes (a stall, or a slow answer), accepts and serves
  its keys alongside their new owner until the disagreement is found and the cache cleared.
- **A live member that misses a pending joiner's repeats.** A joiner drops a member of its view that leaves its last few
  broadcasts unanswered, with no probe, and a member that stalls, or misses the announces, for that long is dropped as a
  crashed one would be. If the joiner then activates, it serves the dropped member's keys alongside it until the
  disagreement is found and the cache cleared.
- **A replica cut off from NATS** serves its own process values superseded elsewhere: once its probes fail, it removes
  its peers and owns every key. Its peers are not misled: their requests to it go unacked, so they rediscover and
  remove it within seconds. On a disconnect the replica should stop serving and accepting, and rejoin when it
  reconnects; that needs the connector to fan its reconnect events out to every cache, which it does not do yet. Even
  then, it learns of a connection that died silently only when nats.go declares it stale, about six minutes with the
  transport's defaults. Until reconnect events reach the cache, the reconnected replica is found by rediscovery: its
  peers' lists lack it, so it rejoins and the cache is cleared. When a peer's prompt to reset an unanswered write
  reaches it first, its join becomes a rejoin too (One way back, above). A replica cut off only long enough to miss a
  broadcast, and back before its peers removed it, is not found that way, since the views agree: it keeps what the
  broadcast removed elsewhere, until reconnect handling makes it rejoin.
- **Replicas that start together with no existing member** can each activate alone: on different NATS servers, each
  can announce before the other's subscription interest arrives, and on any server, each can handle the other's
  announce too late for its answer to count. Until the views meet, both serve every key. The rediscovery that follows
  a join that heard from no peer finds the disagreement a few seconds later, and a late announce that makes the views
  agree first makes the replica that activated alone rejoin (Join, above), so either way the cache is cleared.
- **A write queued at a stalled owner, whose reset prompt never arrives.** When the owner stalls before it receives
  a write, for longer than the sender's ack timeout, the write's deadline counts from its late arrival, so only the
  reset prompt fences it. If the sender dies between giving up and sending the prompt, or the owner is cut off when
  it is sent, and a later write of the key lands first, the late write replaces it. Its value survives until it is
  rewritten, evicted, or reaches the max age. Closing this would take tracking each entry's last writer and purging a
  crashed sender's entries when it is removed, which is not worth it for a coincidence of three failures. A shorter
  `maxAge`, or `MaxAge` on a load, bounds how long such a value survives.
- **A broadcast whose multicast misses a live member's answer** ("Broadcasts complete on explicit answers", above).
  The member applies it after the operation reported success, and a load in between can read the old value from it.
- **A split between NATS servers** is not handled: each side forms its own cache.

### Subscriptions are owned by the cache

A cache lives at `:888/dcache/<name>`, with subscriptions named `Dcache<Name>All` and `Dcache<Name>One`, which cannot
collide with those of the microservice's features. The name is a letter followed by letters or digits, so that the
route and the names derive from it directly. The port is not the caller's choice: `gencreds` grants every
microservice `PUB` on its own `:888`, while on another port it would have to find the cache's requests to its peers in
the microservice's code, but they are made inside `dlru`, so NATS would deny them in production.

`start` registers `/all` (a no-queue broadcast) and `/one` (addressed through the `id-` prefix) with `sub.Manual()`, so
the connector's activation passes skip them, and activates them itself, so the cache is reachable from inside
`OnStartup` and through `OnShutdown`. Both lead to one handler, which dispatches on the `do` query argument and rejects
messages from other hosts. The replica takes its attempt and becomes pending before it subscribes, so no request ever
sees it without one. `Close` runs once: a call that overlaps with another fails, since only the microservice closes its
cache, and a second call is a mistake in it. Taking the cache down twice could take off, by name, the subscriptions of
a cache created since. `Close` unsubscribes fully, rather than deactivating, so that `NewCache` can create a fresh
cache under the same name, and so the same subscription names. A cache that the microservice does not close has its
subscriptions taken off, and logged, by the connector's check after `OnShutdown`, as any manual subscription left
active.

The cache records the size of its local shard in the connector's `microbus_cache_elements` and
`microbus_cache_memory_bytes` gauges, labeled `cache` with its name, once it joins, after each
rediscovery round, and as zero when it closes. The gauges lag a write by up to the ping interval, which is enough for
the capacity they track, and recording them at every write would touch every path that changes the shard. The samples
are taken one at a time (`recordMux`), and a sample of a closed cache is zero, so a rediscovery round's sample that
was in flight when `Close` gave up waiting for the loop cannot land after the close's zero.

### The cache's messages carry nothing of their caller

The cache sends to its peers on a context with an empty frame (`ownFrame`), so without the caller's actor, baggage and
call depth. The peers use none of them, and the actor does harm: the connector of the owner verifies it before the
cache's handler runs, and the token of a request expires soon after it. A `Go` routine that outlives its request would
have its writes refused with a 401, which looks like a write that was not answered, so that each one resets the owner
and clears its shard. Only the replicas of the microservice are served: `handle` refuses a message from another host,
which the connector takes from the NATS subject.

### A key has a length limit

A key travels in the URL of a request, which is not sent in fragments, so a key that makes the URL larger than a NATS
message, 1MB by default, cannot be sent. The write would look like one that was not answered, and reset the owner. The
limit of 16KB stays far below that with every byte escaped, and applies whoever owns the key, so that a key does not
work or fail by the replica it falls on.

### A later protocol version is not acted on

Every message carries the version of the peer protocol (`protocolVersion`), and so does every answer with peer info.
A replica answers a message of a later version with a 501, and ignores an answer of a later version. A replica that
does not know a protocol cannot apply its messages correctly, and the 501 puts them on the paths that are already
safe: a write that is not answered with a 200 is invalidated, and a broadcast that is not answered with a 200 fails. A
release that changes the protocol increments `protocolVersion`.

### Compressed values carry a magic word

`Compress` stores a value brotli-compressed behind a four-byte magic-word prefix, so that compressed and uncompressed
values coexist. A value that begins with the word by itself is compressed too, whether or not the caller asked for it,
so that every stored value that begins with the word is one that the cache compressed. Without that, a value that comes
from a user, who can choose its bytes, could fail every load of its key, or expand without limit: 41KB that decode to
64MB.

### An element counts for the memory that it takes

`maxMemory` bounds memory, so an element counts for its key, its value and `entryOverhead`, the list node, the map
entry and the rounding of the allocations, measured at 140 to 200 bytes on arm64. For a value of a few bytes that is
nearly all of it. The shard takes over the key and the value that it stores (`storeLocal`), so a caller's are copied
first. Of a request, the value is read into a buffer of its exact size (`readBody`) and the key is cloned: `io.ReadAll`
returns a buffer of at least 512 bytes, and the key is a part of the query string, which it would keep in memory whole.
Without the copies, an element of 8 bytes took about 800.

### One computation per key, run by the caller that missed first

`LoadOrCompute` runs one maker per key and process at a time, since a maker can be expensive. The first caller that
misses runs it, on its own goroutine, and the others wait for its result or for their own deadline (`computeOnce`). If
its request ends before the value is ready, one of the others takes over, so that a client that disconnects does not
fail the requests of others. A maker that calls a microservice fails a round trip or more before its caller's deadline,
since each call is given less time than its caller has, so an error with the `time_budget` fault code in the last
second of the first caller counts as the end of its request too (`outOfTime`). With more time left than that, it is an
endpoint that ran out of a budget of its own, and the others would fail on it one after another. The others are
released once the value is ready, and only the first caller waits for it to be stored: the store at an owner that
crashed takes several ack timeouts to fail. The cache keeps the runs itself rather than use `singleflight`, whose `Do`
does not let a caller stop waiting. Its `DoChan` does, but runs the maker on a goroutine of its own, which shutdown
would have to drain, and on which a panic ends the process. On the goroutine of the caller, the maker is part of a
request that shutdown drains already, and whose panic the connector catches.

A maker may have read what a later write replaces, so a computed value is stored only if its key has not been written
since the miss that its maker followed. The owner is the judge, since every write of a key reaches it: a miss carries
the revision of the key (`revisions`), a write raises it, and the value comes back with the revision of its miss, which
the owner compares and stores under one lock. Storing it raises the revision too, so of two values computed after the
same miss the first one wins, which a load may have returned already. To look whether the key is still absent instead
would not do, since the first value may have been evicted by then. A caller joins a run in progress only if it missed
at the same revision, so one that comes after a write starts a run of its own. An owner that did not serve the load
gives no revision, and the value is then not sent. Callers then go by the revision of their own replica, which is
raised by the writes that it makes, and by those that their owner refuses or does not answer, as they are broadcast. A
caller can then join a run that began before the write of another replica, and get its value, which is not stored. Not
to share such a run would have every caller compute the keys of an owner that crashed, until it is dropped: 200 callers
at once ran the maker 200 times rather than once.

The revisions are a table of counters that keys hash to, apart from the shard. A revision kept with the element, and a
tombstone for a deleted one, would be lost to eviction, and a tombstone would have to outlast the slowest maker. Keys
that share a counter now and then keep each other's computed values from being stored, which only costs another
computation. A single counter would do so at every write: at 50 writes a second and makers of 200ms, next to nothing
would be stored. The table has 8,192, or 64KB, for the sake of a cold cache, where many keys are computed at once: of
500 computed at the same time on one replica, 16 were not stored, and 99 were not with 1,024.

The counters add to a random base, drawn again when the shard is cleared or a replica joins. So a revision of another
owner, or of an earlier attempt, never matches, nor does one from before the key moved to a joiner, whose writes this
replica did not see, and back.

A predicate delete does not raise the revisions. Its owner cannot tell which of the keys being computed match, and to
raise them all would keep every other value from being stored: with an unrelated `DeletePrefix` ten times a second and
makers of 50ms, 54 of 60 values were not. Every replica hears a predicate delete, so each detaches its own runs that
match instead (`supersede`), and checks that its run is still attached right before it stores or sends the value, after
it compressed it, which takes long enough for a delete to slip in. A value that is on its way to the owner at that
moment can still be cached, for as long as the max age.

A caller that misses loads the key once more when its run begins, which costs a second round trip for a key that a peer
owns. It catches a value that another caller stored while the first load was under way. Without it, a burst of callers
would run the maker again as they straggle in, and the maker is what costs the most on a miss.

Each caller gets its own copy of a shared result, since it may edit the slice. A value that its owner does not take is
returned all the same: the caller cannot do anything about the cache, which only ever saves work. The failure is
logged, unless the owner did not ack, as one that crashed does not for the seconds until its peers remove it.
`marshalValue` turns a string into a read-only view of its memory, which is safe for `Set` but not for `GetOrCompute`,
whose bytes can reach a `*[]byte` value unshared, so `GetOrCompute` copies a string instead.

### Weight and Len sum disjoint shards

Each key lives on one owner, so `Weight` and `Len` broadcast and sum each replica's local total.

### Test seams

The cache embeds a `seamster.Seamster`, inert in production. Faults: `skipGoodbye` makes `Close` skip its goodbye, and
`mute` makes the handler fail every request, as a stalled replica would. Checkpoints: `announceReceived`,
`goodbyeReceived` and `writeReceived` fire in the handlers before they act, `beforeSend` before a write is sent,
`beforeTally` when a joiner has heard the answers to an announce, and `beforeDiscover` when a rediscovery starts, so a
test can hold every rediscovery but the one it runs.
The handler checkpoints wait on the cache's lifetime rather than the request's context, so a test can hold a request
past its sender's deadline and deliver it late; a write held that long is refused. `SetTiming` shortens the protocol's
delays in tests.

### Stress tests check the contract on random histories

The stress scenarios of `stress_test.go` run random stores, deletes and loads on random replicas, with an occasional
`Clear` or `DeletePrefix`, while replicas join, leave, crash, and crash partway through a join, under faults injected by
a wrapping transport: delayed sends and handling (which reorder requests), requests delivered after their sender gave up
on them (with an ack timeout or an answer timeout, as the connector reports them), members whose answer to a joiner's
broadcast announce goes unheard, replicas cut off from their peers, and muted replicas. No fault loses a request
outright: the transport sets no pending limits, so a connected subscriber never drops a message, and a request is lost
only to a crash or a disconnect. Every store writes a unique value, so a loaded value names its write, and a checker
flags each load that returns a value superseded by a write that returned before the load began, or one older than a
value an earlier load returned. Writes that returned an error have an unknown outcome and are left out. Cut-offs and
mutes are outside the contract, so their scenario only reports violations, and every scenario then stops the faults,
waits for the cache to converge, and reads every key from every replica before it writes anything, since a refill would
hide a superseded value that survived. Those reads must keep the contract in every scenario. Last, it stores a value per
key and checks that every replica serves it, or misses. `DLRU_STRESS_DURATION` lengthens each scenario from its
two-second default.