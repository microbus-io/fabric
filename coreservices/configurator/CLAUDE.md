# configurator.core

## Design Rationale

The configurator is the source of runtime configuration for every microservice in the application. It loads
`config.yaml` from its working directory and serves each microservice only that microservice's own values over the
bus. (`config.local.yaml` is a git-ignored overlay used only in local development to keep secrets out of source
control; a production deployment carries the secrets in a single `config.yaml` delivered through the secrets
pipeline.) Operational deployment guidance (run several isolated instances, because it sits on every microservice's
boot path and its `config.yaml` aggregates secrets across microservices) lives in the production deployment guide;
this file captures the rationale a framework agent needs when touching the configurator or the config-fetch path.

### The config fetch is a hard boot dependency by design - do not add a fallback

Every microservice that defines a config property fetches its values from the configurator during `Startup`, before
`OnStartup` runs, and fails startup if the fetch fails. This looks like a single point of failure, and it is a
deliberate one. A microservice that cannot reach the configurator cannot distinguish "no override exists for me"
from "an override exists that I failed to fetch," so falling back to compiled-in defaults would start it on
silently-wrong configuration. In production the config file is not on the microservice's host anyway, and must not
be: the production `config.yaml` aggregates every microservice's secrets, and the configurator is the access-control
boundary that hands each caller only its own slice. So the fetch must block, and an unreachable configurator must fail
startup. Do not "fix" this by reading a local file or using defaults when the configurator is unreachable; the
reliability answer is operational (run the configurator highly available), not a code fallback.

### The configurator must not define any config properties of its own

`refreshConfig` runs before the configurator's own `Values` subscription is activated, so if the configurator
defined a config property it would try to fetch config from itself before it can answer, and deadlock its own
startup. It currently defines none, and it must stay that way - adding a `DefineConfig` to the configurator is a
self-inflicted boot deadlock. `TestConfigurator_NoConfigsOfItsOwn` guards this: it starts the service under a
renamed hostname next to a stand-in `configurator.core` and fails if startup fetches config from the stand-in,
which only happens when the service declares a config of its own.

### Configuration distribution is disabled in TESTING

`refreshConfig` skips the call to `configurator.core` when `deployment == TESTING`, using YAML defaults plus values
set via `SetConfig`. Tests override config with `SetConfig` / `ResetConfig` directly; outside TESTING those setters
error. This is why a test app does not need the configurator present.

### Distribution is push-triggered-pull, with no file watch

The configurator loads the config files once at its `OnStartup`, then multicasts `config-refresh` to tell every
microservice to pull its values from `:888/values`, going live first ("The configurator serves values before it asks for
a refresh", below). There is no file-system watch: an edit to `config.yaml` takes effect only when the configurator
restarts, loads the file and refreshes every microservice. The periodic refresh below redistributes the values already
in memory, and does not read the files, so it reaches a microservice that missed a refresh, such as one that could not
apply its values, but never brings an edit. A microservice that reads config files of its own reads them once too
(`connector/CLAUDE.md`), so an edit of a file that both read does not reach it in part.

### The microservice validates its values, not the configurator

The configurator serves values without checking them; each microservice validates the values it fetches, and rejects a
revision that holds an invalid one (`connector/CLAUDE.md`). Checking in the configurator would need the validation rules
of every microservice, brought from the microservices or from their manifests, and matching the version of the code that
consumes each value, which can differ from replica to replica during a rollout. It would also act worse: a value the
configurator withholds is absent to the microservice, which then takes the default, while a microservice that rejects a
value keeps its current values, or refuses to start. At best it would report an invalid value a little sooner than the
refresh's errors, which name each microservice that rejects it. Do not add validation here without settling both
problems.

### The periodic refresh retries the microservices that failed

`PeriodicRefresh` ticks every 5 minutes. Every 20 minutes since the last refresh of every microservice, it refreshes
every microservice again, and records the hostnames of those that reported an error: a value that failed validation or
a callback that failed to apply one. In between, it refreshes each of those hostnames on its own, and drops a hostname
once it succeeds.

A tick up to a minute short of the 20 minutes counts (`fullRefreshSlack`). A refresh records the time it began, a little
after the tick that ran it, so the tick 20 minutes later would otherwise come too early and leave it to the next.
The connector calls a failed callback again at every refresh, so a failure is retried within 5 minutes, while the
microservices that applied their values are asked once every 20 minutes. Every call of `Refresh`, the
startup's and an operator's, refreshes every microservice and records the hostnames that failed too.

The retries run together, so that one hostname whose callbacks are slow does not hold up the others, nor the next tick. A
retry must not return its error to `Parallel`, which would cancel the rest.

A failed microservice is known by the frame of the reply its error came with, `frame.Of(res.HTTPResponse).FromHost()`,
which the connector keeps with an error it decodes. In a refresh of every microservice, a failure that came with no
reply, such as a timeout, names no hostname, and clears the time of the last refresh, so that the next tick runs
another. A retry knows its hostname, and only keeps it queued: otherwise one microservice that keeps timing out would
have every microservice refreshed at every tick. A hostname reaches all of its replicas, those that succeeded included,
which find nothing to apply. The 20 minutes are a constant rather than a config, since the configurator must not define
configs of its own. A hostname leaves the queue only when a retry gets a reply and no failure from it, so a microservice
that is briefly unreachable is retried at the next tick, and one that is gone stays queued until the next refresh of
every microservice. Refreshes can overlap, such as a tick and an operator's `Refresh`, or a tick and a refresh of every
microservice that is slow to complete. Each records its outcome when it completes, the last one winning. Ordering them
would take bookkeeping, and an outcome recorded out of order costs at most a hostname retried once more than it needed,
or one left for the next refresh of every microservice.

Failures are tracked by hostname, not by replica. A retry multicasts to the hostname and reaches every replica, and the
replicas of a hostname run the same code on the same values, so a failure is rarely confined to one of them. Tracking
replica IDs would keep a hostname queued while a replica that failed has not answered, at the cost of matching replicas
across refreshes. Without it, a replica that fails and then does not answer a retry, while another replica of its
hostname succeeds, waits for the next refresh of every microservice, at most 20 minutes later. Do not add per-replica
tracking unless that wait proves too long.

### The configurator serves values before it asks for a refresh

Every microservice that hears the startup broadcast fetches its values from `:888/values` at once, so `Values` must
answer by then. A microservice's subscriptions go on the bus when `OnStartup` returns, unless `OnStartup` goes live
itself, so `OnStartup` calls `ActivateAutomaticSubscriptions` once the files are loaded, before it syncs its peers and
broadcasts. Without it, a configurator that restarts as the only replica would ask every running microservice to fetch
from a `Values` that is not there yet, and each fetch would fail with a `503`.

`ActivateAutomaticSubscriptions` waits for the NATS server to confirm the subscriptions, and logs a confirmation that
fails rather than returning it: the connection is down then, which the peer sync right after logs. As with every
activation, the confirmation covers the NATS server the configurator is attached to; in a cluster, interest can reach
the other servers later. `TestConfigurator_SoleConfiguratorRestart` restarts the only configurator while a
microservice runs, and the microservice gets the new value from the startup refresh.

A replica that loaded a stale file serves it from this point rather than from the end of its startup. How replicas
agree on their files is a separate concern ("Replicas reconcile by timestamp").

### A microservice's failure is reported, never fatal to the configurator

`OnStartup` launches its refresh with `Go` and does not wait for it, so the startup neither fails on a microservice's
error nor waits for every microservice's answer, which a callback that is slow to apply a value would otherwise hold up.
Every refresh logs the failures one by one in `refreshHost` ("Updating config"), and `Refresh` also returns them all,
joined, to its caller, who asked to learn whether the change applied everywhere.

`refreshHost` keeps every error a responder returns, `404` included. A multicast that finds no responders yields no
responses, so every error in its loop comes from a microservice that answered, and a callback's `404`, such as one from
a call to a microservice that is not running, is a failure to apply its values like any other, which `Refresh` must not
report as success.

### `Refresh` does not coalesce its callers

Each call to `Refresh` runs its own multicast on its caller's context, so it starts after the caller's change, ends with
the caller's cancellation, carries the caller's actor, and returns its own result. Coalescing concurrent calls into
shared rounds would protect nothing: the only callers are the configurator's own startup and an operator's occasional
call, the ticker calls `PeriodicRefresh` directly, and the microservices get overlapping refreshes anyway, since every
replica runs its own ticker and its own startup refresh. Sharing one multicast among callers needs a context that
belongs to none of them, and each way to provide one brings a bug: the first caller's cancellation or actor reaching the
callers after it, or a round that outlives the lifetime that started it. Do not bring coalescing back without a caller
that calls `Refresh` in bursts.

### The repository is a `cfg.ConfigStore`

The configurator's repository holds a `cfg.ConfigStore`, which loads the config files and resolves a value for a host
with the same rules as the connector's own reading of its config files (`cfg/CLAUDE.md`). The repository keeps only what
syncing between replicas needs: a peer's values are installed with `cfg.NewConfigStore`, and two repositories are
compared by their `Values()`, by `Equals` and by its digest. A store is not modified once built, so a change of values,
from the files or from a peer, installs a new store.

`OnStartup` replaces the repository with the store of its config files, even an empty one, and fails when a file cannot
be read or does not parse. With no config file, it resets the repository to an empty one with a zero timestamp, as at a
first startup. An emptied file takes a fresh timestamp, so its peers adopt it, while no file at all loses to any peer
that loaded one. A repository that a test set with `loadYAML`, which is refused in PROD, is marked preloaded and kept,
since the tests run below directories that have config files of their own.

### Replicas reconcile by timestamp

Configurator replicas gossip their loaded repositories to each other via `SyncRepo` and pick a winner by comparing
the wall-clock time at which each loaded its files. A replica that receives a repository compares and installs it
under one write lock, so two concurrent deliveries cannot both pass the comparison and then commit in the wrong
order. A repository with the same timestamp and different content is ordered by a digest of its values, so every
replica picks the same winner whatever order the repositories arrive in. The digest must agree with `Equals`: two
repositories that differ but share a digest would each keep its own and send it back, without end. A replica that
receives its own content with a later timestamp keeps the later timestamp, so it does not go on to accept an older
conflicting repository that its peers reject.

A replica syncs at startup, before it asks for a refresh, and again before each refresh of every microservice. The
startup's sync alone is not enough: a replica that was cut off from NATS while another started with a newer file, or
whose sync failed, would serve its older values until a replica restarts, and the values of a microservice would
alternate with the replica that answers each fetch. It does not matter which replica syncs, since one that holds a newer
repository answers with its own, and replicas that agree send nothing further.

A sync waits for its peers for `syncTimeout` at most, and logs those that do not answer. A peer that is killed after it
acknowledged the sync never answers, and without a limit of its own the sync would spend the whole budget of the startup
or of an operator's `Refresh`, and fail it. A repository of 10,000 values of 2,000 bytes synced among 6
replicas over a local NATS in 0.3 seconds.

The timestamp orders loads, not configurations. It assumes replica clocks are loosely synchronized and that the
replica that loaded last holds the newest file. A replica whose clock runs fast, or one that restarts late with a
stale file, wins and spreads its configuration to every peer. Keep this in mind when changing `SyncRepo` - the
arbitration is time-based, not version-based.
