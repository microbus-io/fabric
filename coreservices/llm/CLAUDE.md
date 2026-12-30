# llm.core

## Agent Instructions

This microservice implements agentic workflows. See `.claude/rules/workflows.txt` for the conventions.

## Design Rationale

### Conversation Item Model

`Chat`, `Turn`, and the workflow tasks carry the conversation as an ordered, append-only `[]llmapi.Item` log. An `Item`
is a discriminated union - `message`, `tool_call`, `tool_result`, or `reasoning` - mirroring OpenAI's Responses "items"
model, which is the neutral shape every provider translates to and from its native wire format. Do not fold the tool
calls and the reasoning into fields of a message: that cannot represent the order of interleaved reasoning and tool
calls, which a provider needs back. A tool call and its result are separate items correlated by `CallID`; reasoning is a
distinct item that a provider round-trips for continuity (see each provider's CLAUDE.md). `Turn` returns the assistant
turn as `[]Item` (reasoning, message, and tool_call items in order); `Chat`/`ChatLoop` return the full accumulated
`[]Item` conversation.

### Provider and Model Resolution

`Chat` (and the `ChatLoop` workflow) accept `provider` and `model`, but neither is required:

- **`provider`** is a provider microservice hostname; empty or `"any"` triggers resolution. **`model`** is a
  capability-tier alias (`fast`/`default`/`smart`, exported as `llmapi.ModelFast`/`ModelDefault`/`ModelSmart`), a
  provider family alias (`claude-opus-latest`, `gpt-terra-latest`, ...; a bare word such as `opus` is not one), or a concrete model name; empty defaults to `"default"`.
- **Model is still a cost choice** (Opus is ~100x the cost of Haiku), so it stays visible at the call site - but as a
  portable *tier* rather than a vendor-specific string, so an example runs on whatever single provider a user
  configured. There is no `DefaultProvider`/`DefaultTier` config: an llm.core-side default would hide the cost knob
  the tier is meant to expose.

**Resolution is a DNS-like lookup over an outbound event, owned entirely by llm.core.** `resolveProvider` (in
`service.go`) fires the `OnResolveProvider(model) (ok bool)` outbound event; each real provider sinks it (a static
`define.InboundEvent`) and answers `ok = APIKey configured && resolveModel(model) != ""` - it says yes only if it
holds a key and its own catalog recognizes the alias/name. llm.core reads each `ok` responder's **verified** hostname
from the response frame (`frame.Of(resp.HTTPResponse).FromHost()`, spoof-proof per the connector) and picks one at
random. The event subject *is* the enumeration, so there is no provider registry or hostname list; a provider opts in
purely by wiring the inbound event. Resolution runs **once per call** and is not cached, since a cache of
`model -> providers` would go stale when a provider gets a key or a new catalog. In the `ChatLoop` workflow the same
resolution happens in `InitChat`, which persists the resolved provider/model into flow state so the whole loop
dispatches to one provider and the step is retryable.

**llm.core never maps model names.** It forwards the alias/name unchanged; each provider's `Turn` resolves it to a
concrete model (`resolveModel`: alias -> concrete, known-prefix -> passthrough, else the raw string is passed through
on the explicit-provider path). This keeps the vendor catalog knowledge in the provider that owns it.

**No automatic simulated fallback.** If no provider answers `ok`, `Chat` returns `503` ("no LLM provider configured
for model") rather than silently degrading. The simulated `chatbox.example` provider deliberately does **not**
subscribe to `OnResolveProvider`, so it never participates in `"any"` resolution and can never absorb production
traffic; it is reachable only by explicitly pinning `provider="chatbox.example"`.

**Stickiness is caller-pin.** `Chat` returns the resolved host in `ChatOut.ResolvedProvider`; a stateful caller can
pass it back as `provider` on the next call to guarantee the same provider across a multi-call conversation.
Within a single `Chat`/`ChatLoop` call the provider is always fixed (resolved once, up front).

There is no typed model-constant catalog: a per-provider const list for a quarterly-rotating external catalog churns
forever if kept current and rots if frozen. Each provider builds its table of aliases at run time from the models that
its API lists.

### `Turn` on `llm.core` is a stub

The `Turn` endpoint is part of the contract that provider microservices implement. `llm.core` itself is not a provider - calling its `Turn` endpoint returns 501. Use `llmapi.NewClient(svc).ForHost(<providerHost>).Turn(...)` to invoke a specific provider directly, or use `Chat` for the conversation loop.

The endpoint stub is registered (rather than removed) because `llmapi.Turn.URL()` is referenced elsewhere as the canonical form of the contract.

### Tool Resolution

The public `Chat` endpoint takes `[]string` of endpoints, each its method and canonical URL (e.g. `calculatorapi.Arithmetic.MethodURL()`). At chat time `InitChat` fetches each host's `:888/openapi.json` in parallel (the connector's built-in handler, reached via `controlapi.NewClient(svc).ForHost(host).OpenAPI(ctx)`) and resolves the requested method and URL against the document's port-qualified path keys to build `[]llmapi.Tool` - capturing operation name, description, request-body JSON Schema, method, URL, and feature type. Authorization piggybacks on the OpenAPI fetch: the handler omits operations the caller's actor cannot satisfy. Resolution is strict. A tool URL with query arguments fails with a `400`, `query arguments not allowed in tool URL`: the request would carry them as fixed values that override whatever the LLM passes for the same argument, while the tool schema still offers that argument to the LLM. A tool URL with no operation in the document (unauthorized, unknown, or an outbound event) fails with a `400`, `no openapi entry for tool URL`, and one whose feature type is not `FeatureFunction`/`FeatureWorkflow` fails with a `400`, `unsupported feature type`: a task is a step of a workflow, and the document has no schema for the input of a web handler, so nothing would tell the LLM what to send. So does one whose request body is a list or a scalar, with `tool input is not an object`, since the arguments of a tool call are always an object. The provider does not get the OpenAPI document, so `toolschema.Input` resolves every reference of the schema into it, as it does for the MCP portal (see the portal's notes). Each of these errors fails `Chat`, or `InitChat` and with it the `ChatLoop` flow, before the first turn. Failing loudly beats handing the LLM a quietly shorter tool list than the caller asked for.

A tool is named by its method as well as its URL, since the endpoints of a REST API share one URL: by the URL alone, a
caller that asks for the one that loads a record would hand the LLM the one that deletes it too. A URL without a method
stands for `ANY`, and `ANY` for `POST`, as the document lists a function or a workflow that takes any method. Do not have
such a URL take the method of the only endpoint at its route instead: the document leaves out those that the claims of
the caller do not allow, so the same call would work for one caller and fail for another with more claims.

Tool names are made unique during resolution: the operation name followed by an underscore and a 12-digit hex hash of
the method and canonical URL (the document's path key without the leading slash), e.g. `Arithmetic_770e749299d7`.
Feature names are unique only within a microservice, so this lets callers concatenate URLs across multiple `*api`
packages without collision, and a tool's name never depends on which other URLs share the call. Hashing the canonical
URL also gives an endpoint the same name however the caller spelled its URL, and the same name the MCP portal gives it,
whose notes explain the length of the name and of the hash. The tool's
description is the operation's description, the endpoint's godoc. A URL repeated in the list resolves to the same name
and is included once. Two different operations under one name fail the call with an error that names both, for the
same reason resolution is strict elsewhere: the LLM would otherwise get a shorter tool list than the caller asked for.
The check guards against silence rather than against a likely event: among n operations whose names trim to the same
prefix, the odds of a collision of the 48-bit hash are about n^2/2^49.

The internal `ChatLoop` workflow and `InitChat`/`ExecuteTool` tasks carry already-resolved `[]llmapi.Tool` between steps via flow state - only the caller-facing `Chat` shape is `[]string`. `ExecuteTool` branches on `Tool.Type == FeatureWorkflow` to dispatch workflow tools as dynamic subgraphs; all other types go through a direct bus call.

`Tool.QueryArguments` tells that call which arguments to send in the query: those of the path and the query of a function with an
`httpRequestBody`, whose body has no place for them. They are resolved with the rest of the tool, since `ExecuteTool` does not have
the OpenAPI document. The notes of the MCP portal explain why the call leaves the path empty.

### Token Usage Tracking

Each provider's `Turn` populates `llmapi.Usage` with input/output/cache-read/cache-write tokens, the resolved model identifier, and `Turns: 1`. `Chat` aggregates per-turn usage via `Usage.Add` and returns the aggregate alongside the messages. The `LLMTokens` counter metric (Prometheus name `microbus_llm_tokens_total`, labeled by `provider`, `model`, `direction`) is emitted from `logCompletion` for each turn so cost-by-model dashboards work out of the box.

**Why not the OTel GenAI semantic convention?** The OTel GenAI spec defines a standard metric `gen_ai.client.token.usage` (histogram) with attributes `gen_ai.token.type`, `gen_ai.system`, `gen_ai.request.model`, etc., which off-the-shelf APM dashboards (Datadog, Grafana, Honeycomb) recognize. Do not adopt it in place of the counter, because:

- It requires a histogram (higher cardinality and storage cost than a counter) for what is fundamentally a cumulative measurement.
- The `gen_ai.system` attribute requires a hostname-to-vendor mapping (`claude.llm.core` -> `"anthropic"`, etc.) that doesn't exist natively in Microbus and would couple `llm.core` to the set of known providers.
- The spec doesn't yet standardize cache read/write tokens, which are first-class in `Usage`.

If/when external GenAI dashboard compatibility is needed, the OTel metric can be emitted in parallel as a second metric - both can coexist. The `Usage` struct already carries everything needed; only the attribute key mapping and a histogram emission would be added in `logCompletion`.

`ChatLoop` workflow accumulates usage in flow state via `ProcessResponse` (which `Add`s the per-turn `turnUsage` into the running `usage` key) and exposes `items` and `usage` as declared workflow outputs.

### Tool-Call Tracking

The `ToolCalls` counter (OTel name `microbus_llm_tool_calls`, queried in Prometheus as `microbus_llm_tool_calls_total`), labeled by `tool_url`, `tool_type`, and `outcome`, records one increment per resolved tool invocation. `tool_type` is the resolved feature type (`function`/`workflow`); `outcome` is `ok` or `error`.

It is emitted at the two places a tool actually resolves, so the live `Chat` Go loop and the `ChatLoop` workflow are both covered without double counting (a given tool call runs through exactly one path):

- **Direct bus tools** (`executeTool` in `tools.go`) - used by the live `Chat` loop for every tool and by the `ExecuteTool` task for non-workflow tools. `executeTool` folds transport errors and `>=400` responses into the tool-result JSON (returning a nil Go error so one bad tool doesn't fail the whole chat), so the outcome can only be read *inside* `executeTool`; a deferred increment flips to `error` on any of those failure branches. The `tool not found` early return is not counted (it has no URL to attribute).
- **Workflow tools** (the `ExecuteTool` task's subgraph branch) - counted on resolution, never on the park. `flow.Subgraph` yields (parks) on the first call and re-enters on the child's terminal state; the increment fires on re-entry (`ok`) or on a subgraph error (`error`), so a parked-but-not-yet-finished tool is not counted until it actually settles.

This is the tool-use signal; it is distinct from the engine's `dwarf_steps_executed_total` (which does not tell a tool call from any other step) and the connector's generic `microbus_client_*` downstream metrics.

### A failed tool is a result, not a failure of the conversation

A tool that fails, a workflow included, or whose name the model got wrong, gives the model a result of `{"error": ...}`,
which it can act on, such as by correcting the arguments or the name. Failing the conversation would lose the turns that
were already paid for. A model that keeps calling a wrong name is stopped by the limit of tool rounds. `ExecuteTool` does
not tell the cancellation of the conversation apart from a failure of its workflow, since the engine ends a cancelled flow
whatever the task returns.

### A failed tool is described to the LLM without internal details

The provider of an LLM is outside the application, so in LAB and PROD `executeTool` gives it the message of a tool's
error by the same rule as the MCP portal, `utils.ToolError`: whole for a 4xx, which tells the model what to correct, and
the standard text of the status otherwise. A response that a tool writes itself with a status of 400 or more is passed
on as it is, since it is the tool's answer and not an internal error.

### A conversation that is cut off is not a failed tool

When `llm.core` shuts down while a tool runs, the `ctx` of `ExecuteTool` is cancelled, and the call of the tool fails with
it. `executeTool` returns that as an error, with which the connector marks the task as `severed` and the foreman runs it
again. Do not make it a result: every deploy would tell the LLM of tools that failed, and the conversation would go on from
there. `resolveProvider` returns the cancellation for the same reason, rather than that no provider is configured, which
fails the flow. The cost is that a tool can run twice, as after a crash, which the godoc of `ChatLoop` says. A tool that
runs out of time is a failure of the tool, which the LLM is told of: the connector ends the `ctx` of a task before the
foreman stops waiting for it, so the result still arrives.

### ChatLoop Workflow

The chat loop is `InitChat -> FirstLLM -> ProcessResponse -> forEach pendingToolCalls -> ExecuteTool -> NextLLM -> ProcessResponse`. Each round, ProcessResponse decides:

- If no tool calls are pending (the prior turn's `stopReason` was a completion: `end_turn`,
  `stop_sequence`, or `refusal`), it calls `flow.Goto(workflow.End)` to exit the loop. The forEach
  transition is skipped. A truncation / pause_turn / unknown `stopReason` never reaches
  `ProcessResponse`: `CallLLM` fails the step before that, so the workflow's `OnError` route (if any)
  handles it.
- A tool call counts only in a turn that stopped with `tool_use`. A provider that refuses a turn after a tool call withdrew
  the call, maybe with incomplete arguments, so it is not run. It gets a result that says so (`skippedToolCalls`), since
  providers refuse a conversation that holds a call without a result. Do not remove the call instead: a reasoning item
  that came with it is refused without it. `requestedToolCalls` applies this for `Chat` too. It takes
  the calls of the one turn, wherever its text is, since a model may write text after a call.
- Otherwise the forEach fans out one ExecuteTool per pending tool call. On the last permitted round
  (`toolRounds+1 >= maxToolRounds`) ProcessResponse also sets the ambient `finalCall` flag, so the next
  `CallLLM` offers no tools and the model must return a text answer instead of the loop ending on
  dangling, unexecuted `tool_use` items. This mirrors the live `Chat` loop's post-limit "one final call
  without tools". If the model stops that turn to use a tool nonetheless, the conversation fails with a `502` in
  both, since it has no answer. The `toolRounds >= maxToolRounds` done-check is a
  failsafe against an unbounded loop.

**`CallLLM` is the sole writer of `items`, and only `toolResults` is folded at the fan-in.** Each forEach branch
(`ExecuteTool`) writes its own single `ToolResult` to `toolResults`, and the append reducer concatenates them at
`NextLLM`. `CallLLM` then folds the assembled `toolResults` into the conversation, clears the key (so that the next
round's fan-in does not add to this round's results), calls the provider, and writes the whole conversation back to
`items`. A write replaces its field, so `CallLLM` must return the history along with the new turn. The engine stores
only the items that the write added, not the full list at every step. The rate-limit retry path in `CallLLM` returns
`items` as they were, since a nil would delete the conversation, and leaves `toolResults` in place to be re-folded on
re-dispatch. No branch writes `items`. Its append reducer is there for `Continue`: a `Continue` of a completed
`ChatLoop` flow adds the `items` it is given to the conversation.

`FirstLLM` and `NextLLM` are two graph positions sharing one task URL (`CallLLM`). `FirstLLM` is the initial sequential call after `InitChat`; `NextLLM` is the fan-in nexus that closes each per-round tool cohort. The split is forced by the lineage validator: a fan-in target requires a stack frame to pop, so the initial entry (which has no frame) cannot also be the fan-in. Both nodes dispatch to the same task; the foreman runs `CallLLM` once at each visit. See `exampleservices/creditflow` for the same pattern (the `ReviewJoin` / `ReviewCredit` split).

`ExecuteTool` dispatches a workflow tool via `flow.Subgraph(def.URL, input, &out)`, which returns `(yield, err)`. On
the first call it yields (the foreman parks the step and runs the child); on re-entry it returns the child's failure, or
fills `out` with its final state, which `ExecuteTool` wraps into a `tool_result` and returns as its single-element
`toolResults` output (merged into the `toolResults` state key by the append reducer). Re-entry is detected purely by
`flow.Subgraph`'s `yield`, so no state field or snapshot-diff tracks it.

Only the fields that the workflow declares pass between the LLM and the child: those of its `In` struct from the arguments,
and those of its `Out` struct to the result. The state of a flow takes any field, so without this a model, or a text that
steers it, could set from the start a field that one task sets for another, such as `approved`, and whatever the child
leaves in its state would go to the provider, which is outside the application. The structs are the interface that
`NewSubgraph` enforces too, and a function's do the same for a function tool. The names come from the `InputSchema` and the
`OutputSchema` of the tool.

A tool can return an `Attachment`, such as an image. `ToolResult.Output` is text, in which a model would read the base64 as
characters rather than see the image, so `toolResult` moves each one to `ToolResult.Attachments`, named after the result that
it came from unless the tool named it. The providers send each after its name.

A tool does not know which provider its result goes to, so a media type that the provider does not take in a tool's result
is not an error: the model is told of it in a note, such as `voice: audio/wav, not shown`, or with the address of one that
has a `URI`. An attachment of a message, which the caller chose for the provider, is refused with a `400` instead. Content
that is broken, such as a damaged image or a dead link, is a bug of the tool. It is sent as it is, and the refusal of the
API fails the conversation. Do not hide it from the caller with a note.

**The live `Chat` entry point does not use this workflow.** `Chat` implements the loop entirely in Go for the synchronous request/response case, and therefore rejects workflow tools with a `400`. A workflow is asynchronous, so running one inside a synchronous `Chat` call would implicitly turn it into a synchronous call bounded by the request's time budget; and running it at all would mean llm.core calling the foreman, inverting the dependency (the foreman drives llm.core's tasks, not the other way around). Posting the workflow URL directly is not an option either, since that returns the graph rather than running it. `ChatLoop` runs workflow tools as subgraphs, inside a flow the foreman already owns. `ChatLoop` is exposed as a workflow so it can be invoked via `foremanapi.Run` (or composed as a subgraph) when the caller wants the foreman's persistence, fork/resume, and observability for an LLM conversation. The graph is part of the API contract whether or not it's exercised by every test.

### Options Layering

`ChatOptions` (caller-facing) and `TurnOptions` (provider-facing) are deliberately separate types so each layer controls what it exposes. `ChatOptions` adds `MaxToolRounds` (loop-level) and forwards `MaxTokens`/`Temperature`/`Effort` to a `TurnOptions` built per turn. The duplication is intentional: it lets future fields be added to one layer without auto-leaking to the other.

`Temperature` is a pointer because 0 is a temperature of its own, for the least random answers, while `nil` leaves the provider's default.

`MaxToolRounds` remains as a service config (operational guardrail), with `ChatOptions.MaxToolRounds` as an optional override.

`Effort` is the reasoning-effort knob, and it is **passed through verbatim** - llm.core does not validate, clamp, or translate it, and no provider normalizes it against another's vocabulary. This is the same stance as model names ("llm.core never maps model names"): effort is a vendor knob, so each provider drops the string into its own native reasoning field and an unrecognized value returns that provider's `400`. Normalizing would mean owning a per-model clamp table and chasing three providers' quarterly effort-enum churn; a caller who wants cross-provider normalization routes through LiteLLM. Practical guidance for portable callers: `low`/`medium`/`high` are accepted by all three providers, while `xhigh`/`max` (Anthropic) and `none`/`minimal` (OpenAI) work only where the pinned provider accepts them - so effort, like model, is a choice the caller makes with the resolved provider in mind. Each provider's own CLAUDE.md documents which native field it maps `Effort` into.

### Reasoning nomenclature

"Reasoning" is the canonical term in the neutral layer; vendor wire terms are kept as-is in each provider. The neutral surface uses *reasoning* uniformly - the `Reasoning` item, `Usage.ReasoningTokens`, `isReasoningModel`, and the unprefixed `Effort` knob - matching OpenAI's "reasoning" items model that the `[]Item` log mirrors. A provider keeps its vendor's field names where it maps the wire (Anthropic `output_config.effort`/`thinking`, Gemini `thinkingConfig`/`thinkingLevel`/`thoughtsTokenCount`, OpenAI `reasoning.effort`), since renaming those would obscure the mapping; but any neutral-facing helper inside a provider still uses *reasoning*.

### Stop-Reason Branching

`Turn` returns a normalized `stopReason` (constants in `llmapi/stopreason.go`: `StopReasonEndTurn`,
`StopReasonToolUse`, `StopReasonMaxTokens`, `StopReasonStopSequence`, `StopReasonRefusal`,
`StopReasonPauseTurn`, `StopReasonUnknown`). Each provider maps its native value (Anthropic's
`stop_reason`, OpenAI's `finish_reason`, Gemini's `finishReason`) into this set; anything that
doesn't map cleanly becomes `StopReasonUnknown`. The `Chat` loop and `CallLLM` workflow task
branch on it through `stopReasonError`, which `turn` calls:

- `tool_use`: continue the loop and execute the tool calls.
- `end_turn` / `stop_sequence` / `refusal`: emit the final assistant message and return.
- `max_tokens`: return `errors.New("LLM response truncated at max_tokens", 507)`. Truncation is
  treated as a budget violation: if the caller set `MaxTokens` (or accepted the provider default)
  and the response hit the cap, the orchestrator's job is to surface that, not to ship a partial
  response downstream. There is no `TruncationPolicy` knob; partial content is dropped because
  attaching it to the error would inflate every truncation failure with a potentially large
  payload, and the caller can re-architect (workflow loop with explicit continuation) if they
  need long-form generation.
- `pause_turn`: `502`. Anthropic's long-running-tools extension isn't wired through today; if it
  becomes load-bearing, replace the error with a `Sleep`+retry path.
- `""` / unknown: `502`, on the same principle as truncation: fail loud rather than silently
  treat an unrecognized state as completion.

### Rate-limit handling (the `retryAfter` contract)

A rate-limited provider error is identified by the **presence of a `retryAfter` attribute** on the
error (a duration string), never by the `429` status code. This is deliberate: a `429` can also report a
request the provider will never accept (e.g. one whose token count permanently exceeds the model's limit),
so each provider classifies its own error (it alone sees the status, body, headers, and token count) and
attaches `retryAfter` only on a genuine, transient throttle. Presence means retryable, and the value is the
wait; absence means permanent. This fails closed - an error nobody could classify simply has no `retryAfter`
and is not retried.

The providers set the same wait as `retryAfter!` too, the form that the HTTP ingress shows to an external client, so that
one whose request met the rate limit knows when to try again. `retryAfter` alone is the contract: a provider of a project
that sets only that is retried as well.

**In the `ChatLoop` workflow, `CallLLM` retries.** When `turn` returns a `retryAfter` error, `CallLLM` arms `flow.Retry`
with the same backoff as the foreman's redelivery: from a second, doubling up to an hour, with a jitter that shortens
each delay by up to a fifth, so that the steps a throttle held do not all arrive together. It also sleeps for the
`retryAfter`, so each wait is at least what the provider asked for. The horizon is the `RateLimitHorizon` config, 96
hours by default, and counts only the backoff, so a `retryAfter` that varies from call to call does not distort it:
Dwarf recomputes the total of earlier delays from the current call's arguments, and a `retryAfter` passed as the delay
would be multiplied by the number of attempts, and cut short by the jitter. The cost is that a wait can run up to an
hour past the provider's reset, and that a provider throttling for days on end stretches the wall time past the horizon.

**It retries a provider that is off the bus too,** whose error is marked `undelivered`, on the same backoff and horizon.
The turns before it were paid for, and nothing ran, so the call is safe to repeat. The foreman cannot do it, since the connector
clears the fault code from the error that a task returns. The cost is that a mistyped provider keeps a flow waiting for the
whole horizon rather than fail it at once.

Do not bound the retry by the task's time budget: the budget says how long a call may run, not how long a provider may
throttle, and a quota that resets daily, or the backlog after it, takes far longer than a 2-minute budget. Only a
throttle that will pass carries `retryAfter`, since each provider classifies its own errors, so the long horizon does
not hold a request that can never succeed. A wait makes no call to the provider: a step that wakes while its model is still blocked meets
the provider's preemption gate below.

**The caller of `Chat` owns its retry.** `Chat` is synchronous and does not retry. Do not have it wait out a `retryAfter`
itself: the wait takes from the time budget of the turns still to come, and holds the worker of a task that calls `Chat`,
where a retry of the task yields to the engine. `llmapi.RetryAfter(err) (wait,
retryable)` is the typed accessor for the `retryAfter` signal, so the caller decides whether and how long to wait without
spelunking the error's properties or trusting the `429` status, and owns the attempt cap. A functional endpoint sends
either its outputs or its error, so an error of `Chat` carries no items, and a retry pays for the earlier turns again and
repeats their tool calls. Do not attach the items to the error: its properties go to the logs and to clients. A
conversation that must survive a failure belongs in `ChatLoop`, which keeps its items in the flow.

**Provider-side preemption gate.** Each provider microservice also keeps an in-memory
`map[model]blockedUntil`: on a `retryAfter`-bearing throttle it records the block and, at the top of
`Turn`, preempts with a synthetic `429` (carrying the remaining wait as `retryAfter`) without dialing
the provider. It lives in the provider, not here, because the provider holds the API key (so it
unambiguously is one account) and the gate then covers every caller, not just `llm.core`-routed traffic.
Keyed by model, since rate limits are per-model.
