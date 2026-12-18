---
name: review-microservice
description: Reviews a single Microbus microservice for completeness, framework compliance, code quality, security, tests, documentation, API design and data access. Use when the user asks to review or audit a microservice.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Report findings only about the microservice you are asked to review. Read framework code, and the callers
of its endpoints, where they decide how it behaves, but do not review other microservices: system-wide findings belong
to `review-architecture`.

**CRITICAL**: Perform this review sequentially in the current context. Do NOT launch subagents to parallelize the steps unless the user explicitly asks to run the review concurrently or asks for a faster review.

**Naming convention used in this skill**: `service.go` refers collectively to all hand-written `.go` implementation files in the microservice directory (excluding `intermediate.go`, `mock.go`, and test files). `service_test.go` refers collectively to all `*_test.go` files. In most microservices these are single files, but they may be split across multiple files in rare cases. Step 1 identifies the actual files; subsequent steps use these shorthand names.

## Workflow

To review a change rather than a whole microservice, use `review-changes`, which runs this skill on each microservice
the change touches.

The checks of Steps 3, 6 and 10 are in files under `references/` in this skill's directory. Read each file when you reach
its step, and do not review the step from memory.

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

Read `references/framework-compliance.md` and apply each of its checks to the hand-written `.go` files.

If the microservice has tasks or workflows, also read `references/workflow-internals.md` and apply each of its checks to
the graphs and tasks.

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

Read `references/code-quality.md` and apply each of its checks.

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

Read `references/data-access.md` and apply each of its checks that is relevant. Most are for SQL-backed microservices.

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
