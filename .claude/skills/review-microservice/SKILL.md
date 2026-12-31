---
name: review-microservice
description: Reviews one or more Microbus microservices for bugs, completeness, framework compliance, code quality, simplification, security, tests, documentation, API design and data access, and records the findings in TODO.md, or in TODO.local.md if they are private. Use when the user asks to review or audit a microservice, or a list of them such as all core microservices. Use also when the user asks to simplify a microservice, or what in it is not worth keeping. To fix the findings use fix-microservice.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Do not change the code or the tests of the microservice. The review writes only to `TODO.md` and
`TODO.local.md`. For a temporary test, or to try a change to the code, run `go test -overlay` with a file kept elsewhere: it
can add a file as well as replace one.

**CRITICAL**: Report findings only about the microservice you are asked to review. Read framework code, and the callers
of its endpoints, where they decide how it behaves, but do not review other microservices: system-wide findings belong
to `review-architecture`. If you happen to see that another one has the same problem, file it as the rules describe.

**CRITICAL**: Perform this review sequentially in the current context. Do NOT launch subagents to parallelize the steps unless the user explicitly asks to run the review concurrently or asks for a faster review.

**Naming convention used in this skill**: `service.go` refers collectively to all hand-written `.go` implementation files in the microservice directory (excluding `intermediate.go`, `mock.go`, and test files). `service_test.go` refers collectively to all `*_test.go` files. In most microservices these are single files, but they may be split across multiple files in rare cases. Step 1 identifies the actual files; subsequent steps use these shorthand names.

## Workflow

To review a change rather than a whole microservice, use `review-changes`, which runs this skill on each microservice
the change touches.

If the user asks only to simplify the microservice, or what in it is not worth keeping, do Steps 1, 8, 14 and 15 alone, and
say in the report that the rest was not reviewed.

For several microservices, such as "all core microservices", list the directories that have a `manifest.yaml` and complete
the workflow for one, up to recording its findings, before starting the next. If the list is long, suggest to the user to
split it over several sessions. For a review of the whole system, suggest `review-architecture` too.

The checks of Steps 4, 7 and 12 are in files under `references/` in this skill's directory. Read each file when you reach
its step, and do not review the step from memory.

Copy this checklist and track your progress:

```
Microservice review:
- [ ] Step 1: Read the microservice
- [ ] Step 2: Implementation completeness
- [ ] Step 3: Correctness
- [ ] Step 4: Framework compliance
- [ ] Step 5: Test quality
- [ ] Step 6: Spec consistency
- [ ] Step 7: Code quality
- [ ] Step 8: Simplification
- [ ] Step 9: Security
- [ ] Step 10: Documentation
- [ ] Step 11: API design
- [ ] Step 12: Performance and data access
- [ ] Step 13: Run vet and tests
- [ ] Step 14: Record the findings
- [ ] Step 15: Produce the report
```

#### Step 1: Read the Microservice

List the directory to identify all files. Read `myserviceapi/definition.go` (the API spec), all hand-written `.go` implementation files (`service.go` and any others), all `*_test.go` files other than `mock_test.go`, and the files under `resources/`. The generated files (`manifest.yaml`, `intermediate.go`, `client.go`, `mock.go`, `mock_test.go`) follow from `definition.go`: look something up in them if a check calls for it, rather than read them.

Build a feature inventory from the `define.*` vars in `definition.go`. This is the ground truth for what the microservice exposes; each var's kind (`define.Function`, `define.Web`, `define.Config`, `define.Task`, `define.Workflow`, `define.OutboundEvent`, `define.InboundEvent`, `define.Metric`, `define.Ticker`) gives the feature type directly.

Read `.claude/rules/todo.txt`, which this skill refers to as the rules, and the open findings of the microservice, which it
says where to find. Read the microservice's `CLAUDE.md`. A design whose reason it gives is not a finding, unless you can
show that the reason does not hold.

#### Step 2: Implementation Completeness

For each feature in the inventory (each `define.*` var in `definition.go`), verify it is implemented and tested:

- **Functions, webs, tasks, inbound events, tickers** - a handler method in `service.go`, and at least one test case in `service_test.go`.
- **Workflows** - a graph builder method in `service.go`, and a test.
- **Config callbacks / observable metrics** - an `OnChangedFeatureName` / `OnObserveFeatureName` method in `service.go` when the var sets `Callback: true` / `Observable: true`; `service_test.go` coverage is desirable but optional.
- **Outbound events, non-callback configs, non-observable metrics** - no `service.go` handler is expected.

Report any feature whose required handler or test is missing, and any handler in `service.go` that no `define.*` var backs.

Do not audit the generated files feature by feature. Instead, run `go run github.com/microbus-io/fabric/cmd/genservice -check <microservice dir>` and flag any file it reports as out of date (the generated files were edited by hand or never regenerated).

#### Step 3: Correctness

Look for bugs with an open mind rather than by a list. The other steps check for known mistakes, and this one is for those
that no list names.

Take each handler, and each helper with logic of its own, and work out from its godoc, its signature and `CLAUDE.md` what
it promises. Then trace the code and try to break the promise:

- inputs at the limits: empty, zero, negative, nil, duplicate, very large, or not in the expected order
- a failure after each step that has an effect: what was already done, and what does a retry do
- two requests at once, on one replica or on two, and a request during startup, a config change or shutdown
- state that outlives the request, such as a cache, a map, a row or a timer, when what it describes changes
- what callers assume, and what the code assumes of the microservices that it calls, against what they really do

A suspicion is not a finding. Verify it by tracing the full path to the wrong result, or with a temporary test, and drop it
if it does not hold. If it cannot be tested here, such as for lack of a database server, mention it in the report only. Say
in the finding which inputs or events lead to which result.

Dropping a suspicion takes as much proof as recording it. A library can hide a problem from a test, as Go's HTTP client does
with a header that HTTP/2 forbids and other clients refuse, so look at what is really sent or stored, or try another client.

#### Step 4: Framework Compliance

Read `references/framework-compliance.md` and apply each of its checks to the hand-written `.go` files.

If the microservice has tasks or workflows, also read `references/workflow-internals.md` and apply each of its checks to
the graphs and tasks.

#### Step 5: Test Quality

Review all `*_test.go` files in the microservice directory (commonly just `service_test.go`, but tests may be split across multiple files):

- Does each integration test check an observable result or state change? Flag a test that calls a feature but checks
  nothing, and one that sets up by hand what the behavior under test should do, rather than driving it through its
  entry point, such as an endpoint, an inbound event or a config change.
- Would the tests notice if the code broke? Change what a test should pin in a copy of the file, such as by dropping a
  field that is stored, and run the tests with `go test -overlay`, which does not touch the file itself. The tests must pass
  without the change, and a failure counts only if it is that of a check on what changed, and not that of the build or of
  the setup. Report what no test catches.
- Are failure paths and boundaries tested, not only the success path? Where a probe would settle whether an untested
  case works, write a temporary test and run it.
- Does each integration test initialize a proper `application.New()` + `RunInTest(t)` harness?
- Are downstream dependencies mocked? Flag tests that would fail if a real downstream microservice is unavailable.
- Is `mock_test.go` present and unmodified? It is generated by `cmd/genservice` and should not be edited by hand. Flag any microservice that lacks it or whose `TestXxx_Mock` lives in `service_test.go` instead.
- Are top-level test functions run with `t.Parallel()`? A missing `t.Parallel()` is acceptable if the same line is preceded by a comment of the form `// No parallel: {reason}` explaining why.
- **Mock handler quality** - do mock handler functions in `MockXxx` calls exercise the feature in a meaningful way, or do they return zero values unconditionally? Flag mocks that always return the same constant regardless of inputs, as these may mask bugs in the caller.
- **HINT scaffold comments** - `/* HINT: ... */` or `// HINT: ...` blocks in test files are intentional placeholders for future work. Do not flag their presence.

#### Step 6: Spec Consistency

Review `definition.go` itself:

- Does every `define.*` var have a meaningful godoc (it becomes the description), not placeholder text?
- **Config defaults in range** - for each `define.Config` with both a `Default` and a range `Validation`, verify the default falls within the declared range.
- **Dead metrics** - for each `define.Metric`, check that the generated `svc.IncrementXxx` / `svc.RecordXxx` recorder is actually called somewhere in the hand-written code. Flag metrics that are declared but never recorded.
- **Metrics coverage** - are this microservice's key operations (payments, user actions, external API calls, expensive computations) instrumented with a counter, gauge, or histogram? Flag important operations that carry no metric.
- **Histogram buckets** - for each histogram metric, are the `Buckets` appropriate for the expected value range? Flag buckets that cannot cover the real distribution (e.g. latency buckets maxing out at 10ms for an operation that routinely takes seconds).

#### Step 7: Code Quality

Read `references/code-quality.md` and apply each of its checks.

#### Step 8: Simplification

Look for code that could be removed, and not for code that could be written differently:

- code that nothing reaches, parameters and fields that nothing uses, and options that have only one value
- an abstraction with a single use, or a layer that only passes calls on
- logic that is repeated, or that the framework, the standard library or a helper in the project already provides
- handling of cases that cannot occur, and state that could be derived from other state
- a mechanism that costs more than the problem it solves

Such a simplification is a finding only if it removes code or a concept and keeps the behavior for any caller, and not only for
the framework: a nil check of an exported function can spare another caller a panic. Say what it removes.

Then look one level up, for what works as intended but may not be worth its machinery. Ask of each feature, config, option and
mechanism:

- What does it cost? Count its code, tests, state, goroutines and special cases, and the prose that it takes to explain it.
- Who uses it? Say where you searched before you write that nobody does.
- What would be lost without it, who would notice, and what would they do instead?
- Is there a much simpler version that keeps most of its value?

Such a finding changes behavior, so its status is always `Needs a decision`, with the cost, the loss and a
recommendation. Raise it only if it answers the reason that `CLAUDE.md` gives for the mechanism: being complicated is
not enough. For a security control, name the attack that would become possible, and who else guards against it. If
`CLAUDE.md` gives no reason, say so in the finding: if the user decides to keep the mechanism, their reason belongs
there. A few that are well argued are worth more than many, and none is a legitimate result. In the report, list what
you considered and kept, with the reason.

#### Step 9: Security

- **Missing `requiredClaims`** - do endpoints that handle sensitive operations (mutations, private data, admin actions) specify `requiredClaims`? Use the Ports table in `.claude/rules/microbus.md` to find reachable routes, including `:0` routes, `:444` in `LOCAL`, and ports in `AllowedInternalPorts`. Flag endpoints that appear sensitive but lack authorization. Do not flag `:666` trust-root endpoints for missing `requiredClaims`, which they must leave empty. Instead confirm that each `:666` endpoint meets the trust-root threshold in `.claude/rules/microbus.md`, and flag one that does not: a sensitive endpoint placed on `:666` would otherwise escape this check.
- **Stale issuer predicates** - flag `iss=~"access.token.core"` (or `iss==`) predicates inside `requiredClaims` as redundant. Issuer verification is enforced at the framework layer via JWKS pinning, so these predicates have no effect and just add noise. Recommend removal.
- **Unmarked secrets** - do config properties whose names suggest a secret value (e.g. `Key`, `Password`, `Token`, `Secret`, `APIKey`) have `secret: true` in the manifest?
- **Input handling** - are user-supplied path/query/body values validated before use? Flag direct use of user input in file paths, SQL strings, or HTML output without sanitization.
- **Multi-tenant isolation** - for SQL microservices that scope data by tenant, every `WHERE` and `JOIN ON` clause on tenant-scoped tables must include the tenant predicate. Bare queries without a tenant filter are cross-tenant data leaks. Distributed cache keys for tenant-scoped data must include the tenant ID in the key, otherwise cache hits cross tenants.
- **Sensitive data in logs** - grep `LogInfo`/`LogWarn`/`LogError`/`LogDebug` calls for arguments named or containing `password`, `token`, `secret`, `apiKey`, `authorization`, `email`, `ssn`. Flag direct logging of values from config properties marked `secret: true` in the manifest.

#### Step 10: Documentation

- **`CLAUDE.md`** - does the file contain meaningful content beyond the H1 hostname heading? Is the design rationale captured (the *why*, not just the *what*)?
- **Accuracy** - do the godoc, `CLAUDE.md` and the `jsonschema_description` tags match what the code does, such as defaults, limits, errors and examples? If they differ, work out which of the two is wrong before you file the finding.
- **`PROMPTS.md`** - if present, does it accurately describe how to reproduce the microservice in its current form?
- **Complex logic** - are non-obvious algorithms, business rules, or workarounds explained with inline comments? Flag complex blocks that are hard to follow without explanation.
- **TODO/FIXME** - grep the code for `TODO`, `FIXME`, `HACK`, `XXX` comments. Flag any that indicate unfinished work.

#### Step 11: API Design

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

#### Step 12: Performance and Data Access

Read `references/data-access.md` and apply each of its checks that is relevant. Most are for SQL-backed microservices.

#### Step 13: Run Vet and Tests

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

#### Step 14: Record the Findings

Record the findings as the rules describe: private ones, such as those about security, in `TODO.local.md`, and the others in
`TODO.md`. Skip this step if the user asked not to record the findings.

- Record only what you verified against the code and what someone would plausibly act on.
- Do not record again what an entry already covers. Correct the entry if it is incomplete.
- Check, as the rules describe, each entry that no longer holds, and each with the status `Fixed on <branch>`.
- Set the priority of a missing test by the harm of the bug that it could let through, which is seldom a P0 or a P1.

#### Step 15: Produce the Report

Compile the findings into a report. For each category (Steps 2 to 13) list its findings, the highest priority first, each
with its ID, priority, location and a recommendation. Include the findings that were already known, marked as such, with
their status if it is not `Open`. List a finding once, under the category that fits it best, and the nits after the
categories. Omit categories with no findings, but mention them as passing in the summary.

```md
# Microservice Review: {hostname}

## Summary
Brief description of the microservice, what was reviewed, and overall assessment.
Note categories that passed without issues.

## Correctness
- KXQDM [P2] `service.go:274` ... Recommendation: ...

(repeat for each category that has findings)

## Nits
- PWTHB [P3] ...

## Not Verified
Suspicions that could not be tested here, and what it would take. Omit this section if there are none.

## Conclusion
Prioritized action items.
```

A review that finds little is a good result. Do not lower the bar to fill the report.

Suggest the `fix-microservice` skill to fix the findings.
