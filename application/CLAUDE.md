## Design Rationale

### Groups *are* the dependency mechanism

Each call to `Add(...)` creates a new group. Within a group, services start in parallel goroutines; between groups, startup is sequential. This is the entire dependency-ordering API - there is no `DependsOn` or topological sort. A service that must come up after another goes in a later `Add` call:

```go
app.Add(httpingress)            // group 0
app.Add(authn, authz)           // group 1: parallel, after group 0
app.Add(myservice)              // group 2: after group 1
```

Shutdown reverses this: groups shut down in reverse order, services within each group in parallel. So a service shuts down strictly before any service it depends on.

### Startup retries until the deadline, not until first error

`group.Startup` does *not* fail fast. If a service's `Startup` returns an error, the goroutine waits one second and retries - until the context deadline expires. The deadline is the only stopping condition.

The retry exists for the case where one service is required to be up before another can start. The classic motivator was an anti-pattern in which microservices declared SQL foreign keys against another service's tables, so service B's startup would fail until service A had created its schema. The framework's preferred design is the opposite: a service should start regardless of its peers and fail at runtime when a missing dependency is actually needed, not at startup. The retry behavior is a safety net for the older patterns and for genuine boot-order races (NATS not yet up, etc.), not a feature to lean on.

`Run` allots 120 seconds for `Startup` and 24 seconds for `Shutdown` by default (overridable via `MICROBUS_STARTUP_TIME_BUDGET` / `MICROBUS_SHUTDOWN_TIME_BUDGET`). `RunInTest` allots 8 seconds for each. So an unhealthy service in tests will hold up the whole suite for 8s before failing.

The loop checks the deadline again before each attempt, because a `select` with both the deadline and the retry timer
ready picks one at random, and could otherwise start an attempt after the deadline. The group waits for every attempt
to return, even one that runs past the deadline.

### Startup is all or nothing

`Startup` either starts every microservice it was asked to start, or leaves none of them running. When a group fails,
whether by error, by deadline or because a signal cancelled the context, `startupGroups` waits for the group's attempts
to return and then shuts down, in reverse order, every microservice that this call started, the failing group's
started members included. Microservices that were already running before the call, such as those started by an
earlier `Startup`, are left alone.

A group that succeeds after the context is done fails too, since a microservice can finish starting after the
deadline, and the startup did not complete within its budget.

The rollback shuts down only the microservices whose startup this call ran and saw succeed. `group.Startup` reports
them, rather than the rollback taking every microservice that was not started when the call began, because code outside
the application can start one of them at the same time by calling its `Startup` directly. A retry that finds its
microservice already started stops, without counting it as its own.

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
waits for its reply or for the startup budget that remained when it was sent. Running over
the startup budget is preferred to holding part of it in reserve: nothing outside the process enforces the startup
budget, while the reserve would cost every slow startup, including the ones that succeed. The returned error joins the
startup error with the error of any microservice that failed to shut down.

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
the failed startup is rolled back with cleanup budgets that add up to 16 seconds, which leaves room in the grace
period that follows the SIGTERM for the startup attempts in flight to return.
`Interrupt` cancels a startup in progress the same way. Without the early handler the signal took Go's default action
and ended the process on the spot, with no shutdown at all.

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
end the process. `WaitForInterrupt` keeps its channel registered after it returns, so in the pattern of `Startup`,
`WaitForInterrupt` and `Shutdown`, a later signal lands in that channel and is ignored. A runner that forwards a Ctrl-C
the terminal already sent therefore cannot end that shutdown midway, and the process has no second-signal escape.

### `RunInTest` overrides plane and deployment *at run time*

`Add` propagates `app.plane` and `app.deployment` (read from `MICROBUS_PLANE` / `MICROBUS_DEPLOYMENT` env vars at `New()` time) onto each added service. `RunInTest` then *overwrites* these on the app and re-walks every group, calling `SetPlane` / `SetDeployment` on every already-added service. Two consequences:

- The plane chosen by `RunInTest` is a fresh 12-char `RandomIdentifier` per call, *not* the SHA-256-of-test-name plane that a bare connector would derive in `Startup`. Every service in one test app shares one plane (so they can talk to each other), and that plane is unique per `RunInTest` call (so concurrent test apps don't collide on shared NATS).
- The deployment is forced to `connector.TESTING`, regardless of any prior setting.

The override happens before `Startup`, so individual `s.SetPlane(...)` calls a test makes between `Add` and `RunInTest` are clobbered. If a test needs a particular plane, set it via `MICROBUS_PLANE` before `New()`.

### Cleanup is registered *before* startup in `RunInTest`

`t.Cleanup(shutdown)` is registered *before* `Startup` is called. A failed `Startup` already shuts down what it
started, so the cleanup normally finds nothing running; it remains the safety net for a microservice whose rollback
failed, and walks the groups in reverse, shutting down whatever is still up.

### `RunInTest`'s 8s budget vs `Run`'s 120s/24s

`RunInTest` uses 8-second budgets for both startup and shutdown; `Run` defaults to 120s startup and 24s shutdown. The shorter test budget is feasible because tests run on the in-process short-circuit transport (no NATS round-trip on co-located calls) and there are no cold-start dependencies to wait for. `Run`'s 120s startup absorbs production cold-boot work (cache warm, ML model load, slow dependency wait); the 24s shutdown sits below the k8s 30s default `terminationGracePeriodSeconds` so the container exits cleanly before SIGKILL.

### Plane / deployment are app-level, hostname is service-level

The `Application` itself carries only `plane` and `deployment` - never hostnames. There is no notion of "the app's services" beyond bookkeeping. The plane/deployment fields exist purely to stamp the same value on every service the app manages, so the resulting microservices form a coherent isolated unit on the bus. Add a service to two apps and it sees the second app's plane/deployment writes (last write wins).

### Stagger on parallel start/shutdown

Each goroutine in a group is launched with an additional 1ms `time.Sleep` (services 0, 1, 2 start at +0ms, +1ms, +2ms, ...). This is a startup-thunder-mitigation hack: tens of services hitting NATS in the same scheduler tick produced bursty connect failures in practice. The stagger spreads the load enough to avoid that without meaningfully delaying total startup time. Same logic in `Shutdown`.

### `Remove` does not shut down

`Remove(svc)` detaches a service from the app's lifecycle bookkeeping but leaves it running on the same plane. Use case is almost exclusively tests that want to transfer lifecycle ownership of a service or detach it from the auto-shutdown chain. Production code rarely needs this.

### Group startup errors retain each microservice's final failure

An unsuccessful startup group returns every failing microservice's final error, with its hostname and in group
order. If a microservice never attempts startup before the deadline, its cause is the context error.

### Shutdown continues past failures

Startup stops at the first group that fails, because the later groups depend on it. Shutdown does the opposite: it shuts
down every group in reverse order, and each group every member, whatever fails along the way. Shutting down releases
transports, database connections and background workers, and a connector that returns an error, such as one from its
`OnShutdown` callback, has usually finished its own cleanup by then. Stopping at the first failure would leave every
earlier group running, which is the resource leak shutdown exists to prevent.

The returned error joins each failing microservice's error with its hostname, groups in shutdown order and members in
group order, matching what startup reports. The walk continues even past the context deadline: a group reached after
it gets none of the budget, so its connectors skip the steps that need time, such as the distributed cache's goodbye
and the OTel flush, and still release their transports and subscriptions, so a late group costs little and is still
released. The whole application's shutdown thus fits its budget when every callback honors its context.

### Each group gets half of what remains of the shutdown budget

`shutdownGroups`, which both `Shutdown` and the rollback of a failed startup use, gives each group a context whose
deadline is half of what remains of the budget, and the last group to shut down all of it. The last group is the last
one that has a started microservice, not the last in the list: `Remove` can empty a group, and a rollback passes a
group for each group it walked, empty when the call started nothing in it, and an empty last group would leave the
group before it with half of the budget and nothing to give the rest to. Passing the one context to
every group let the first groups to shut down spend the whole budget, and left a microservice unable to tell how much
of what remained was its own, so the connector sized its drains as small shares of it. With a share of its own, a
microservice can use what it is granted. The first group to shut down gets precedence: it is usually the HTTP
ingress, added last, which drains its client connections in `OnShutdown` and needs the time most. The time a group does
not use carries over, since the next group's half is taken of what remains when it starts: with 20 seconds and four
groups, the first gets up to 10 seconds, and if it finishes in 2, the second gets up to 9. Half rather than an equal
share of what remains, because an equal share would give the ingress of a four-group application a quarter of the
budget, though it needs the time most. Either share keeps a slow group from starving the groups after it, which the
one context did not. A context with no deadline is passed to every group as it is.

### Adding microservices to a running application

`Add` stamps the application's plane and deployment on each microservice it adds, and puts them in a new group. A
microservice added after the application has started is started by calling `Startup` again, which walks every group
and starts every member that is not running, the added ones and any that was shut down on its own; a failure rolls
back only those. A test that shut a microservice down on purpose, to simulate an outage, and then adds another, starts
the added one with its own `Startup` instead, after `Add` has stamped it. The setters refuse once a
microservice has started, and `Add` ignores their errors, so a microservice that is already running when it is added
keeps its own plane. It is still shut down with the application. The standard pattern remains to declare every
microservice up front with `Add`, then `Run` or `Startup` once; adding later is mostly for tests.
