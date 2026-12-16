---
name: review-microservice
user-invocable: true
description: Performs a thorough review of a single Microbus microservice. Checks for completeness, framework compliance, code quality, security, test coverage, documentation, API design, and data access performance. Produces a structured report with findings and recommendations.
---

**CRITICAL**: Report findings only about the microservice you are asked to review. Read framework code, and the callers
of its endpoints, where they decide how it behaves, but do not review other microservices: system-wide findings belong
to `review-architecture`.

**CRITICAL**: Perform this review sequentially in the current context. Do NOT launch subagents to parallelize the steps unless the user explicitly asks to run the review concurrently or asks for a faster review.

**Naming convention used in this skill**: `service.go` refers collectively to all hand-written `.go` implementation files in the microservice directory (excluding `intermediate.go`, `mock.go`, and test files). `service_test.go` refers collectively to all `*_test.go` files. In most microservices these are single files, but they may be split across multiple files in rare cases. Step 1 identifies the actual files; subsequent steps use these shorthand names.

## Workflow

To review a change rather than a whole microservice, use `review-changes`, which runs this skill on each microservice
the change touches.

Copy this checklist and track your progress:

```
Microservice review:
- [ ] Step 1: Read the microservice
- [ ] Step 2: Implementation completeness
- [ ] Step 3: Framework compliance
- [ ] Step 4: Test quality
- [ ] Step 5: Spec consistency
- [ ] Step 6: Code quality
- [ ] Step 7: Security
- [ ] Step 8: Documentation
- [ ] Step 9: API design
- [ ] Step 10: Performance and data access
- [ ] Step 11: Run vet and tests
- [ ] Step 12: Produce the report
```

#### Step 1: Read the Microservice

List the directory to identify all files. Read `myserviceapi/definition.go` (the API spec), `manifest.yaml`, and the generated `intermediate.go`, `client.go`, and `mock.go`. Read all hand-written `.go` implementation files (`service.go` and any others) and all `*_test.go` files.

Build a feature inventory from the `define.*` vars in `definition.go`. This is the ground truth for what the microservice exposes; each var's kind (`define.Function`, `define.Web`, `define.Config`, `define.Task`, `define.Workflow`, `define.OutboundEvent`, `define.InboundEvent`, `define.Metric`, `define.Ticker`) gives the feature type directly.

#### Step 2: Implementation Completeness

For each feature in the inventory (each `define.*` var in `definition.go`), verify it is implemented and tested:

- **Functions, webs, tasks, inbound events, tickers** - a handler method in `service.go`, and at least one test case in `service_test.go`.
- **Workflows** - a graph builder method in `service.go`, and a test.
- **Config callbacks / observable metrics** - an `OnChangedFeatureName` / `OnObserveFeatureName` method in `service.go` when the var sets `Callback: true` / `Observable: true`; `service_test.go` coverage is desirable but optional.
- **Outbound events, non-callback configs, non-observable metrics** - no `service.go` handler is expected.

Report any feature whose required handler or test is missing.

The generated files (`intermediate.go`, `client.go`, `mock.go`, `mock_test.go`, `manifest.yaml`) are projections of `definition.go` and are always mutually consistent, so they are not audited feature-by-feature here. Instead, run `go run github.com/microbus-io/fabric/cmd/genservice -check <microservice dir>` and flag any file it reports as out of date (the generated files were edited by hand or never regenerated).

#### Step 3: Framework Compliance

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
- **`context.Background()` or `context.TODO()`** - handlers must propagate the received context, not create a new root context
- **`errors.Newc`, `errors.Newf`, `errors.Newcf`** - deprecated constructors; use `errors.New` instead
- **`httpx.PathValues`** - deprecated; use `r.PathValue("name")` instead
- **Resource lifecycle** - trace each resource from acquisition to release, through startup, a failed startup, a
  restart by a config callback, and shutdown. Check what state survives a restart, whether a late callback can use or
  reopen a released resource, and whether cleanup fits its deadline, including waits on goroutines and I/O.
- **Foreman call sites (`foremanapi.NewClient`)** - grep this microservice's hand-written files for `foremanapi.NewClient`. The foreman is the execution engine, not a downstream dependency, so most call sites are anti-patterns. **Flag each of these:**
  - a function or web handler that calls `foremanapi...Run` (or `Create`+`Await`) and returns the flow's result - a synchronous endpoint wrapping a workflow, running an open-ended flow on the caller's request budget and coupling an API provider to the foreman (wrong whether the workflow is this microservice's or another's; fix with a shared Go helper the handler and the task body both call);
  - a `define.Task` handler that calls `foremanapi` at all (`Run`, `Create`, `Await`, `Snapshot`, `Cancel`, `Resume`) - a task must never reach the foreman. To invoke another microservice's workflow as a child from inside a task body, use `flow.Subgraph(otherflowapi.OtherFlow.URL(), input)` or the downstream microservice's generated `otherapi.NewSubgraph(flow)` client (return nil while `yield=true`, adopt `out` on re-entry). The foreman call spawns a detached flow that loses re-entry, cascading cancel, single-flow audit trail, and interrupt propagation. Flag every `foremanapi` reference inside a task handler;
  - a pass-through endpoint forwarding to `foremanapi.Create/Run/Cancel/Await/Snapshot/Resume` (`Run<Workflow>`, `<Workflow>Status`, ...) - the trigger code should call the foreman directly.
- **Legitimate launch site - do not flag, but check duration handling** - a `foremanapi.Run`/`Create` is correct in code that owns a *triggering event* this microservice genuinely holds and does not block a caller on the flow's result: its own ticker, an inbound event sink, or a UI/webhook action that fires the flow and returns a handle or redirect (an acceptable shortcut for a self-contained microservice; a separate launcher microservice is cleaner). There, verify an `Await` handles the timeout (poll-later handle, error, compensating cancel). There is no stop-notification event; a follow-up that must happen reliably belongs in the workflow as its own durable task (an orchestrating graph that runs the real work as a subgraph and routes success/failure to separate retryable tasks), not in a caller's `Await`.

**Agentic workflow internals** (skip if this microservice has no `tasks` or `workflows`). A graph and its tasks live entirely inside this directory, so their internal correctness is reviewed here; cross-service composition (launcher-vs-provider placement, `main.go` wiring, subgraph boundaries into *another* microservice's workflow) is a `review-architecture` concern.

- **Reducer correctness at fan-in** - for every `graph.SetFanIn(node)`, check that every state field a branch writes is either replace-safe (last write wins is intended) or has an explicit `graph.SetReducer(field, reducer)`. The default is Replace; a branch that writes a `messages` field expecting accumulation silently loses its siblings' values without a reducer. Match the reducer to the semantic: `Append` for ordered lists, `Add` for numeric sums, `Union` for sets, `Merge` for objects, `And`/`Or` for booleans, `Concat` for strings.
- **A write replaces, and only a fan-in folds** - a write replaces its field whatever reducer it has. A reducer combines only the values that branches hand their fan-in, and the additional state of `Continue`. List every field that each graph wires with `graph.SetReducer`, then check every task that writes one, through a typed output or `flow.Set`. Flag:
  - outside a fan-out branch, a write of only what the task adds, such as `flow.Set("messages", []Item{reply})`, which replaces the history with the reply: it should read the field, append and write the whole value;
  - inside a fan-out branch, a write that includes the value the branch was handed, such as an `Out` pair returning `append(field, x)` or a running total, which the fan-in then adds once more for each branch: it should write only the branch's own value;
  - a read-modify-write made before `flow.Interrupt` or `flow.Subgraph` in the same task, which is made again when the task re-runs after the park;
  - a loop back to a fan-out that does not `flow.Del` a reduced field after using it, so that the next fan-in folds onto the last round's value.
- **Returned values are applied** - any value a task returns without an error replaces its field in the state, zero value included, on every successful return including a park's `yield` path, and nil deletes the field. Check that each path returns what it means to apply; on the `yield` path of a park or a `flow.Retry`, an `Out` pair should return its input unchanged. Flag a task that both `flow.Set`s a field in its body and returns it as an output: the returned value is applied after the body and overwrites the `Set`.
- **Subgraph state hygiene** - a subgraph's final state is returned to the calling task, never merged into the caller's state. Check that each task calling a subgraph builds the child's input under the child's field names and merges back only the fields it needs from the result. Flag code that expects the child's state to appear in the caller's state on its own, or that writes the child's whole result into a reduced field from inside a fan-out branch.
- **Retry errors** - `flow.Retry` returns `(yield, err)`. Flag a call that drops `err`, such as one made as a statement or with `_` for the error: it is the flow's cancellation or a `400` for an invalid argument, which the task must return as it is. Flag a retry in a task that also calls `flow.Interrupt` or `flow.Subgraph`: the next run asks the human again or runs a new child, so the work to retry belongs in the next step. Flag any call of `flow.Redeliver`, which is the foreman's alone and fails the step.
- **Task idempotency** - tasks may run more than once for the same logical step (`flow.Retry`, foreman lease recovery, subgraph re-entry, manual `Retry`). A task that fires an external side effect (charging a card, sending an email, mutating a non-transactional store) must deduplicate it with a durable key, normally `flow.StepKey()`, enforced where the effect happens (a provider idempotency key, or a uniqueness constraint in the same transaction as the write). Pure-state tasks need no guard. Flag any external side effect without such a guard, a key minted inside the task (a replay mints a different one), and a check-then-act guard that overlapping dispatches can both pass.
- **Long-running tasks free the worker** - a task that intrinsically exceeds the foreman's `TimeBudget` ceiling (default 2m, max 15m) must use Interrupt/Resume or Sleep/Retry polling, never block in `time.Sleep` or a synchronous external wait. Grep tasks for long blocking calls that ignore the return of `svc.Sleep`, or for polling shapes lacking `flow.Retry` / `flow.Interrupt`.
- **LLM tool exposure shape** - if the workflow uses `llmapi.ChatLoop` as a subgraph, the prepare task should produce `toolURLs []string` of canonical endpoint URLs (`calculatorapi.Arithmetic.URL()` style), not a pre-built `[]llmapi.Tool`. Pre-resolving `Tool` schemas duplicates what `InitChat` does internally and bypasses the actor-aware OpenAPI fetch that gates tools by `requiredClaims`. Flag any prepare task that constructs `llmapi.Tool` literals.

#### Step 4: Test Quality

Review all `*_test.go` files in the microservice directory (commonly just `service_test.go`, but tests may be split across multiple files):

- Does each integration test check an observable result or state change? Flag a test that calls a feature but checks
  nothing, and one that sets up by hand what the behavior under test should do, rather than driving it through its
  entry point, such as an endpoint, an inbound event or a config change.
- Are failure paths and boundaries tested, not only the success path? Where a probe would settle whether an untested
  case works, write a temporary test, run it, and delete it before reporting.
- Does each integration test initialize a proper `application.New()` + `RunInTest(t)` harness?
- Are downstream dependencies mocked? Flag tests that would fail if a real downstream microservice is unavailable.
- Is `mock_test.go` present and unmodified? It is generated by `cmd/genservice` and should not be edited by hand. Flag any microservice that lacks it or whose `TestXxx_Mock` lives in `service_test.go` instead.
- Are top-level test functions run with `t.Parallel()`? A missing `t.Parallel()` is acceptable if the same line is preceded by a comment of the form `// No parallel: {reason}` explaining why.
- **Mock handler quality** - do mock handler functions in `MockXxx` calls exercise the feature in a meaningful way, or do they return zero values unconditionally? Flag mocks that always return the same constant regardless of inputs, as these may mask bugs in the caller.
- **HINT scaffold comments** - `/* HINT: ... */` or `// HINT: ...` blocks in test files are intentional placeholders for future work. Do not flag their presence.

#### Step 5: Spec Consistency

`manifest.yaml` and the other generated files are projections of `definition.go`, so review the spec itself:

- Is every feature in `definition.go` implemented in `service.go` per Step 2, and is every `service.go` handler backed by a `define.*` var (no orphan handlers)?
- Does every `define.*` var have a meaningful godoc (it becomes the description), not placeholder text?
- **Config defaults in range** - for each `define.Config` with both a `Default` and a range `Validation`, verify the default falls within the declared range.
- **Dead metrics** - for each `define.Metric`, check that the generated `svc.IncrementXxx` / `svc.RecordXxx` recorder is actually called somewhere in the hand-written code. Flag metrics that are declared but never recorded.
- **Metrics coverage** - are this microservice's key operations (payments, user actions, external API calls, expensive computations) instrumented with a counter, gauge, or histogram? Flag important operations that carry no metric.
- **Histogram buckets** - for each histogram metric, are the `Buckets` appropriate for the expected value range? Flag buckets that cannot cover the real distribution (e.g. latency buckets maxing out at 10ms for an operation that routinely takes seconds).

#### Step 6: Code Quality

- **Route conventions** - are routes in kebab-case? Routes typically follow the handler name (e.g. `MyHandler` becomes `/my-handler`) but deviations are acceptable when intentional (e.g. REST-style paths, versioned routes). Flag routes that appear inconsistent without obvious reason.
- **Port conventions** - compare the route with the Ports table in `.claude/rules/microbus.md`. Check whether
  ingress can reach it in each supported deployment. A `:0` route can match `:443` and `:444` is reachable
  through ingress in `LOCAL`. Flag unintended exposure or a port inconsistent with the endpoint's purpose.
- **Error strings** - do `errors.New` strings start with a lowercase letter and not end with punctuation?
- **HTTP status code on errors** - `errors.New` and `errors.Trace` accept an unpaired `int` argument as the HTTP status code. Errors caused by user input (validation failures, missing fields, unauthorized state) should attach a 4xx code (e.g. `http.StatusBadRequest`); errors caused by internal failures default to 500. Flag user-caused errors that return a generic 500.
- **Godoc** - do all exported functions and methods in `service.go` and `*api/` have godoc comments?
- **Description consistency** - the description lives once, as the godoc on the `define.*` var in `definition.go`, and genservice propagates it everywhere. Flag a handler in `service.go` whose godoc meaningfully contradicts its var's godoc (not just minor wording differences).
- **Magic HTTP arguments** - are `httpRequestBody`, `httpResponseBody`, and `httpStatusCode` used correctly in function signatures?
- **Struct tags** - do JSON struct tags on the In/Out and domain structs in `*api/definition.go` (and sibling type files) use `omitzero` (not `omitempty`)?
- **`jsonschema` tags** - do structs used in functional endpoint signatures have `jsonschema_description:"..."` tags on their fields?
- **Concurrent map access** - are maps that are read or written from multiple goroutines (e.g. from ticker handlers, `svc.Go` calls, or `OnStartup` vs. request handlers) protected by a mutex or replaced with `sync.Map`? Flag unprotected shared maps.
- **Ticker concurrency** - the connector runs a ticker's handler synchronously and drops the ticks it misses, so a
  replica never overlaps itself. Every replica runs the ticker, though: flag work that must happen once per interval but
  runs on every replica, and work a handler launches asynchronously that can overlap the next tick.
- **Actor context in tickers** - tickers run on a service-derived context with no inherited request frame or actor. If a ticker calls a downstream endpoint that requires `requiredClaims` or relies on `frame.Of(ctx).ParseActor`/`IfActor` for tenant scoping, it must establish its actor context explicitly. Flag tickers that call authorized endpoints without setting up an actor.
- **`svc.Parallel` opportunities** - look for sequential blocks of two or more independent downstream calls (each result unused by the next call before all complete). Flag these as candidates for `svc.Parallel` to reduce latency.
- **Context cancellation in long loops** - flag loops that iterate over large or unbounded collections without checking `ctx.Err()`. A cancelled request should not continue doing expensive work.
- **Time budget awareness** - do long-running operations respect the context deadline? Flag downstream calls in a loop that never check `ctx.Err()`, and a call on a `ctx` without a deadline, which may take up to the default time budget of 15 minutes, where a shorter bound is meant: give it a `pub.Timeout`.
- **Failure isolation and graceful degradation** - when a downstream call fails, is the error handled or does it propagate unchecked and take down the whole operation? Are there fallback paths for non-critical downstream failures? For multicast calls (iterating over `NewMulticastClient` responses), is the zero-response case handled?
- **Blocking operations** - are there synchronous operations in handlers that can block for extended periods without respecting cancellation (file I/O, network calls without timeout, channel operations without a `select` on `ctx.Done()`)?
- **Resource exhaustion** - are there maps, slices, or channels on the `Service` struct that grow without bound? Distributed caches and `lru.Cache` have built-in limits, but hand-rolled maps and slices do not. Flag handlers that accumulate state with no eviction or size limit.
- **Ticker intervals** - is each ticker's `Interval` appropriate for its purpose? Flag intervals that run far too frequently (sub-second) or too infrequently for the ticker's stated goal.
- **Externalized strings** - are user-facing strings (error messages shown to end users, UI labels) externalized to `resources/text.yaml` and loaded via `svc.LoadResString`, rather than hardcoded? Internal messages for logging or developer consumption need not be externalized.
- **Distributed cache lifecycle** - a cache made with `svc.NewDistribCache` is created in `OnStartup` and closed in `OnShutdown`; flag one that is not closed, which the connector reports as subscriptions left active. [Info] do its `maxMemory` and `maxAge` fit its data and its load? Zero or less disables the cache. The cache is for data that tolerates loss and staleness; flag any use of a distributed cache to share authoritative state between peers, which the framework explicitly warns against.
- **Cache invalidation** - when handlers mutate data that is also cached in a distributed cache, the corresponding cache entry must be invalidated (`Delete`) or overwritten (`Set`). Flag mutating handlers that change the canonical store without updating the cache, since subsequent reads will return stale data until the entry expires.
- **Cache stampede protection** - for distributed cache miss paths that perform expensive work (DB query, downstream call, heavy computation), prefer `GetOrCompute`/`LoadOrCompute` over the `Get`+miss+compute+`Set` pattern. The compute methods deduplicate concurrent callers in the same process via singleflight, bounding backend load to one call per key per process instead of one per request. Flag heavy miss paths that use the read-then-write pattern.

#### Step 7: Security

- **Missing `requiredClaims`** - do endpoints that handle sensitive operations (mutations, private data, admin actions) specify `requiredClaims`? Use the Ports table in `.claude/rules/microbus.md` to find reachable routes, including `:0` routes, `:444` in `LOCAL`, and ports in `AllowedInternalPorts`. Flag endpoints that appear sensitive but lack authorization. Do not flag `:666` trust-root endpoints for missing `requiredClaims`, which they must leave empty. Instead confirm that each `:666` endpoint meets the trust-root threshold in `.claude/rules/microbus.md`, and flag one that does not: a sensitive endpoint placed on `:666` would otherwise escape this check.
- **Stale issuer predicates** - flag `iss=~"access.token.core"` (or `iss==`) predicates inside `requiredClaims` as redundant. Issuer verification is enforced at the framework layer via JWKS pinning, so these predicates are no longer load-bearing and just add noise. Recommend removal.
- **Unmarked secrets** - do config properties whose names suggest a secret value (e.g. `Key`, `Password`, `Token`, `Secret`, `APIKey`) have `secret: true` in the manifest?
- **Input handling** - are user-supplied path/query/body values validated before use? Flag direct use of user input in file paths, SQL strings, or HTML output without sanitization.
- **Multi-tenant isolation** - for SQL microservices that scope data by tenant, every `WHERE` and `JOIN ON` clause on tenant-scoped tables must include the tenant predicate. Bare queries without a tenant filter are cross-tenant data leaks. Distributed cache keys for tenant-scoped data must include the tenant ID in the key, otherwise cache hits cross tenants.
- **Sensitive data in logs** - grep `LogInfo`/`LogWarn`/`LogError`/`LogDebug` calls for arguments named or containing `password`, `token`, `secret`, `apiKey`, `authorization`, `email`, `ssn`. Flag direct logging of values from config properties marked `secret: true` in the manifest.

#### Step 8: Documentation

- **`CLAUDE.md`** - does the file contain meaningful content beyond the H1 hostname heading? Is the design rationale captured (the *why*, not just the *what*)?
- **`PROMPTS.md`** - if present, does it accurately describe how to reproduce the microservice in its current form?
- **Complex logic** - are non-obvious algorithms, business rules, or workarounds explained with inline comments? Flag complex blocks that are hard to follow without explanation.
- **TODO/FIXME** - grep for `TODO`, `FIXME`, `HACK`, `XXX` comments. Flag any that indicate unfinished work.

#### Step 9: API Design

Review the public interface of the microservice - its functions, web handlers, events, and configs - for design quality:

- **Cohesion** - does each endpoint do exactly one clearly defined thing? Flag endpoints that combine unrelated concerns or whose names suggest they do two things (e.g. `GetAndValidate`, `CreateOrUpdate` without a clear reason).
- **Function signatures** - are signatures clean? Flag functions with more than 4 or 5 parameters that should use an input struct, or functions that return an unusually large number of values.
- **Separation of concerns** - does this microservice mix UI rendering (HTML templates, static assets, browser-facing pages) with data or business logic endpoints? UI concerns belong in a dedicated microservice; data and business logic belong in another. Flag microservices that do both.
- **Event vs direct call** - are events used for loose coupling where appropriate (notifications, cross-domain reactions, cache invalidation) and direct calls used where a synchronous response is needed? Flag cases where a direct call is used where an event would decouple better, or where an event is used where the caller clearly needs a response.
- **Missing operations** - given the data model and described purpose, are there obviously missing endpoints (e.g. a microservice that creates but never lists or deletes, without a clear reason)?
- **Output size** - do list-style endpoints or response structs return unbounded or excessively large payloads? Flag endpoints that could return large result sets without pagination.
- **Naming consistency** - are endpoint, event, and config names consistent in style and vocabulary across the microservice (e.g. not mixing `Get`/`Fetch`/`Load` for the same semantic)?
- **Idempotency** - are mutating endpoints naturally idempotent or do they use optimistic concurrency (e.g. revision checks)? Clients may choose to retry on timeout; endpoints that produce irreversible side effects on every call (e.g. sending emails, charging a payment method, firing a webhook) should note this in their godoc so callers know not to retry blindly.
- **Backward compatibility** - for an existing microservice in Git, compare its API and behavior with the default
  branch, or with the base the user names. Flag removed or renamed exported types, fields, JSON tags, `define.*` vars,
  routes and signatures, and changed config semantics, all of which break downstream microservices. When
  `definition.go` changed, verify that `Version` advanced. Skip this check for a microservice created on this branch.

#### Step 10: Performance and Data Access

This step applies primarily to SQL-backed microservices. Skip checks that are not relevant if the microservice does not use a database. For one that does, also check it against the practices in `.claude/rules/sequel.txt`.

- **N+1 queries** - look for loops that iterate over a result set and perform a database query or call another microservice per row. This is a common and expensive pattern. Flag any loop where the body contains a SQL query, a call to `svc.*` client, or a call to a downstream `*api` client.
- **Expensive operations inside DB loops** - flag any loop over database rows where the body performs HTTP requests, sleeps, or other slow operations. Database connections should be released quickly; long-held result sets block connection pool slots.
- **Cross-microservice data access** - flag a foreign key to, or a `JOIN` with, a table that belongs to another microservice. Another microservice's data is reached through its endpoints, a cache, or a denormalized copy kept current by its events.
- **Unindexed query conditions** - read the database schema from migration files (typically in `resources/sql`). Extract all indexed columns (from `PRIMARY KEY`, `UNIQUE`, `CREATE INDEX`, and `INDEX` declarations). Then examine hardcoded SQL `WHERE`, `JOIN ON`, and `ORDER BY` clauses in the code and flag conditions on columns that have no index and are likely to cause full table scans.
- **Unbounded queries** - flag SQL `SELECT` statements without a `LIMIT` clause that could return arbitrarily large result sets.
- **Transaction scope** - flag database transactions that span expensive operations such as downstream microservice calls or HTTP requests. Transactions should be kept as short as possible.
- **Migration safety** - SQL migration files should be append-only. Flag edits to existing migration files. Destructive operations (`DROP TABLE`, `DROP COLUMN`, type-narrowing `ALTER COLUMN`) should be flagged for review even if intentional. New `NOT NULL` columns without a default break in-flight rollouts where old replicas still write rows that omit the column.

#### Step 11: Run Vet and Tests

Run from the repository root, with the microservice's path:

```shell
go vet ./path/to/microservice/...
go test -cover ./path/to/microservice/...
```

In a project with a `main` directory, also run `go vet ./main/...` to check the application's wiring. Add `-race` to
the tests when reviewing lifecycle or concurrency code. Report compilation errors, vet warnings and test failures with
their output, and any check that could not run.

Read the coverage of the main microservice package, not of its `*api/` or `resources/` subpackages. Coverage below 70%
is a cue to look for untested paths; report the behavior they leave unverified, not the percentage.

#### Step 12: Produce the Report

Compile findings into a structured report. For each category (Steps 2 to 11), list specific findings with file paths and line numbers where applicable, followed by actionable recommendations.

Use severity levels:
- **Critical** - missing tests, security gaps, or framework violations that could cause data loss, security vulnerabilities, or silent misbehavior
- **Warning** - code quality or consistency issues that may cause problems during evolution
- **Info** - minor style or documentation gaps

Omit categories with no findings but mention them as passing in the summary.

```md
# Microservice Review: {hostname}

## Summary
Brief description of the microservice, what was reviewed, and overall assessment.
Note categories that passed without issues.

## MARKER Completeness
### Findings
- ...
### Recommendations
- [severity] ...

(repeat for each category that has findings)

## Conclusion
Prioritized action items.
```
