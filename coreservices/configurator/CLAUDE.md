# configurator.core

## Design Rationale

The configurator is the source of runtime configuration for every microservice in the application. It loads
`config.yaml` from its working directory and the directories above it, and serves each microservice only that
microservice's own values over the bus. (`config.local.yaml` is a git-ignored overlay used only in local development
to keep secrets out of source control; a production deployment carries the secrets in a single `config.yaml` delivered
through the secrets pipeline.) Operational deployment guidance (run several isolated instances, because it sits on
every microservice's boot path and its `config.yaml` aggregates secrets across microservices) lives in the production
deployment guide; this file captures the rationale a framework agent needs when touching the configurator or the
config-fetch path.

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

`refreshConfig` skips the call to `configurator.core` when `deployment == TESTING`, using the default of each config
and the values set via `SetConfig`, and no config file. Tests override config with `SetConfig` / `ResetConfig`
directly; outside TESTING those setters error. This is why a test app does not need the configurator present.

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

### The periodic refresh keeps no record of failures

`PeriodicRefresh` refreshes every microservice every 5 minutes, as `Refresh` does. It brings the current values to a
microservice that missed a refresh, reconciles replicas that were kept apart, and retries failures: the connector calls
a failed callback again at every refresh, and fetches anew the values it rejected. A microservice whose values did not
change finds nothing to apply.

It waits at most a minute for the answers (`periodicRefreshTimeout`), since each microservice answers only once it has run its
callbacks, and the ticks that pass while one of them hangs are dropped, which delays the refresh of all the others. A
callback that takes longer is cancelled, and called again at the next refresh. The minute is a guess, and not a measurement.

Do not track the failures to retry only those that failed and refresh the rest less often. It takes a queue that
overlapping refreshes update out of order, rules for a microservice that does not answer and for a failure that names no
microservice, and a slow retry that must not hold up the others. What it saves is small: with 1,000 replicas of
microservices and 3 of the configurator, a refresh every 5 minutes is 10 fetches a second on average, and a refresh of
1,000 replicas that changes nothing took under 40 milliseconds in one process, on an Apple silicon laptop.

### The configurator serves values before it asks for a refresh

Every microservice that hears the startup broadcast fetches its values from `:888/values` at once, so `Values` must
answer by then. A microservice's subscriptions go on the bus when `OnStartup` returns, unless `OnStartup` goes live
itself, so `OnStartup` calls `ActivateAutomaticSubscriptions` once the files are loaded, before it syncs its peers and
broadcasts. Without the call, a configurator that restarts as the only replica could ask every running microservice to
fetch from a `Values` that is not there yet, and each fetch would fail with a `503`. A replica that starts with an older
repository would also miss its peer's answer to the sync, and go on starting up with its older values.
`TestConfigurator_StartupAdoptsNewerRepo` checks that the answer arrives before `OnStartup` returns.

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
`Refresh` logs the failures one by one ("Updating config"), and also returns them all, joined, to its caller, who asked
to learn whether the change applied everywhere.

`Refresh` keeps every error a responder returns, `404` included. A multicast that finds no responders yields no
responses, so every error in its loop comes from a microservice that answered, and a callback's `404`, such as one from
a call to a microservice that is not running, is a failure to apply its values like any other, which `Refresh` must not
report as success.

### `Refresh` does not coalesce its callers

Each call to `Refresh` runs its own multicast on its caller's context, so it starts after the caller's change, ends with
the caller's cancellation, carries the caller's actor, and returns its own result. Coalescing concurrent calls into
shared rounds would protect nothing: the only callers are the configurator's own startup, an operator's occasional call,
and the ticker, and the microservices get overlapping refreshes anyway, since every replica runs its own ticker and its
own startup refresh. Sharing one multicast among callers needs a context that belongs to none of them, and each way to
provide one brings a bug: the first caller's cancellation or actor reaching the callers after it, or a round that
outlives the lifetime that started it. Do not bring coalescing back without a caller that calls `Refresh` in bursts.

### The repository is a `cfg.ConfigStore`

The configurator's repository is a `cfg.ConfigStore`, which loads the config files and resolves a value for a host with
the same rules as the connector's own reading of its config files (`cfg/CLAUDE.md`). A peer's values are installed with
`cfg.NewConfigStore`, and two repositories are compared by the JSON text of their values (`repoText`). A store is not
modified once built, so a change of values, from the files or from a peer, installs a new store.

`repoText` is the canonical form of RFC 8785 (`jsontext.Value.Canonicalize`), not the bytes that the encoder writes. When
two timestamps are equal, the higher text wins, and replicas of two builds must pick the same winner. `json.Deterministic`
promises the same bytes only within one build, and two versions of Go may escape a character differently.

`OnStartup` sets the repository to the store of its config files, even an empty one, and fails when a file cannot be
read or does not parse. With no config file, the repository stays a nil store with a zero timestamp. An emptied file
takes a fresh timestamp, so its peers adopt it, while no file at all loses to any peer that loaded one. `OnStartup`
keeps a repository that is already set, which only a test does (`loadYAML` in the test file), since the tests run below
directories that have config files of their own.

### Replicas reconcile by timestamp

Configurator replicas gossip their loaded repositories to each other via `SyncRepo` and pick a winner by comparing the
wall-clock time at which each loaded its files. A replica that receives a repository compares and installs it under one
write lock, so two concurrent deliveries cannot both pass the comparison and then commit in the wrong order.
Repositories with the same timestamp and different content are ordered by their JSON text, so every replica picks the
same winner whatever order they arrive in. Without an order, each replica would keep its own and send it back, without
end. A replica that receives its own content with a later timestamp keeps the later timestamp, so it does not go on to
accept an older conflicting repository that its peers reject.

A replica syncs at startup, before it asks for a refresh, and again before each refresh. The startup's sync alone is not
enough: a replica that was cut off from NATS while another started with a newer file, or whose sync failed, would serve
its older values until a replica restarts, and the values of a microservice would alternate with the replica that
answers each fetch. It does not matter which replica syncs, since one that holds a newer repository answers with its
own, and replicas that agree send nothing further.

A sync waits for its peers for `syncTimeout` at most, and logs those that do not answer. A peer that is killed after it
acknowledged the sync never answers, and without a limit of its own the sync would hold up the startup for the default
time budget of a request, or spend that of an operator's `Refresh` and fail it. A repository of 10,000 values of 2,000
bytes synced among 6 replicas over a local NATS in 0.3 seconds.

The timestamp orders loads, not configurations. It assumes replica clocks are loosely synchronized and that the
replica that loaded last holds the newest file. A replica whose clock runs fast, or one that restarts late with a
stale file, wins and spreads its configuration to every peer. Keep this in mind when changing `SyncRepo` - the
arbitration is time-based, not version-based.
