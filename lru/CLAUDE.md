## Design Rationale

The `lru` package is a single-node, weight-bounded, TTL-aware LRU cache: a `map` for lookup plus an intrusive
doubly-linked list for recency, guarded by one mutex. It is the local tier under [dlru](../dlru); the notes here
cover the decisions that are not obvious from the code.

### `Load` takes the exclusive lock because a read is a write

An LRU read is not read-only. The default `Load` bumps: it unlinks the entry and relinks it at the front of the
recency list, and updates the hit/miss counters. All of that mutates shared state,
so `Load` takes the plain `sync.Mutex` exclusively, exactly like `Store` and `Delete`. There is deliberately **no**
`RWMutex`: an `RLock` on the read path would be wrong, since the read writes. Only a `NoBump()` load (used by
`Exists`) is genuinely read-only, and it is the minority. Consequently the way to add read concurrency is not to
swap in an `RWMutex` but to first stop mutating on most reads (e.g. probabilistic/lazy bump, or a CLOCK-style
reference bit), which is a larger change and unnecessary at the volumes a roundtrip-saving cache actually sees - the
single mutex sustains millions of loads/sec (see `BenchmarkLRU_LoadBumpParallel`), orders of magnitude above real
request rates, so it is not sharded and not an `RWMutex` on purpose.

### The age of an entry counts from its store

A bump decides what the weight limit evicts, and nothing else. It does not renew the entry's `inserted` time, so
`maxAge` bounds how stale a value can be, however often it is read. If reads renewed it, the values that are read the
most would never be refreshed. An expired entry is deleted by the load that finds it, before the bump.

### Expired entries are reaped from the tail

An entry that expires and is not read again has to leave the cache even when it is under its weight limit, where `diet`
never fires, or it would pin memory and inflate the reported weight. `maybeTrimOldest` checks the tail on every `load`,
`store` and `delete`, so any activity reaps, including that of a read-heavy workload with few stores. It reaps at most
two entries per call, so that a single operation never stalls on a large backlog.

The list is ordered by recency of use, so the tail is not always the oldest. An expired entry that was bumped can sit
ahead of entries that have not expired, and waits for them. New entries and bumped ones only ever move to the front, so
everything behind it was stored before it expired, and expires at most one `maxAge` later. A dead entry is never
returned, and it keeps its weight for at most that long in a cache that is in use. In the meantime, `diet` can evict a
live entry at the tail and keep a dead one ahead of it, at the cost of a miss. Under such pressure, new entries push
the dead one to the tail soon. A second list, ordered by age, would reap it at once, for two more pointers per entry
and more surgery in every store and delete, which is not worth it.

### List surgery goes through `unlink` and `pushNewest`

The list keeps `newest == nil` if and only if `oldest == nil`. `store`, the bump in `load`, and `delete` all relink
through the two shared helpers, and `pushNewest` is the single place that sets `oldest` when pushing onto an empty
list. A hand-rolled push that skips that case breaks on exactly one input: bumping the only entry, which empties the
list mid-move and leaves `oldest` nil. The next `store` then makes itself the tail, and `diet`'s tail fixup cuts the
bumped entry off from both ends while it stays mapped and weighed. Neither `diet` nor the expiry reaper can reach it
again, so it lingers and its weight keeps counting against capacity. A bump of the node that is already newest does
nothing. The tail pops in `diet` and `maybeTrimOldest` stay inlined because
they operate only on `oldest`.

### `maybeTrimOldest` must not call `delete`

`delete` calls `maybeTrimOldest`, so `maybeTrimOldest` must not call `delete`, or the two would recurse. It instead
inlines the tail unlink (the same removal `diet` performs), operating only on `c.oldest`. Keep this constraint in
mind before "simplifying" the reaper to reuse `delete`.

### Expiry is measured against the cache-wide max age, not the per-call max age

The cache enforces a **maximum** TTL (`c.maxAge`); a caller may pass a *shorter* per-call `MaxAge` to a `Load`, but
not a longer one. Two consequences follow. A `Load` with a shorter `MaxAge` that finds the entry past that shorter
age treats it as a miss **and deletes it then and there** (the load path's own expiry check). But `maybeTrimOldest`,
which runs on unrelated activity with no per-call age, measures against `c.maxAge` alone - so an entry within the max
age is left in place even if some shorter-age read would have missed it. "Reclaimed only once it exceeds the max
age" is the contract the reaper relies on: an entry past `c.maxAge` is dead for every possible reader, so trimming
it is always safe.

### A single `now` is threaded through one operation

Each public operation reads the clock exactly once via `c.now()` and threads that `now` snapshot through the
internal `load`/`store`/`delete`/`maybeTrimOldest`. This is both a performance and a correctness choice. Performance:
the bump path would otherwise call `time.Now` twice (reaper check, expiry check); a single
read makes the reaper's cost effectively nil and leaves the bump path faster than before the reaper existed.
Correctness: every sub-step of one operation observes the same instant, rather than a clock that can advance
mid-operation. `now()` also folds in `timeOffset`, the test-only clock control that lets tests advance time
deterministically; because `now` is captured once per op and `timeOffset` changes only between ops, the snapshot is
equivalent to reading the clock live.

### Weight, not count, is the budget

Capacity is a total **weight**, not an entry count; each entry carries a caller-supplied weight (default 1), and
`SetMaxWeight`/`SetMaxMemory` (in dlru) bound the sum. `diet` evicts from the tail until the total is back under the
limit. Billing by weight is what lets dlru account real memory honestly (it weighs each entry by the bytes of its key
and value), so the eviction budget reflects bytes held rather than a proxy count.

A value whose own weight exceeds `maxWeight` can never be kept, and `store` rejects it up front rather than inserting
it and letting `diet` reclaim it. Inserting first is not equivalent: the oversized node pushes the total over the
limit, so `diet` would shed *other, smaller, live* entries from the tail before finally evicting the oversized one -
wiping good data to make room for a value that cannot stay. Two consequences at the seam:

- `Store` still deletes any prior entry under the key **before** the size check, so overwriting with an oversized
  value removes the old value rather than leaving a stale one the caller believes it replaced. (The distributed
  `dlru` layer above returns success regardless of whether the local keep happened, so this delete is what prevents
  a stale local read after an oversized overwrite.)
- `LoadOrStore` of an oversized value for an absent key is a clean no-op - it neither keeps the value nor disturbs
  the rest of the cache.
