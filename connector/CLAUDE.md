## Design Rationale

### Lifecycle phases are an atomic state machine

The connector lives in one of four phases - `shutDown`, `startingUp`, `startedUp`, `shuttingDown` - held in an `atomic.Int32`. Almost every setter (`SetHostname`, `SetPlane`, `SetDeployment`, `SetOnStartup`, `DefineConfig`, ...) refuses to run unless the phase is `shutDown`. This is what makes the connector effectively immutable once started - there is no locking around the configuration fields because the phase guard makes mutation impossible after `Startup`.

The lifetime context is the exception. `Startup` replaces it on every restart, yet `Lifetime()` is also read on goroutines that neither the phase guard nor the shutdown drain orders against that restart, such as response handling, which `lifetimeOps` does not count. It is therefore held in an `atomic.Pointer`. The cancel function stays a plain field, because only `Startup` and `Shutdown` touch it. The runtime context, which `Startup` creates with it, is held the same way.

`captureInitErr` exists to defer pre-start errors. Callers can chain `Init(...)` and similar setup without checking
each error; the *first* init error is stashed and re-raised by `Startup`. Only calls made while shut down are captured,
not errors raised during `Startup`. The error stays until the connector starts, so every attempt fails with it: an init
error leaves a registration missing for good, and the application retries a failed `Startup` every second, so an error
cleared on its first report would let the next attempt start the microservice without the registration. A `Startup`
that gets past the check clears `initErr` when it returns, dropping what a goroutine captured after a failed startup
shut the connector down.

`Startup` uses `defer phase.CompareAndSwap(startingUp, shutDown)` as a fallback so a startup that errors out before reaching `startedUp` returns the connector to a startable state. The error path also calls `Shutdown` to clean up partially-initialized state (transport, OTel providers) - the deferred CAS only fires if `Shutdown` didn't already advance the phase. That `Shutdown` gets a budget of its own, as described in "A failed startup cleans up on a budget of its own" below.

### Subscription activation order during Startup

Subscriptions activate in deliberate waves, not all at once:

0. **Response sub.** Immediately after the transport connects, the connector subscribes to its own response subject (`<plane>.r.<reverseHost>.<id>`). This must come before everything else because the connector itself makes outbound requests during the rest of Startup - most obviously to `configurator.core` to fetch config values - and those replies have nowhere to land without the response sub already in place.
1. **Distributed cache subs** of a cache that `OnStartup` creates with `NewDistribCache` activate as the cache is
   created, so that the cache can join its peers before the microservice goes live. The cache does this itself: it
   registers its `/all` and `/one` subscriptions with `sub.Manual()` and activates them. The connector does not look
   for them.
2. **Control subs** (`:888/ping`, `/config-refresh`, `/metrics`, `/trace`, `/on-new-subs`, `/openapi.json`) are registered before `OnStartup` runs and activate when the microservice goes live, *after* `OnStartup` returns unless `OnStartup` goes live itself - the control plane is not exposed until the service has finished its own init. Registering them up front, rather than as part of going live, leaves going live nothing to register, so two calls to `ActivateAutomaticSubscriptions` cannot both register them.
3. **User business subs** activate after the control subs, via `activateSubs` which skips any sub marked `sub.Manual`. User-owned manual subs (Python venv handlers, etc.) come on-bus when user code calls `Connector.ActivateSubscription` - typically from inside `OnStartup` once a backing resource is ready, or from a recovery path on `410 Gone`.

Waves 2 and 3 are one step, `ActivateAutomaticSubscriptions`, which `OnStartup` may call itself to put the microservice
live before it returns. Code that must run once the microservice is reachable, such as the configurator asking every
microservice to fetch from its `Values` endpoint, then follows the call in `OnStartup`. This is a method rather than a
callback after `OnStartup`: a callback would split one microservice's startup across two functions, while the method
lets the code read in order and costs nothing to a microservice that does not call it. It is a one-shot: once the
microservice is live it does nothing, so `Startup` calls it after `OnStartup` either way. `subsActivated`, guarded by
`subsLock`, records that the microservice is live: it is set when the batch collects the active subscriptions and
cleared when shutdown takes the automatic subscriptions off. Once it is set, `Subscribe` activates a new automatic
subscription at once, so there is nothing left for a later call to do. The phase is checked under `subsLock` too, as in
`ActivateSubscription` below, so a call waiting for the lock when shutdown begins does not put the microservice back on
the bus.

`ActivateSubscription` takes several names and waits once for the transport to confirm them all, in every phase. A
caller that activates a subscription expects it to be reachable when the call returns, which the wait provides while
NATS is up, and the variadic form keeps the one wait for several subscriptions that the startup batch has. The wait is
best effort: a failed confirmation is logged, not returned (see "Multicast known-responders cache"). It validates every name before activating any.

Tickers start only after `phase` reaches `startedUp`. The lifetime context (`lifetimeCtx`) is created immediately after the transport connects, *before* `OnStartup` runs, so user code can pass `c.Lifetime()` to long-lived goroutines launched from `OnStartup` (worker pools, refillers, ML workers) without rolling its own root context. The lifetime ctx stays valid through `OnShutdown` and is cancelled only after `OnShutdown` returns - see "Shutdown's ordering and drain budget" below. The runtime context (`runtimeCtx`) is created with it, as its child, and shutdown cancels it before `OnShutdown`.

### Manual subscriptions

`sub.Manual()` opts a subscription out of the connector's automatic activate/deactivate passes. A [distributed
cache](../dlru) uses it, since it must be reachable from `OnStartup`, where the microservice creates it, and through
`OnShutdown`, where the microservice closes it. The cache registers its two subscriptions with `sub.Manual()`, so the
connector's passes skip them, activates them as it is created, and unsubscribes them in `Cache.Close`.

User code uses the same `sub.Manual()` mechanism for any subscription whose backing resource is not ready by the end of `OnStartup` (Python venvs, ML model loads, database pools). Those subscriptions stay off-bus through Startup and are activated by user code once the resource is ready - typically by iterating `Connector.Subscriptions()` filtered by a user-chosen tag (e.g. `"python"`).

A manual subscription belongs to the microservice through `OnShutdown`. `DeactivateSubscription(ctx, names...)` takes
it off, waits for the transport to confirm, and then drains it: it waits, for as long as `ctx` allows, until no request
is in flight on it, so that the caller can tear down the resource behind it once the call returns. Each subscription
counts its own requests in flight (`InFlight`, which `onRequest` increments beside `lifetimeOps`), and the drain waits
on the sum for all the named subscriptions under one deadline.

A transport can dispatch a delivery before the unsubscribe and run it after the drain has read a zero count: the
short-circuit transport calls the handlers it looked up beforehand, and NATS can hold a message it already took off
the subscription. The subscription's `Activation` closes that window. Each activation takes a new number from a
connector-wide counter and stores it in the subscription before it subscribes, and the transport callbacks it creates
carry that number to `onRequest`. Deactivation stores zero before it unsubscribes. `onRequest` counts the request
first and then compares the subscription's number with the one its delivery carries, dropping the delivery when they
differ. The number and the counts are atomics, which Go orders as one sequence, so either the drain reads a count
that includes the request and waits for it, or the request reads the number after the drain began and finds the
activation over. A number rather than a flag also drops a delivery that the transport dispatched before a
deactivation and that arrives after the subscription was activated again: its caller has given up on an ack timeout
by then and may have retried elsewhere, so handling it could run the request twice. A dropped request is answered by
no one, and its caller sees an ack timeout, as it would had the unsubscribe reached it first. The drain still begins
after the transport confirms the unsubscribe, so that few deliveries are dropped this way.
`TestConnector_DeliveryAfterDeactivationIsDropped` and `TestConnector_DeliveryAcrossReactivationIsDropped` hold a
delivery at the top of `onRequest` (`checkpointBeforeRequestCounted`) across the deactivation.

`ActivateSubscription` refuses once shutdown begins. Activation belongs to the time the microservice takes input, and
a resource's callback that arrives late, such as a Python venv reporting it is ready after `OnShutdown` has drained
and closed it, would otherwise put the subscription back on the bus while the microservice shuts down. It checks the
phase while it holds `subsLock`, which shutdown takes to take the subscriptions off after it sets the phase, so an
activation that was waiting for the lock when shutdown began is refused too; one that got the lock first is taken off
by shutdown. `DeactivateSubscription` stays valid through `OnShutdown`, which is where a microservice takes its manual
subscriptions off.

The framework guarantees the documented sequences (activate in `OnStartup` or a resource's callback, deactivate in
`OnShutdown`) and makes the rest fail safe, a subscription left active being taken off and logged after `OnShutdown`,
rather than ordering every interleaving of user goroutines against the lifecycle.

A manual subscription still active when `OnShutdown` returns is a bug in the microservice. `deactivateLeftoverSubs`
takes it off without draining it and logs its name, and its requests in flight end with the lifetime context. There is
no drain because the shutdown budget is shared: the application shuts its groups down one after another, each on a
share of what remains, so time spent on one microservice's forgotten subscription is time every later group loses. Before this
step, a forgotten subscription kept its transport handles after the transport disconnected, so a restart in place
found it active and never subscribed it again. A distributed cache that the microservice did not close is caught
the same way: its subscriptions are taken off and logged. Its background loop runs on, and a restart in place fails
to create it again, since its subscriptions are still registered, which makes the forgotten `Close` hard to miss.

A manual subscription behaves the same in every deployment, `TESTING` included. A mock has no resource to wait for,
so the generated `Mock`'s `OnStartup` activates its manual subscriptions itself, and a test of an upstream
microservice reaches the mocked endpoints. The connector once ignored the `sub.Manual` flag in `TESTING` for the same
purpose. That missed mocks in `LOCAL`, where they are also allowed, and tested a lifecycle other than the deployed
one: manual subscriptions were activated, drained and taken off with the automatic ones, so a test could not catch a
bug in the code that activates them. A test of the microservice itself that needs its manual endpoints without their
resource activates them with `ActivateSubscription`.

### Distributed caches are the microservice's

The connector creates no distributed cache of its own. A microservice that wants one creates it in `OnStartup` with
`NewDistribCache(ctx, name, maxMemory, maxAge)`, keeps it in a field, and closes it in `OnShutdown`. Every connector
used to create one before `OnStartup`, whether or not the microservice used it, which cost each replica four NATS
subscriptions, more with a locality, and a join of the cache's peers, while two microservices in the repo used it. A
microservice may create several, each with subscriptions of its own: few have more than one, and routing several
caches through shared subscriptions by name would take more machinery than the subscriptions it saves.

The cache lives at `:888/dcache-<name>`, and its subscriptions are named `Dcache<Name>All` and `Dcache<Name>One`. The
prefix keeps them from colliding with the subscriptions of the microservice's features, which are named after their
declarations, and the name is limited to a letter followed by letters or digits so that the route and the
subscription names derive from it cleanly. The subscription names capitalize the name's first letter, so `orders` and
`Orders` would share them; `NewDistribCache` therefore keeps the lowercased names it created since startup
(`distribCacheNames`) and rejects a second use of one, with an error that names the cache rather than the duplicate
subscription that `Subscribe` would report. The set is cleared at `Startup`, not when a cache closes, which the
connector does not see: a cache closed mid-life cannot be created again under its name in the same lifetime, and
resizing one needs no new cache, since `SetMaxMemory` and `SetMaxAge` change it in place.

`maxMemory` and `maxAge` have no default. A size is a choice about the data the cache holds, and a zero that meant a
default would have hidden the missing choice. Zero or less disables the cache, as the cache's setters read it, so the
same value means the same thing in both places, and a size taken from a config can turn the cache off without a
branch in the code. Port `:888` is the connector's, but `gencreds` grants every microservice
the right to publish to its own `:888` and to subscribe to its own subjects, so a cache needs no rule of its own. On
another port, `gencreds` would have to find the cache in the microservice's code, since the cache's requests to its
peers are made inside `dlru`.

The cache's subscriptions are manual: it activates them as it is created, so it can join its peers during
`OnStartup` before the microservice goes live, and they stay on the bus through `OnShutdown`. `Close` is the
microservice's to call. One it forgets is caught by the check after `OnShutdown`, as any manual subscription left
active is (see "Manual subscriptions"), rather than closed by the connector, which would have to track every cache it
created.

Each cache records the size of its local shard in the `microbus_cache_elements` and `microbus_cache_memory_bytes`
gauges, labeled `cache` with the last segment of its route: once it joins, after each rediscovery round, and as zero
when it closes. The connector describes the gauges but no longer records them, having no cache of its own to read at
scrape time, and does not know the caches a microservice creates.

### One lock guards the subscriptions' transport handles

A subscription's transport handles are a plain slice that activation appends to and deactivation clears, and the
concurrency-safe map that holds the subscriptions does not protect what is stored in it. `subsLock` guards the slice:
`Subscribe`, `ActivateSubscription`, `DeactivateSubscription`, `Unsubscribe` and the activation and deactivation
passes of the lifecycle change it under the lock, and `Subscriptions`, the OpenAPI handler and the startup batch read
it under the lock. Without it, two activations could both find the slice empty and register the route twice, and a
deactivation could miss handles being appended. What waits on the network stays outside the lock: the `WaitForSub`
confirmation, the announcement, and the OpenAPI handler's token checks, which run on the active subscriptions it
copied under the lock.

### Shutdown's ordering and drain budget

Two contexts divide a microservice's work. The **runtime context** (`runtimeCtx`) carries the requests on the
automatic subscriptions, the ticker invocations and the goroutines launched with `Go`: the input the bus brings and
the work it starts. The **lifetime context** carries the requests on manual subscriptions and what the connector
launches on their behalf (`goLifetime`), and is the root for the long-lived goroutines a microservice launches from
`OnStartup` and stops in `OnShutdown`. The runtime context is a child of the lifetime context, created with it.

`Shutdown` stops the input, drains the work, and only then calls `OnShutdown`, so that `OnShutdown` can release what
the handlers use, such as a database, without racing requests still running. The guarantee is bounded by the drain's
budget: a handler that does not return once its context is cancelled can still be running when `OnShutdown` begins,
and is logged. A handler waiting on a request to another microservice is the common case, since `Publish` does not
observe cancellation once a peer has acked. `OnShutdown` is for cleanup, not for
taking input: the exception is a microservice whose input is not the bus, such as the HTTP ingress's connections,
which drains that input in `OnShutdown`, the only point it has, with manual subscriptions that stay live for it.

1. **Stop the input.** Stop tickers; deactivate the automatic subscriptions. Manual subscriptions, those of the
   microservice's distributed caches included, stay on-bus.
2. **Drain the runtime context.** Polls until nothing runs on the runtime context (`runtimeOps`): no request on an
   automatic subscription, ticker invocation or goroutine of `Go`. `onRequest` counts a request there when it arrives,
   so a request whose subscription is removed with `Unsubscribe` while it runs is still waited for. The drain takes
   a share of the remaining budget (`runtimeDrainBudgets`: a half, at most 4s). Then cancels the runtime context,
   which is the hard kill: Go cannot stop a goroutine, so a kill can only be a cancellation. A short second drain (an
   eighth, at most 1s) always follows, to give what still runs a moment to observe it, and what remains is logged. A handler that returns
   because its context was cancelled answers `503`, since the replica went away, rather than the `500` an
   unexplained `context.Canceled` would get. A request acked before the subscription came off that reaches its
   handler only after the cancellation, held up in parsing, reassembly or scheduling, is answered `503` without
   running the handler, so that no handler starts during `OnShutdown`. From the cancellation on, `Go` refuses to
   launch.
3. **`OnShutdown(ctx)`.** `c.Lifetime()` is still valid, the distributed caches are still up, the transport is still
   connected, and outbound calls work. User code that owns long-lived workers drains them here (the foreman, for
   example, drains its worker pool, timer, and refiller in strict order before returning), takes its manual
   subscriptions off with `DeactivateSubscription`, which drains them, and closes its distributed caches.
4. **Take off the manual subscriptions left active** (`deactivateLeftoverSubs`), and log them, without a drain (see
   "Manual subscriptions").
5. **Cancel the lifetime context.** What still runs on it, such as a request on a subscription left active, observes
   `Lifetime().Done()` and should exit promptly.
6. **Hard drain.** A short tail of `lifetimeOps`, which counts every request, ticker goroutine and invocation, and
   goroutine launched by `Go`, `goLifetime` or `Parallel`, for what observes the cancellation to exit
   (`shutdownDrainBudget`: a quarter of what remains, between 100ms and 2s). Anything launched with bare `go` is
   invisible to the counters.
7. **Mandatory teardown.** Unsubscribes the response sub, disconnects the transport, flushes OTel. These steps run on the shutdown context itself, capped at 2 seconds (`teardownBudget`), so they get only what remains of the caller's budget. See "One budget for the whole shutdown" below.

There is no soft drain after `OnShutdown`. The work that runs on the lifetime context after it, requests on manual
subscriptions left active, is a bug in the microservice, and the budget is shared by every group of the application
in turn, so a drain there would spend the later groups' time waiting for it. Before the runtime context, `OnShutdown`
ran before any drain, and requests and goroutines of `Go` could still run while it closed what they used; a
microservice had to stop its own workers there first. The connector cannot tell a request that is done with a
resource from one that is not, so the only safe order is for the requests to end first.

A distributed cache stays reachable through `OnShutdown`, since its subscriptions are manual, and goes down inside
`Cache.Close`, which the microservice calls there. `Close` drops the replica's shard and refuses writes, says goodbye
to its peers, and only then unsubscribes its `/all` and `/one` subscriptions, so a peer that has not yet processed the
goodbye gets a refusal rather than no answer. The goodbye runs on the context `Close` is given, and is skipped once
that context is done.

Drain budgets: if the caller ctx has a deadline, `remaining = time.Until(deadline) - teardownBudget`, and the drains
take the shares above of it, measured when each begins; when no more than `teardownBudget` remains, the drains get
nothing, and every drain also ends when the ctx is cancelled. Without a deadline the runtime drains get 4s and 1s and
the hard drain 2s. `application.Run` reads `MICROBUS_SHUTDOWN_TIME_BUDGET` (default 24s, deliberately below k8s's 30s `terminationGracePeriodSeconds`) and `MICROBUS_STARTUP_TIME_BUDGET` (default 120s, no comparable k8s ceiling so the budget targets headroom for cache warmup / model load / slow dependency wait) and applies them as deadlines on the ctx it passes to `Shutdown` / `Startup`.

### One budget for the whole shutdown

`OnShutdown`, the drains and the mandatory teardown all run on the context passed to `Shutdown`. A callback that
returns early leaves the drains their partition and the teardown its full 2 seconds, and a callback that spends the
budget leaves them nothing: the last telemetry is not flushed, including the "Shutdown" log line and any error trace
of `OnShutdown`. The steps that take no time still run, so the response sub is still unsubscribed and the transport is
still closed. Waits that would
otherwise take their own time are bounded by the context too: the confirmation from NATS that the auto subscriptions
are gone (`WaitForSub`), and the drains.

Stopping the OTel workers is one of the steps that must run with no time left. Given a context that is already done,
the SDK's trace and log providers return before they shut down their batch processors, whose goroutines then never
stop. The connector keeps both processors and shuts them down itself after the provider. `Shutdown` on a processor that
the provider already shut down is a no op, and on an expired context it stops the worker without waiting for it. The
metric provider needs no such help: its periodic reader stops its loop whatever the context.

What the budget bounds is how long `Shutdown` waits, not what the SDK's own goroutines do afterwards. The span
processor drains its queue on a context of its own when it stops, so its exporter is wrapped in a
`discardingSpanExporter`, which the connector switches to dropping spans once the provider's shutdown returns: no new
export starts once the budget is spent. An export already in flight,
in either processor, is left to finish under the exporter's own timeout (`OTEL_EXPORTER_OTLP_TIMEOUT`, 10 seconds by
default) rather than cancelled, since the SDK owns those goroutines; under `application.Run` the process exits right
after the shutdown anyway. The log processor needs no wrapper, because its final export runs on the context of the
shutdown, so an expired one sends nothing.

The teardown used to run on `context.WithoutCancel(ctx)` with a fixed 2 seconds of its own, so that an expired caller
deadline could not skip a flush. That let a shutdown run past its budget. `application.Shutdown` passed one context to
every group in turn, and each group reached after the deadline still ran its own 2-second teardown, so an application
of six groups whose first group spent its budget could take up to about 12 seconds more than the budget, past
Kubernetes' SIGKILL. With every step on the same context, an application whose callbacks honor their context finishes
within the budget, and a group reached late releases its local resources and returns at once.

### A failed startup cleans up on a budget of its own

When `Startup` fails, its error path calls `Shutdown` to undo what it set up. It cannot use the startup context: a
startup that failed at its deadline, or was cancelled by a signal, has nothing left of it, and the cleanup would lose
the OTel flush of the very telemetry that explains the failure. It cannot use an unbounded context either, because
`OnShutdown` runs as part of it and a callback that waits on its context would never be told to stop. So the cleanup
runs on `context.WithoutCancel(ctx)`, which keeps the startup span as its parent, with a fixed 8 seconds
(`failedStartupCleanupBudget`).

The budget is fixed rather than the application's shutdown budget for two reasons. `MICROBUS_SHUTDOWN_TIME_BUDGET`
belongs to the application, not the connector. And a failed startup runs two shutdowns in a row, this cleanup inside the
failing attempt and then the application's rollback of the microservices that did start, so with the 24-second shutdown
budget for each, a SIGTERM during startup could take 48 seconds and overrun Kubernetes' 30-second grace period. The
rollback gets the same 8 seconds, or the shutdown budget if that is shorter, so the two cleanup budgets add up to 16
seconds. That is not a bound on the whole: before either starts, the startup attempts in flight have to return, which
callbacks that honor their context do promptly. A callback blocked on a request to another microservice is the
exception once a peer has acked it: `Publish` does not observe cancellation, so the request waits for its reply or for
its time budget, which is what remained of the startup budget when it was sent.

A startup that is still running when its context is done fails too, even if `OnStartup` returned without an error. A
callback that returns `nil` once its context is done has most likely given up rather than finished, and a startup that
took longer than its budget did not start within it. The connector checks right after `OnStartup`, before its control
and business subscriptions are activated (its response subscription, and those of any distributed cache `OnStartup` created, are active by then),
and again after activating them, just before it marks itself started. The application checks once more after each
group.

Activation itself does not run on the startup context. It is already bounded, by the one-second NATS confirmation and
the announcement's own timeout of four network round trips, and at least a second, and the announcement of the new
subscriptions runs on the lifetime context so that it is always sent. The timeout matters once a peer acks: without
it, the announcement would wait for that peer's reply for the default time budget of 20 seconds. On the startup
context, a startup with less than a round trip of budget left would have had its announcement refused by `Publish`,
and could then have gone live with peers whose known-responder sets miss it. A startup that fails after announcing
costs its peers only a relearn of their responder sets.

### Lifecycle callbacks are waited for, never abandoned

The connector waits for `OnStartup` and `OnShutdown` to return, however long they take. Abandoning a callback at its
deadline would leave the microservice half started or half stopped while the callback keeps touching live state, and
whoever owns the process (an orchestrator, or a developer at a terminal) is better placed to kill it. What the connector
does instead is log an error naming the callback when it is still running a second after its context is done
(`logOverdue`), so the operator can see what is stuck before the process is killed. The second of grace keeps the log
to callbacks that ignore their context: one that honors it returns well within it, including the callbacks of a group
reached after the shutdown budget is spent, which begin with a context that is already done, and the callbacks of a
startup that a signal cancelled.

### Plane is a NATS-level isolation prefix

The plane prefixes every NATS subject this connector subscribes to or publishes on, allowing multiple Microbus apps to coexist on the same NATS infrastructure without crosstalk. Three uses:

- **Test parallelism.** When no plane is set and the binary is running under `go test`, the plane is derived from `sha256(testFuncName)[:8]`. Concurrent `go test` runs against the same NATS cluster therefore cannot leak messages into each other.
- **Multi-tenant prod.** Multiple production apps can share NATS infrastructure by each setting their own plane.
- **Default development.** In `LOCAL`, the default plane is named after the project: the directory that contains
  `go.mod`, found by walking up from the working directory, lowercased, or a hash of that name when it has
  characters a plane cannot hold. Two projects run on one machine share the local NATS server, and on a shared plane
  their microservices would answer each other's requests, and their configurators would overwrite each other's
  configuration. Every microservice of one project finds the same `go.mod`, so the processes of one project still
  share a plane. The plane is computed once per process, so a working directory that changes between connectors
  cannot split a bundle. A binary run outside any project, and every other deployment, defaults to `microbus`.

`MICROBUS_PLANE` env var or `SetPlane` overrides the default. The plane is otherwise opaque - it has no parsing rules beyond `[0-9a-zA-Z]*`.

### Time budget is a duration, depth is a counter

Time budget propagates as a duration header (decremented per hop by `networkRoundtrip`), not a deadline timestamp - clocks across replicas are not assumed to be synchronized. A request whose remaining budget falls below one network round-trip errors out as `408 Request Timeout` rather than being dispatched.

That 408 is delivered to the caller as an `OpCodeError` response, not signalled by a bare early `return` from `handleRequest`. `onRequest` acks before it spawns the handler goroutine, so once acked the caller is past the ack-timeout fast-fail and is waiting for a real response; a subscriber that rejected the request but sent nothing back would strand the caller until its own `pub.Timeout`. This bites hardest when the budget is shortened below a round-trip by the subscription's own `sub.TimeBudget` rather than by caller drawdown: the caller's `pub.Timeout` is generous, the caller-side `time.Until(deadline) <= networkRoundtrip` check in `Publish` therefore does not fire, and only the subscriber knows the declared budget is too small - so the subscriber must be the one to report it. The budget rejection feeds `handlerErr` and falls through the shared error-response path (skipping the handler) instead of returning early.

A method other than the nine standard ones (`httpx.IsStandardMethod`) can reach a subscription to `ANY`, whose subject
matches any method. `onRequest` refuses it with a `501` sent in place of the ack (`rejectRequest`), and the caller takes
the error as it would a response that arrived before its ack. `501` is what RFC 9110 gives a method that the server
supports for no resource, as the HTTP ingress answers too; a `405` would need an `Allow` header. A request dropped
without an answer would leave the caller to wait out the ack timeout and get a `404`. Refusing before the ack, rather
than through the handler path as the 408 above does, admits no fragment transfer, so a fragmented request is not sent in
full only to be refused once per fragment. It also runs no handler, starts no span and records no request metrics, so a
sender cannot create a series per method.

On the caller's side, `Publish` checks the remaining budget against one round trip before its first send, and
`makeRequest` checks it again for every send, because the locality-aware retry calls `makeRequest` directly after the
first attempt has spent part of the budget.
`makeRequest` falls back to the default time budget only for a context with no deadline. Treating an expired deadline
the same way gave a retry sent after the caller's deadline a fresh 20 seconds.

Call depth is propagated similarly, incremented by `Publish` on each outbound hop. The default cap of 64 is a cycle detector - at depth 64 `Publish` returns `508 Loop Detected` synchronously without touching the bus.

### Ack-or-fail-fast and the LOCAL escape hatch

`makeRequest` waits up to `ackTimeout` (defaulting to the transport's measured latency) for any responder to ack. If no ack arrives:

- For unicast: synthesize a `404 Not Found` "ack timeout" error, with the fault code `ack_timeout`.
- For multicast: assume zero responders matched, drop the known-responders cache entry, return cleanly with no responses.

When the ack timer fires, the messages already in the request's channel are handled before the timer is acted on.
They arrived before the timer was read, so they count as in time. Only as many as were buffered when the timer was
read are taken, so that later arrivals cannot stretch the ack window, nor a steady stream of them hold off the check
of the time budget. Without this, a waiting goroutine descheduled past
the ack timeout finds both the channel and the timer ready, and `select` picks either at random. Over the
short-circuit transport the receiver acks inside the sender's publish call, so the ack is always in the channel
before the timer starts, and losing that draw failed an acked unicast with a 404 and ended an acked multicast with
no responses. The 10ms short-circuit ack timeout made it likely under `-race` with the suite's parallel tests.

In LOCAL deployment only, if the ack timer fires after `8 * ackTimeout` of wall time the timer is reset once and a debug log is emitted. This is a safety net for long pauses that aren't reflective of a missing responder - most obviously a developer paused in a debugger. The threshold is not exposed; LOCAL is the gating signal.

### Fault codes and hops mark the errors the connector raises

A status code cannot say why an error was raised, or where: a `404` is a missing record or a request that no
responder acked, and a `408` is a time budget that ran out or a handler's own answer. So the connector marks the
errors it raises with a fault code (`errors.FaultCode`):

- `ack_timeout`, the `404` of a unicast that no responder acked, raised by `makeRequest`.
- `time_budget`, the `408` of a time budget that ran out: one too small to send a request (`Publish`,
  `makeRequest`) or to serve it (`handleRequest`), and one that ran out while awaiting the response. The key stores
  raise it too, when the context is done while a request waits for keys.
- `loop_detected`, the `508` of a call depth overflow.
- `transfer_expired`, the `408` of a fragment that finds no transfer to join, of a request or of a response.

The fault code survives wrapping and the bus, so it says what failed wherever the error arrives, but not where. The
hop says where (`errors.Hop`). It counts the replies that carried the error back to a caller: `decodeResponseError`
increments it on every error it decodes from a reply, so hop 0 is an error raised in this process, hop 1 one raised by
the responder of the request, its handler or its connector, and more is one passed up from further down. An error
carried any other way keeps its hop, such as a subgraph's error that a task reads from the flow state in its request:
the task did not call the process the error came from, so its hop is never checked there. A caller that acts on a
failure of its own request checks both: the locality
fallback, `refreshConfig`, the distributed cache's load from an owner and the foreman's dispatch retry take
`ack_timeout` only at hop 0, while the HTTP ingress answers a `408` marked `time_budget` or `transfer_expired` with a
`504` at any hop.

The codes are written out as strings where they are raised and where they are checked, with no constants. They are
values on the wire, which code that does not import the connector, such as Dwarf's, matches as strings too, and a
raise site has to write the code in brackets anyway. Each check is a single expression,
`errors.FaultCode(err) == "ack_timeout" && errors.Hop(err) == 0`, so it is not wrapped in a helper either.

The hop is counted where the error is decoded, not where it is sent, so the receiver does not depend on the sender
having counted: a responder that sends no hop, such as one on an older release, still decodes at hop 1. Counting where
the error is sent would also need a copy of it, since a handler may return a shared error, such as a package-level
variable, that an increment in place would change for every request that returns it. A decoded hop is not checked: a
responder that sent a negative one could make its error read as raised in this process, and responders are trusted
not to, as they are trusted with the rest of the error.

The configurator's `503` in `refreshConfig` wraps the ack timeout and inherits its fault code: the status says that
the microservice cannot start, and the fault code why.

### An error reply keeps its response

`makeRequest` decodes an error reply into the caller's error (`decodeResponseError`), and keeps the reply with it
(`pub.NewErrorResponse`, given the reply), so `frame.Of(res)` of an error names the responder that returned it, as it
does for a response. A multicast caller needs it to know which responder failed: the configurator retries the hostnames
whose refresh returned an error. `FromHost` is the verified sender, since `handleResponse` overwrites it from the
subject, while `FromID` is what the responder claims: the reply subject carries the caller's ID, not the responder's. An
error raised without a reply, such as an ack timeout or a request the connector refused to send, has none.

### Multicast known-responders cache

Multicasts can finish before the full timeout when the connector recognizes "I've seen everyone I expected." `knownResponders` is keyed by NATS subject and stores the set of responder queues seen on the previous successful call. Each subsequent call compares `seenQueues == expectedResponders` and short-circuits when the set matches.

A multicast completes early only once no message is waiting in its channel, and it checks after every message it
reads. Over the short-circuit transport every responder acks inside the publish call, so the ack of a responder that
the cached set misses is in the channel before the multicast reads anything. The responses of fast responders can be
ahead of it, though, and completing on the last expected response would return without the newcomer, and cache the
set without it. Checking the channel makes the cache exact in a process without NATS
(`TestConnector_KnownRespondersBufferedAck`). Over NATS, an ack that has not arrived yet can still be missed, which
the announcement and the late-reply eviction below cover.

The cache is invalidated when any peer announces new subscriptions on `:888/on-new-subs`, and when the connector
activates subscriptions of its own. `notifyOnNewSubs` is broadcast on every `Subscribe` call (after Startup), telling other microservices that a new subscriber is in town so they can drop stale cache entries. On a request timeout the local cache entry for that subject is also dropped.

The broadcast is a deliberate O(replicas)-per-activation cost paid for multicast determinism. Without it, a client
holding a stale known-responders set short-circuits before the new responder answers and misses it - while another
client, whose timing differs, sees it. Two clients issuing the same multicast would then get different responder
sets indefinitely, with nothing driving convergence: a successful short-circuit never times out, so the stale cache
never self-corrects. Post-startup subscription churn is rare and coarse (a manual sub activating once its backing
resource is ready, a `410 Gone` recovery), so the per-activation cost is acceptable; a service that flips manual
subscriptions at high frequency is an application design smell, not a load the framework optimizes for.

The subscription comes on-bus first and the broadcast follows. The broadcast routes nothing; it only makes
publishers drop entries, which they re-learn on their next multicast. Announcing first would let a publisher re-learn
the set before the new subscription can answer, caching a set that misses it, with no later broadcast to correct it.
So `Subscribe`, `ActivateSubscription` and `activateSubs` activate, call `WaitForSub`, which waits for the NATS server
to confirm it has registered the subscription, and only then broadcast. A failed confirmation is logged and the
broadcast goes out anyway, since the subscription stays registered and the client sends it again when it reconnects.
It is not returned to the caller: a failed confirmation means the connection to NATS is down, which the caller's next
operation on the bus reports anyway, as the configurator's sync with its peers right after going live would. Returning
it was tried, and made activation a stateful retry: a retry that found the subscriptions active returned at once and
reported success while NATS was still down, and confirming on every call made the call that `Startup` makes after
`OnStartup` able to fail a startup that `OnStartup` had already taken live. The confirmation covers only the server the
connector is attached to; in a NATS cluster, a publisher on another server can still re-learn its set before interest
reaches it. `Subscribe` does not return until the broadcast has landed or its wait for replies, capped at four network
round trips and at least a second, has run out, which is why the broadcast cannot be debounced or coalesced without
delaying `Subscribe`.

The startup batch announces the host of every subscription active when `activateSubs` collects it under `subsLock`,
not only of those it activated, so the manual subscriptions activated earlier in `Startup`, such as those of a
distributed cache that `OnStartup` created, ride along with the automatic ones. The batch marks the microservice live (`subsActivated`) under
the same lock, and from then on `ActivateSubscription` announces its own activation. An activation either lands before
the batch collects, and rides along, or finds the microservice live, and announces itself. While shutting down the
microservice is no longer live, and an activation is not announced.

Deactivation is never announced, because a departed responder cannot make a multicast wrong, only slow. A cached set
that lists it never completes, so the next multicast waits out the ack timeout and caches the set it heard instead.

Activating first still leaves one race: a multicast that published before the new subscription activated never
hears from it, and if the broadcast lands while that multicast is still waiting out its ack timeout, there is no entry
to drop yet. The multicast would then cache a set without the new responder *after* the invalidation passed, and that
entry would stay stale. To close it, the cache keeps a generation per destination host. A multicast reads its host's
generation before it publishes (`knownRespondersGeneration`), and caches its responders only if it is unchanged
(`storeKnownResponders`). Invalidating a host deletes its entries and then advances its generation
(`evictKnownResponders`), and the store's check-and-write and the eviction's delete-and-advance hold the same mutex,
so an eviction is atomic against every store. A multicast that read the generation before an eviction finds it
advanced; one that read it after found the evicted entries already gone. Deletes outside this path (a request
timeout, an ack timeout with no responders) need no fence, because deleting is always conservative.

A connector invalidates its own cache for its new subscriptions before it announces them, and ignores its own
announcement when it hears it. Announcing is itself a multicast to `all:888/on-new-subs`, which this connector answers
too. Had it handled its own announcement as a peer's, invalidating by host, a subscription on the `all` host would
have deleted the cached responders of that very announcement and advanced the generation that the announcement read,
so the next announcement waited out the ack timeout. Instead, `invalidateKnownRespondersOfSubs` deletes only the
cached subjects that the new subscriptions' transport subjects match (`subjectMatches`, with the subscription's `*`
and `>` wildcards), and advances the generation of their hosts before the announcement reads its own. The connector
knows its subscriptions' subjects exactly, so it can match them. Peers receive only hostnames and invalidate by host.
Ignoring the announcement without the local invalidation would be wrong: a set the connector learned before it
subscribed lacks itself, so a multicast on it could complete before its own reply arrived.

The generation is per host, not connector-wide, so that an invalidation fences only the multicasts to its hosts, and
a multicast to an unrelated host still caches its responders. A clear of the whole cache, as in `Startup`, advances
a generation shared by all hosts.

Hosts are keyed by their encoded destination segment (`knownRespondersHostKey`, lowercased then escaped exactly as
`subjectOf` does), both for generations and when `invalidateKnownRespondersCache` matches cached subjects, because
spellings such as `route_alias.example` and `route.alias.example` flatten to the same subject. The match compares
each cached subject's raw destination segment (`subjectDestSegment`) without decoding it, and keys are computed
outside the mutex. The table of host generations is capped; when it overflows it is
discarded and the shared generation advances, which keeps fencing multicasts that read a discarded host's
generation. Only multicasts read a generation, so unicast requests never take the cache's mutex.

A connector uses and learns responders only in multicasts it published once started up. During startup it can
already multicast (`OnStartup` may, and a distributed cache it creates does), but its own `:888/on-new-subs` subscription
is not active until `activateSubs`, so broadcasts from peers starting at the same time never reach it, and a set
learned then could miss a peer with nothing to invalidate it. Anything a peer announced before this connector could
hear it was already on-bus, so a multicast published after startup observes it directly. Shutdown takes that
subscription off-bus before `OnShutdown`, so from then on cached entries could no longer be invalidated, and are not
read either. `Startup` also clears the cache, through `evictKnownResponders`, so a restarted connector does not reuse
responders learned in its previous lifetime, and a multicast still in flight from that lifetime cannot store into it.

### A late reply evicts the known responders it was missing from

An announcement can fail to reach a publisher. A connector disconnected from NATS while a peer announces never hears
it, and in a NATS cluster interest can reach the publisher's server after the announcement did. The publisher then
completes every multicast on a set that misses the new responder, before it replies, and nothing corrects the set.
The new responder's ack or response still arrives, after the multicast completed. `handleLateResponse` evicts the
set, through the generation fence, if the message is from a queue outside the set and arrived within an ack timeout
of the multicast's publishing. The multicast that missed the responder has already returned without it; the
eviction makes the next one complete.

The window is the ack timeout because that is how long a multicast without a cached set accepts acks. A responder
that replied within it would be heard by the multicast that relearns the set, so the cache converges on what a cold
multicast sees. A responder slower than the ack timeout cannot evict: a cold multicast misses it too, and evicting
for it would make every multicast wait out the ack timeout and still miss it. The window is measured from just
before publishing, while the ack timer starts after the publish returns, so it never admits a reply that a cold
multicast with the same timing would miss.

A narrower window would leave out responders that a cold multicast hears. A multicast in which a responder's ack
overran the ack timeout stores a set without it, every later multicast then completes early without it, and its
usual reply arrives late each time. Only a window that covers its usual latency brings it back. The cost of the full
window falls on a responder whose ack time straddles the ack timeout: each overrun drops it from the set, and the
next multicast returns without it and then relearns. That happens as often as the responder overruns the ack
timeout, the same rate at which a cold multicast misses it, and a responder that churns often calls for a longer ack
timeout.

Acks, responses and errors all count, because a response can arrive before its ack. A message with any other op
code does not.

The multicast's marker outlives its registration in `cachedMulticasts`, keyed by message ID. Its max age is the
window, set at startup to the ack timeout, so the cache holds only the markers of multicasts published within the
last ack timeout, and an expired marker reads as a miss. The marker is written before the multicast is
published, because the short-circuit transport dispatches to local subscribers in the publisher's goroutine, and a
marker written after a slow dispatch would stretch the window. Keeping the request registered through the window
instead would hold the registration, goroutine and timer of a multicast that completes in a few milliseconds for
many times its duration. Only a multicast that expected a cached set writes a marker. One that did not completes on
the ack timer, past the window.

The set is evicted only while it still lacks the queue. The most common late message is an expected responder's ack
arriving after its own response, which must not evict. Once the set is gone, the late replies of overlapping
multicasts must not advance the generation again, or they would fence the multicast that is relearning the set.

A message that finds the request still registered can reach its channel after the multicast's last read, either
before or after the registration is released. Nothing reads the channel after that, so both sides drain it into
`handleLateResponse` once `Done` is closed: the release right after closing it, and each delivery right after its
push. A push before the release's drain is drained by the release, and a push after it finds `Done` closed.

### Locality-aware routing is a NATS subscription trick, not a router

A connector with `locality = "us-west-b-1"` subscribes its handlers to *several* NATS subjects derived from the same route: the bare-slot subject, the per-instance subject (`id-<id>` slot), and one slot per locality prefix (`loc-us`, `loc-us-west`, `loc-us-west-b`, `loc-us-west-b-1`). The locality is stored hyphen-joined and broadest-first (the AWS region/AZ shape), and `escapeLocality` simply prepends `loc-`. `SetLocality` also accepts DNS-style dot notation with the most specific identifier first (`1.b.west.us`); when the input contains a dot, the segments are reversed and joined with hyphens before storage, so legacy dot-form values continue to work without behavior change.

NATS itself does not pick the "most specific" slot - it only queue-group-dispatches within whichever slot the publisher addresses. The narrowing happens publisher-side, driven by a response header. Every responder stamps its own locality on the response (`frame.Of(res).Locality()` carries the hyphen-form). `Publish` reads that header, walks segment-by-segment to find the longest common prefix between the caller's locality and the responder's, and caches that prefix in a `localResponder` LRU keyed by canonical URL (sans query). Subsequent unicasts wrap the cached prefix in slot form and inject it as a single hostname segment before publishing (e.g. `https://example.com/foo` becomes `https://loc-us-west.example.com/foo`). If a locality-prefixed request times out waiting for an ack (the slot has no responders), `Publish` falls back to the original URL once and clears the cache entry. Over a few requests the publisher converges on the most specific slot whose subscribers actually answer.

Only an ack timeout of the request itself triggers the fallback. A `404` returned by a handler is the handler's
answer, and retrying it would run the handler a second time, repeating whatever it did. `Publish` recognizes the ack
timeout by its `ack_timeout` fault code at hop 0, as the foreman does. An ack timeout that the handler ran into on a
downstream call of its own, and returned, arrives at hop 1 or more, and is returned as it is
(`TestConnector_LocalityNoRetryOnHandlerAckTimeout`).

A request whose host already carries a slot skips locality optimization: an instance ID (`https://id-<id>.host/...`)
pins a specific replica, and an explicit locality is the caller's choice. An `id-` segment takes precedence over a
`loc-` one, because a request pinned to an instance is not routed by locality.

### Subject encoding

NATS subjects are derived from `(plane, trust, port, src, dest, idOrLocality, method, path)`. The trust segment is `safe` for non-`:666` ports, `danger` for `:666`, or `reply` for response subjects. A dedicated `id_or_locality` slot sits between the dest and the method, carrying an instance prefix (`id-XXXX`), a locality slot (`loc-flat-suffix`), or `_` when neither is present. Subject layout:

```
<plane>.<trust>.<port>.<src_flat>.<dest_flat>.<id_or_locality>.<method>.<path...>
```

A request whose derived subject exceeds 1024 characters (`maxSubjectLength`) is rejected by `Publish` with a
`414 Request URI Too Long` before touching the bus, and `activateSub` refuses to subscribe to a subject over the
same cap - NATS recommends short subjects, and the cap bounds attacker-lengthened URLs. The HTTP ingress enforces
the same bound at the edge, rejecting external request paths longer than 1024 so oversized URLs never enter the
mesh, its logs, or its spans.

The slot keeps per-instance and locality-aware addressing on a separate axis from the dest hostname so publishers
can target without ambiguous segment-level reasoning. The URL hostname may be preceded by segments with the reserved
prefixes `id-`, `loc-` and `ext-`, in any order, and `routingHost` reads them: an `id-` or `loc-` segment becomes the
slot value, an `id-` taking precedence, an `ext-` segment is dropped, and the first segment without a reserved prefix
starts the dest. The reservation is enforced centrally in `httpx.ValidateHostname`, which rejects any hostname
matching `^id-`, `^loc-` or `^ext-`. Both service identities (via `SetHostname` / `SetLocality`) and subscription
route hostnames (via `sub.NewSubscription`'s route-validation helper) flow through the same check, so reserved first
segments cannot enter the system at either registration point. A reserved prefix counts only before the hostname:
`my.id-thing.example` is a valid identity, and `example.core.ext-123` names a host, not an extension.

Hostname encoding (`escapeHostname` / `unescapeHostname`):

- `.` becomes `_` (the legacy flattening - keeps typical service identities readable: `payments.core` becomes `payments_core`).
- URL-special characters that the route validator allows (e.g. `$`, `!`, `~`) are percent-encoded as `%xx` (2-digit lowercase hex per byte). So a route hostname `my$.xml` flattens to `my%24_xml`.
- `[A-Za-z0-9_-]` pass through unchanged.

The asymmetry between `.` (legacy `_`) and other specials (`%xx`) is intentional: the readable flat form is preserved for the common case, and route hostnames with URL specials remain representable. Note that `_` in input is preserved, so a route hostname containing a literal underscore can collide with one whose dot maps to underscore. The framework forbids `_` in service identities to avoid this collision; route hostnames inherit the legacy ambiguity for compatibility.

`unescapeHostname` first reverses `_` to `.` and then percent-decodes `%xx` sequences, recovering the canonical hostname form.

Path encoding rules:

- An empty path becomes `_`.
- A greedy path argument `{name...}` becomes `>`.
- Other path arguments and segments equal to `*` become `*`.
- Each path segment is independently escaped: every byte outside `[A-Za-z0-9-]` becomes `%xx` (2-digit lowercase hex). Includes `.` (`%2e`), `_` (`%5f`), `{` (`%7b`), `}` (`%7d`), and any byte of a multi-byte UTF-8 rune.

Path segments are case-sensitive: uppercase letters pass through unchanged. Hostnames, methods, and the id/locality segment are lowercased before encoding; path segments are not.

Subscription wildcards: port `0` becomes `*` (any port - by convention nothing publishes to port `0`); method `ANY` becomes `*` (any method); the source segment is always `*` (see below).

Reply subjects use `reply._` for the trust+port slots: `<plane>.reply._.<src_flat>.<dest_flat>.<id>`. The trust segment alone identifies the channel; the port slot uses the `_` placeholder for symmetry with request subjects of constant depth. The receiver's response subscription wildcards the source: `<plane>.reply._.*.<own_dest_flat>.<id>`.

The trust segment exists to make "any port except `:666`" expressible as a single ACL pattern (`<plane>.safe.*.<from>.>`) without colliding with trust-root subscriptions on `<plane>.danger.666.*.<dest>.>`. NATS deny-precedence semantics would otherwise make the carve-out impossible.

Subscriptions always wildcard the source segment (`*`). A service does not discriminate at the subscription layer over which peers may call it - that's the publisher's NATS PUB ACL's responsibility. Per-source SUB would also explode the subscription count by allowed-caller and compound with replicas and locality-aware routing.

`splitSubject` parses an inbound subject back into the six slots and unflattens the source and dest hostnames to canonical dot form. Every subject the framework emits has at least six segments by construction (requests have six plus method and path; replies have exactly six), so `splitSubject` does not signal malformed input. A subject with fewer segments produces zero values for the missing fields, which downstream code already treats as unverifiable (an empty source segment fails the `ackRequest` contract).

### `ext-` segments carry data past routing

A segment with the `ext-` prefix lets a URL name something inside a microservice without a subscription of its own.
`routingHost` drops it before the subject is built, so it never reaches NATS, while the request's URL and `Host` keep
it for the handler to read. The HTTP ingress, for example, can be addressed at
`ext-<conn>.id-<ingress>.http.ingress.core:435/...`: the request is routed to the ingress replica by its instance ID,
and the relay reads the WebSocket connection from the `ext-` segment. A subscription per connection would cost the
server memory and a cluster-wide subscribe and unsubscribe per connection, and the client a goroutine per
subscription, where the `ext-` segment costs nothing.

`ext-` segments may appear in any order with the slot segments, but only before the hostname, like them, so the
prefix needs reserving only in the first segment of an identity. Dropping them anywhere in the host would reserve the
prefix in every segment, and a real hostname with such a segment would silently route elsewhere.

### Subject encoding is a contract, not an implementation detail

The exact subject layout is **load-bearing for security**, not a private implementation detail of the connector. Three independent things have to agree on it byte-for-byte:

1. **`subjectOf` and helpers in `subjects.go`** - what publishers emit and subscribers match against at runtime.
2. **This document** - the operator-facing description of the wire format. Operators reading or writing NATS ACLs depend on it being accurate.
3. **A future ACL generator skill** - Markdown + prompt instructions, hardcodes the layout from this doc since it can't call Go at run time. Drift here means generated ACLs don't match runtime traffic, and the failure looks like "ACLs are broken" rather than "the encoding changed."

The pinning mechanism is a regression-test golden table in `subjects_test.go` covering representative cases (multi-segment and hyphenated hostnames, root paths, path arguments, greedy paths, wildcard ports, lowercasing). Any change to the layout has to update those goldens, and the diff in the test file is what code review catches.

If you change anything in `subjectOf`, `splitSubject`, `flattenHostname`, `extractPosition`, `localitySlot`, or `escapePathPart`:

- Update the regression-test goldens in `subjects_test.go` (the test failure is the contract being enforced).
- Update the "Subject encoding" section above to reflect the new layout. The doc and the test goldens are the contract, in two forms.
- Treat it as a release-notes-worthy breaking change. There is no transitional state where mixed-version services interoperate, since the wire formats won't match.

### Verified source on receive

NATS PUB ACLs in production pin each NATS user to publish only under their own `<fromHost>` segment. The segment is therefore an ACL-enforced sender identity by the time a message arrives at a subscriber, in a way the `Microbus-From-Host` header (publisher-set, no broker-side check) is not. `onRequest` (request path) and `handleResponse` (response path) **unconditionally overwrite** `Microbus-From-Host` with the source segment parsed from `msg.Subject` via `splitSubject` before any downstream code reads it.

The overwrite is unconditional even when `splitSubject` returns `ok=false`. A malformed subject or transport bug that fails to populate `Msg.Subject` produces an empty verified source, which the framework propagates as an empty `From-Host`. The downstream `ackRequest` path treats an empty `From-Host` as a hard error - the correct response to an unverifiable inbound message. Falling back to the publisher-set value would defeat the verification contract; if we can't verify, we don't accept.

The short-circuit transport carries `Msg.Subject` the same way the NATS path does (set from the `subject` argument in `deliverWithShortCircuit`), so in-process traffic gets the same overwrite semantics. Cryptographic enforcement of the source segment doesn't apply within a bundle (no broker), but the framework still routes through the verified-source path so observability and per-caller throttle behavior is uniform across transports.

### Direct addressing for fragmented requests

The first fragment of a multi-fragment request publishes on the normal subject so any replica's queue group can pick it up. Once a replica acks, fragments 2..N are published with the responder's `id-XXXX` value as the `id_or_locality` slot, so they all land on the exact replica that took the first fragment. Without direct addressing the queue group would round-robin subsequent fragments across replicas, and the receiving replica would never see a complete request. Any locality slot present in the original URL is stripped at fragment-publish time - once we have an instance ID, locality is no longer relevant.

The ack op-code reflects this: a fragmented request acks with `100 Continue`, an unfragmented one with `202 Accepted`. A partial fragment set is timed out after `8 * networkRoundtrip` of inactivity, or when it outlives the caller's time budget, by the connector-wide defrag sweeper (see "Fragment reassembly" below).

### The outbound body is released once sent, not held for the call

`makeRequest` drops its hold on the request body as soon as the body can no longer be needed, rather than pinning it
until the response arrives. The duration of a remote call is not ours to control, so holding a body for it makes
in-flight memory a function of how slow the far end is: a hung downstream turns every queued request into a retained
body for the whole time budget (20s by default, up to 15 minutes). Releasing early makes the retention a function of
the ack window instead, which is ours.

The body is released at two points, in `releaseBody`:

- **Unfragmented**, immediately after the publish returns. Nothing will re-read it.
- **Fragmented**, when the ack timer fires. Fragments 2..N are only ever sent to a responder that acked, so once no
  further ack is expected the fragmentor is dead. This is deliberately *not* done per-fragment-pull: in a multicast
  every responder pulls the full set (`fragmentsSent` is keyed by `fromID`), so discarding a fragment after its
  first pull would starve every responder after the first. It also would not free anything, because the fragments
  are slices into one backing array and the array dies only when the last view does.

Two rules keep this safe:

**Only this connector's own references may be dropped.** `httpReq` is left strictly alone. The short-circuit
transport hands the live `*http.Request` to the receiver by pointer, and `onRequest` acks before it spawns the
handler goroutine, so the receiver is still reading the body after the send call has returned to the sender.
Clearing `httpReq.Body` nil-panics that handler. Dropping `req.Body` and the fragmentor is safe because the
receiver's own `Msg.Request` then keeps the bytes alive for exactly as long as it needs them, and no longer.

**The fragment-sending goroutine snapshots the fragmentor.** `fragger` is a captured variable shared with the
awaiting goroutine, so a release would otherwise nil it out from under a send already in flight. The goroutine takes
a local copy, which both keeps the fragmentor alive for the send and leaves the release free to proceed.

An ack arriving after the release is presumed absent by the same contract that governs ack-or-fail-fast, and is
logged rather than served; its transfer fails at the receiver's defrag timeout.

Because the release mutates `req.Body`, the locality-aware retry in `Publish` (which re-issues the same
`pub.Request` at the original URL) stashes the body beforehand and restores it before retrying. That case genuinely
holds its body for the first attempt's duration, and is the one path that cannot benefit.

The stashed `BodyReader` itself is never sent. `makeRequest` wraps its bytes in a new `BodyReader` on every attempt,
because the short-circuit receiver of the localized attempt can still be reading when the retry goes out: its ack may
have been lost or delayed while its handler runs. Rewinding one shared reader would move that handler's cursor, or
race with its reads, and hand it a truncated body. A fragmented body needs no such care, since each attempt builds a
new fragmentor whose fragments get readers of their own.

### Fragment reassembly

Reassembly state lives in `defragCache` (`defragcache.go`), a plain map keyed `fromID|msgID`. Each entry carries
its assembler and a lifetime deadline. The map has no count cap; a stalled transfer is reclaimed by the cache's own
sweeper on inactivity. One invariant carries the design:

**Only fragment 1 creates an entry, and it is created synchronously in `onRequest` before the ack**
(`admitFirstFragment`), *not* in the handler goroutine. Request handlers run concurrently, so creating the entry
in the handler would let consecutive fragments lookup race ahead of fragment 1's create.
A fragment with index >1 that finds no entry is rejected `408` rather than starting a fresh assembly.

Each `defragCache` owns its sweeper goroutine and **runs it lazily** - started on the first admit, self-stopping on
the first tick that finds the cache empty. The laziness is load-bearing, not tidiness: an always-on per-connector
sweeper, waking on a short interval and taking two mutexes, added enough scheduler contention across a bundle of
hundreds of connectors to tip a tight-timing multicast test into failure. A connector that never reassembles a
fragment - the overwhelmingly common case - must run no sweeper at all.
The sweeper is **not** counted in `lifetimeOps` and instead stopped via a dedicate `stop` called in the shutdown prepare phase.

### Frame propagation in Publish is an explicit allowlist

Outgoing requests do *not* inherit the inbound request's full header set. `Publish` copies only:

- `Accept-Language`
- The actor (access token) header
- The client IP header (`Microbus-Client-Ip`, set by the ingress proxy)
- Any header with the baggage prefix

This is a security boundary, not an oversight. Internal control headers (`Microbus-Op-Code`, `Microbus-From-*`, etc.) are set per-call from connector state, so a malicious upstream that smuggled them onto an inbound request cannot have them propagate.

The `X-Forwarded-*` headers are not on the list. The HTTP ingress deletes them, with `Forwarded` and the single-IP
headers, before a request reaches the bus, and nothing in the framework reads them: links are relative, and the client
IP travels in `Microbus-Client-Ip`. A header a microservice sets on one call therefore does not leak into the calls
the callee makes. Like baggage, `Microbus-Client-Ip` can be replaced by a `Publish` option, so any microservice in a
call chain can change it for the calls it makes, unlike the signed actor.

### Header names are canonical on the wire

`Publish` copies the request's headers under their canonical names, merging the values of a name spelled two ways,
and drops a `Host` header, since the host comes from the URL. `pub.CopyHeaders` canonicalizes the same way. A header
map written by hand can hold a non-canonical key, such as `host`, beside the canonical one. Over NATS, Go would write
both, and the receiver's parser rejects a request with two `Host` lines. In-process, the request is handed over by
pointer, so the stray key would reach the handler, where `Header.Get` cannot find it. Canonical names make the two
transports agree.

### `Go` and `Parallel` decouple goroutines from the request that started them

`c.Go(ctx, fn)` clones the *frame* of `ctx` (so baggage and actor flow), copies the trace span, but parents the new
goroutine on the runtime context rather than `ctx`. The goroutine therefore outlives the originating request but is
drained and then cancelled when shutdown begins, before `OnShutdown`. It is counted in `runtimeOps`, for that drain,
and in `lifetimeOps`. `Parallel` follows the same accounting via `lifetimeOps`, and since it waits for its jobs, a job
is drained with whatever called it.

`Go` is for work that finishes. A loop that runs for the microservice's lifetime belongs on a goroutine of its own,
on a context derived from `c.Lifetime()`, that `OnShutdown` cancels and waits for: launched with `Go`, it is counted,
so the drain waits out its whole share for a loop that never ends, and it is cancelled before `OnShutdown` could stop
it in order.

`Go` launches while the connector is starting up or started, until the runtime context is cancelled, and refuses
from then on, which includes `OnShutdown`: the goroutine would start on a cancelled context. An `OnShutdown` that
needs goroutines launches them itself. No microservice launched any with `Go` in `OnShutdown` when the order changed.
`Go` counts the goroutine before it checks the runtime context, and backs the count out when it refuses. Shutdown
cancels the runtime context and then always runs the short second drain, even when the first one found nothing. So a
launch either is counted before that drain reads the count, and is waited for, or is counted after the cancellation,
and finds the context cancelled. Checking first and counting after let a caller that paused between the two launch a
goroutine that started during `OnShutdown` (`TestConnector_GoCountedBeforeCheck`, through `checkpointGoCounted`).
`goLifetime` counts before it checks the lifetime context, for the same reason.

The connector's own launches on behalf of a request use `goLifetime`, which parents on the lifetime context and
refuses only once it is cancelled: the key stores' fetches and `ForceTrace`'s broadcast. A request on a manual
subscription can arrive during `OnShutdown`, after the runtime context is cancelled, and one with an access token
whose key is not cached must still be verified (`TestConnector_ActorKeyFetchDuringShutdown`).

### `:888` control surface

Control endpoints subscribe twice: once on the connector's own host, once mirrored on `//all<route>` (e.g. `//all:888/ping`) so they are reachable via the broadcast hostname `all`. The mirror preserves the port - only the hostname segment is replaced. The OpenAPI handler skips the `//all` mirror entries when rendering the document because they are not separate operations.

The OpenAPI handler is *actor-aware*: operations whose `RequiredClaims` the caller cannot satisfy are omitted from the document. The response is `Cache-Control: private, no-store` because the rendered document varies per caller. Only `function`, `web`, `workflow`, and `task` subscription types are included; events and infra/control subs are filtered out at this boundary. Tasks are included so internal inspectors such as agentstudio can discover task signatures, so a consumer that turns the document into callable tools (`openapiportal`, `mcpportal`, `llm.core`) must whitelist the feature types it exposes.

### Trace sampling - `selectiveProcessor` is a tail sampler

In `PROD`, spans are not exported eagerly. `selectiveProcessor` buffers ended spans in a ring; when a trace ID is `Select`ed (either by `ForceTrace` locally, or by an inbound `:888/trace?id=...` from a peer that hit an error), the buffer is scanned and matching spans are flushed downstream. Future spans on that trace ID are also flushed.

The selected-trace-IDs map uses a two-generation rotation (`selected1`, `selected2`) primarily as a memory cap - old entries roll out without an explicit TTL sweep. Buffer capacity is fixed at ~8192 spans / ~10MB per microservice.

`ForceTrace` broadcasts to `https://all:888/trace?id=...` so every microservice with spans on that trace exports its share - without this fan-out only the connector that hit the error would flush.

An error a handler returns forces its trace only with a 5xx or a `408` status. Most 4xx are outcomes, not failures:
a `404` from a lookup, a `401` or `403`, a `400` from validating what a user sent. A client can set them off at will on
any public endpoint, and each forced trace costs a broadcast to every microservice. A `408` is a time budget that ran
out, which a client cannot set, since the HTTP ingress strips the `Microbus-` headers, and its trace shows where the
time went. The ack timeout, a `404`, does not force the trace either. A handler that builds a downstream URL from what
the client sent lets the client set off ack timeouts at will, and the trace holds nothing of the responder that did not
answer. A handler that counts a missing dependency as a failure returns a 5xx, as `refreshConfig` turns an ack timeout
from the configurator into a `503`, and the trace is forced.

The log grades a handler's error by the same rule, so that the log and the trace agree on what failed: a 5xx or a
`408` is logged as an error, a `404` as info and any other 4xx as a warning, as the HTTP ingress's `Logger` middleware
grades them. A client that sets off 4xx at will would otherwise fill the error log of the microservice it reaches, and
`microbus_log_messages` with the `ERROR` severity, which is what alerts watch.

### OTLP exporter resilience

Telemetry export is best-effort sideband - its failure must never affect service health. The three signals - traces (`tracer.go`), metrics (`metrics.go`) and logs (`logger.go`, when a logs endpoint is configured) - share two configuration choices that enforce this:

1. **`WithRetry(RetryConfig{Enabled: false})`.** With retries on, the OTLP gRPC client retries failed exports with internal timeouts that can exceed 75 seconds per call. A flaky or down collector therefore stalls the connector's batch span/metric processor flushes, which in turn stalls `Shutdown` (the SDK contract is to drain before returning). Disabling retries means each export attempt is single-shot - succeed or drop on the floor with a log line.

2. **No `WithBlock`, no `WithTimeout` option set explicitly.** The SDK's default constructor connects lazily (first export, not at `New(...)`), so `Startup` is never blocked on the dial. The per-export timeout is governed by `OTEL_EXPORTER_OTLP_TIMEOUT` (or the signal-specific `OTEL_EXPORTER_OTLP_TRACES_TIMEOUT` / `OTEL_EXPORTER_OTLP_METRICS_TIMEOUT`) per the OTel spec, in milliseconds. The SDK auto-reads it from `os.Getenv`; values set in `env.yaml` or via `env.Push` (in tests) reach the SDK because the env package writes through to the OS env. The SDK's spec-default 10s applies when unset.

The combined effect: a service with a configured-but-unreachable collector starts up immediately, makes one bounded export attempt per flush (giving up after the configured timeout), and shuts down within `timeout * N` worst case (one final flush per exporter type). Without these settings, the same misconfiguration would hang both startup and shutdown indefinitely - observed pre-fix as orchestrator-killed pods on rolling deploys.

Regression tests in `metrics_test.go` and `logger_test.go` cover the fast connection-refused path, the slow-timeout path that exercises the spec-defined timeout, and the logs signal.

### Shared OTLP connection

OTLP exporters in one executable targeting the same endpoint/protocol/TLS-material share one reference-counted connection (`otel.go`, `acquireOTLPConn`/`releaseOTLPConn`), collapsing up to 3N connections (N microservices times three signals) to one per distinct target. Per-signal teardown flushes its provider *then* releases, so the final batch still exports. Two invariants keep sharing safe:

- **The connector owns the connection, not the SDK.** Exporters get it via `WithGRPCConn`/`WithHTTPClient`, and the SDK never closes a caller-provided connection, so one connector's shutdown cannot pull it from under another still holding a reference.
- **Dialing is lazy** (connect on first export, not construction), preserving the non-blocking `Startup`.

Because the connector builds the connection itself (the SDK's `otlpconfig` is `internal/`, with no public factory), `otel.go` reads the OTLP certificate env vars directly to honor a custom CA and mTLS client cert.

### Log enrichment and fan-out live in the handler

`LogDebug/LogInfo/LogWarn/LogError` are thin delegations to the `*slog.Logger` from `Logger()`; all enrichment lives in `logHandler`, the root slog handler, so a record logged through `Logger()` directly is enriched identically. The `*Context` methods carry the span and actor in the context; the non-context methods carry a background context and pass through un-enriched (intended).

`logHandler.Handle` does the context work once - mirror the record onto the active span as an event (non-PROD), increment `microbus_log_messages`, dump errors to stderr in developer deployments - then fans out to the deployment terminal handler (colorful in LOCAL, text in TESTING, JSON in LAB/PROD) and, when configured, an `otelslog` bridge. The `MICROBUS_LOG_DEBUG` gate lives in `Enabled`, so a gated debug record is never counted or exported. The trace id is a `trace` attribute only on the console leg (the OTLP leg gets native `TraceId`/`SpanId` from the bridge); span-event mirroring is kept alongside OTLP logs because it survives the PROD tail sampler.

On shutdown the final "Shutdown" log is recorded while the meter and tracer are still live (it feeds both a counter and a span event), then providers tear down in reverse of init order: logs, traces, metrics. Tearing the meter or tracer down first would silently drop that last log's counter increment and span event.

### Telemetry provider accessors are concrete, not interface

`Logger() *slog.Logger`, `MeterProvider()` and `TracerProvider()` expose the underlying handles so application code can instrument third-party libraries against the same pipelines and resource as the framework. `MeterProvider`/`TracerProvider` return a no-op provider (never nil) when the signal is disabled. They are concrete methods on the connector and deliberately *not* part of any `service` interface: `MeterProvider`/`TracerProvider` return raw OTEL types, and the `service` package is kept insulated from OTEL behind the `trc` wrapper (e.g. `service.Tracer` returns `trc.Span`, not `trace.Span`). A provider cannot be wrapped without defeating its purpose - handing the real provider to OTEL-instrumented libraries - so the accessors stay off the interfaces and remain reachable via the embedded connector on the concrete `*Service`.

### `MeterProvider()` injects identity attributes

An OTEL **resource** attribute (`service.name`, ...) is *not* a label on each metric series - the OTLP/Prometheus pipeline splits it into a separate `target_info` series reachable only by a join. So identity that must be filterable per series (`service`, `deployment`, `plane`, `ver`, `id`) has to be a per-measurement attribute. `MeterProvider()` returns `attributedMeterProvider` (`metricsdecor.go`), a decorator that injects those attributes into every measurement, so third-party libraries handed the meter (sequel's `sequel_*`, dwarf's `dwarf_*`) filter uniformly with the connector's own `microbus_*` under a plain selector, no `target_info` join.

The decorator is the **single** injection site - `c.meter` is built from it too - so do not stamp identity by hand in the recording path or it doubles. It wraps synchronous instruments and the `Observer` passed to `RegisterCallback`; a callback registered via the `WithInt64Callback`/`WithFloat64Callback` construction option is *not* intercepted and would emit without identity (neither library uses that form).

### Actor tokens are verified whenever present, not only under requiredClaims

A present actor token is signature-verified on the receive path even when the endpoint declares an empty
`requiredClaims`. The gate on the request path (`subscribe.go`) branches on whether a token is present, not on
whether the endpoint gates itself: a missing token fails only when `requiredClaims` is non-empty, but a token that
is present is always run through `verifyToken`, and a token that fails verification is rejected `401` before the
handler runs. When `requiredClaims` is empty, `verifyToken` still checks the signature and skips only the claim
evaluation.

This exists because signature verification and claim reads were otherwise decoupled: handlers read actor claims via
`frame.IfActor` / `frame.ParseActor`, which parse with `ParseUnverified` (the `frame` package is a thin header
wrapper with no key access, so it cannot verify). If verification only ran under a non-empty `requiredClaims`, an
endpoint that authorized in-handler via `IfActor` instead of declaratively would trust claims nothing had checked,
and any mesh peer authorized to reach it could forge an actor with arbitrary claims. Verifying on presence closes
that gap: by the time a handler reads claims, the framework has already validated the signature. The external path
was never exposed here - the ingress `InternalHeaders` middleware strips inbound `Microbus-*` headers and re-mints
the actor from a verified bearer - so this specifically hardens peer-to-peer and in-bundle traffic.

### `alg=none` JWTs in TESTING

`verifyToken` accepts unsigned tokens (`alg=none`) only when `deployment == TESTING`. Only the signature check is
skipped. An unsigned token goes through the same parser as a signed one, so its signature segment must be empty (as
`pub.Actor` makes it), its `exp` and `nbf` claims, if present, must be numbers, and it must be neither expired nor
not yet valid. Each of these failures is a `401`, decided before `requiredClaims` is evaluated against the payload.
TESTING relaxes the *signature* check, not the *authorization* check. This is what lets test code use
`pub.Actor(claims)` without standing up a signing key, as long as the claims carry no `exp` in the past.

Two gates must both open for an unsigned token: `none` is among the parser's valid methods only in TESTING, and
the key callback returns the jwt library's explicit `UnsafeAllowNoneSignatureType` opt-in only in TESTING. The
gates are redundant on purpose, so tests observe the pair, not either gate alone.

### One parse per verification

`verifyToken` decodes the token once. The issuer pin, the `kid` lookup and the JWKS fetch run inside the jwt
parser's key callback, which sees the header and claims before the signature is checked, so the claims
`verifyToken` returns come from the same parse that verified the signature and the expiry. Decoding the token a
second time, unverified, just to find its key would double the decoding work and the allocations, and would leave
claims in hand before the signature was checked.

The `requiredClaims` expression is evaluated from its text on every request rather than compiled when the
subscription is registered. The Ed25519 signature check is nearly all of the cost of `verifyToken`
(`BenchmarkConnector_VerifyToken`); evaluating a typical expression adds about 2%, and one with a `=~` regexp
about 7%. A compiled form in `boolexp` would cost a rewrite of its evaluator for little gain.

### An unreachable configurator is its own startup error

A microservice with configs fetches their values during `Startup`, so a configurator that is down fails every
startup attempt, and the application retries each one a second later until its startup budget runs out. Each failed
attempt is logged by `Startup`, so what matters is that its error says what is wrong. `refreshConfig` asks
`configurator.core:888/values`, and an ack timeout, meaning no configurator took the request, is a `503` saying so. A
configurator that answers with an error is a different failure and keeps its own status, and a reply that does not
decode is a third. The log is not rate limited: one line per microservice per attempt, a second apart, is the signal
an operator needs while the configurator is down.

### A refresh validates its revision whole and retries failed callbacks

A value is validated before it is committed, and a value that fails is rejected, not replaced by the default. At
startup, `Startup` fails with an error that names every rejected config. What is validated is the value selected for
each config, the one given or the default when none is, so a required config whose default its validator rejects starts
once a valid value is given. On refresh, a revision with any invalid value commits nothing: the microservice keeps its
current values, which passed validation when they were committed, and the refresh reports every rejection. Committing
the valid values beside the kept ones would run a mix that nobody approved together. Validation is pure, so it decides
the same on every replica, and nothing was applied that would need undoing. Replacing an invalid value with the default,
as the connector once did, ran the microservice on a value nobody chose, which the configurator never heard of, and
turned a check meant to fail closed into a quiet change of posture. The cost is that one bad value holds back the
microservice's other changes until it is fixed, and that a deployment holding an invalid value refuses to start.

A config's callback is registered with the config (`cfg.OnChanged`), so the connector knows which one failed. A refresh
calls the callbacks of the configs that changed and of those whose callback failed before (`configDirty`), one at a time
in the order of their names, each inside `CatchPanic` and with a sample of its own in
`microbus_callback_duration_seconds`, named `OnChanged<Name>`. A failure stops no other callback. A config whose
callback failed stays dirty, and its callback is called again at every refresh, with the committed value, until it
succeeds, also when the refresh's revision is rejected. The refresh reports each rejection, each failed callback and
each skipped one in a single error with status `500` that names the hostname and instance ID in its message, since the
dirty set is per replica and the message is what reaches the logs, and a callback's own `404` must not pass for an ack
timeout. `microbus_config_rejections` counts the rejections by config, and `microbus_config_pending_callbacks` is the
dirty set's size. `Startup` clears the dirty set, since `OnStartup` applies every value.

One refresh runs at a time, behind `refreshLock`, a channel of capacity one held from the fetch through the callbacks,
so the commits and callbacks of two refreshes do not interleave and a callback never runs twice at once. A refresh
waiting for it gives up when its request's context ends, with an error saying that a refresh is still running, which
tells the configurator which replica is stuck. The startup refresh takes the lock too, and the lock belongs to the
connector, not to a lifetime, so a restart in place waits for a callback of the previous lifetime that is still running,
and fails its startup if the callback outlasts the startup budget. The revision is committed under one hold of
`configLock`, so a getter never sees part of it. Running the callbacks on a goroutine of their own, so that a stuck
callback could not hold back later commits, was considered and dropped: the configurator does not wait on a
microservice's refresh, and a stuck callback holds back only the refreshes of its own microservice, each of which
reports it.

A refresh is live while the runtime context it began under is not done. Once it is not, the refresh commits nothing, and
the callbacks it has not called yet are skipped and reported. A refresh is a request on an automatic control
subscription, so shutdown drains it with the other requests and cancels it before `OnShutdown`, and a config callback
does not overlap `OnShutdown`, within the bound of that drain. The runtime context decides rather than the phase,
because a restart in place reuses the connector: a refresh of the previous lifetime that is still waiting or running
would see the next lifetime's phase, while its own runtime context is cancelled, so it cannot commit, call a callback or
touch the dirty set of the next lifetime.

`SetConfig` is allowed only in TESTING, before startup as after. Outside TESTING, the startup refresh would replace a
value set before startup with that of the files, the configurator or the default, so the call is refused, and its error
fails the startup. Before startup the deployment may not be set yet, so `SetConfig` resolves it from the environment as
`Startup` does. Once started, it calls the config's own callback when the value changes. It holds `refreshLock` as a
refresh does, and records a failed callback in the dirty set, so that the next refresh calls it again.

### Metric observers run per metric

An observable metric registers its observer with its description (`mtr.OnObserve`), and the connector runs the observers
of all its metrics in parallel just before the metrics are collected (`observeMetricsJustInTime`), each inside
`CatchPanic`. A failure stops no other observer, and is logged with the name of its metric. Each observer's duration is
a sample of `microbus_callback_duration_seconds` named after its metric, with the type `metric`. An observer that failed
is simply called again at the next collection: unlike a config callback, it applies nothing, so there is no state to
keep between collections.

### Metric definitions outlive a lifetime, their instruments do not

Metrics are defined once, at construction, because a microservice defines its own in `NewIntermediate`, which a
restart in place does not run again. Instruments are bound to a lifetime's meter provider, so `termMeter` clears them,
and a record caches one only if the provider has not changed since it read the meter.

### Config files are read as the configurator reads them

Outside TESTING, `refreshConfig` starts from the values that config files in the working directory and its ancestors set
for the microservice (`readConfigFile`), and the values the configurator serves override them. The files are read with
`cfg.ConfigStore`, the code the configurator builds its repository with, so a file means the same to both: a list or a
mapping value is JSON text, a null lets a broader domain or the default apply, and domain keys are lowercased. A
file that cannot be read or does not parse fails the startup, or the refresh, naming the file, rather than leaving the
microservice on the values of the other files. A microservice that defines no configs reads no config file, so a bad
file fails only the microservices that would read values from it.

### Configurator is disabled in TESTING

`refreshConfig` skips the call to `configurator.core` when `deployment == TESTING` and uses YAML defaults plus values set via `SetConfig`. Tests that want to override config call `SetConfig` / `ResetConfig` directly; outside of TESTING those calls error out.

### Actor keys come from the key store

`verifyToken` resolves an actor token's `kid` to a public key through `actorKeys`, an `internal/keystore` store,
which caches each issuer's keys until their max age and fetches them one at a time, at most once a second; the
store's `CLAUDE.md` explains its rules. Only an EdDSA token with a `kid` from a pinned issuer reaches the store: the
parser rejects other algorithms before the key callback runs, and the callback rejects a missing `kid` and an unpinned
issuer before the lookup. Since a present actor token is verified even under empty `requiredClaims` (see "Actor tokens
are verified whenever present"), any mesh peer can present a token with a made-up kid, and the store's one-a-second
limit is what keeps that from turning into a bus call per request.

The connector's fetcher is a raw `GET :888/jwks`, since the connector cannot import the token services' api packages.
It reports a `bearer.token.core` response as complete, so a key the operator withdrew is dropped at the next fetch,
and an `access.token.core` response as incomplete, since its multicast can miss a replica. Its timeout is four
network round trips, and at least a second: an access-token fetch is four hops plus the ack window of the issuer's
own multicast, and the floor keeps the 10ms short-circuit round trip from failing healthy fetches under load. A lookup
failure of any kind is a 401, with the fetch's error wrapped when there is one.

The 401 is the caller's answer, and the request's log and trace follow its status: a warning, no forced trace. A failed
fetch is the operator's concern, so `fetchActorKeys` logs it as an error and forces the trace of the request that
started it. Reporting it there rather than per request also bounds it: the store starts at most one fetch a second per
issuer, while every request that waits on a failed fetch fails with it.
