## Design Rationale

### Lifecycle phases are an atomic state machine

The connector lives in one of five phases - `notStarted`, `startingUp`, `startedUp`, `shuttingDown`, `shutDown` -
held in an `atomic.Int32`. Almost every setter (`SetHostname`, `SetPlane`, `SetDeployment`, `SetOnStartup`,
`DefineConfig`, ...) refuses to run unless the phase is `notStarted`. This is what makes the connector effectively
immutable once started - there is no locking around the configuration fields because the phase guard makes mutation
impossible after `Startup`.

A connector starts up once. `Startup` runs only from `notStarted`. A startup that succeeds ends in `startedUp`, from
which `Shutdown` takes the connector to `shutDown`, and one that fails ends in `shutDown` itself, so a connector that
started, or failed to, cannot start again: a process that fails to start exits, and its platform starts a new one.
Restarting a connector in place would run `OnStartup` on a microservice whose goroutines and callbacks from the previous
lifetime may still be running, and each piece of state that outlives a lifetime would need a fence against them. No
state is fenced that way, in the connector or in the core microservices, so relaxing the phase check would not bring a
restart in place back. The application does not retry a failed startup either ("A failed startup is not retried" in the
application's notes).

`Shutdown` runs only from `startedUp`. While the connector is starting up, it returns an error rather than interrupt
the startup: the caller waits for `Startup` to return, or cancels its context, which fails it. The startup's own
cleanup after a failure moves the phase to `shuttingDown` itself and runs the same steps (`shutdown`).

The lifetime and runtime contexts are created with the connector rather than by `Startup`, so that they need no
guard either: `Lifetime()` is read on goroutines that the phase guard does not order against `Startup`, such as
response handling. A startup that fails before it sets anything up cancels them.

`captureInitErr` exists to defer pre-start errors. Callers can chain `Init(...)` and similar setup without checking
each error; the *first* init error is stashed and re-raised by `Startup`, which fails. Only calls made while the
connector is `notStarted` are captured, not errors raised during `Startup`.

`Startup` uses `defer phase.CompareAndSwap(startingUp, shutDown)` for a startup that errors out before it has set
anything up, such as on an init error. Past that point, its error path cleans up the partially-initialized state
(transport, OTel providers) by running the shutdown steps, which end in `shutDown`, on a budget of its own, as
described in "A failed startup cleans up on a budget of its own" below.

### Nothing is held back to send after an outage of NATS

The transport holds nothing back to send after an outage (`internal/transport/CLAUDE.md`), so requests, acks and replies
fail when nats.go rejects the publish during a reconnect. A request whose ack cannot be sent is not handled, so the
caller, who takes it for undelivered, is right. A multicast yields an error, rather than nothing, which would look as if
no one subscribed: the SMTP ingress would accept an email that no sink got.

### PROD refuses an unencrypted transport

In PROD, the connector has the transport use NATS only with TLS, so `Startup` fails before it presents its credentials
to a server without it. In LAB it only logs a warning if TLS is not enforced, since a LAB often runs a plain NATS, as
the framework's own tests do, and the HTTP ingress does not require TLS either. The short-circuit transport is secure,
since it does not leave the process. The rule is the same for every microservice, and does not depend on whether it
defines a secret config: the configurator defines none, but sends every secret to its peers as it starts, and secrets
aside, the access tokens of the actors cross the bus with the requests.

### Subscription activation order during Startup

Subscriptions activate in waves:

0. **Response subscription**, right after the transport connects, since the rest of `Startup` makes requests of its
   own, such as fetching config values from `configurator.core`, whose replies need somewhere to land.
1. **Distributed caches** that `OnStartup` creates activate their own manual subscriptions as they are created, so
   that they join their peers before the microservice goes live.
2. **Control subscriptions** (`:888/ping`, `/config-refresh`, `/metrics`, `/trace`, `/on-new-subs`, `/openapi.json`)
   are registered before `OnStartup` and activate when the microservice goes live, so that the control plane is not
   exposed before the microservice has finished its own init.
3. **Business subscriptions**, except manual ones, activate with the control subscriptions. Manual ones come on the
   bus when user code calls `ActivateSubscription`, typically in `OnStartup` once a backing resource is ready.

Waves 2 and 3 are one step, `ActivateAutomaticSubscriptions`, which `Startup` runs after `OnStartup`, and which
`OnStartup` may call itself to go live earlier, before code that needs the microservice to be reachable, such as the
configurator asking every microservice to fetch its values. A method rather than a callback after `OnStartup` keeps a
microservice's startup in one function that reads in order. Once the microservice is live (`subsActivated`), the call
does nothing, and `Subscribe` activates a new automatic subscription at once. The control subscriptions are registered
before `OnStartup`, rather than when going live, so that two calls cannot both register them.

`ActivateSubscription` takes several names so that a group of subscriptions waits once for NATS to confirm them all,
as the startup batch does. The wait is best effort (see "Multicast known-responders cache").

Tickers start as the connector is marked started, under the tickers' lock, which `Shutdown` takes to stop them. A
`Shutdown` therefore either finds the connector still starting up, and returns its error, or finds every ticker running:
marked started before the tickers started, a connector could be shut down while they were starting, and leave behind a
ticker that fires after its teardown.

### Manual subscriptions

`sub.Manual()` opts a subscription out of the connector's automatic activation and deactivation. It serves a
subscription whose backing resource is not ready by the end of `OnStartup` or may be rebuilt mid-life (a Python venv,
a model load, a database pool), and the subscriptions of a distributed cache. User code activates them with
`ActivateSubscription` once the resource is ready, typically selecting them by a tag from `Subscriptions()`, and takes
them off in `OnShutdown` with `DeactivateSubscription`, which drains them, so that the resource can be released once
it returns.

The drain counts each subscription's own requests in flight (`InFlight`). A transport can dispatch a delivery before the
unsubscribe and run it after the drain has read a zero count: the short-circuit transport calls the handlers it looked
up beforehand, and NATS can hold a message it already took off the subscription. The subscription's `Activation` number
closes that window. Each activation stores a new number in the subscription, which its transport callbacks carry to
`onRequest`, and `DeactivateSubscription` stores zero. `onRequest` counts the request first and then drops it if the
numbers differ, so that either the drain sees the count or the request sees the activation over. A number rather than a
flag also drops a delivery dispatched before a deactivation that arrives after a reactivation, whose caller has given up
on an ack timeout and may have retried elsewhere. A dropped request is answered by no one, so its caller gets a
`404` `undelivered`, even if another replica could have taken it.

Only `DeactivateSubscription` and `deactivateLeftoverSubs` end the activation, since only there can a request find its
resource gone. Shutdown and `Unsubscribe` take a subscription off without it, and what the transport had already
dispatched is handled. Shutdown counts such a request in the runtime drain, and answers one that arrives after the
drain with a `503`. Dropping those too failed requests whenever a busy microservice shut down beside another replica
in its process: about 1 in 2,000 in a test with 64 concurrent callers.

`ActivateSubscription` refuses once shutdown begins, so that a resource's late callback, such as a venv reporting it is
ready after `OnShutdown` has closed it, cannot put the subscription back on the bus. One that arrives while
`DeactivateSubscription` drains does put it back, and `DeactivateSubscription` then returns an error at once, so that
its caller does not release what the new requests use. `DeactivateSubscription` stays valid through `OnShutdown`. The
framework guarantees these documented sequences and makes the rest fail safe, rather than ordering every interleaving of
user goroutines against the lifecycle.

A manual subscription still active when `OnShutdown` returns is a bug in the microservice. `deactivateLeftoverSubs`
takes it off and logs it, without draining it: the application shuts its groups down one after another on a shared
budget, so time spent on one microservice's forgotten subscription is lost to every later group. A distributed cache
left open is caught the same way.

Manual subscriptions behave the same in every deployment, `TESTING` included, so that a test runs the lifecycle that
is deployed and can catch a bug in the code that activates them. The generated `Mock` activates its manual
subscriptions as it starts, since it has no resource to wait for.

### Distributed caches are the microservice's

A distributed cache ([dlru](../dlru)) is sharded among the replicas of a microservice: each key is owned by one
replica, chosen by rendezvous hashing over the replicas that are members, and a replica reaches the others' shards
over the bus. Its design and its guarantees are described in its own package.

The connector creates no cache of its own. A microservice that wants one creates it in `OnStartup` with
`NewDistribCache`, keeps it in a field, and closes it in `OnShutdown`, so that a microservice that does not use a
cache pays nothing for it, neither its subscriptions nor a join of its peers. A microservice may create several, each
with subscriptions of its own, rather than routing several caches through shared subscriptions by name.

`dlru` derives a cache's route and subscription names from its name. The subscription names capitalize the name's
first letter, so `NewDistribCache` uses a name once regardless of case, which only the connector, knowing
the microservice's other caches, can check.

`maxMemory` and `maxAge` have no default: a size is a choice about the data, which a default would hide. Zero or less
disables the cache, so that a size taken from a config can turn it off without a branch in the code.

The cache's subscriptions are manual (see "Manual subscriptions"): it activates them as it is created, so that it
joins its peers during `OnStartup`, and they stay on the bus through `OnShutdown`, where the microservice closes it.

### No request matches two subscriptions of a connector

`Subscribe` refuses a route that overlaps with that of another subscription of the connector (`checkSubOverlap`), and
`SetHostname` a hostname that makes two of them overlap. In one queue, the transport gives such a request to either
subscription at random rather than to the more specific one, so `/orders/search` would often run the handler of
`/orders/{id}`. In different queues or none, both handlers run and the connector replies twice, while a caller takes the
replies of a connector ID for those of one handler: a multicast completes when every responder that acked is done, and
drops the reply of the second handler. The fragments of a request are also addressed to a connector, and not to one of
its subscriptions, so both would take them.

The rule admits no exception for a port or a queue. A `:0/{path...}` route overlaps with the built-in `:888` endpoints
and is refused for it. Overlaps among connectors are unaffected, such as of two versions of a microservice during a
deployment.

The check compares the new subscription with each of the others, which is quadratic over a startup. Registering 100
subscriptions takes about 2ms in all, on an Apple M1 Pro.

### One lock guards the subscriptions' transport handles

A subscription's transport handles are a plain slice, which the concurrency-safe map of subscriptions does not
protect, so `subsLock` guards every change and read of it. Without it, two activations could both find the slice
empty and register the route twice. What waits on the network stays outside the lock: the NATS confirmation, the
announcement, and the OpenAPI handler's token checks.

### Shutdown's ordering and drain budget

Two contexts divide a microservice's work. The **runtime context** carries the requests on automatic subscriptions,
the ticker invocations and the goroutines launched with `Go`: the input the bus brings and the work it starts. The
**lifetime context** carries the requests on manual subscriptions and what the connector launches on their behalf
(`goLifetime`), and roots the long-lived goroutines that a microservice launches from `OnStartup` and stops in
`OnShutdown`.

`Shutdown` stops the input and drains the work before it calls `OnShutdown`, so that `OnShutdown` can release what the
handlers use, such as a database, without racing them. The connector cannot tell a request that is done with a resource
from one that is not, so the requests must end first. The guarantee is bounded by the drain's budget: a handler that
ignores its cancelled context can still be running during `OnShutdown`. One that waits on another microservice returns,
since `Publish` observes the cancellation. A microservice whose input is not the bus, such as the HTTP ingress, drains
that input in `OnShutdown`, with manual subscriptions that stay live for it.

1. **Stop the input.** Stop the tickers and take the automatic subscriptions off. Manual subscriptions stay on.
2. **Drain the runtime context** (`runtimeOps`). A request is counted when it arrives, so that one whose subscription
   is removed with `Unsubscribe` is still waited for. Then cancel the runtime context, which is the only kill Go
   allows, and drain briefly again for what observes it; what remains is logged. A handler that returns because of
   the cancellation answers `503` marked `severed`, since the replica went away. A request acked before its subscription
   came off that reaches its handler only after the cancellation is answered `503` marked `undelivered` without running
   it, so that no handler starts during `OnShutdown`. From the cancellation on, `Go` refuses to launch.
3. **`OnShutdown`**, with the lifetime context valid, the transport connected and the manual subscriptions on. User
   code stops its own workers, takes its manual subscriptions off and closes its distributed caches.
   `DeactivateSubscription` drains the manual ones as step 2 drains the automatic ones: it waits, cancels the requests
   that remain (the subscription's `Stop`), and waits briefly again. Waiting on `OnShutdown`'s context alone would let
   one slow request spend the whole budget, and leave none to close the resource it uses.
4. **Take off the manual subscriptions left active** (`deactivateLeftoverSubs`), without a drain.
5. **Cancel the lifetime context.**
6. **Hard drain** of `lifetimeOps`, a short tail for what observes the cancellation to exit. Goroutines launched with
   a bare `go` are invisible to the counters.
7. **Teardown**: unsubscribe the response subscription and record the last log, then disconnect the transport and
   flush the three signals of OTel at the same time, since none waits for another, within `teardownBudget` (2s) of
   what remains of the budget. Each runs on a goroutine of its own, which catches its panic and returns it with the
   shutdown's error: the final collection of metrics calls the callbacks that code registered with the meter provider,
   and the application cannot recover a panic on a goroutine that it did not call
   (`TestConnector_ShutdownCatchesPanicOfMetricCallback`).

The drains of steps 2 and 3 wait for a half of what remains of the budget, measured when each begins, then cancel what
still runs and wait for a quarter more. The quarter left is for `OnShutdown` and the teardown. A share is a ceiling,
not a cost: a drain ends as soon as nothing is in flight, so a microservice with nothing in flight leaves nearly all of
its budget to the application's later groups, and one whose handlers honor their cancellation spends little of the
second share. The shares are not capped, so that a group with long requests in flight can use the time, and the first
such group gets the most of it. Do not shrink the second share below a few ack timeouts: a call that is cancelled
waits to learn who acked it, so a handler whose call is cancelled within its ack window returns only at the end of
it. The hard drain of step 6 takes a quarter of what remains past `teardownBudget`, between 100ms and 2s. There is no
soft drain after `OnShutdown`: what still runs on the lifetime context then is a bug in the microservice, and the budget
is shared with the application's later groups. `application.Run` sets the budget from `MICROBUS_SHUTDOWN_TIME_BUDGET`,
28s by default, below Kubernetes' 30s grace period.

### One budget for the whole shutdown

`OnShutdown`, the drains and the teardown all run on the context passed to `Shutdown`, and so do the waits in between,
such as the NATS confirmation that the automatic subscriptions are gone. A callback that spends the budget leaves the
rest nothing: the steps that take no time still run, so the transport is still closed, but the last telemetry is not
flushed. A teardown with a fixed 2 seconds of its own, which would always flush, let each group reached after the
deadline overrun it by 2 more seconds, so that an application of six groups could pass Kubernetes' SIGKILL. On one
context, an application whose callbacks honor their context finishes within the budget.

Stopping the OTel workers must work with no time left. Given a context that is already done, the SDK's trace and log
providers return before they shut down their batch processors, whose goroutines then never stop. The connector keeps
both processors and shuts them down itself after the provider: on an expired context, that stops the worker without
waiting for it. The metric provider's periodic reader stops whatever the context.

The budget bounds how long `Shutdown` waits, not what the SDK's goroutines do afterwards. The span processor drains its
queue on a context of its own when it stops, so its exporter is wrapped in a `discardingSpanExporter`, which drops
spans once the provider's shutdown returns. An export already in flight is left to finish under the exporter's own
timeout (`OTEL_EXPORTER_OTLP_TIMEOUT`), since the SDK owns those goroutines. The log processor's final export runs on
the shutdown's context, so an expired one sends nothing.

### A failed startup cleans up on a budget of its own

When `Startup` fails, its error path calls `Shutdown` to undo what it set up. The startup context may have nothing
left, which would lose the OTel flush of the telemetry that explains the failure, and an unbounded context would never
tell an `OnShutdown` that waits on it to stop. So the cleanup runs on `context.WithoutCancel(ctx)`, keeping the startup
span as its parent, with a fixed 8 seconds (`failedStartupCleanupBudget`). The budget is fixed because the shutdown
budget belongs to the application, and because a failed startup runs two shutdowns in a row: this cleanup, then the
application's rollback of the microservices that did start. With 28 seconds for each, a SIGTERM during startup could
overrun Kubernetes' 30-second grace period; with 8 for each, they add up to 16. The startup attempts in flight return
first, which callbacks that honor their context do promptly.

A startup still running when its context is done fails, even if `OnStartup` returned `nil`: a callback that returns
once its context is done has most likely given up rather than finished. The connector checks right after `OnStartup`
and again just before it marks itself started, and the application checks once more after each group.

Activation itself does not run on the startup context. It is bounded already, by the one-second NATS confirmation and
the announcement's timeout of four network round trips, and at least a second, and the announcement runs on the
lifetime context so that it is always sent. On the startup context, a startup with less than a round trip left would
have its announcement refused by `Publish`, and could go live with peers whose known-responder sets miss it.

### Lifecycle callbacks are waited for, never abandoned

The connector waits for `OnStartup` and `OnShutdown` to return, however long they take. Abandoning a callback at its
deadline would leave the microservice half started or half stopped while the callback keeps touching live state, and
whoever owns the process (an orchestrator, or a developer at a terminal) is better placed to kill it. What the connector
does instead is log an error naming the callback when it is still running a second after its context is done
(`logOverdue`), so the operator can see what is stuck before the process is killed. The second of grace keeps the log
to callbacks that ignore their context: one that honors it returns well within it, including the callbacks of a group
reached after the shutdown budget is spent, which begin with a context that is already done, and the callbacks of a
startup that a signal cancelled.

A startup may have no deadline at all, so while `OnStartup` runs, the connector also logs every 20 seconds that it is
still starting up (`logStillStarting`), with the time elapsed. It is logged as info: a long migration or a model that
takes minutes to load is not a fault.

### Plane is a NATS-level isolation prefix

The plane prefixes every NATS subject this connector subscribes to or publishes on, allowing multiple Microbus apps to
coexist on the same NATS infrastructure without crosstalk. Three uses:

- **Test parallelism.** When no plane is set and the binary is running under `go test`, the plane is a hash of the name
  of the test and of a random ID of the process (`planeOfTest`). The connectors of one test therefore share a plane, and
  tests that run at the same time against one NATS server do not hear each other, also when they are two runs of the same
  test, such as from two worktrees.
- **Multi-tenant prod.** Multiple production apps can share NATS infrastructure by each setting their own plane.
- **Default development.** In `LOCAL`, the default plane is named after the project: the directory that contains
  `go.mod`, found by walking up from the working directory, lowercased, or a hash of that name when it has
  characters a plane cannot hold. Two projects run on one machine share the local NATS server, and on a shared plane
  their microservices would answer each other's requests, and their configurators would overwrite each other's
  configuration. Every microservice of one project finds the same `go.mod`, so the processes of one project still
  share a plane. The plane is computed once per process, so a working directory that changes between connectors
  cannot split a bundle. A binary run outside any project, and every other deployment, defaults to `microbus`.

`MICROBUS_PLANE` env var or `SetPlane` overrides the default. The plane is otherwise opaque - it has no parsing rules
beyond `[0-9a-zA-Z]*`.

### Time budget is a duration, depth is a counter

Time budget propagates as a duration header (decremented per hop by the margin, `timeBudgetMargin`), not a deadline
timestamp - clocks across replicas are not assumed to be synchronized. A request whose remaining budget is no more than
the margin errors out as `504 Gateway Timeout` rather than being dispatched.

The context of a handler ends a margin before its caller's budget, so that its `504` reaches the caller before the
caller times out on its own, and the caller gets the handler's error, which says where the time went. In that margin the
request travels, the handler returns once its context is done, and its reply travels back. `networkRoundtrip` covers the
travel, and over NATS it is padded already. `replySlack`, 20 ms, covers the handler's return and its reply, which take
time of their own, more than the 10 ms of an in-process round trip leaves under load. The margin is taken once per hop,
so a deep call chain gives up that much of its budget at each.

That 504 is delivered to the caller as an `OpCodeError` response, not signalled by a bare early `return` from
`handleRequest`. `onRequest` acks before it spawns the handler goroutine, so once acked the caller is past the
ack-timeout fast-fail and is waiting for a real response; a subscriber that rejected the request but sent nothing back
would strand the caller until its own `pub.Timeout`. This bites hardest when the budget is shortened below a round-trip
by the subscription's own `sub.TimeBudget` rather than by caller drawdown: the caller's `pub.Timeout` is generous, the
caller-side check of the margin in `Publish` therefore does not fire, and only the
subscriber knows the declared budget is too small - so the subscriber must be the one to report it. The budget rejection
feeds `handlerErr` and falls through the shared error-response path (skipping the handler) instead of returning early.

A method that the bus does not carry (`httpx.IsStandardMethod`) can reach a subscription to `ANY`, whose subject
matches any method. `onRequest` refuses it with a `501` sent in place of the ack (`rejectRequest`), and the caller takes
the error as it would a response that arrived before its ack. `501` is what RFC 9110 gives a method that the server
supports for no resource, as the HTTP ingress answers too; a `405` would need an `Allow` header. A request dropped
without an answer would leave the caller to wait out the ack timeout and get a `404`. Refusing before the ack, rather
than through the handler path as the 504 above does, admits no fragment transfer, so a fragmented request is not sent in
full only to be refused once per fragment. It also runs no handler, starts no span and records no request metrics, so a
sender cannot create a series per method.

On the caller's side, `Publish` checks the remaining budget against the margin before it applies the options, which
read the body. `makeRequest` measures the deadline when it takes the budget, and checks right before it sends the first
fragment that the caller is not cancelled and that more than the margin remains, which the first fragment then
carries. It does so for every send, the locality-aware retry included, whose first attempt has spent part of the budget.
Fragmenting the body and registering the inbox take time, and a budget that runs out meanwhile would otherwise go out
stale, or, when it runs out as it is taken, as no budget at all, which the receiver replaces with the default. Both
checks give way to a cancellation, so that a unicast cancelled close to its deadline is not reported as a `504`.
`makeRequest` falls back to the default time budget only for a context with no deadline. Treating an expired deadline
the same way would give a retry sent after the caller's deadline a fresh default budget.

Call depth is propagated similarly, incremented by `Publish` on each outbound hop. The default cap of 64 is a cycle
detector - at depth 64 `Publish` returns `508 Loop Detected` synchronously without touching the bus.

### Ack-or-fail-fast and the LOCAL escape hatch

`makeRequest` waits up to `ackTimeout` (defaulting to the transport's measured latency) for any responder to ack. If no
ack arrives:

- For unicast: synthesize a `404 Not Found` "ack timeout" error, with the fault code `undelivered`.
- For multicast: assume zero responders matched, drop the known-responders cache entry, return cleanly with no
  responses.

The messages of a request wait in its `inbox`, an unbounded queue rather than a channel. A bounded channel needs a
place for the messages that do not fit, and whatever waits outside it is missing from its length, on which a multicast
decides that it is complete. The inbox adds no bound of its own because the goroutine that empties it never blocks on
the caller: it pushes the responses to a `pub.ResponseQueue`, which is unbounded too.

The collector keeps one timer, set to the next of its deadlines: the end of the ack window, the end of the time budget,
and the end of the silence of each responder that sends heartbeats (see "Heartbeats tell a caller that its responder
went away") or whose answers are missing (see "A handler can send several answers"). When it fires, it handles the
deadlines that have passed, however late it is read. Of the ack window and the time budget, the one that ended first
decides. An ack window that ended is closed before the responders that went silent are failed, whichever ended first.
The silence of a responder that sends heartbeats lasts at least 4 seconds from its ack, at the shortest interval that a
responder sends, and that of one whose answers are missing 8 ack timeouts, so it ends after the ack window, unless the
ack timeout is that long. The responders found silent fail together, in no particular order. Do not go back to a timer
for each: `select` picks at random among channels that are ready, so whenever both had fired, which came first would be
decided by chance, and every rule that depends on it would need a patch of its own. One timer allocates less too.

When the timer fires, the messages already in the inbox are handled before the deadlines are acted on. They arrived
before the timer was read, so they count as in time. Only as many as were in the inbox when the timer was read are
taken, so that later arrivals cannot stretch the ack window, nor a steady stream of them hold off the check of the time
budget. Without this, a waiting goroutine descheduled past the timeout finds both the inbox and
the timer ready, and `select` picks either at random. Over the short-circuit transport the receiver acks inside the
sender's publish call, so the ack is always in the inbox before the timer starts, and losing the draw to the timer
fails an acked unicast with a 404 and ends an acked multicast with no responses. Losing it to the time budget answers
work that was done with a `504`. The 10ms short-circuit ack timeout makes it likely under `-race` with the suite's
parallel tests.

In LOCAL deployment only, if the ack window ends after `8 * ackTimeout` of wall time the window is reopened and a debug
log is emitted. This is a safety net for long pauses that aren't reflective of a missing responder - most obviously a
developer paused in a debugger. The threshold is not exposed; LOCAL is the gating signal. The window is not reopened
once the time budget has run out too: the budget ends the request at once, and a window reopened would only leave it not
knowing who acked, so that a cancelled request would end as timed out.

### A `Nop` is a reply that its caller does not see

A request can reach a responder that has nothing to answer, such as a replica of a proxy without a queue that does not
hold what the request names. Its handler calls `AnswerNothing`, and the connector replies with the op code `Nop`. An
error that the handler returns is sent as an `Err` in its place. A handler that sets the op code of its response to
`Nop` itself has the same effect.

A `Nop` counts as the reply of its responder in all but the result. A multicast does not yield it, learns its sender
among the known responders, and completes early once every one of them replied, those with a `Nop` included. Do not have
such a responder stay silent instead: its ack is out by then, so its caller would wait out the time budget for it. Nor
send an empty response, which a unicast would return in place of the answer of another replica.

A unicast takes the first response or error, and waits past a `Nop` for the others that acked. If they all sent a `Nop`,
another responder may still ack, so the unicast is back to not knowing who took the request: it waits for the ack window
to end, a cancellation waits with it, and it then fails as a request that no one acked does, with a `404` marked
`undelivered`, whose message says `no answer`. A handler did run, but it did nothing with the request, so sending it
again is as safe as after an ack timeout. The error comes with a `Nop` as its `http.Response`, whose frame names a
responder that sent one, where an ack timeout has none.

A unicast takes the replicas of a microservice to be identical, so the `Nop` of one stands for them all. It is not sent
again to a wider locality, nor from the short-circuit transport to NATS, in search of a replica with an answer
(`TestConnector_NopLocalityNoRetry`). The replicas of a stateful microservice are not identical, such as those of the
HTTP ingress, each of which holds connections of its own: its caller finds the replica first, and addresses it by its
instance ID.

### A handler can send several answers

A proxy that passes a request on to many, such as to connections that it holds, has an answer from each. So the
`http.ResponseWriter` of a handler is also an `httpx.Answerer`: `Answer` sends what the handler wrote so far as one
answer, at once, and clears the writer for the next (`httpx.MultiResponseRecorder`, whose callback is in
`handleRequest`). The answers are not collected and sent once the handler returns, which would hold all of them until
the slowest is in.

Each answer is a reply with `Microbus-Answer: i/?`, its index in the order that the handler sent them, and a count that
is not known yet. When the handler returns, the connector sends the last reply, `N+1/N+1`: the handler's error, or else
what it wrote and did not send, so that an `Answer` left out at the end loses nothing, or else a `Nop`. Only then does
the caller know the count, and is done with the responder once it has every reply of it. A reply without the header is
the only one, `1/1`, so the collector handles both alike, and `AnswerNothing` alone makes a plain `Nop`. The header is
always set on the last reply, or removed, since a handler can copy an answer of another microservice to its response,
whose header would have its caller wait for more (`TestConnector_AnswerCopiedToReply`).

Each answer is a reply of its own in all else. It is in fragments if it is large, whose transfer is told apart by the
index of the answer, and its headers have the limit of any reply. There is no limit on the number of answers, nor on
what a caller holds of them, as there is none on the fragments of a reply.

An error is an answer too, with `AnswerError`, and one that a handler returns differs from it only in that it is the
last, and in the metrics. These count requests, so one that a handler answers with an error among others is not a failed
one, such as an event to many clients of which one does not reply. `errorReply` prepares both, so that they have the
same status, log and trace, and that neither has the fault code `undelivered`: left on, it would have the caller send
the whole request again, though the handler took it (`TestConnector_AnswerPassesOnUndelivered`). The error of an answer
keeps the headers that the handler set, by which a proxy tells the caller which of the many it is from. One that is
returned has none, since it is about the request.

Each answer that fails gives the caller an error of its own, since a handler can ignore the error that `Answer` returns.
One that cannot be sent, because its headers are too large, is an `Err` in its place, as an only reply that cannot be
sent is. One whose fragments stop arriving is a `503` marked `severed` in its place, as that of any reply, and the
others go on.

An answer that NATS refuses, or that is lost on its way, leaves a gap, which the count of the last reply shows. The
caller awaits those missing for 8 ack timeouts, as it awaits the fragments of a reply, and then yields a `503` marked
`severed` for each, whose response has the index of the answer. Do not fail them as soon as the last reply arrives: NATS
keeps the order of the messages of one connection, but a responder that reconnects to another server of a cluster can
have its last reply overtake an answer. When the last reply is lost, or never comes, the count is not known, so there is
one error for the responder, when the heartbeats stop or the time budget runs out.

An answer is recorded before it is yielded, since from then on its consumer may change it.

An answer that comes before the ack of its responder tells who took the request, and is recorded as an ack is
(`recordAck`), so that a cancelled unicast waits for no other. It stands for the ack in that alone (`ackOf`). Do not
take its other headers, which are about one of the many that a proxy answers for: an error for an answer that is missing
would then name a client that did answer. The ack still counts when it arrives, since it alone tells that the responder
sends heartbeats (`TestConnector_AnswerBeforeAck`).

### A caller that stops waiting gets an error for each outstanding responder

A caller stops waiting when its time budget runs out, or when its context is cancelled. Each responder that acked and
did not respond then yields a result of its own: the error, with its ack as the `http.Response`, whose frame names it.
One result for all of them would not say who they are, nor how many. Each result has an error value of its own: the
framework copies an error before it changes it, but code that gets one with `errors.Convert` and edits it would change
every result that shares it, and could race with another goroutine that reads one. The responders are not told, and
finish the request within their time budget, so the caller does not know whether the work was done. Do not tell them to
stop: every endpoint would then have to guard against an unexpected cancellation of its context. An error without a
responder means that no one is known to have taken the request, which is not proof over NATS, where an ack can be late
or lost.

A cancellation takes effect only once it is known who acked: when the ack window of a multicast ends, or its known
responders acked, and with the first ack of a unicast, unless a `Nop` follows it. Do not act on it sooner. A caller that
gives up within the ack window could not tell that no one is listening from acks that had yet to arrive. The wait is an
ack timeout at most, after which a request that no one acked ends as it does without a cancellation: a unicast with its
ack timeout, and a multicast with no responses. A time budget runs out only after the ack window, unless `pub.Timeout`
sets one that is shorter. If the window is still open then, a last error without a responder stands for those that did
not get to ack. The window of a multicast can close early, once its known responders acked, and then there is no such
error. A cancellation that waits for the acks stays a cancellation when the time budget runs out while they are read.
When both deadlines have passed by the time the timer is read, the one that came first decides how the request ends: a
cancellation if the ack window closed first, and a timeout if the budget ran out first. The collector reads the
cancellation from the context where it decides, rather than keep it in a flag, so that one that has not reached the
collector's loop yet counts too. The context does not tell when it was cancelled, so a cancellation that came after the
budget ran out, but before a collector that was late reading its timer decided, counts as having come first. Do not
record the time of the cancellation to tell the two apart: the loop records only what it has read, which a late
collector has not, and a cancellation at about the moment the budget runs out may end the request either way.

A request whose responders all replied is complete, and ends as such also when it is cancelled or its time budget runs
out. While it waits, it ends only with an empty inbox, since a message in it can be from one more responder. At the end
that does not matter: what is left in the inbox is handled as a late reply (`TestConnector_NopInBusyInbox`).

A request on a context that is already cancelled is not sent, a multicast included. `Publish` returns before it applies
the options, so the body is not read either.

The rest of a body in fragments goes to each responder all or nothing, decided when its ack is read: not at all if the
context of the caller is cancelled or its time budget ran out by then, and otherwise whole, whatever becomes of the
caller. A responder thus either gets the whole request or never runs the handler, and one that got the whole request
does the work, as one that got a request in a single message does. An ack that waits together with a cancellation, or
with the end of the time budget, can be read first, so the decision checks both. Do not check the context again
before each fragment: a unicast's context is cancelled also after its response, when the caller returns, and other
replicas that acked may still be receiving the body. A request can still be sent in full when the cancellation lands at
that very moment. Do not add checks to close that window, which they only narrow.

A multicast observes the cancellation of its context as a unicast does, whether or not its responses are iterated. The
context of a handler ends when the handler returns, so a multicast that is to outlast it, such as an event fired and
forgotten, is made in a goroutine launched with `Go`, as any other call. Do not exempt a multicast whose responses are
not iterated: the connector cannot tell a caller that gave up from a handler that returned, and it would be the one
operation on a handler's context that outlives it. Nor document that an event fired on the handler's context arrives
because its first message is sent before `Publish` returns: that is how `Publish` works today, not a promise, and an
event in fragments does not arrive. A context whose deadline passed is left to the deadline of the time budget, which is
set to it.

The error of a cancellation wraps `context.Canceled`, with the default status, so that `handleRequest` takes it for any
other cancellation that a handler returns, such as for the `503` of a microservice that shuts down. A multicast that is
cancelled learns its responders when the cancellation takes effect, as one that completes does, since every ack is in
by then, and evicts none. A handler that leaves the loop at the first answer and returns cancels its multicast, and
without this each such multicast would wait out the ack window.

### Heartbeats tell a caller that its responder went away

A caller asks for heartbeats with `Microbus-Heartbeat` when its time budget is longer than the silence it tolerates,
`heartbeatSilence` intervals: 4 of 5 seconds, so 20 seconds. Not in LOCAL, where a developer paused in a debugger would
be cut off. The responder names the interval it will use in its first ack, no shorter than `minHeartbeat`, and until it
has sent its reply it acks again at that interval with the status `102 Processing`, from a timer of its own
(`startHeartbeats`). The caller keeps, for each responder that named an interval, the time it last heard from it, and
adds the end of its silence to the deadlines of its one timer. Any later ack of that responder counts, the acks of the
fragments of a body included, which cover the transfer before the handler starts. A responder silent for that long fails
with a `503` marked `severed`, as a time budget that runs out fails it, and the others of a multicast go on.
Silence that would end at or after the time budget is left to the budget.

A heartbeat says that the request is still in flight there, not only that the process is alive: the responder stops them
once it has sent its reply, so a reply lost on its way ends the wait as a responder that died does. Do not replace them
with a ping by the caller to each instance it waits on: it takes a new op code, a table that every request shares and a
lookup on every message received, and a lost reply is still waited for until the budget ends.

A responder sends heartbeats whenever its caller asks, also when its reply goes over the short-circuit transport, where
they are not needed: there they cost a call within the process every interval, of requests that take longer than the
silence. Do not exempt them: how the request came does not tell how the reply goes, since a multicast goes over NATS
whenever it is connected, also to the responders of the caller's own process, and neither does whether the caller is in
the process, since with the short-circuit transport disabled the reply goes over NATS, which can lose it.

`102` tells a heartbeat from a first ack, which is `100 Continue` or `202 Accepted`. A heartbeat must not count as a new
responder, send the rest of a body again, or be taken for an ack that came after the body was released. It can be the
last message in the inbox, so a multicast checks whether it is complete after a heartbeat too (`completed`). One that
arrives after the caller returned is dropped by `handleLateResponse`, with no log and no eviction of known responders.

The interval of 5 seconds and the silence of 20 trade detection for false alarms. A healthy responder paused for longer
than the silence, by CPU throttling or a starved node, fails its caller's request, which costs more than noticing a dead
one in 20 seconds rather than the 8 of an interval of 2 seconds. Since a request does not wait out its budget for a
responder that went away, the default time budget is the maximum, 15 minutes.

### Fault codes mark the errors that callers decide on

A status code cannot say why an error was raised: a `404` is a missing record or a request that no responder acked,
and a `503` work that was cut off, a request that no handler took, or a dependency a handler found unavailable. So the
connector marks the errors it raises that a caller decides on with a fault code (`errors.FaultCode`). There are two, for
the one thing a caller decides: whether the work can have run.

- `undelivered`: no handler took the request, so nothing ran, and it can be sent again at once. It is the `404` of a
  unicast that no responder acked, or whose responders all sent a `Nop` (`makeRequest`), and the `503` of a request
  that the responder's connector failed before its handler ran: one that reaches its handler after the shutdown's
  drain, one that a shutdown cancels while it waits for an actor's key, and one whose body cannot arrive in full,
  because its subscription went off the bus (`rejectPartialRequests`), its fragments stopped arriving, or a fragment
  found no transfer to join. The `404` is inferred from silence, so an ack that is late or lost over NATS can hide a
  responder that did take the request.
- `severed`: the work was cut off and may run again: a responder that went silent while it worked on a request (see
  "Heartbeats tell a caller that its responder went away"), a handler that a shutdown cancelled, and a reply whose
  fragments stopped arriving, or found no transfer to join, or whose answers did not all arrive. It is a `503`,
  and the HTTP ingress raises it as a `410` when a WebSocket client disconnects before its reply.

A time budget that runs out is a `504`, with no fault code: one too small to send a request (`Publish`, `makeRequest`)
or to serve it (`handleRequest`), one that runs out while awaiting the response, a transfer or a wait for keys that
outlives it, and a handler that returns because its budget ran out, with an error that wraps `context.DeadlineExceeded`
and has the default status, once the deadline of the request's context has passed. No caller decides on it by more than
its status. `504` is what a gateway answers when the server behind it did not answer in time, and what gRPC maps a
deadline that passed to. Do not give it a `408`: that tells an external client that it was slow to send its request,
and that it may send it again, which the HTTP ingress answers only when a client was.

A fault code exists only for an error that a caller acts on, where its status alone does not say what happened. Do not
mark every error the framework raises: the `508` of a call depth overflow is the framework's alone, and nothing decides
on it, so it has none. A new code comes with the decision that needs it.

`severed` survives wrapping and the bus, and means the same at any depth: work cut off anywhere below was cut off, and
a caller that sends it again waits past its deadline, by when every deadline below has passed.

`undelivered` concerns only the caller of the request that no handler took. One hop up it is false, since the handler
that made the request may have done other work before it. So `handleRequest` clears it from the error that a handler
returns, and replies with a `502` in place of its `404`, so a caller further up does not take a missing dependency for
a missing record, and the failure is logged and traced as any other 5xx is (`TestConnector_AckTimeoutPastFirstHop`). It
is not a `503`, which suggests that a retry will succeed: the hostname may be a mistake in the code that called it. An
error to which the handler gave another status keeps the status. The connector's own errors from before the handler
(`ownUndelivered`) keep the code, since they are about the request itself. The rule is in `handleRequest` because that
is the hop: where a handler's error becomes a reply, over either transport. The locality fallback, `refreshConfig`, the
distributed cache, the foreman's dispatch and the HTTP ingress's token exchange act on it.

A caller takes `undelivered` on the word of the responder's connector, so a process that writes its replies to NATS
itself could send it. It could send `severed` too, which also has its caller send the work again, so all it would gain
is that the work is sent again sooner.

Do not tell where an error was raised by counting the replies it crossed, nor by naming an emitter on each frame of its
stack: the count must be kept in the right places, and both are the responder's word, which it can forge. Nor keep
`undelivered` in a Go sentinel, or in a part of the error that is not serialized, so that it cannot cross the wire: a
caller would read one code with `errors.Is` and the other with `errors.FaultCode`, and the limit would rest on
serialization, which is not the hop, since an error is also stored, and passed between goroutines.

The codes are written out as strings where they are raised and where they are checked, with no constants. They are
values on the wire, which code that does not import the connector, such as Dwarf's, matches as strings too, and a raise
site has to write the code in brackets anyway. Each check is a single expression, such as `errors.FaultCode(err) ==
"undelivered"`, so it is not wrapped in a helper either.

The configurator's `503` in `refreshConfig` wraps the error of a request that no configurator took, and inherits its
fault code: the status says that the microservice cannot start, and the fault code why.

### The connector does not retry a request

A request that fails is not sent again, and `pub` has no option for it. A `503` or a `429` tells of a microservice that is
short of capacity, and a retry adds load when it can bear it the least. Retries at each level multiply: three attempts at each
of five levels are 243 calls to the last. After `severed` or a `504`, the work may have been done. Waiting for a microservice
that is not running takes from the time budget of the handler that gets the request in the end, and only the caller can tell
how much it can spare.

Work that must be done belongs in a workflow. The foreman keeps its state in a database, and tries again over hours rather than
within the deadline of one request. The locality fallback is not a retry in this sense: it sends the request to all replicas
once none in the nearby locality took it, so nothing ran.

### An error reply travels under a status that has a body

An error reply carries the error, its status code included, as JSON in its body, and the caller takes everything from
there. A response with a `1xx`, `204` or `304` status has no body, over HTTP and in `httpx.ResponseRecorder` alike, and
one above `999` does not parse, so `handleRequest` sends an error with such a status under a `500`. The metrics record
the error's own status.

### A handler's error is copied, and always answered

`handleRequest` sets the trace ID, and sometimes the status and fault code, of the error that a handler returns. It does
so on a copy, since a handler may return a shared error, such as a package-level variable, to many requests at once. A
property that JSON cannot hold, such as a NaN or a function, does not keep the error from encoding: `errors` writes a
`!BADVALUE_` member in its place. The request was acked, so a caller that gets no reply waits out its whole time budget.

### An error reply keeps its response

`makeRequest` decodes an error reply into the caller's error (`decodeResponseError`), and keeps the reply with it
(`pub.NewErrorResponse`, given the reply), so `frame.Of(res)` of an error names the responder that returned it, as it
does for a response. A multicast caller needs it to know which responder failed. `FromHost` is the verified sender,
since `handleResponse` overwrites it from the subject, while `FromID` is what the responder claims: the reply subject
carries the caller's ID, not the responder's. The error of a responder that acked and did not respond
comes with its ack instead. An ack timeout, or a request the connector refused to send, has neither.

### Multicast known-responders cache

Multicasts can finish before the full timeout when the connector recognizes "I've seen everyone I expected."
`knownResponders` is keyed by NATS subject and stores the set of responder queues seen on the previous successful call.
Each subsequent call compares `seenQueues == expectedResponders` and short-circuits when the set matches.

A multicast completes early only once no message is waiting in its inbox, and it checks after every message it
reads. Over the short-circuit transport every responder acks inside the publish call, so the ack of a responder that
the cached set misses is in the inbox before the multicast reads anything. The responses of fast responders can be
ahead of it, though, and completing on the last expected response would return without the newcomer, and cache the
set without it. Checking the inbox makes the cache exact in a process without NATS
(`TestConnector_KnownRespondersBufferedAck`). Over NATS, an ack that has not arrived yet can still be missed, which
the announcement and the late-reply eviction below cover.

The cache is invalidated when a peer announces new subscriptions on `:888/on-new-subs`, and when the connector
activates subscriptions of its own. A connector announces the hosts of the subscriptions it activates once live (the
startup batch, a `Subscribe` of an automatic subscription, an `ActivateSubscription`), so that its peers drop their
stale entries. A request timeout also drops the cache entry of its subject.

The broadcast is a deliberate O(replicas)-per-activation cost paid for multicast determinism. Without it, a client
holding a stale known-responders set short-circuits before the new responder answers and misses it - while another
client, whose timing differs, sees it. Two clients issuing the same multicast would then get different responder
sets indefinitely, with nothing driving convergence: a successful short-circuit never times out, so the stale cache
never self-corrects. Post-startup subscription churn is rare and coarse (a manual sub activating once its backing
resource is ready, a `410 Gone` recovery), so the per-activation cost is acceptable; a microservice that flips manual
subscriptions at high frequency is an application design smell, not a load the framework optimizes for.

The subscription comes on the bus first and the announcement follows. Announcing first would let a publisher relearn its
set before the new subscription can answer, with no later announcement to correct it. So activation waits for the NATS
server to confirm the subscription (`WaitForSub`) before it announces. A failed confirmation is logged and the
announcement goes out anyway, since the client registers the subscription again when it reconnects. It is not returned:
it means the connection to NATS is down, which the caller's next operation on the bus reports anyway, and returning it
would make activation a stateful retry, which would report success on a retry while NATS was still down and could fail a
startup that `OnStartup` had already taken live. The confirmation covers only the server the connector is attached to;
in a NATS cluster, interest can reach another server after the announcement. An announcement waits for replies for up to
four network round trips, and at least a second, which is why it cannot be debounced or coalesced without delaying
`Subscribe`.

The startup batch announces every subscription active when it collects them under `subsLock`, so that the manual
subscriptions activated earlier in `Startup`, such as those of a distributed cache, ride along with the automatic
ones. From then on an activation announces itself. While shutting down, none is announced.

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
a multicast to an unrelated host still caches its responders.

A subscription on every host, such as `//*:435/{path...}`, takes part in the multicasts to every host on its port, so
its activation has to evict them all. Its own connector does so by its subjects, whose destination is `*`. Peers receive
only the host `*`, without a port, so they evict their whole cache, and the host advances the shared generation, which
fences the multicasts in flight to every host (`everyHostKey`). That is more than the port's entries, but a proxy comes
on the bus rarely, at startup (`TestConnector_EveryHostEvictsKnownResponders`).

Hosts are keyed by their encoded destination segment (`knownRespondersHostKey`, lowercased then escaped exactly as
`subjectOf` does), both for generations and when `invalidateKnownRespondersCache` matches cached subjects, because
spellings that differ in case map to the same subject. The match compares
each cached subject's raw destination segment (`subjectDestSegment`) without decoding it, and keys are computed
outside the mutex. The table of host generations is capped; when it overflows it is
discarded and the shared generation advances, which keeps fencing multicasts that read a discarded host's
generation. Only multicasts read a generation, so unicast requests never take the cache's mutex.

A connector uses and learns responders only in multicasts it published once started up. During startup it can already
multicast (`OnStartup` may, and a distributed cache it creates does), but its own `:888/on-new-subs` subscription is not
active until `activateSubs`, so broadcasts from peers starting at the same time never reach it, and a set learned then
could miss a peer with nothing to invalidate it. Anything a peer announced before this connector could hear it was
already on-bus, so a multicast published after startup observes it directly. Shutdown takes that subscription off-bus
before `OnShutdown`, so from then on cached entries could no longer be invalidated, and are not read either.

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
before publishing, while the ack window starts after the publish returns, so it never admits a reply that a cold
multicast with the same timing would miss.

A narrower window would leave out responders that a cold multicast hears. A multicast in which a responder's ack
overran the ack timeout stores a set without it, every later multicast then completes early without it, and its
usual reply arrives late each time. Only a window that covers its usual latency brings it back. The cost of the full
window falls on a responder whose ack time straddles the ack timeout: each overrun drops it from the set, and the
next multicast returns without it and then relearns. That happens as often as the responder overruns the ack
timeout, the same rate at which a cold multicast misses it, and a responder that churns often calls for a longer ack
timeout.

Acks, responses, errors and `Nop`s all count, because a reply can arrive before its ack. A message with any other op
code does not.

The multicast's marker outlives its registration in `cachedMulticasts`, keyed by message ID. Its max age is the
window, set at startup to the ack timeout, so the cache holds only the markers of multicasts published within the
last ack timeout, and an expired marker reads as a miss. The marker is written before the multicast is
published, because the short-circuit transport dispatches to local subscribers in the publisher's goroutine, and a
marker written after a slow dispatch would stretch the window. Keeping the request registered through the window
instead would hold the registration, goroutine and timer of a multicast that completes in a few milliseconds for
many times its duration. Only a multicast that expected a cached set writes a marker. One that did not completes when
its ack window ends, past the marker's window.

The set is evicted only while it still lacks the queue. The most common late message is an expected responder's ack
arriving after its own response, which must not evict. Once the set is gone, the late replies of overlapping
multicasts must not advance the generation again, or they would fence the multicast that is relearning the set.

A message that finds the request still registered can reach its inbox after the multicast's last read, either
before or after the registration is released. Closing the inbox returns the messages left in it, and a push after that
is refused, so either the release or the delivery hands the message to `handleLateResponse`.

### Locality-aware routing is a NATS subscription trick, not a router

A connector with `locality = "us-west-b-1"` subscribes its handlers to *several* NATS subjects derived from the same
route: the bare-slot subject, the per-instance subject (`id-<id>` slot), and one slot per locality prefix (`loc-us`,
`loc-us-west`, `loc-us-west-b`, `loc-us-west-b-1`). The locality is stored hyphen-joined and broadest-first (the AWS
region/AZ shape), and `escapeLocality` simply prepends `loc-`. `SetLocality` also accepts DNS-style dot notation with
the most specific identifier first (`1.b.west.us`); when the input contains a dot, the segments are reversed and joined
with hyphens before storage, so legacy dot-form values continue to work without behavior change.

NATS itself does not pick the "most specific" slot - it only queue-group-dispatches within whichever slot the publisher
addresses. The narrowing happens publisher-side, driven by a header. Every responder stamps its own locality on its ack
and its response (`frame.Of(res).Locality()` carries the hyphen-form). `Publish` reads that header from the result of
the request: the response, the error that the responder returned, or, when the caller stops waiting, the ack of the
responder that took the request. Locality narrows the replicas that a request targets, and says nothing of whether they
work, so a replica that acked counts as one that answers. `Publish` walks segment-by-segment
to find the longest common prefix between the caller's locality and the responder's, and caches that prefix in a
`localResponder` LRU keyed by canonical URL (sans query). Subsequent unicasts wrap the cached prefix in slot form and
inject it as a single hostname segment before publishing (e.g. `https://example.com/foo` becomes
`https://loc-us-west.example.com/foo`). If a locality-prefixed request times out waiting for an ack (the slot has no
responders), `Publish` falls back to the original URL once, within what is left of the request's time budget, and clears
the cache entry. Over a few requests the publisher converges on the most specific slot whose subscribers take the
request.

Only a request that no handler took triggers the fallback, which `Publish` recognizes by its `undelivered` fault code,
as the foreman does: one that no responder in the slot acked, or that the one that did refused before its handler ran,
such as while shutting down. A replica that sent a `Nop` did take the request, though its error has the code too: it
comes with the `Nop`, which `Publish` checks for. A `404` returned by a handler is the handler's answer, and retrying it
would run the handler a second time, repeating whatever it did. An `undelivered` `404` that the handler ran into on a
downstream call of its own, and returned, arrives as a `502` without the code, and is returned as it is
(`TestConnector_LocalityNoRetryOnHandlerAckTimeout`).

A request whose host already carries a slot skips locality optimization: an instance ID (`https://id-<id>.host/...`)
pins a specific replica, and an explicit locality is the caller's choice. An `id-` segment takes precedence over a
`loc-` one, because a request pinned to an instance is not routed by locality.

### Subject encoding

NATS subjects are derived from `(plane, trust, port, src, dest, idOrLocality, method, path)`. The trust segment is
`danger` for the port `:666`, `private` for `:127`, `safe` for all others, or `reply` for response subjects. A dedicated
`id_or_locality` slot sits between the dest and the method, carrying an instance prefix (`id-XXXX`), a locality slot
(`loc-flat-suffix`), or `_` when neither is present. Subject layout:

```
<plane>.<trust>.<port>.<src_flat>.<dest_flat>.<id_or_locality>.<method>.<path...>
```

A request whose derived subject exceeds 1024 characters (`maxSubjectLength`) is rejected by `Publish` with a
`414 Request URI Too Long` before touching the bus, and `activateSub` refuses to subscribe to a subject over the
same cap - NATS recommends short subjects, and the cap bounds attacker-lengthened URLs. The HTTP ingress refuses most
oversized URLs earlier, by the length of the path, so that they do not enter its logs or spans.

The slot keeps per-instance and locality-aware addressing on a separate axis from the dest hostname so publishers
can target without ambiguous segment-level reasoning. The URL hostname may be preceded by segments with the reserved
prefixes `id-`, `loc-` and `ext-`, in any order, and `routingHost` reads them: an `id-` or `loc-` segment becomes the
slot value, an `id-` taking precedence, an `ext-` segment is dropped, and the first segment without a reserved prefix
starts the dest. The reservation is enforced centrally in `httpx.ValidateHostname`, which rejects any hostname
matching `^id-`, `^loc-` or `^ext-`. Both microservice identities (via `SetHostname` / `SetLocality`) and subscription
route hostnames (via `sub.NewSubscription`'s route-validation helper) flow through the same check, so reserved first
segments cannot enter the system at either registration point. A reserved prefix counts only before the hostname:
`my.id-thing.example` is a valid identity, and `example.core.ext-123` names a host, not an extension.

Hostname encoding (`escapeHostname` / `unescapeHostname`):

- `.` becomes `_` (keeps typical microservice identities readable: `payments.core` becomes `payments_core`).
- `_` and the URL-special characters that the route validator allows (e.g. `$`, `!`, `~`) are percent-encoded as `%xx`
  (2-digit lowercase hex per byte). So the route hostnames `my$.xml` and `my_.xml` flatten to `my%24_xml` and
  `my%5f_xml`.
- `[A-Za-z0-9-]` pass through unchanged.

`_` must be encoded, or `admin_example` and `admin.example` would be the same subject: a request could reach a
microservice under a hostname that it does not have, past anything that decides by the hostname in the URL, such as the
HTTP ingress's middleware (`TestConnector_UnderscoreInRouteHostname`).

`unescapeHostname` first reverses `_` to `.` and then percent-decodes `%xx` sequences, recovering the canonical hostname
form.

Path encoding rules:

- An empty path becomes `_`.
- A greedy path argument `{name...}` becomes `>`.
- Other path arguments and segments equal to `*` become `*`.
- Each path segment is independently escaped: every byte outside `[A-Za-z0-9-]` becomes `%xx` (2-digit lowercase hex).
  Includes `.` (`%2e`), `_` (`%5f`), `{` (`%7b`), `}` (`%7d`), and any byte of a multi-byte UTF-8 rune.

Path segments are case-sensitive: uppercase letters pass through unchanged. Hostnames, methods, and the id/locality
segment are lowercased before encoding; path segments are not.

Subscription wildcards: port `0` becomes `*` (any port - by convention nothing publishes to port `0`); method `ANY`
becomes `*` (any method); the host `*` of a route on every host, such as `//*:435/{path...}`, becomes `*` (any host);
the source segment is always `*` (see below). Only the exact host `*` is a wildcard, and only in a subscription: the
host `*.example` is escaped as any other, and `Publish` refuses a request to the host `*`, since its escaped form,
`%2a`, would reach every subscription on every host of its port.

Reply subjects use `reply._` for the trust+port slots: `<plane>.reply._.<src_flat>.<dest_flat>.<id>`. The trust segment
alone identifies the channel; the port slot uses the `_` placeholder for symmetry with request subjects of constant
depth. The receiver's response subscription wildcards the source: `<plane>.reply._.*.<own_dest_flat>.<id>`.

The trust segment exists to make "any port except `:127` and `:666`" expressible as a single ACL pattern
(`<plane>.safe.*.<from>.>`) without colliding with trust-root subscriptions on `<plane>.danger.666.*.<dest>.>`, or private
ones on `<plane>.private.127.*.<dest>.>`. NATS deny-precedence semantics would otherwise make the carve-out impossible.
`utils.TrustOfPort` is the one place that tells the ports apart.

### The private port is for the replicas of a microservice

Only the replicas of a microservice may call its endpoints on `:127`, such as those by which they share a cache or hand
work to each other. `Subscribe` refuses a route to `:127` of another host, or of every host (`checkPrivatePort`): it could
take no call, and would add a `500` to the answers when the replicas of that host call each other. Do not extend this
check to other ports, since the framework does not judge which routes a developer picks. Two layers refuse a call from
another microservice:

- **The connector that gets the request refuses it,** with a `500` that names both microservices, unless its verified source
  ("Verified source on receive") is the connector's own hostname. This works in every deployment and over both transports,
  and is what a developer sees, since no ACLs are deployed in `LOCAL` and `TESTING`. It is a `500` because it is a bug in the
  code that called. Do not refuse it at the sender instead, where a sender that is not a connector would get by.
- **The broker does not carry it** where ACLs are deployed: `gencreds` grants each microservice the port of its own hostname and
  of no other, and warns of a call to another. The segment of its own keeps it out of the grants on any port, which
  microservices that call whatever they are given have, such as the HTTP ingress and the foreman.

A microservice that calls a URL that it was given is a peer to itself, so the HTTP ingress never forwards a request to
`:127` (`coreservices/httpingress/CLAUDE.md`). One that takes URLs from others, as the foreman does, must not have an endpoint
on `:127` that they are not to reach. The endpoints are left out of the OpenAPI document.

Subscriptions always wildcard the source segment (`*`). A microservice does not discriminate at the subscription layer
over which peers may call it - that's the publisher's NATS `PUB` ACL's responsibility. Per-source `SUB` would also
explode the subscription count by allowed-caller and compound with replicas and locality-aware routing.

`splitSubject` parses an inbound subject back into the six slots and unflattens the source and dest hostnames to
canonical dot form. Every subject the framework emits has at least six segments by construction (requests have six plus
method and path; replies have exactly six), so `splitSubject` does not signal malformed input. A subject with fewer
segments produces zero values for the missing fields, which downstream code already treats as unverifiable (an empty
source segment fails the `ackRequest` contract).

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

The exact subject layout is **load-bearing for security**, not a private implementation detail of the connector. Three
independent things have to agree on it byte-for-byte:

1. **`subjectOf` and helpers in `subjects.go`** - what publishers emit and subscribers match against at runtime.
2. **This document** - the operator-facing description of the wire format. Operators reading or writing NATS ACLs depend
   on it being accurate.
3. **`cmd/gencreds`**, which writes the subject patterns of its NATS ACLs itself (`aclbuild.go`). Drift here means
   generated ACLs don't match runtime traffic, and the failure looks like "ACLs are broken" rather than "the encoding
   changed."

The pinning mechanism is a regression-test golden table in `subjects_test.go` covering representative cases
(multi-segment and hyphenated hostnames, root paths, path arguments, greedy paths, wildcard ports, lowercasing). Any
change to the layout has to update those goldens, and the diff in the test file is what code review catches.

If you change anything in `subjectOf`, `splitSubject`, `routingHost`, `escapeHostname` or `unescapeHostname`,
`escapeLocality`, `escapePathPart`, or `subjectOfResponse` and `subjectOfResponseSub`:

- Update the regression-test goldens in `subjects_test.go` (the test failure is the contract being enforced).
- Update the "Subject encoding" section above to reflect the new layout. The doc and the test goldens are the contract,
  in two forms.
- Update `cmd/gencreds`' patterns.
- Treat it as a release-notes-worthy breaking change. There is no transitional state where mixed-version microservices
  interoperate, since the wire formats won't match.

### Verified source on receive

NATS `PUB` ACLs in production pin each NATS user to publish only under their own `<fromHost>` segment. The segment is
therefore an ACL-enforced sender identity by the time a message arrives at a subscriber, in a way the
`Microbus-From-Host` header (publisher-set, no broker-side check) is not. `onRequest` (request path) and
`handleResponse` (response path) **unconditionally overwrite** `Microbus-From-Host` with the source segment parsed from
`msg.Subject` via `splitSubject` before any downstream code reads it.

The overwrite is unconditional even when the subject is malformed, and `splitSubject` returns an empty source. A
malformed subject or transport bug that fails to populate `Msg.Subject` produces an empty verified source, which the
framework propagates as an empty `From-Host`. The downstream `ackRequest` path treats an empty `From-Host` as a hard
error - the correct response to an unverifiable inbound message. Falling back to the publisher-set value would defeat
the verification contract; if we can't verify, we don't accept.

The short-circuit transport carries `Msg.Subject` the same way the NATS path does (set from the `subject` argument in
`deliverWithShortCircuit`), so in-process traffic gets the same overwrite semantics. Cryptographic enforcement of the
source segment doesn't apply within a bundle (no broker), but the framework still routes through the verified-source
path so observability is uniform across transports.

### A request must match its subject

A request names its destination twice: in its subject, which the broker authorizes and routes by, and in its method and
URL, which the handler acts on. A sender that writes its own NATS messages could have them differ, and with a grant to
`GET` item 42 have an endpoint on `ANY /items/{id}` delete item 43. `onRequest` therefore rebuilds the subject from the
parsed request and drops, with no ack, a request whose subject differs. Do not compare with the subjects of the
subscription instead: they are patterns, which match any method and any argument.

Two segments are taken from the subject it arrived on rather than compared. The source is the only verified statement of
the sender, and the slot only picks the replica, which the broker did already: the fragments after the first arrive on
an `id-` slot that their URL does not name. A request that the short-circuit transport hands over without serializing it
is not checked, since the connector built its subject from it. Neither is one whose method the bus does not carry, which
is refused before it: `net/http` serializes `CONNECT` without its path.

A change to how a subject is built from a URL has a replica of the old version drop what one of the new version sends,
wherever the two disagree. `TestConnector_SubjectSurvivesSerialization` checks that the two agree on any URL.

### Direct addressing for fragmented requests

The first fragment of a multi-fragment request publishes on the normal subject so any replica's queue group can pick it
up. Once a replica acks, fragments 2..N are published with the responder's `id-XXXX` value as the `id_or_locality` slot,
so they all land on the exact replica that took the first fragment. Without direct addressing the queue group would
round-robin subsequent fragments across replicas, and the receiving replica would never see a complete request. Any
locality slot present in the original URL is stripped at fragment-publish time - once we have an instance ID, locality
is no longer relevant.

The ack op-code reflects this: a fragmented request acks with `100 Continue`, an unfragmented one with `202 Accepted`. A
partial fragment set is timed out after `8 * networkRoundtrip` of inactivity, or when it outlives the caller's time
budget, by the connector-wide defrag sweeper (see "Fragment reassembly" below).

### The outbound body is released once sent, not held for the call

`makeRequest` drops its hold on the request body as soon as the body can no longer be needed, rather than pinning it
until the response arrives. The duration of a remote call is not ours to control, so holding a body for it makes
in-flight memory a function of how slow the far end is: a hung downstream turns every queued request into a retained
body for the whole time budget (15 minutes by default). Releasing early makes the retention a function of
the ack window instead, which is ours.

The body is released at two points, in `releaseBody`:

- **Unfragmented**, immediately after the publish returns. Nothing will re-read it.
- **Fragmented**, when the ack window closes. Fragments 2..N are only ever sent to a responder that acked, so once no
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
logged rather than served; its transfer fails at the receiver's defrag timeout. The collector ignores that responder's
later replies too, such as the error of the expired transfer. Recorded, its ack would have the request wait for a reply
that cannot come but as that error, and report it, or wait out the whole time budget when the error is lost. The ack can
be the last message in the inbox, so the collector checks whether the request is complete after it too
(`TestConnector_LateAckAfterLastReply`).

Because the release mutates `req.Body`, the locality-aware retry in `Publish` (which re-issues the same
`pub.Request` at the original URL) stashes the body beforehand and restores it before retrying. That case genuinely
holds its body for the first attempt's duration, and is the one path that cannot benefit.

The stashed `BodyReader` itself is never sent. `makeRequest` wraps its bytes in a new `BodyReader` on every attempt,
because the short-circuit receiver of the localized attempt can still be reading when the retry goes out: its ack may
have been lost or delayed while its handler runs. Rewinding one shared reader would move that handler's cursor, or
race with its reads, and hand it a truncated body. A fragmented body needs no such care, since each attempt builds a
new fragmentor whose fragments get readers of their own.

### Headers fit what each message sets aside for them

A message holds the headers and a fragment of the body, and NATS takes no message over its limit, of 1 MB by default. The
body is cut into fragments that leave `headerReserve` (64 KB) for the headers, which every fragment repeats. Headers over
that fit beside a small body and not beside a large one, so they are refused whatever the size of the body
(`maxHeaderSize`), and whatever the transport. A failure that waits for a large body, or for NATS, shows up in production
rather than in a test. The headers are measured before the body is cut, since each fragment adds its number to them, and
`maxHeaderSize` leaves 4 KB for that and for the other control headers that the connector adds late. Each has a limit of
its own, such as the name of the queue, of up to 1 KB (`sub.Queue`). The two constants go together: a higher limit on the
headers needs smaller fragments of the body.

`Publish` refuses the request with a `431` before it sends anything, as it refuses a long subject with a `414`. A handler
whose response has headers over the limit fails with a `500`, since the fault is its own and not that of the request. Its
caller was acked, so a response that is not sent would have it wait out its time budget
(`TestConnector_ResponseHeadersTooLarge`).

### Fragment reassembly

Reassembly state lives in `defragCache` (`defragcache.go`), a plain map keyed by transfer. Each entry carries its
assembler and a lifetime deadline. The map has no count cap; a stalled transfer is reclaimed by the cache's own sweeper
on inactivity. The key (`transferKey`) is the sender's verified hostname, its instance ID and the message ID, for a
request also the activation of the subscription, and for a response the index of the answer. The two IDs are the
sender's word, and with them alone another sender could add to a transfer, or complete a request on another
subscription, whose handler and claims would then apply to it.
One invariant carries the design:

**Only fragment 1 creates an entry, and it is created synchronously in `onRequest` before the ack**
(`admitFirstFragment`), *not* in the handler goroutine. Request handlers run concurrently, so creating the entry
in the handler would let consecutive fragments lookup race ahead of fragment 1's create.
A fragment with index >1 that finds no entry is rejected with a `503` marked `undelivered` rather than starting a fresh
assembly.

The entry's deadline is the arrival of fragment 1 plus the time budget that it carries, or the default when it carries
none, as `handleRequest` reads it. The assembly completes the headers that describe the whole request, as if it had just
arrived in one message: the length of the body, no fragment header, and as its budget what remains of the transfer's,
or it rejects the request `504` if nothing does. The deadline is the one record of when fragment 1 arrived, so do not
move the budget out of the assembly into `handleRequest`, which would need the deadline passed through the assembly
and a case of its own for a request in fragments. `handleRequest` reads the budget after the assembly. Read before it,
from the fragment that completed the request, the budget would be counted again from the arrival of the last fragment,
so a slow upload would give the handler more time than its caller waits.

A transfer that is dropped before it completes is rejected at once (`defragEntry.reject`), rather than by the next
fragment, which may never arrive. The sender of a request gets an error reply, and the request that awaits a response
gets the error in its inbox, as if the responder had sent it (`deliverResponseError`). Either would otherwise wait out
its time budget.

A response is assembled only while its request awaits it. `handleResponse` looks the request up for every fragment, and
drops the transfer of one that is over, so that what late responses hold does not grow with their size and number. The
first fragment found to be late stands for the response in `handleLateResponse`, which reads only its headers. A
fragment that finds no transfer while its request awaits the response, because the first fragment was lost or the
transfer was dropped, tells the request that the response cannot be assembled (`deliverResponseError`), so that it does
not wait out its budget. A responder whose error the request already has is not counted twice.

A request that is still arriving when its subscription goes off the bus cannot arrive in full, since its other fragments
are addressed to that subscription. Its sender was acked and would wait out its whole time budget, so
`rejectPartialRequests` drops the transfer and answers with a `503` wherever a subscription is taken off. It drops those
of the activation that ended, since the subscription can be activated again by then. The handler never runs, so the
request is safe to send again. A first fragment that the transport dispatched before that and that arrives after it is
rejected by `onRequest`. The drains do not wait for such requests instead: the subscription would have to stay on the
bus for them, and a large body can take longer to arrive than a shutdown has.

Each `defragCache` owns its sweeper goroutine and **runs it lazily** - started on the first admit, self-stopping on the
first tick that finds the cache empty. The laziness is load-bearing, not tidiness: an always-on per-connector sweeper,
waking on a short interval and taking two mutexes, added enough scheduler contention across a bundle of hundreds of
connectors to tip a tight-timing multicast test into failure. A connector that never reassembles a fragment - the
overwhelmingly common case - must run no sweeper at all. The sweeper is **not** counted in `lifetimeOps` and instead
stopped via a dedicated `stop` called in the shutdown prepare phase.

### Frame propagation in Publish is an explicit allowlist

Outgoing requests do *not* inherit the inbound request's full header set. `Publish` copies only:

- `Accept-Language`
- The actor (access token) header
- The client IP header (`Microbus-Client-Ip`, set by the ingress proxy)
- Any header with the baggage prefix

This is a security boundary, not an oversight. Internal control headers (`Microbus-Op-Code`, `Microbus-From-*`, etc.)
are set per-call from connector state, so a malicious upstream that smuggled them onto an inbound request cannot have
them propagate.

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
needs goroutines launches them itself.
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

Control endpoints subscribe twice: once on the connector's own host, once mirrored on `//all<route>` (e.g.
`//all:888/ping`) so they are reachable via the broadcast hostname `all`. The mirror preserves the port - only the
hostname segment is replaced. The OpenAPI handler skips the `//all` mirror entries when rendering the document because
they are not separate operations.

Every microservice may publish to every `:888` endpoint of every host. `cmd/gencreds` grants each one
`PUB <plane>.safe.888.<self>.>`, since the connector calls the control plane from code that `gencreds` does not read, and
a list of the endpoints would have to change with each one that the framework adds, and take space in a JWT of at most
4000 bytes. So a `:888` endpoint that holds anything sensitive decides by the verified source,
`frame.Of(r).FromHost()`, as the configurator's `:888/values` does, and the others return nothing
that any microservice may not see, such as the public keys of `:888/jwks`. The HTTP ingress refuses `:888` from outside.

The OpenAPI handler is *actor-aware*: operations whose `RequiredClaims` the caller cannot satisfy are omitted from the
document. The response is `Cache-Control: private, no-store` because the rendered document varies per caller. Only
`function`, `web`, `workflow`, and `task` subscription types are included; events and infra/control subs are filtered
out at this boundary. Tasks are included so internal inspectors such as agentstudio can discover task signatures, so a
consumer that turns the document into callable tools (`openapiportal`, `mcpportal`, `llm.core`) must whitelist the
feature types it exposes.

### Trace sampling - `selectiveProcessor` is a tail sampler

In `PROD`, spans are not exported eagerly. `selectiveProcessor` buffers ended spans in a ring; when a trace ID is
`Select`ed (either by `ForceTrace` locally, or by an inbound `:888/trace?id=...` from a peer that hit an error), the
buffer is scanned and matching spans are flushed downstream. Future spans on that trace ID are also flushed.

The selected-trace-IDs map uses a two-generation rotation (`selected1`, `selected2`) primarily as a memory cap - old
entries roll out without an explicit TTL sweep. All selections expire together, 20 seconds after the last one of any
trace, and `Select` clears those that expired before it looks the trace up, so that a request that is forced early and
fails late exports what was buffered in between. Buffer capacity is fixed at 8192 spans per microservice.

`ForceTrace` broadcasts to `https://all:888/trace?id=...` so every microservice with spans on that trace exports its
share - without this fan-out only the connector that hit the error would flush. The endpoint is `sub.NoTrace()`, or every
microservice would add a span of the broadcast to the trace it exports. The sampler (`muffler`) cannot leave these spans
out: it decides only on root spans, and that of a request takes after its caller's.

An error a handler returns forces its trace only with a 5xx status other than `503`, a time budget that ran out
included (`TestConnector_ErrorGrading`). Most 4xx are
outcomes, not failures: a `404` from a lookup, a `401` or `403`, a `400` from validating what a user sent. A client can
set them off at will on any public endpoint, and each forced trace costs a broadcast to every microservice. An
`undelivered` `404` that a handler returns forces the trace too, since the handler's reply is a `502` (see "Fault
codes mark the errors that callers decide on"): the endpoint exists, so a dependency that does not answer is a bug to
report. Do not exempt a handler that builds a downstream URL from what the client sent. One that returns that `404`
without handling it has a bug too, even though a client can then set it off at will.

A `503` tells of a condition that is known and temporary, such as a dependency that is down or a shutdown. In an outage
every request can end with one, which is the worst time to add a broadcast for each. A microservice that expects an
error returns it as a `503`, and a caller that takes it for a failure returns another 5xx, which forces the trace. The
cost is that the trace of work that was `severed`, such as by a replica that crashed, is not exported in `PROD` unless
something else forces it. Do not exempt the `502` of a missing dependency, which is a bug to report, nor the `504`, whose
trace shows where the time went.

The log grades a handler's error by its status too: a 5xx is logged as an error, and any other status as info, as the
HTTP ingress's `Logger` middleware grades them. A client can set off 4xx at will, so a warning for each would tell an
operator nothing: their rate is in the request metrics, by status code. A `503` is logged as an error though it forces
no trace, or an outage could pass without one in the log, and in `microbus_log_messages` with the `ERROR` severity,
which is what alerts watch.

### OTLP exporter resilience

Telemetry export is best-effort sideband - its failure must never affect microservice health. The three signals - traces
(`tracer.go`), metrics (`metrics.go`) and logs (`logger.go`, when a logs endpoint is configured) - share two
configuration choices that enforce this:

1. **`WithRetry(RetryConfig{Enabled: false})`.** With retries on, the OTLP gRPC client retries failed exports with
   internal timeouts that can exceed 75 seconds per call. A flaky or down collector therefore stalls the connector's
   batch span/metric processor flushes, which in turn stalls `Shutdown` (the SDK contract is to drain before returning).
   Disabling retries means each export attempt is single-shot - succeed or drop on the floor with a log line.

2. **No `WithBlock`, no `WithTimeout` option set explicitly.** The SDK's default constructor connects lazily (first
   export, not at `New(...)`), so `Startup` is never blocked on the dial. The per-export timeout is governed by
   `OTEL_EXPORTER_OTLP_TIMEOUT` (or the signal-specific `OTEL_EXPORTER_OTLP_TRACES_TIMEOUT` /
   `OTEL_EXPORTER_OTLP_METRICS_TIMEOUT`) per the OTel spec, in milliseconds. The SDK auto-reads it from `os.Getenv`;
   values set in `env.yaml` or via `env.Push` (in tests) reach the SDK because the env package writes through to the OS
   env. The SDK's spec-default 10s applies when unset.

The combined effect: a microservice with a configured-but-unreachable collector starts up immediately, makes one bounded
export attempt per flush (giving up after the configured timeout), and shuts down within `timeout * N` worst case (one
final flush per exporter type). Without these settings, the same misconfiguration would hang both startup and shutdown
indefinitely, which was observed as orchestrator-killed pods on rolling deploys.

Regression tests in `metrics_test.go` and `logger_test.go` cover the fast connection-refused path, the slow-timeout path
that exercises the spec-defined timeout, and the logs signal.

### Shared OTLP connection

OTLP exporters in one executable targeting the same endpoint/protocol/TLS-material share one reference-counted
connection (`otel.go`, `acquireOTLPConn`/`releaseOTLPConn`), collapsing up to 3N connections (N microservices times
three signals) to one per distinct target. Per-signal teardown flushes its provider *then* releases, so the final batch
still exports. Two invariants keep sharing safe:

- **The connector owns the connection, not the SDK.** Exporters get it via `WithGRPCConn`/`WithHTTPClient`, and the SDK
  never closes a caller-provided connection, so one connector's shutdown cannot pull it from under another still holding
  a reference.
- **Dialing is lazy** (connect on first export, not construction), preserving the non-blocking `Startup`.

Because the connector builds the connection itself (the SDK's `otlpconfig` is `internal/`, with no public factory),
`otel.go` reads the OTLP certificate env vars directly to honor a custom CA and mTLS client cert.

### Log enrichment and fan-out live in the handler

`LogDebug/LogInfo/LogWarn/LogError` are thin delegations to the `*slog.Logger` from `Logger()`; all enrichment lives in
`logHandler`, the root slog handler, so a record logged through `Logger()` directly is enriched identically. The
`*Context` methods carry the span and actor in the context; the non-context methods carry a background context and pass
through un-enriched (intended).

`logHandler.Handle` does the context work once - mirror the record onto the active span as an event (non-PROD),
increment `microbus_log_messages`, dump errors to stderr in developer deployments - then fans out to the deployment
terminal handler (colorful in LOCAL, text in TESTING, JSON in LAB/PROD) and, when configured, an `otelslog` bridge. The
`MICROBUS_LOG_DEBUG` gate lives in `Enabled`, so a gated debug record is never counted or exported. In PROD the console
leg takes no debug records, and the OTLP leg does, on purpose, once the operator turned them on. The trace id is a
`trace` attribute only on the console leg (the OTLP leg gets native `TraceId`/`SpanId` from the bridge). Span-event
mirroring runs alongside OTLP logs outside PROD only.

The gate drops a record only after its arguments are built, so wrap a debug log on a path that every request takes in
`if c.logDebug`.

On shutdown the final "Shutdown" log is recorded while the meter and tracer are still live (it feeds both a counter and
a span event), and only then are the three providers torn down, at the same time. Tearing the meter or tracer down
before it would silently drop that last log's counter increment and span event
(`TestConnector_ShutdownFlushesFinalTelemetry`).

### Telemetry provider accessors are concrete, not interface

`Logger() *slog.Logger`, `MeterProvider()` and `TracerProvider()` expose the underlying handles so application code can
instrument third-party libraries against the same pipelines and resource as the framework.
`MeterProvider`/`TracerProvider` return a no-op provider (never nil) when the signal is disabled. They are concrete
methods on the connector and deliberately *not* part of any `service` interface: `MeterProvider`/`TracerProvider` return
raw OTEL types, and the `service` package is kept insulated from OTEL behind the `trc` wrapper (e.g. `service.Tracer`
returns `trc.Span`, not `trace.Span`). A provider cannot be wrapped without defeating its purpose - handing the real
provider to OTEL-instrumented libraries - so the accessors stay off the interfaces and remain reachable via the embedded
connector on the concrete `*Service`.

### `MeterProvider()` injects identity attributes

An OTEL **resource** attribute (`service.name`, ...) is *not* a label on each metric series - the OTLP/Prometheus
pipeline splits it into a separate `target_info` series reachable only by a join. So identity that must be filterable
per series (`service`, `deployment`, `plane`, `ver`, `id`) has to be a per-measurement attribute. `MeterProvider()`
returns `attributedMeterProvider` (`metricsdecor.go`), a decorator that injects those attributes into every measurement,
so third-party libraries handed the meter (sequel's `sequel_*`, dwarf's `dwarf_*`) filter uniformly with the connector's
own `microbus_*` under a plain selector, no `target_info` join.

The decorator is the **single** injection site - `c.meter` is built from it too - so do not stamp identity by hand in
the recording path or it doubles. It wraps synchronous instruments and the `Observer` passed to `RegisterCallback`; a
callback registered via the `WithInt64Callback`/`WithFloat64Callback` construction option is *not* intercepted and would
emit without identity (neither library uses that form).

### Actor tokens are verified whenever present, not only under requiredClaims

A present actor token is signature-verified on the receive path even when the endpoint declares an empty
`requiredClaims`. The gate on the request path (`subscribe.go`) branches on whether a token is present, not on
whether the endpoint gates itself: a missing token fails only when `requiredClaims` is non-empty, but a token that
is present is always run through `verifyToken`, and a token that fails verification is rejected `401` before the
handler runs. When `requiredClaims` is empty, `verifyToken` still checks the signature and skips only the claim
evaluation.

This exists because signature verification and claim reads were otherwise decoupled: handlers read actor claims via
`frame.ParseActor`, which parses with `ParseUnverified` (the `frame` package is a thin header
wrapper with no key access, so it cannot verify). If verification only ran under a non-empty `requiredClaims`, an
endpoint that authorized in-handler instead of declaratively would trust claims nothing had checked,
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

The `requiredClaims` expression is parsed once, by `sub.RequiredClaims`, which keeps the `boolexp.Expr` on the
subscription, so a malformed one fails `Subscribe`. Evaluating it against the claims allocates nothing, and the Ed25519
signature check is nearly all of the cost of `verifyToken`: about 46us on an Apple M1 Pro, with or without an
expression, a `=~` regexp included (`BenchmarkConnector_VerifyToken`).

### An unreachable configurator is its own startup error

A microservice with configs fetches their values during `Startup`, so a configurator that is down fails its startup, and
the process exits for its platform to start it again. What matters is that the error says what is wrong. `refreshConfig`
asks `configurator.core:888/values`, and an ack timeout, meaning no configurator took the request, is a `503` saying so.
A configurator that answers with an error is a different failure and keeps its own status, and a reply that does not
decode is a third.

### A refresh validates its revision whole and retries failed callbacks

A value is validated before it is committed, and a value that fails is rejected, not replaced by the default. At
startup, `Startup` fails with an error that names every rejected config. What is validated is the value selected for
each config, the one given or the default when none is, so a required config whose default its validator rejects starts
once a valid value is given. On refresh, a revision with any invalid value commits nothing: the microservice keeps its
current values, which passed validation when they were committed, and the refresh reports every rejection. Committing
the valid values beside the kept ones would run a mix that nobody approved together. Validation is pure, so it decides
the same on every replica, and nothing was applied that would need undoing. Replacing an invalid value with the default
would run the microservice on a value nobody chose, which the configurator never heard of, and turn a check meant to
fail closed into a quiet change of posture. The cost is that one bad value holds back the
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
dirty set's size.

One refresh runs at a time, behind `refreshLock`, a channel of capacity one held from the fetch through the callbacks,
so the commits and callbacks of two refreshes do not interleave and a callback never runs twice at once. A refresh
waiting for it gives up when its request's context ends, with an error saying that a refresh is still running, which
tells the configurator which replica is stuck. The startup refresh takes the lock too. The revision is committed under
one hold of `configLock`, so a getter never sees part of it. Running the callbacks on a goroutine of their own, so that
a stuck callback could not hold back later commits, was considered and dropped: a stuck callback holds back only the
refreshes of its own microservice, each of which reports it. The configurator waits for the answers to a periodic
refresh, and cuts it short after a minute, so that one stuck callback does not hold up the next refresh of all the
others.

A refresh is live while the runtime context is not done. Once it is not, the refresh commits nothing, and
the callbacks it has not called yet are skipped and reported. A refresh is a request on an automatic control
subscription, so shutdown drains it with the other requests and cancels it before `OnShutdown`, and a config callback
does not overlap `OnShutdown`, within the bound of that drain.

`SetConfig` is for TESTING, where the configurator is not consulted. Outside TESTING, the startup refresh would replace
a value set before startup with that of the files, the configurator or the default, so such a value fails the startup.
`SetConfig` cannot refuse it on the spot: before startup the deployment is not known yet, and `RunInTest` sets TESTING
only after a test has set its values, so a refusal read from the environment, such as a developer's
`MICROBUS_DEPLOYMENT=LOCAL`, would fail tests that set a config before `RunInTest`. It records that a value was set
(`configSetEarly`), and `Startup` refuses once it has resolved the deployment. Once started, `SetConfig` calls the
config's own callback when the value changes.

A config's callback may not call `SetConfig`, which would wait for the `refreshLock` that the change running the
callback holds. `SetConfig` refuses while any config callback runs (`configCallbacks`), since it cannot tell its own
goroutine from another's, so a test that sets a config while another config's callback runs gets an error too. It holds
`refreshLock` as a refresh does, and records a failed callback in the dirty set, so that the next refresh calls it
again.

### Metric observers run per metric

An observable metric registers its observer with its description (`mtr.OnObserve`), and the connector runs the observers
of all its metrics in parallel just before the metrics are collected (`observeMetricsJustInTime`), each inside
`CatchPanic`. A failure stops no other observer, and is logged with the name of its metric. Each observer's duration is
a sample of `microbus_callback_duration_seconds` named after its metric, with the type `metric`. An observer that failed
is simply called again at the next collection: unlike a config callback, it applies nothing, so there is no state to
keep between collections.

The observers are called one last time during the shutdown (`observeLastMetrics`), or the last export would miss what they
have to tell since the one before, up to a minute earlier. This is once the requests in flight are drained, and before
`OnShutdown`, which releases what the observers read, such as a database. It takes only what the drain left of its share
of the budget, and is left out if something still runs, which can be an observer itself. A microservice that failed to
start is not asked, since its observers may rely on what `OnStartup` did not get to set. A gauge of something that
`OnShutdown` itself brings down, such as open connections, is to be recorded there again: the last value stays with the
collector for some minutes after the microservice is gone.

### The connector times the OTLP metric exports itself

`exportMetrics` calls the observers and then flushes the meter provider, once every `OTEL_METRIC_EXPORT_INTERVAL`. The
SDK's periodic reader is there to collect, batch and export on the flush, with an interval of its own that never ends.
Do not give it the interval and run the observers as its external `Producer`:

- It collects its instruments before it calls the producers, so a value observed there goes out with the next export, an
  interval late, and the first export has none.
- Its `Shutdown` waits for a collection in progress, observers included, without regard to the context.
- The observers would run on its context rather than on the microservice's, and could still run during `OnShutdown`.

On the connector's own goroutine the observers are work like any other: `runtimeOps` counts them, and they are cancelled
with the runtime context, so shutdown drains them before `OnShutdown`. An observer that ignores its context can outlive
the drain, and then holds up only its own goroutine. `termMeter` shuts the provider down outside `metricLock`, which
that observer takes to record its value.

### The framework's metrics are defined at construction

`NewConnector` defines the framework's metrics, before a microservice defines its own in `NewIntermediate`, so a
microservice's metric under a framework name is an init error that fails its startup, rather than replacing the
framework's.

### Config files are read as the configurator reads them

Outside TESTING, `refreshConfig` starts from the values that config files in the working directory and its ancestors set
for the microservice (`readConfigFile`), and the values the configurator serves override them. The files are read with
`cfg.ConfigStore`, the code the configurator builds its repository with, so a file means the same to both: a list or a
mapping value is JSON text, a null lets a broader domain or the default apply, and domain keys are lowercased. A file
that cannot be read or does not parse fails the startup, naming the file, rather than leaving the microservice on the
values of the other files. A microservice that defines no configs reads no config file, so a bad file fails only the
microservices that would read values from it.

A file beside a microservice customizes that one deployment of it, such as two processes that run the same microservice
with different settings, which the configurator cannot tell apart, since it resolves values by hostname. It sets only
what the configurator leaves unset: a value that the configurator has for the property, under `all` included, wins.

The files are read once, by the startup's refresh, and their values kept for the refreshes after it
(`configFileValues`), as the configurator reads its own once. Where the two share a directory, reading them at every
refresh would apply an edit in part: a property that the edit adds would take effect, while one that it changes would
keep the value the configurator holds, and an edit that does not parse would fail every refresh. The cost is that a
property removed from a shared file keeps its value in a microservice that runs on while the configurator restarts in
another process: the configurator leaves the property out, as it does one it never had, and the value kept from the file
applies until the microservice restarts too.

### Startup fetches the configs twice

A microservice fetches its configs before `OnStartup`, which needs them, and its `:888/config-refresh` endpoint goes on
the bus only after it. A refresh sent in between does not reach it, and the configurator cannot tell that it was missed,
since it knows only the failures of those that answered. So `Startup` refreshes once more when the microservice is live,
calling the callbacks of the configs that changed meanwhile. `Startup` waits for it, rather than launch it with `Go`, so
that a microservice that has started is on the current values, and no refresh overlaps what its caller does next. It is
bounded by the default time budget, and its failure is logged and not returned: the microservice holds values that
passed validation, and from then on it hears every refresh.

### Configurator is disabled in TESTING

`refreshConfig` skips `configurator.core` in TESTING, and reads the values that the defaults and `SetConfig` gave.

### Actor keys come from the key store

`verifyToken` resolves an actor token's `kid` to a public key through `actorKeys`, an `internal/keystore` store, which
caches each issuer's keys until their max age and fetches them one at a time, with a pause of a second after a fetch
that did not find its key, under the rules in `internal/keystore/CLAUDE.md`. Only an EdDSA token with a `kid` from a
pinned issuer reaches the store: the parser rejects other algorithms before the key callback runs, and the callback
rejects a missing `kid` and an unpinned issuer before the lookup. Since a present actor token is verified even under
empty `requiredClaims` (see "Actor tokens are verified whenever present"), any mesh peer can present a token with a
made-up kid, and the store's pause is what keeps that from turning into a bus call per request.

The connector's fetcher is a raw `GET :888/jwks?kid=...`, since the connector cannot import the token services' api
packages. It names the key that is needed, which the replica that answers may have to collect from another. It reports
the keys of `access.token.core` as ephemeral, so that the store trusts one for the last tokens of a replica that shut
down, and those of `bearer.token.core` as not (`TestConnector_WithdrawnActorKeyExpires`). A key that the issuer marks as
compromised is refused from the response on (`TestConnector_CompromisedActorKey`). Its timeout is four network
round trips, and at least a second: a fetch for which the issuer collects keys is four hops plus the ack window of its
multicast, and the floor keeps the 10ms short-circuit round trip from failing healthy fetches under load. A lookup
failure of any kind is a 401, with the fetch's error wrapped when there is one, except when the request's own context
ends while it waits for the key: that is the request's error, not the token's, and it is returned as it is, so that a
shutdown that cancels the request answers `undelivered`, and a budget that runs out a `504`
(`TestConnector_ActorKeyWaitUndeliveredByShutdown`).

The 401 is the caller's answer, and the request's log and trace follow its status: info, no forced trace. A failed
fetch is the operator's concern, so `fetchActorKeys` logs it as an error and forces the trace of the request that
started it. Reporting it there rather than per request also bounds it: the store pauses for a second after a failed
fetch, while every request that waits on it fails with it.