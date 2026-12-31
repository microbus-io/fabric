# foreman.core

## Agent Instructions

This microservice does not maintain a `PROMPTS.md`. Skip the prompts step when running housekeeping.

## Overview

The foreman is the orchestrator for agentic workflows in Microbus. It is a **thin Microbus adapter over the
embedded [dwarf](https://github.com/microbus-io/dwarf) workflow engine** (`dwarf/engine`). The engine owns
all orchestration logic: scheduling, execution, fan-out/fan-in, transitions, retries, subgraphs, the SQL
schema, metrics, and tracing. This microservice owns only the Microbus seam:

- **Bus endpoints** delegate 1:1 to engine methods (`Create`, `Run`, `Resume`, `Cancel`, `Terminate`, ...). The
  `Service` struct holds the engine as a member (`svc.engine`), built in `OnStartup`, shut down in `OnShutdown`.
- **`engine.Host` implementation** (`host.go`): two methods - `LoadGraph` (GET the graph over the bus) and `ExecuteTask`
  (mint the actor token from baggage, POST the flow to the task URL, send again a step it could not deliver, and return
  any other error undecorated). The engine has no stop-notification callback and no cross-replica transport, so `Host`
  carries neither.
- **Identity**: the actor claims are read from `frame.Of(ctx)` at `Create`/`Run` and passed to the engine as opaque
  `FlowOptions.Baggage`; the engine never interprets them. Baggage sent by the caller is always dropped.
- **Config / lifecycle**: `OnStartup` builds the engine from the config (`Shards`, `Workers`, `TimeBudget`,
  `MaxPriority`, `Retention`, `FlowExpiration`), injects the connector's meter/tracer/slog providers, and starts it.

The engine's internal design rationale lives in dwarf's own `CLAUDE.md`; this file covers only the adapter
and the decisions that are non-obvious *because* the foreman is a delegating shell.

## Non-obvious decisions

**The foreman classifies an error only as delivered or not.** `ExecuteTask` returns every error of a task that it
delivered **undecorated** (`errors.Trace(err)`), which the engine treats as an ordinary failure, routed via the graph's
`onError` transition if one exists, else failing the step. It does not tell a task that should back off: there are no
engine-side backpressure dispositions, since Dwarf has no adaptive valve or circuit breaker. Backpressure is owned by
the layer that holds the resource identity: a task that wants to back off reads its own signal, such as an LLM
provider's `retryAfter`, and arms `flow.Retry` itself, as `CallLLM` in `coreservices/llm` does. The status code is
preserved on the error (a 429 stays a 429), but it is not a control signal.

**The one exception: the foreman sends again a step it could not deliver.** When the step did not reach its task, or its
work was cut off, the task could not arm its own `flow.Retry`, so `ExecuteTask` arms `flow.Redeliver` on the carrier and
returns `nil`, and the engine sends the step again as it stands. It reads the fault codes of the connector:

- `undelivered` of the task: no handler took it, so nothing ran, and the step waits for its backoff alone. It is only
  ever about the foreman's own call: the connector clears it from the error that a task returns, so the `404` of a
  call of the task's own that no microservice took arrives as a `502`, an ordinary failure.
- An error of the mint of the actor's token, other than a 4xx that is not `undelivered` or `severed`, a timeout or a
  rate limit: the task was not sent, so it is safe to send whatever went wrong. The mint runs the claims transformers of
  the application, whose errors often have no status and are a `500`, such as that of a database that is down for a
  minute.
- `severed` of the task, raised at any depth: a microservice shut down or went silent, or a reply was lost. The task may
  still run until its deadline, so the step waits for that, plus 30 seconds of padding, before its backoff, and two runs
  do not overlap unless the first ignores its context. The HTTP ingress raises it too, when a WebSocket client that took
  a request disconnects before its reply.

The foreman does not read `socket_gone`, which the HTTP ingress raises when a WebSocket client is gone before the work
reached it. Whether that is a failure is the task's to say: a task that notifies a browser whose tab may be closed has
done its job, and one that passes its work to a worker that is not there arms `flow.Retry` itself. Sending such a step
again on its own would have run a task that charges a card and then notifies its user once per redelivery while the
user stays offline, for as long as the horizon.

Anything else is the task's answer, a `504` included: a task that ran past its deadline while its microservice kept
sending heartbeats is too slow or does not end, and another run would most likely end the same way and hold back the
flow's `onError` route. Below the heartbeats' threshold, a budget of 20 seconds or less or in `LOCAL`, a `504` cannot
tell a task that does not end from a host that crashed or a reply that was lost, so a crash then fails the
step too, the safer guess when it may be the task that does not end. Do not use `flow.Retry` to send a step again: it
starts the step over, so a task whose microservice went away after a human answered its `Interrupt`, or after its
subgraph returned, would ask again or run a new child.

**One backoff for every cause, bounded by `RedeliveryHorizon`.** The backoff doubles from a second up to an hour, and a
jitter shortens each delay by up to a fifth, so that the steps that waited on one microservice do not all arrive when it
returns, also once they reach the cap: dense early, to catch a restart or a deploy, and no step waits more than an hour
after its microservice returns. The horizon bounds the total of the backoff delays, not the waits past a deadline, and
its default of 96 hours, about 107 deliveries, covers an outage over a long weekend. Past it the step fails with a 503,
what Dwarf's `Host` contract asks of a host that waited for a worker. With one policy, a step's count of redeliveries
means one thing, whatever the cause. The step fails without the fault code of the error that kept it from being
delivered, which keeps its status. A parent flow whose task returns that error from its `flow.Subgraph` would otherwise
take it for one to send again, and every redelivery would replay the same result of the child, for another whole
horizon.

Do not bound the redelivery by the step's time budget: the budget says how long a task may run once it started, not how
long its microservice may be missing, and a task with a short `sub.TimeBudget` would fail its flow in any deploy that
takes longer. Nor by the age of the flow or the step: a flow parked on an interrupt for days looks the same by its age
as one stuck retrying. Whether the work still makes sense when it finally runs is the task's to check, by its age or by
the state it acts on. The cost of the long horizon is that a task URL that never existed, from a bug, waits for days
rather than failing in minutes: `giveup` shows it only at the end, and the age of the oldest pending step long before. A
flow that gave up is recovered with `Fork` at the step that failed.

**There is no cross-replica messaging.** The engine sends nothing to its peers: replicas sharing a database
discover pending work, flow outcomes, and fleet membership entirely by polling it. The foreman therefore wires
no inter-replica transport. A multi-replica fixture is simply several foreman replicas resolving to the same
databases.

**Replica identity is pinned from the microservice ID (`SetEngineID`).** The engine registers an identity in
the shared peer registry so each replica's share of a shard's connection budget can be computed. Its default is
random per process; the foreman pins it to a hash of `svc.ID()` instead, which satisfies the engine's
requirement (a positive `int64`, unique among replicas concurrently sharing the databases) and ties the registry
entry to the identity the rest of Microbus already uses for the replica.

**Telemetry providers are set before `Startup`, and only there.** `SetLogger` / `SetMeterProvider` /
`SetTracerProvider` are construction-time-only on the engine (it resolves them once at `Startup`; calling
them on a running engine returns an error). So `OnStartup` calls `eng.SetLogger(svc.Logger())` etc. *before*
`eng.Startup(ctx)`. (The engine's config API is `Set*`, each returning an `error`; the pre-`Startup` sets
here can't fail, so the real error surfaces from `Startup`.) The engine emits `dwarf_*` instruments and spans
straight through the connector's OTEL pipeline. (The Grafana dashboard at
`setup/grafana/dashboards/workflow-overview.json` reads the `dwarf_*` names, and covers the engine's whole
instrument set. The engine's instruments name no workflow and no task, whose values would be unbounded, so the panels
by workflow and by task count the requests to those endpoints in the connector's own metric. The aggregation rules for
the per-shard gauges are load-bearing rather than cosmetic: `dwarf_steps_pending` and
`dwarf_steps_oldest_pending_age_seconds` are reported every 30 seconds by one leading replica per shard, so
`dwarf_steps_pending` aggregates with `max` per shard and priority, then `sum` across shards, and the oldest-pending age
and `dwarf_steps_dispatch_lag_seconds` aggregate with `max`. The per-replica gauges sum.)

**The foreman emits exactly one microbus metric of its own: `UndeliveredTasks`** (OTel name
`microbus_foreman_undelivered_tasks`; the Prometheus exporter appends `_total`, so it queries as
`microbus_foreman_undelivered_tasks_total`, labeled `task_url`, `outcome`). It records the dispatches in `ExecuteTask`
that end `undelivered` - `outcome="retry"` on each redelivery, `outcome="giveup"` when the horizon is spent and the step
is failed (the alertable "a microservice is missing" signal). A dispatch is undelivered when no microservice acked it,
and also when the one that did was shutting down, or did not receive the whole request, so a deploy shows as a short
run of retries. It lives here, not in the engine, because the engine is host-agnostic and never sees the fault code: it
counts a redelivery, as `dwarf_steps_executed_total{status="redelivered"}`, but not for which task, nor that the last
one gave up, which is a failure like any other. The label is `task_url`, the dispatch URL `ExecuteTask` receives. A call
that the engine's `Shutdown` cancels within its ack window also ends undelivered, and counts as a `retry`.

We do not just filter the connector's `microbus_client_timeout_requests` by `service="foreman.core"` because (a) it
conflates the dispatch with the foreman's other downstream calls (token mint, graph load), counts every kind of
timeout and none of the other undelivered dispatches, and carries no `retry`/`giveup` split, and (b) the `service`
label is the deploy-time hostname, so an alternative-hostname deployment would silently break a dashboard hard-coded to
`foreman.core`. The dedicated metric is hostname-independent and pre-split.

**TESTING runs the engine of production, not `NewEngineUnderTest`.** Do not switch to the engine's test constructor: it
runs none of the engine's background jobs, which it leaves to dwarf's own tests to drive. One of them wakes a step that
is sleeping, backing off or interrupted when its flow is cancelled or terminated, so in a test of an application such a
flow would never stop, and `Await` would time out. The foreman instead declares one shard on a testing database of
sequel, dropped once closed. The plane keys it, which every replica in a test app shares, so a multi-replica
shared-state fixture resolves to the same one. Its connections are capped, since `SEQUEL_TESTING_DSN` can point every
test app of a run at one server. The `Shards` config is not consulted under TESTING.

**Shard resolution is per deployment.** `LOCAL` with no configured `Shards` falls back to a single
`file:shard_1.local.sqlite` shard in the process's working directory, with the pragmas dwarf recommends for a durable
SQLite file (`journal_mode(WAL)`, `synchronous(NORMAL)`, and `auto_vacuum(FULL)` so the file shrinks as the archive
drops its days); PROD/LAB use the `Shards` secret verbatim. Each shard carries its own DSN - the engine never
templates one - so a multi-shard deployment names every database explicitly.

**Actor token is minted per `ExecuteTask` from baggage (`mintActorToken`).** The original caller's actor claims are
captured into `FlowOptions.Baggage` at `Create`/`Run` and ride the dispatch ctx for the flow's whole life. Each task dispatch
mints a *fresh* access token from those claims so the downstream task runs as that actor, even hours later. The claims go to
`Mint` as they are, and it keeps the actor's identity provider. No claims means an empty token, and an unauthenticated dispatch.

The token is minted at `access.token.core` by name. Do not route the mint by the actor's `iss`, with a `ForHost`: the
connector verifies actor tokens only of the token services it pins, so no other issuer can occur, and a host that is not a
literal would grant the foreman the trust root port `:666` of every host, which `gencreds` refuses.

The claims transformers of `access.token.core` run at each of these mints, so a step has the claims that the application
gives the actor when it runs, such as the roles of that day. The baggage itself is written once and stays as it was, which
also tells who started the flow. Do not keep a bearer token in it instead: the foreman sees only the access token, so it
would have to mint one from the same claims, and a token at rest is a credential where claims are not.

A transformer that refuses the actor, with a `401` or a `403`, leaves the step without one, as it does a request at the
ingress. Failing the step instead would fail its `onError` step too, since that needs a token as well.

Because `access.token.core` signs whatever claims it is given, the baggage must hold only claims the connector has
verified. `resolveOptions` therefore drops any `Baggage` in the caller's options, and `Create` and `Run` then set it to
the claims of the caller's actor, if any. It works on a copy so an in-process caller's options are not modified.
Dropping it only when the caller had an actor let an anonymous caller plant arbitrary claims and have them signed for
every task of the flow. The field reaches the wire at all because the endpoints take the engine's `FlowOptions` as is; a
separate wire type without it would change `*workflow.FlowOptions` in every generated `Executor`, for a field that is
ignored anyway. Nothing else can set baggage: `flow.Subgraph` takes no options and the carrier holds none.

**A flow has the identity of the caller who created it, for good.** `Resume`, `Continue` and `Fork` keep it, whoever calls
them: an operator who forks a failed flow to recover it finishes the work of the user who started it, and must not do it in
their own name. One rule for all three is also one that a developer can remember. Only the identity is fixed, since the
transformers refresh the claims at every mint. Whoever wants a flow of their own calls `Create`, with the final state of the
other from `Snapshot`.

The cost is that `Continue` and `Fork` take state from their caller, and run tasks on it with the claims of another actor. The
foreman does not check who may do that to which flow. The ACLs of the broker limit which microservices may call it, the key
of a flow holds a random token, and a microservice that takes a key from a user checks that the flow is theirs. `Continue`
and `Fork` must leave `Baggage` nil, with which the engine keeps that of the source flow.

**There is no `Start` endpoint; `Create` auto-runs.** The engine folds create-and-run into one
transaction (dwarf v0.8.0), so the foreman exposes no `Start` and `Create`/`Continue`/`Fork` all return a
flow that is already `running`. `Run` remains `Create` + `Await`. A deferred start is authored in the
workflow itself - an entry task that calls `flow.Interrupt`, released by `Resume` - not via a foreman flag.

**Terminal flows are immutable; the bus surface offers no in-place re-run.** A `completed`/`failed`/`terminated`/
`cancelled` flow is frozen - the only operations on it are read (`Snapshot`/`History`) and removal
(`Delete`/`Purge`/`PurgeBefore`, and the archive's retention). Recovery is `Fork`, which re-runs the chosen step in a
*new* flow and never touches the original. The invariant itself is the engine's (its rationale lives in dwarf's
`CLAUDE.md`); the adapter consequence is simply that no foreman endpoint can move a terminal flow off its frozen
outcome.

**The foreman does not derive a fairness key.** Which claim tells the tenant, if any, and in what form, is up to the
application, and a key guessed from the claims would leave a project whose claims differ with no fairness and no sign of it.
A caller that wants fairness among tenants sets `FairnessKey`.

**There is no stop-notification endpoint or event; the foreman offers no `NotifyOnStop` or `OnFlowStopped`.**
The engine has no stop-notification callback (its `Host` is the two methods above), so the adapter exposes
nothing for it either. A caller learns a flow's outcome by **`Await`** (block a live caller, re-await if its
context deadline fires first), by **`Poll`** (the long-poll sibling of `Await`), or by **composing** the
follow-up into the workflow itself - an orchestrating graph that runs the real work as a subgraph and routes
success/failure to separate tasks, each a durable, independently retried step.

`Poll` mirrors `Await` on both layers (`engine.Poll` in dwarf, the `Poll` endpoint here) so the APIs stay
symmetric. Both return the flow's latest outcome once it stops or the wait ends; the public `Await` turns a
non-stopped result (the ctx expired before the flow stopped, detected via `outcome.Stopped()`) into a timeout
error, whereas `Poll` returns that running outcome as-is with no error. Because `Poll` never returns an error on
a not-yet-stopped flow, the foreman handler returns cleanly and Microbus logs nothing - which is the whole point:
an error returned to the bus is auto-logged on the server, so a client-side "translate the timeout" wrapper would
be too late. The one non-delegating bit in the `Poll` **handler** is the HTTP-bridge headroom:
it awaits only ~80% (`pollBudgetFraction`) of the request's remaining budget so the running outcome returns
*before* the ingress cuts the request, letting the caller re-poll immediately with no client-side delay - see
`banksupport.example`'s `DemoStatus`. Do not add an event that fires when a flow stops: it would reach only a receiver
that is live on the bus at that instant. `mintActorToken` copies every baggage key into the actor claims with nothing
to scrub, since the baggage holds only the actor's identity.

**`Shards` is applied once at startup, not live.** `OnStartup` calls `eng.SetShard` once per entry before
`Startup`, and the config has **no** `Callback`, so a runtime change to `Shards` does not re-shard a running
foreman. Sharding is a heavyweight topology change (it opens and migrates database instances and changes how
new flows are placed), and the engine rejects `SetShard` on a running engine outright, so a change takes effect
only as each replica restarts. A flow created on a shard that a peer does not know is unroutable (404) there, so a
rolling restart must never put a replica that places flows on a shard beside one that does not list it. Add a shard in
two rolling restarts, first with `"cordoned": true`, which excludes it from new placement while its flows are routable,
and then without. Retire one the other way around: cordon it, let its flows drain and their retention pass, and then
drop its entry. Dwarf adds no other condition, and neither does the foreman, which only hands the list to the engine.

**`Workers` defaults to "derive", and a shard's connections are set per shard.** The engine derives each shard's
connection budget (250-500 by round trip, clamped by the server's `max_connections`, split between the shard's
two dispatcher replicas) and the worker ceiling from the budgets and the measured round-trip time. So `OnStartup`
calls `SetMaxWorkers` only for a value `>= 0`, and the config defaults to `-1` to mean "leave it derived". `-1`
rather than `0` is the sentinel because `SetMaxWorkers(0)` is itself a meaningful shape - a replica that creates,
awaits, and serves reads but never executes a task - which the config has to stay able to express. There is no
process-wide pool override: the lever is `maxConnections` on a `Shards` entry, the shard's fleet-wide budget,
which `foremanapi.ShardSpec` carries because it aliases `engine.ShardSpec`. Set it lower for a database shared
with other workloads, and explicitly when several shards are databases on one server.

**`MaxPriority` is a config, and the default priority is not.** The engine runs priorities from 1 to a maximum
(5 by default, at most 100) and gives a flow that sets none the midpoint, so the range is the only knob left.
It must be the same on every replica, which a config guarantees, and it is read once before `Startup`. Work
stored above the range (for example, flows created by a replica with a larger `MaxPriority`) is served after every
level in it.

**The state cache sizes itself from the memory limit.** The engine's state cache defaults to a tenth of the
memory the process may use: the Go runtime's soft limit (`GOMEMLIMIT` or `debug.SetMemoryLimit`), else the
cgroup limit, else 1 GiB. The foreman exposes no override; bound it by setting `GOMEMLIMIT` (or calling
`debug.SetMemoryLimit` before the foreman starts), which also stops the heap from growing to about twice the
cache. In a bundle, the foreman's share is of the whole process's limit.

**Tracing needs the provider before `Startup`.** The engine binds its tracer at `Startup` and never picks up a
provider installed later. The connector initializes its tracer before `OnStartup`, and `OnStartup` passes
`svc.TracerProvider()` to the engine before calling `eng.Startup`, so the order holds.

**Closed flows are archived, and the archive keeps them `Retention` days.** The engine moves each closed flow to a
per-day archive about a minute after it closes and drops a whole day once the retention has passed, so the live
tables hold the open flows and little else. `Retention` (default 30, the engine's) and `FlowExpiration` (default
off) are configs read once before `Startup`, and must match across replicas: any replica may drop an expired day
or expire a flow, so the smallest value in the fleet wins. The bus surface follows the engine's split by state:
`ListOpen`, `ListRecentlyClosed` and `ListClosed` (only `ListClosed` can be paged, backward by its archive time, and it
needs a window of at most 31 days), `Delete`/`Purge` remove only closed flows (`Terminate` an open one first), and `PurgeBefore` drops whole
archive days, which is the cheap bulk removal; `Purge` deletes row by row and is for erasing specific records. A
flow that closes leaves `ListOpen` at once but reaches `ListClosed` only when it is archived, about a minute later,
so `ListRecentlyClosed` covers the gap: a caller wanting every closed flow calls it, then `ListClosed`, and drops
duplicates by key (in that order, since a flow archived between the calls is then in both rather than neither).
`Summary` reads one flow's summary by its key in any state, and its `Subgraph`, `RootFlowKey` and `ParentStepKey`
tell a subgraph child from a root.

**`LoadGraph` runs as the flow's actor.** At a subgraph, the engine calls it on a context of its own, which carries the
flow's baggage and no actor, so a workflow with `requiredClaims` would refuse every flow. It mints the actor's token
from the baggage, as `ExecuteTask` does. At `Create` and `Run` the context is that of the caller, who is the flow's
actor, so the request passes the actor on and nothing is minted.

**`LoadGraph` tells a missing worker from a missing graph.** An `undelivered` request for the graph, or for the mint of
the actor's token for it, means no microservice handled it, which the engine hands back to a calling task's `flow.Subgraph` as
a 503 it may wait out with `flow.Retry`. A `404` returned by a responding endpoint means there is no such graph,
reported to the engine as `(nil, nil)`, which it turns into its own 404. An `undelivered` `404` that the endpoint ran into on a
call of its own arrives as a `502` and is returned as it is: a 503 would have the calling task wait out what may be a
mistake in a URL for as long as it retries. An unknown route on a live host also ack-times out on the bus, so in
practice the generated workflow endpoints yield the 503. A graph host that is `severed` while it serves the graph, or a
mint of the token for it, is a 503 without the fault code: the spawn fails, and a redelivery of the calling task would
only replay the failure, where its `flow.Retry` spawns anew.

**`Cancel` and `Terminate` only record the request.** The engine marks the root and returns, and the tree drains as its
steps come up for dispatch, so the flow is still open when the call returns. The endpoints do not wait for the close: a
caller that needs it calls `Await`, which treats an interrupted flow on its way down as not stopped.

**The engine's shutdown keeps to `OnShutdown`'s deadline.** `OnShutdown` passes its context to `engine.Shutdown`, which
takes no new work, cancels the calls to tasks still running at 80% of the time to the deadline, and returns by it.
`svc.engine` stays set after that, since a handler that outlasts the connector's drain may still call the engine, which
answers it with a 503. The task of a call that the engine cancelled is not told and may run on, so the engine hands its
step back to run again no sooner than its time budget plus 30 seconds, by when that run is over unless it ignores its context.
`ExecuteTask` meets what the engine asks of a host for this: a call on a context that has ended is not sent, the time
budget travels with the call to the task and ends it there, and a call cancelled while it waits returns an error that
wraps `context.Canceled`, never a success. A call cancelled within its ack window ends with `undelivered`, for which
`ExecuteTask` arms `flow.Redeliver`; the engine still waits the time budget plus 30 seconds, since its `Shutdown`
cancelled the call (`TestForemanIntegration_ShutdownHandsBackTask`).

**The foreman has a group of its own in the application.** It comes after the microservices that host tasks and before
the ingresses. The application shuts its groups down in reverse, so the foreman stops first: its shutdown hands back the
steps whose tasks run past it, while their hosts are still up and finish them, and no task fails because its host
stopped under it. It also starts once the hosts are up, so that it sends them no step before they can take it. In the
group of the core microservices, it would stop after the hosts, which would cancel its tasks first. A microservice that
calls the foreman in its `OnStartup` does not find it up. In production, an application of its own for the foreman, with
a shutdown budget and a grace period long enough for its longest task, keeps a deployment of the other microservices
from restarting it.

**`Startup`'s context bounds the engine's schema migrations.** `OnStartup` passes its own, so that a signal during the
startup stops a migration. The context has a deadline only if `MICROBUS_STARTUP_TIME_BUDGET` sets one, and a release
whose migrations outlast it fails to start until it is raised.

**Both carrier directions are trimmed.** `ExecuteTask` sends `workflow.RequestCarrier(flow)` and reads the reply
through `workflow.ResultCarrier(flow)`, then calls `workflow.ValidateResult`, which fails a step whose task armed
`flow.Redeliver`, the host's alone. The generated task handlers mirror the carriers, so the state crosses the wire
once per step rather than twice; the engine reads back only the task's changes and control signals either way.
The carrier is versioned (`"v": 1`), so a foreman and a microservice built against different dwarf releases fail
the step loudly rather than misreading each other, but only if the format changed under a new version. Dwarf can add a
field under the same one, as it did for the name of an interrupt, so roll the foreman and every task-bearing
microservice out together on a dwarf bump.
