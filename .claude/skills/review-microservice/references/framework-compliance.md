# Framework Compliance Checks

Grep the hand-written `.go` files (same set as Step 1) for violations of Microbus framework conventions:

- **`http.Client`, `http.Get`, `http.Post`, `http.DefaultClient`** - outbound HTTP must go through the HTTP egress proxy (`httpegressapi`)
- **Goroutine ownership** - `svc.Go(ctx, func)` is for work that finishes; the framework drains and cancels it before
  `OnShutdown`. A loop that runs for the microservice's lifetime, such as a listener, worker or watcher, runs on a
  goroutine of its own rooted in `svc.Lifetime()`, which `OnShutdown` stops and waits for within its deadline. Flag a
  bare `go` that is neither, a lifetime loop launched with `svc.Go`, and a loop that nothing can stop, such as one
  with no `ctx.Done()` arm. See the Goroutines section of `.claude/rules/microbus.md`.
- **A call in a bare `go` on the handler's `ctx`** - as in `go otherapi.NewClient(svc).Foo(ctx)`, or within a
  `go func() {...}()` that the handler does not wait for. The `ctx` is cancelled when the handler returns, and a call to
  another microservice on a cancelled `ctx` is not sent, so the call is lost at random. Flag it, and launch it with
  `svc.Go(ctx, func(ctx context.Context) error {...})`, using the `ctx` that it passes to the function.
- **An event fired and forgotten on the handler's `ctx`** - a trigger called without ranging over its responses, as in
  `myserviceapi.NewMulticastTrigger(svc).OnMyEvent(ctx, ...)`, outside `svc.Go`. The event is bound to the `ctx`, which
  ends when the handler returns, so it can be cut off. Flag it, and fire it in `svc.Go`, or range over its responses.
- **Changes that an interruption can leave half done** - two or more changes that must happen together, such as a charge
  and its ledger entry, where the end of the `ctx` or of the process between them leaves a committed effect with no way
  to recover. Flag them unless they form one transaction, or each is safe to repeat, such as a charge with an
  idempotency key, and something runs the work again, such as the foreman running a task again. Flag code that reverses
  committed changes because the `ctx` ended, such as a refund on cancellation; rolling back a transaction that was not
  committed is fine. See the context rules in the Calling Downstream Microservices section of
  `.claude/rules/microbus.md`.
- **`fmt.Errorf`** - must use `errors.New` instead
- **`return err`** without `errors.Trace(err)` - all non-nil error returns must be traced (allow exceptions for `nil` checks and `errors.Trace` already applied in the same line)
- **`fmt.Print`, `log.Print`, `println`** - structured logging must use `svc.LogDebug/Info/Warn/Error`
- **A log message that varies** - the message of `svc.LogDebug/Info/Warn/Error` must be a fixed string, since it is a label of
  the `microbus_log_messages` metric. Flag one that is concatenated, formatted with `fmt.Sprintf`, or the text of an error
  or of a library, and move what varies to attributes. Its priority is higher if a client can choose the text.
- **`context.Background()` or `context.TODO()`** - handlers must propagate the received context, not create a new root context
- **`errors.Newc`, `errors.Newf`, `errors.Newcf`** - deprecated constructors; use `errors.New` instead
- **`httpx.PathValues`** - deprecated; use `r.PathValue("name")` instead
- **Resource lifecycle** - trace each resource from acquisition to release, through startup, a failed startup, a
  restart by a config callback, and shutdown. Check what state survives a restart, whether a late callback can use or
  reopen a released resource, and whether cleanup fits its deadline, including waits on goroutines and I/O.
- **Foreman call sites (`foremanapi.NewClient`)** - grep this microservice's hand-written files for `foremanapi.NewClient`. The foreman is the execution engine, not a downstream dependency, so most call sites are anti-patterns. **Flag each of these:**
  - a function or web handler that calls `foremanapi...Run` (or `Create`+`Await`) and returns the flow's result - a synchronous endpoint wrapping a workflow, running an open-ended flow on the caller's request budget and coupling an API provider to the foreman (wrong whether the workflow is this microservice's or another's; fix with a shared Go helper the handler and the task body both call);
  - a `define.Task` handler that calls `foremanapi` at all (`Run`, `Create`, `Await`, `Snapshot`, `Cancel`, `Interrupts`, `Resume`) - a task must never reach the foreman. To invoke another microservice's workflow as a child from inside a task body, use `flow.Subgraph(otherflowapi.OtherFlow.URL(), input)` or the downstream microservice's generated `otherapi.NewSubgraph(flow)` client (return nil while `yield=true`, adopt `out` on re-entry). The foreman call spawns a detached flow that loses re-entry, cascading cancel, single-flow audit trail, and interrupt propagation. Flag every `foremanapi` reference inside a task handler;
  - a pass-through endpoint forwarding to `foremanapi.Create/Run/Cancel/Await/Snapshot/Resume` (`Run<Workflow>`, `<Workflow>Status`, ...) - the trigger code should call the foreman directly.
- **Legitimate launch site - do not flag, but check duration handling** - a `foremanapi.Run`/`Create` is correct in code that owns a *triggering event* this microservice genuinely holds and does not block a caller on the flow's result: its own ticker, an inbound event sink, or a UI/webhook action that fires the flow and returns a handle or redirect (an acceptable shortcut for a self-contained microservice; a separate launcher microservice is cleaner). There, verify an `Await` handles the timeout (poll-later handle, error, compensating cancel). There is no stop-notification event; a follow-up that must happen reliably belongs in the workflow as its own durable task (an orchestrating graph that runs the real work as a subgraph and routes success/failure to separate retryable tasks), not in a caller's `Await`.
