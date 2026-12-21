---
name: review-architecture
description: Reviews the architecture of a Microbus system across its microservices, such as their boundaries, dependencies, data ownership, workflow composition and edge security. Use when the user asks for an architectural or system-wide review. For a single microservice use review-microservice.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: This review covers only cross-cutting, cross-microservice concerns - the relationships between
microservices and properties of the system as a whole. Anything that can be fully judged from within a single
microservice directory (framework compliance, per-endpoint security, code quality, test coverage, per-service
documentation, data-access performance, and a graph's own internal correctness) is out of scope here. Those checks
belong to the `review-microservice` skill. Do not duplicate its findings - when a per-service concern surfaces,
note it belongs to a per-service review and move on.

**CRITICAL**: Perform this review sequentially in the current context. Do NOT launch subagents to parallelize the
steps unless the user explicitly asks to run the review concurrently or asks for a faster review.

## Workflow

Copy this checklist and track your progress:

```
Architectural review:
- [ ] Step 1: Build the system map
- [ ] Step 2: Service boundaries and data ownership
- [ ] Step 3: Dependencies and coupling
- [ ] Step 4: Cross-service API consistency
- [ ] Step 5: Cross-service data consistency
- [ ] Step 6: Workflow composition
- [ ] Step 7: Edge and system security
- [ ] Step 8: System operations
- [ ] Step 9: Documentation and observability
- [ ] Step 10: Record the findings
- [ ] Step 11: Produce the report
```

#### Step 1: Build the System Map

Read `main/main.go` (or the bundle entry point) for the microservices it adds and their startup groups. Record each
microservice's `general.hostname`, `general.description`, exposed routes, events, and configs from `manifest.yaml`.
Read `CLAUDE.md` for design rationale, the open findings of the project, which `.claude/rules/todo.txt` says where to
find, and the active app config for runtime settings.

Trace caller-to-callee edges, event hooks, SQL access, and HTTP egress from the current Go source code. Generate a
starting diagram from the project root and use the actual bundle path if it differs from `main/main.go`.

```sh
topology_path=$(mktemp "${TMPDIR:-/tmp}/microbus-topology.XXXXXX")
go run github.com/microbus-io/fabric/cmd/gentopology --bundle main/main.go --out "$topology_path"
```

Check the generator's warnings and follow the source code for dependencies it may omit, including microservices
outside the bundle, host overrides, raw bus calls, and workflow calls. If a checked-in topology exists, compare it
with the current inventory before relying on it.

Use the inventory for the remaining checks and for choosing immediate neighbors in a change review. Document
any dynamic target whose destination cannot be resolved from the source code.

#### Step 2: Service Boundaries and Data Ownership

Evaluate how responsibility and data are divided across microservices. Every check here needs a view of two or more microservices at once - it cannot be made from inside one directory.

- **Separation of concerns** - does each microservice own a single, well-defined domain? Flag microservices whose description suggests multiple unrelated responsibilities.
- **Right-sized microservices** - are they too granular (nano-services adding unnecessary network hops) or too broad (a distributed monolith with many unrelated endpoints)?
- **Cohesion across the system** - is related functionality grouped together, or scattered across microservices? Are there endpoints that would be better placed in a *different* microservice than the one hosting them?
- **Encapsulated persistence** - does any microservice access another's database, share tables via foreign keys or JOINs, or make assumptions about another's schema? Grep for SQL statements and check import paths to verify.
- **Encapsulated external APIs** - is each external API (third-party web service, cloud provider, etc.) wrapped in its own dedicated microservice, as evidenced by Go call sites and the source-derived topology? Flag an upstream microservice that reaches an external API directly (grep for `http.NewRequest` or `http.Get`) instead of going through a dedicated wrapping microservice and the HTTP egress proxy. The per-microservice grep for direct HTTP is a `review-microservice` concern; here the question is whether the external dependency deserves its own encapsulating microservice.
- **Hostname conventions** - do hostnames follow the framework's dotted lowercase convention and stay unique across the app? Are core microservices on `.core` and application microservices on an appropriate domain?
- **Data ownership clarity** - does each piece of data have exactly one authoritative owner (one microservice that owns the writes)? Flag data whose write authority is split or ambiguous across microservices.

#### Step 3: Dependencies and Coupling

Analyze the source-derived dependency graph from Step 1 and confirm each relevant edge at its call site.

- **Call cycles** - trace synchronous call dependencies, including indirect cycles and workflow calls that wait
  for a child, and flag any cycle. A dotted topology arrow shows event delivery from publisher to sink, not a call.
  Review event feedback loops separately for re-emission and duplicate processing.
- **Loose coupling** - do microservices interact only through their `*api` client stubs? Grep import statements in each microservice for imports of other microservices' packages. Flag any import of a sibling microservice's internal package (anything other than its `*api` package).
- **Fan-out** - does any single request cascade through many microservices? Trace call chains from ingress-facing endpoints. The framework enforces a max call depth of 64, but even chains deeper than 4-5 levels warrant scrutiny for latency and fragility.
- **Dependency direction** - do higher-level, domain-specific microservices depend on lower-level, generic ones - not the reverse? Flag infrastructure or utility microservices that depend on domain microservices.
- **Event pairing** - does every inbound event sink reference a valid outbound event from the event-source
  microservice? Resolve `inboundEvents.<handler>.package` to that microservice's API package. Read the sink's
  `define.InboundEvent.Source` in `*api/definition.go` to identify the selected event, then match it in the
  event-source microservice's `outboundEvents`.
- **Appropriate use of events** - are events used for loose coupling where appropriate (e.g., notifications, cache invalidation, cross-domain reactions), rather than forcing direct downstream dependencies? Conversely, are events misused where a direct call would be simpler and more reliable (e.g., request/response flows shoehorned into events)?
- **Topology accuracy** - compare the diagram with actual client calls, event hooks, and workflow calls. An
  `*api` import can also supply types or constants. Report a dependency only when a call or subscription supports it.

#### Step 4: Cross-Service API Consistency

Examine the `functions`, `webs`, and `outboundEvents` sections across all manifests together. This step is only about consistency *between* microservices; per-endpoint correctness (route kebab-case, port choice, method usage, signature shape, magic HTTP args, pagination on a given endpoint) is a `review-microservice` concern and is not repeated here.

- **Consistent contracts** - are naming, HTTP methods, routes, and error-handling patterns uniform across microservices? Flag inconsistencies in conventions, e.g. one microservice uses `Load` while another uses `Get` for the same semantic operation, or one returns `404` for absence while another returns an empty result.
- **Consistent error semantics** - are HTTP status codes used the same way across microservices? Is `404` always "not found" system-wide? Are 4xx-vs-5xx conventions applied uniformly?
- **Chatty cross-service APIs** - are there 1+N call patterns where one microservice loops over a singular operation on another instead of using a bulk endpoint? Read the `service.go` of upstream microservices to see how they call downstream clients, and flag opportunities for bulk operations that would collapse a cross-service loop.

#### Step 5: Cross-Service Data Consistency

Evaluate consistency strategies for data that flows between microservices. Per-microservice cache mechanics (distributed cache setup, invalidation, stampede protection) and a microservice's own migration-file safety are `review-microservice` concerns; here the focus is the cross-service data flow.

- **Consistency strategy** - is there an explicit choice between strong and eventual consistency for each cross-service data flow? Flag flows where the consistency model is ambiguous or implicit.
- **Cross-service data access** - when a microservice needs data owned by another, is the strategy appropriate? The three strategies are: on-demand querying via client stubs (strong consistency, higher latency), caching in a distributed cache with event-driven invalidation (eventual consistency, volatile storage), or denormalization into local tables (eventual consistency, durable storage). Flag mismatches between the chosen strategy and the consistency requirement.
- **No distributed transactions** - are there implicit distributed transactions where multiple microservices are mutated in sequence without compensation or saga logic? Flag operations that partially succeed across microservices with no rollback path.
- **Event ordering** - do event sinks assume events arrive in a particular order? In a distributed system, events can arrive out of order or be delivered more than once. Flag handlers that depend on sequencing (e.g., "created" before "updated") without explicit ordering logic or idempotency guards.

#### Step 6: Workflow Composition

Skip this step if no microservice has `tasks` or `workflows` in its `manifest.yaml`. A single graph's internal correctness (fan-in reducers, its own subgraph state hygiene, LLM tool-exposure shape, task idempotency, long-running-task handling, and per-microservice foreman call-site anti-patterns) is a `review-microservice` concern. This step covers only what needs a system-wide view.

- **`main.go` wiring** - if any workflow calls an LLM, verify `foreman.core`, `llm.core`, and an LLM provider (e.g. `claudellm.core`) are all added to `main/main.go`. Even a non-LLM workflow needs `foreman.core`. Flag a `foreman.core` that is not in a group of its own, after the microservices that host tasks and before the ingresses. The workflow compiles without them, but its flows wait for the missing microservice, for up to the foreman's `RedeliveryHorizon` (96 hours by default) when it hosts a task, and otherwise fail at runtime with an `ack timeout` on whichever endpoint is missing.
- **Launcher-vs-provider separation** - a `foremanapi.Run`/`Create` launch site is cleanest in a microservice separate from the workflow's *provider* (the microservice hosting the tasks). Evaluate where launches live across the system: a microservice that both provides a workflow and exposes a pass-through `Run<Workflow>`/`<Workflow>Status` endpoint on it is coupling the provider to the foreman - the code that triggers a workflow should call the foreman directly. The same microservice launching its own workflow is acceptable when it genuinely owns the *triggering event* (its own ticker, an inbound event sink, or a UI/webhook action). Flag concentration of launch logic in the wrong tier.
- **Cross-service subgraph boundaries** - when a workflow in one microservice invokes another microservice's workflow via `flow.Subgraph(otherflowapi.OtherFlow.URL(), input)`, check that the calling task builds the callee's input under the callee's field names and merges back only what it needs from the result. A cross-service subgraph where the parent stores `userQuestion` but the callee reads `prompt`, and the calling task passes its own field names through unmapped, is a boundary smell that only a two-microservice view reveals.

#### Step 7: Edge and System Security

Review the authentication and authorization posture of the system as a whole. Per-endpoint `requiredClaims` correctness, stale `iss` predicates, unmarked secrets, and input validation are `review-microservice` concerns; this step covers the edge and the trust-root tier.

- **Authentication at the edge** - is the HTTP ingress proxy configured with authorization middleware that validates bearer tokens and exchanges them for access tokens? Check the HTTP ingress setup in `main/main.go` and its configuration.
- **Trust-root tier isolation** - inventory every `:666` endpoint and the bundles that call it. Flag any new or
  surprising `:666` endpoint or caller, since each one expands the trust-root tier, and flag any `requiredClaims`
  on a `:666` trust-root route. Verify that NATS `PUB` access is restricted to explicitly trusted callers. Check
  process placement because in-process short-circuit calls bypass the broker ACL. Keep untrusted microservices
  out of processes hosting trust roots. Verify that ingress blocks `:666` and `:888` and that
  `AllowedInternalPorts` contains only intended destinations.
- **System-wide authorization coverage** - use the Ports table in `.claude/rules/microbus.md` to identify
  externally reachable routes, including `:0` routes and the additional ports reachable in `LOCAL`. Flag
  sensitive operations or use of stored credentials on those routes when no `requiredClaims` gates them.
  Defer the claims-expression audit to `review-microservice`.

#### Step 8: System Operations

Evaluate deployment and composition properties that depend on the whole application:

- **Startup group ordering** - in `main/main.go`, are microservices added in the correct startup group order, each starting after its dependencies? Verify against the dependency graph from Step 3.
- **Application composition** - is every microservice the dependency graph reaches either added to this bundle with `app.Add` in `main/main.go`, or deployed separately on the same bus? For a separately deployed dependency, verify its deployment wiring (its own bundle, shared plane and NATS credentials) rather than flagging it as missing; flag a dependency that is in neither. Is the HTTP egress proxy present if any microservice makes web requests? Are `foreman.core`/`llm.core`/providers present when workflows need them (cross-check with Step 6)?
- **Version tracking** - when a microservice's `*api/definition.go` has changed, is its `Version` const incremented? Stale versions across the app hamper rollout coordination.

Per-microservice operational concerns - resource lifecycle symmetry, ticker intervals, embedded-resource placement, config defaults and validation, and test coverage - are `review-microservice` concerns and are not audited here.

#### Step 9: Documentation and Observability

Assess whether the *system* is understandable and observable as a whole. Per-microservice `CLAUDE.md`/godoc quality, dead metrics, non-framework logging, error tracing, and histogram buckets are `review-microservice` concerns.

- **System documentation** - from the inventory, flag microservices with missing, empty, or boilerplate-only `CLAUDE.md`, and note whether the manifests collectively give a coherent picture of the system. Deep per-file documentation audits belong to the per-service review.
- **Manifest description completeness** - do the `description` fields across manifests give a reader enough to model the system without reading code? Flag microservices whose exposed features are described in placeholder terms.
- **Cross-service trace continuity** - is `ctx` propagated across microservice boundaries so distributed traces stay connected? Flag any call site that starts a new `context.Background()` before a downstream call. Within-microservice context propagation is a per-service concern.

#### Step 10: Record the Findings

Read `.claude/rules/todo.txt`, and record each finding as it describes: in the directory whose code its fix changes, or the
nearest one that contains them all if it changes several, and in `TODO.local.md` if it is private, such as one about
security, or otherwise in `TODO.md`. Record only what you verified and what someone would plausibly act on, and not what an
entry already covers. Skip this step if the user asked not to record the findings.

#### Step 11: Produce the Report

Compile the findings into a report. For each category (Steps 2 to 9) list its findings, the highest priority first, each
with its ID if it was recorded, its priority, the microservices involved, its location and a recommendation. Include the
findings that were already known, marked as such, with their status if it is not `Open`. Omit categories where no issues were found, but mention them in
the summary as areas that passed review.

```markdown
# Architectural Review

## Summary
Brief overview of the system, number of microservices reviewed, and high-level assessment.
Note categories that passed review without issues.

## Service Boundaries and Data Ownership
- KXQDM [P2] `service.go:274` of `order.example` ... Recommendation: ...

(repeat for each category that has findings)

## Private Findings
The IDs of the findings that are only in `TODO.local.md`, which nobody else sees, and a suggestion of where to file them.
Omit this section if the project keeps all its findings there.

## Conclusion
Overall assessment and prioritized action items.
```

Present the report to the user.
