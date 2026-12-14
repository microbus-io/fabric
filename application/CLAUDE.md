## Design Rationale

### Groups *are* the dependency mechanism

Each call to `Add(...)` creates a new group. Within a group, microservices start in parallel goroutines; between groups,
startup is sequential. This is the entire dependency-ordering API - there is no `DependsOn` or topological sort. A
microservice that must come up after another goes in a later `Add` call:

```go
app.Add(httpingress)            // group 0
app.Add(authn, authz)           // group 1: parallel, after group 0
app.Add(myservice)              // group 2: after group 1
```

Shutdown reverses this: groups shut down in reverse order, microservices within each group in parallel. So a
microservice shuts down strictly before any microservice it depends on.

### A failed startup is not retried

A group starts its microservices in parallel and waits for every one of them to return, and the application's startup
fails if any of them failed, without starting the later groups. Neither the application nor a connector retries: a
connector starts up once, so a process that fails to start exits, and its platform starts a new one, from scratch.
Retrying in place would run `OnStartup` on a microservice whose goroutines and callbacks from the failed attempt may
still be running, which every piece of state that outlives an attempt would have to be fenced against.

The cost falls on dependencies that come up after the microservice: a NATS broker or a configurator that is not
reachable yet fails the startup, and the platform restarts the process with its own backoff. A dependency between
microservices of one application is expressed with groups instead, since a later group starts only once the earlier
ones have. A microservice should not depend on another one to start at all, and fail at runtime instead when a missing
dependency is needed. The group waits out the siblings of a microservice that failed rather than cancel their
context, so that none of them is cut off in the middle of its startup.

### Startup is all or nothing

`Startup` either starts every microservice it was asked to start, or leaves none of them running. When a group fails,
whether by error, by deadline or because a signal cancelled the context, `startupGroups` waits for the group's attempts
to return and then shuts down, in reverse order, every microservice that this call started, the failing group's
started members included. Microservices that were already running before the call, such as those started by an
earlier `Startup`, are left alone.

A group that succeeds after the context is done fails too, since a microservice can finish starting after the
deadline, and the startup did not complete within its budget.

The rollback shuts down every microservice that this call left running, as `group.Startup` reports them. That includes
one whose `Startup` started its connector and then returned an error, as an override of `Startup` can: any error fails
the startup, whatever state the microservice is in. The application is the only one to start its microservices while
its `Startup` runs, so one that code outside it starts at the same moment fails the startup too, and is rolled back.

`Startup` and `Shutdown` hold the application's lock for their whole run, so they never overlap, and neither can
count on a group whose startup the other might still roll back. The same lock guards the list of groups, so a
callback that calls `Add`, `Remove`, `Startup` or `Shutdown` deadlocks. A lifecycle operation that could run
alongside these, such as one that added a group and started it at once, would need a lock of its own for the lifecycle
and a copy of the list of groups to walk, and the copy would then miss an `Add` or `Remove` made while it walks.

A call that finds nothing to start does not fail on a context that is already done: the check that fails a startup
completed after its deadline applies only to a group in which the call started something.

The rollback cannot use the startup context, which a startup that failed at its deadline has spent, so it runs on
`context.WithoutCancel(ctx)` with 8 seconds (`rollbackBudget`), or the shutdown budget if that is shorter. The failing
connector has already cleaned up after its own attempt with 8 seconds of its own, so the two cleanup budgets of a
failed startup add up to 16 seconds. Before they start, `startupGroups` waits for the attempts in flight to return,
which callbacks that honor their context do promptly, so a SIGTERM during startup normally ends well within the
30-second grace period, though a callback that ignores its context can hold it up past that, and so can one blocked on
a request to another microservice that a peer has acked, since `Publish` does not observe cancellation and the request
waits for its reply or for its own time budget. When a startup budget is set, running over it is preferred to holding
part of it in reserve: nothing outside the process enforces it, while the reserve would cost every slow startup,
including the ones that succeed. The returned error joins the startup error with the error of any microservice that
failed to shut down.

### Callbacks are waited for, never abandoned

Neither `Startup`, `Shutdown` nor `Run` stops waiting for a callback at its deadline. Returning while an `OnStartup` or
`OnShutdown` is still running would leave the application half started or half stopped, with the callback still
touching live state and possibly in the middle of serving requests. The deadline on the context tells a callback how
long it has, the connector logs an error when a callback is still running a second after its context is done, and
the decision to kill a process that is stuck belongs to whoever owns it: Kubernetes sends SIGKILL when the termination
grace period ends, a startup probe that gives up restarts the container, and a developer can press Ctrl-C a second
time. Under `RunInTest`, a stuck callback holds the test until `go test -timeout`, whose goroutine dump shows where it
is stuck.

### Signals are handled from the start

`Run` installs its SIGINT and SIGTERM handler before startup, not after it. A signal during startup, such as a
Kubernetes SIGTERM for a rollout that was cancelled or a startup probe that gave up, cancels the startup context, and
the failed startup is rolled back with cleanup budgets that add up to 16 seconds, which leaves room in the grace period
that follows the SIGTERM for the startup attempts in flight to return. `Interrupt` cancels a startup in progress the
same way. Without the early handler the signal would take Go's default action and end the process on the spot, with no
shutdown at all.

After the first signal, `Run` keeps listening, and a second SIGINT or SIGTERM ends the process at once with `os.Exit`,
with exit code 128 plus the signal number, as a shell reports a process that a signal killed. That is the developer's
escape from a shutdown that is taking too long. A second signal that arrives within a second of the first counts as the
first delivered twice and is ignored: Procfile runners such as foreman, honcho and overmind, and shell wrappers that
`trap` a signal and `kill` their child, forward the terminal's Ctrl-C to a process that the terminal has already sent it
to. Only OS signals count. A shutdown begun by `Interrupt`, for instance by the application itself, is ended by the
second OS signal, not the first, so the single SIGTERM of Kubernetes does not cut it short. Restoring the signal's
default action with `signal.Stop` instead would not be enough: any other `signal.Notify` registration in the process,
such as an earlier `WaitForInterrupt` or a library's own handler, keeps the default action from running. `Run` reads OS
signals from a channel of its own, separate from the one `Interrupt` writes to, so a second call to `Interrupt` does not
end the process. Nor does it block: `Run` reads that channel once, so `Interrupt` drops a call that finds it full, which
lets a callback call it at any time, `OnShutdown` included. `WaitForInterrupt` keeps its channel registered after it
returns, so in the pattern of `Startup`, `WaitForInterrupt` and `Shutdown`, a later signal lands in that channel and is
ignored. A runner that forwards a Ctrl-C the terminal already sent therefore cannot end that shutdown midway, and the
process has no second-signal escape.

### `RunInTest` overrides plane and deployment *at run time*

`Add` propagates `app.plane` and `app.deployment` (read from `MICROBUS_PLANE` / `MICROBUS_DEPLOYMENT` env vars at
`New()` time) onto each added microservice. `RunInTest` then *overwrites* these on the app and re-walks every group,
calling `SetPlane` / `SetDeployment` on every already-added microservice. Two consequences:

- The plane chosen by `RunInTest` is a fresh 12-char `RandomIdentifier` per call, *not* the SHA-256-of-test-name plane
  that a bare connector would derive in `Startup`. Every microservice in one test app shares one plane (so they can talk
  to each other), and that plane is unique per `RunInTest` call (so concurrent test apps don't collide on shared NATS).
- The deployment is forced to `connector.TESTING`, regardless of any prior setting.

The override happens before `Startup`, so individual `s.SetPlane(...)` calls a test makes between `Add` and `RunInTest`
are clobbered, and `MICROBUS_PLANE` has no effect on a test app. A test that needs a particular plane sets
`MICROBUS_PLANE` and calls `Startup` and `Shutdown` itself.

### Cleanup is registered *before* startup in `RunInTest`

`t.Cleanup(shutdown)` is registered *before* `Startup` is called. A failed `Startup` already shuts down what it
started, so the cleanup normally finds nothing running; it remains the safety net for a microservice whose rollback
failed, and walks the groups in reverse, shutting down whatever is still up.

### `Run` limits the shutdown, and not the startup

`Run` gives a startup no deadline unless `MICROBUS_STARTUP_TIME_BUDGET` sets one, and a shutdown 24 seconds unless
`MICROBUS_SHUTDOWN_TIME_BUDGET` says otherwise. The difference is in how a platform enforces its own limit. A startup
probe that gives up sends a SIGTERM, which cancels the startup in order, so a limit of `Run`'s own would only be a
second guess at it. Do not bring a default back: work that outlasts it, such as a SQL migration, is cancelled, and
starts over with each restart of the process, so it never finishes. A startup that hangs on a platform without a probe
is the cost, and the connector logs every 20 seconds that it is still starting up.

The limit on a shutdown is a SIGKILL, which no one can handle: the groups left would get no `OnShutdown`, and the last
telemetry would be lost. The 24 seconds sit below Kubernetes' 30-second default `terminationGracePeriodSeconds`, leaving
about 6 seconds for the runtime and orchestrator to finish.

`RunInTest` allots 8 seconds for each, which is feasible because a test app runs in one process, by default on the
short-circuit transport, with no cold-start work.

### Plane / deployment are app-level, hostname is service-level

The `Application` itself carries only `plane` and `deployment` - never hostnames. There is no notion of "the app's
microservices" beyond bookkeeping. The plane/deployment fields exist purely to stamp the same value on every
microservice the app manages, so the resulting microservices form a coherent isolated unit on the bus. Add a
microservice to two apps and it sees the second app's plane/deployment writes (last write wins).

### Stagger on parallel start/shutdown

Each goroutine in a group is launched with an additional 1ms of delay (microservices 0, 1, 2 start at +0ms, +1ms,
+2ms, ...). This is a startup-thunder-mitigation hack: tens of microservices hitting NATS in the same scheduler tick
produced bursty connect failures in practice. The stagger spreads the load enough to avoid that without meaningfully
delaying total startup time. `Shutdown` does the same. Either delay ends with the context. `Startup` checks the context
after it: a microservice starts only once, so one whose turn comes past the deadline is left unstarted. `Shutdown` shuts
down every microservice regardless.

### A panic is caught on the goroutine of its microservice

The connector catches a panic in a callback, but not one in an override of `Startup` or `Shutdown`. The group catches
that one, on the goroutine that calls it, so that it fails the microservice like any other error and the others are
still shut down. A `CatchPanic` around the whole startup or shutdown would not do: `recover` does not reach another
goroutine, and the panic would end the process.

### `Remove` does not shut down

`Remove(svc)` detaches a microservice from the app's lifecycle bookkeeping but leaves it running on the same plane. Use
case is almost exclusively tests that want to transfer lifecycle ownership of a microservice or detach it from the
auto-shutdown chain. Production code rarely needs this.

### Group startup errors retain each microservice's failure

An unsuccessful startup group returns every failing microservice's error, with its hostname and in group order. If a
microservice does not attempt startup before the deadline, its cause is the context error.

### Shutdown continues past failures

Startup stops at the first group that fails, because the later groups depend on it. Shutdown does the opposite: it shuts
down every group in reverse order, and each group every member, whatever fails along the way. Shutting down releases
transports, database connections and background workers, and a connector that returns an error, such as one from its
`OnShutdown` callback, has usually finished its own cleanup by then. Stopping at the first failure would leave every
earlier group running, which is the resource leak shutdown exists to prevent.

The returned error joins each failing microservice's error with its hostname, groups in shutdown order and members in
group order, matching what startup reports. The walk continues even past the context deadline: a group reached after
it gets none of the budget, so its connectors skip the steps that need time, such as the OTel flush, and still release
their transports and subscriptions, so a late group costs little and is still
released. The whole application's shutdown thus fits its budget when every callback honors its context.

### Each group gets half of what remains of the shutdown budget

`shutdownGroups`, which both `Shutdown` and the rollback of a failed startup use, gives each group a context whose
deadline is half of what remains of the budget, and the last group to shut down all of it. The last group is the last
one that has a started microservice, not the last in the list: `Remove` can empty a group, and a rollback passes a group
for each group it walked, empty when the call started nothing in it, and an empty last group would leave the group
before it with half of the budget and nothing to give the rest to. Passing one context to every group would let the
first groups to shut down spend the whole budget, and leave a microservice unable to tell how much of what remained was
its own. With a share of its own, a microservice can use what it is granted. The first group to shut down gets
precedence: it is usually the HTTP ingress, added last, which drains its client connections in `OnShutdown` and needs
the time most. The time a group does not use carries over, since the next group's half is taken of what remains when it
starts: with 20 seconds and four groups, the first gets up to 10 seconds, and if it finishes in 2, the second gets up to
9 seconds. Half rather than an equal share of what remains, because an equal share would give the ingress of a
four-group application a quarter of the budget, though it needs the time most. Either share keeps a slow group from
starving the groups after it, which one context would not. A context with no deadline is passed to every group as it is.

### Adding microservices to a running application

`Add` stamps the application's plane and deployment on each microservice it adds, and puts them in a new group. A
microservice added after the application has started is started by calling `Startup` again, which walks every group and
starts every member that is not running; a failure rolls back only those. A member that was shut down on its own cannot
start again, so that call fails: a test that shut a microservice down on purpose, to simulate an outage, and then adds
another, starts the added one with its own `Startup` instead, after `Add` has stamped it. The setters refuse once a
microservice has started, and `Add` ignores their errors, so a microservice that is already running when it is added
keeps its own plane. It is still shut down with the application. The standard pattern remains to declare every
microservice up front with `Add`, then `Run` or `Startup` once; adding later is mostly for tests.
