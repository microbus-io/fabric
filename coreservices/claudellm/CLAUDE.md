## Design Rationale

This microservice implements the `Turn` endpoint for the Claude (Anthropic) LLM provider. It translates between the Microbus `[]llmapi.Item` conversation log and the Claude Messages API format. The flat item log is regrouped into Claude's two-level shape: a `system` message folds into `system`, an assistant text item and the `tool_call` items after it coalesce into one assistant message (text then `tool_use` blocks), and `tool_result` items coalesce into one user message (Anthropic requires all tool_results for a turn to share a user message). Reasoning items are dropped on input: extended thinking is not enabled, so Claude produces no thinking blocks to round-trip, and a Claude conversation never contains reasoning items to replay.

The provider ships no typed model catalog and **no shipped default alias table**: provider model IDs rotate every quarter, so any maintained list would go stale. Instead `resolveModel` (in `service.go`) resolves a capability tier (`fast`/`default`/`smart`) or a synthesized floating alias (`claude-opus-latest`/`claude-sonnet-latest`/`claude-haiku-latest`/`claude-fable-latest`) through a `svc.modelAliases` table populated lazily from the live models-list API on first use. Anthropic publishes no `-latest` pointer, so these are synthesized (each resolves to the newest concrete model of its family); they are namespaced under the `claude-` prefix on purpose - a bare family word like `opus`/`sonnet` is **not** a global alias, since it would collide across providers under `"any"` resolution. Only the neutral tiers are global. A concrete `claude-` id passes through *without* the table (a `claude-` prefix that does **not** end in `-latest`), so a concrete `Turn` never depends on the models-list fetch and a newly released model works before it is listed; a `claude-*-latest` name has no matching API model, so it falls to the table. Anything unrecognized returns `""`. **Consequence of dropping defaults:** until a fetch succeeds, only concrete `claude-` names resolve - a tier/family alias returns `""` (and `OnResolveProvider` answers `ok=false`) rather than a stale default. This is an accepted hard dependency: resolving an alias needs the same API and key as the chat call itself.

## Model Alias Refresh

The alias table is populated by `RefreshModels`, which fetches the Claude models-list API (`ModelsURL`, default `https://api.anthropic.com/v1/models`) and rebuilds `svc.modelAliases`. It runs three ways: an eager warm at startup (launched from `OnStartup` via `svc.Go`, non-blocking), a 6h ticker, and a lazy fetch on the first alias resolve. The lazy path is `ensureAliases`: a **retryable "once"** - concurrent resolves are serialized by `fetchMu` and a populated table short-circuits, but a *failed* fetch leaves the table empty so the next call retries. (A plain `sync.Once` is deliberately avoided: with no default fallback, a wedged first fetch would break alias resolution until the ticker.) The table is swapped under `aliasMu` (an `RWMutex`; `resolveModel` reads under `RLock`).

`buildClaudeAliases` (pure, unit-tested) builds the table from the live list: each family's synthesized `claude-<family>-latest` alias (`opus`/`sonnet`/`haiku`/`fable`) and the tier pointing at it (`haiku` -> `fast`, `sonnet` -> `default`, `opus` -> `smart`) resolves to the newest concrete model of that family, by `created_at`. Only the known families are mapped; a family absent from the list simply has no alias.

The same fetch also captures each model's `max_tokens` (its output cap) into `svc.modelMaxTokens` (`buildClaudeMaxTokens`, pure/unit-tested). Anthropic's Messages API **requires** `max_tokens` - unlike the other three providers, which omit the field and let the model use its own maximum - so `Turn` cannot leave it unset. It therefore defaults `max_tokens` to the resolved model's own output cap from that map (so responses are not artificially truncated), which has a dated model by its undated name too, since the API lists `claude-haiku-4-5-20251001` and takes `claude-haiku-4-5`, falling back to `claudeFallbackMaxTokens` (128k) only when the model's limit is not yet known (a concrete-passthrough model not in the list, or a call before the warm completes). A caller-supplied `options.MaxTokens` always wins. This provider does not stream, so a value above a model's streaming threshold will `400` until streaming is added. A missing key is a no-op; a fetch failure is returned by `RefreshModels` (never swallowed) and logged by the framework - its `svc.Go` warm-up and the 6h ticker both log a returned error - while staying non-fatal, so the last-known table keeps serving. A successful fetch doubles as early API-key validation: a `401`/`403` surfaces in the log shortly after startup rather than only on first use.

`OnResolveProvider` is this provider's sink for the `llm.core` resolve event: it answers `ok = APIKey configured && resolveModel(model) != ""`, so `llm.core` selects this provider under an empty/`"any"` request only when Claude holds a key and recognizes the model. See `coreservices/llm/CLAUDE.md` "Provider and Model Resolution".

`Turn` populates `llmapi.Usage` with input/output token counts, cache read/write tokens (from Claude's `cache_read_input_tokens` and `cache_creation_input_tokens` fields), the model identifier echoed by the response, and `Turns: 1`. `llm.core` aggregates these across turns and emits the `LLMTokens` metric.

Types (`Message`, `Tool`, `ToolCall`, `Usage`, `TurnOptions`) are imported from `llmapi` to ensure a uniform interface across all provider microservices.

## Reasoning Effort

`TurnOptions.Effort`, when non-empty, is written verbatim to the top-level `output_config.effort` request field
(`claudeOutputConfig`). Effort is **not** nested under `thinking` on Anthropic - it is its own top-level object, and it
controls overall token spend across the whole response (text, tool calls, and thinking when enabled) rather than
toggling extended thinking. Setting effort therefore does not on its own produce thinking blocks, so the input-side
drop of reasoning items still holds. The value is passed through unchanged (llm.core does not normalize effort); an
unsupported level for the resolved model returns Anthropic's `400`. Current models accept `low`/`medium`/`high`, with
`xhigh` and `max` on the newest tiers.

## Stop-Reason Mapping

`Turn` returns a normalized `stopReason` (constants in `llmapi/stopreason.go`). `mapStopReason` in
`service.go` translates Anthropic's `stop_reason` field one-to-one:

| Anthropic            | Normalized                  |
|----------------------|-----------------------------|
| `end_turn`           | `StopReasonEndTurn`         |
| `tool_use`           | `StopReasonToolUse`         |
| `max_tokens`         | `StopReasonMaxTokens`       |
| `stop_sequence`      | `StopReasonStopSequence`    |
| `refusal`            | `StopReasonRefusal`         |
| `pause_turn`         | `StopReasonPauseTurn`       |
| `""` / anything else | `StopReasonUnknown`         |

`llm.core` interprets these — see `coreservices/llm/CLAUDE.md` "Stop-Reason Branching". An empty or
unrecognized value reaches `llm.core` as `StopReasonUnknown` and surfaces as a `502` rather than as
a silent completion, so a future Anthropic stop reason that we haven't taught the map about fails
loudly until someone adds the case.

## Prompt Caching

Anthropic's prompt cache is opt-in via `cache_control: {"type": "ephemeral"}` markers placed on specific request blocks. The cache is **prefix-based and byte-exact**: a marker tells Anthropic to remember everything from the start of the request up to and including that block, and a future request hits the cache only if the cached prefix matches byte-for-byte.

### What this provider does by default

Two breakpoints are set unconditionally on every request, using 2 of the 4 markers Anthropic allows:

1. **Last tool** if tools are present, else **last system block** if system is present - caches the stable preamble.
2. **Last content block of the last message** - caches the conversation history as a prefix that the next turn (which appends new messages) can reuse.

These are set unconditionally because Anthropic silently declines to cache content below the per-model size threshold (~1024 tokens for Sonnet/Opus, ~2048 for Haiku). For small requests the markers are a no-op; for large ones they're a free win. There's no need to gate by an estimated token count - server-side handles the threshold.

### Why mark the *last* block, not the second-to-last

In multi-turn conversations, marking the last message of turn N caches the longest stable prefix that turn N+1 will reuse:

```
Turn 1 sends [user1]                    → marks user1 → caches "system+tools+user1"
Turn 2 sends [..., assistant1, user2]   → reads "system+tools+user1" prefix
                                          marks user2  → caches the new prefix for turn 3
```

If you marked the second-to-last block instead, every subsequent turn would only hit a shorter prefix and pay full price on the most-recently-stable content. Marking the last block lets each turn's cache write set up the next turn's deeper cache read.

### What the request shape looks like (cache-relevant fields)

`apitypes.go` defines the wire format. Three things matter for caching:

- **`System` is `[]claudeContentBlock`** (not `string`). Anthropic accepts both forms; we always emit the array form so a `cache_control` can be attached uniformly.
- **`Message.Content` is `[]claudeContentBlock`** (not `json.RawMessage`). Same reason - uniform shape, consistent place to attach `cache_control`.
- **`claudeContentBlock` and `claudeTool` both carry `*claudeCacheControl`** with `omitzero`, so the marker is included only when non-nil.

### Byte-exact serialization

Cache hits depend on the request bytes being identical across calls. Three things keep them deterministic:

1. **Go struct field order is declaration order** (`encoding/json` guarantees this), so as long as the structs in `apitypes.go` aren't reordered, the JSON shape is stable.
2. **Tools are sorted by name** in `service.go` before being converted to `claudeTool`. This insulates the cache key from caller-side ordering variance - a downstream caller building tool URLs from a Go map iteration would otherwise produce different orderings between calls and defeat the cache.
3. **`json.RawMessage` for `InputSchema` and `Input`** is pass-through, no re-marshaling. The schema bytes come from the OpenAPI document fetched by `llm.core`; see `openapi/CLAUDE.md` for the schema-stability guarantees on that side.

### What is NOT exposed in `TurnOptions`

`TurnOptions` does not expose cache-marker placement controls (e.g. an `EnableCache bool` or per-section `CacheBreakpoints []string`). Reasons:

- Marking the last tool / last message is the canonical pattern that wins for >95% of workloads.
- Provider-specific cache mechanics (Anthropic's explicit markers vs OpenAI's automatic prefix vs Gemini's implicit caching) don't fit a shared abstraction cleanly.
- Adding the option speculatively is YAGNI - when a real use case emerges (deterministic-test cache bypass, very long history with a custom history breakpoint, per-tenant cache isolation), the option's shape will be informed by that workload rather than guessed.

If a caller explicitly needs to bypass caching, the cleanest workaround today is to set `cache_control` to nil at the call site by patching `claudellm/service.go` - we'll add the option when there's actual demand.

## Attachments

`attachmentBlock` gives the attachments of a user message the form that the Messages API has for them: an `image` block, or a
`document` block for a PDF or text. The API takes text only as `text/plain`, so any `text/*` is sent as that, and only as
data: it reads the URL of a document as a PDF. Attachments go before the text of the message, as Anthropic recommends, and
an empty text is left out, since the API refuses an empty block.

What the API has no form for, such as audio, is refused here with a `400`, as is an attachment of an assistant message,
which the API does not allow. The types of images are left to the API, whose own `400` names those that it takes.

The attachments of a tool's result are blocks in its `tool_result`, each after its name. `takesInToolResult` lists the types
that are sent there, and the model is told of any other.

## Error Classification

The provider-to-ChatLoop contract is a single attribute, **`retryAfter`**: an error that carries a `retryAfter`
duration is retryable (and that is the wait); an error without one is permanent. ChatLoop holds no policy and never
inspects the status code - the provider, which alone sees the status, body, and headers, makes the decision and
expresses it as `retryAfter`. This mirrors the dwarf/foreman split where the task expresses backoff via
`flow.Sleep`+`flow.Retry` and the engine just executes it.

The API's status code is kept, except that a refusal of the API key or of its account (`401`, `402`, `403`, `407`)
becomes a `502`. The key is a config of this microservice, so its refusal is not the fault of the caller: passed on as a
`401`, it would tell a signed-in user to sign in, and the ingress would show them the provider's message, which is meant
for the owner of the key.

On a non-OK response the provider parses Anthropic's `{error:{type,message}}` body and constitutes a `TracedError`
via `errors.New`: the text is the body's `error.message`; the attributes are the status code,
`type` (body `error.type`), `Request-Id` and `Traceresponse` headers, and the **entire `Anthropic-*` header family**
(`HeaderAttrs`) - the organization id (`Anthropic-Organization-Id`, the per-org account identifier, returned on every
response) plus every `Anthropic-Ratelimit-*` dimension. Capturing the full header set lets a caller of `Chat` make
its own retry decision from the raw limit/remaining/reset values, not just the boolean `retryAfter`.

`retryAfter` is set from the `Retry-After` header (delta-seconds). **Anthropic sends `Retry-After` exactly on the
cases it wants retried** (429 `rate_limit_error`, 529 `overloaded_error`), and omits it on permanent failures - so
keying `retryAfter` off that header needs no per-type allow-list and naturally classifies the permanent cases
(billing `402`, oversized `413`, context-window `400`, auth `401/403`) as non-retryable.

The header is read as a whole number of seconds or an HTTP date, as the standard defines it, and the wait is capped at
24 hours. It comes from
outside the application, and the preemption gate refuses every call to the model for as long as it says: uncapped, a
value of a billion seconds would stop the model on the replica until it restarted.

### Example: oversized request (live capture)

Sending a prompt larger than the model's 200k-token context window. A clean permanent `400` with no `Retry-After`, so
no `retryAfter` attribute is attached and ChatLoop will not retry.

```
status 400   (authentic, not remapped)
headers:
  Anthropic-Organization-Id: 17a4db89-fded-4b3d-a5e9-c1f8ec02d31a
  Request-Id:                req_011CcFeQK8sU5EubttGUs31K
  Traceresponse:             00-bd61476a8eb29f552e60cf107e235d45-042bf9271da17926-01
  X-Should-Retry:            false      (Anthropic's own retryability hint; no Retry-After present)
  Content-Type:              application/json
body:
  {"type":"error","error":{"type":"invalid_request_error",
   "message":"prompt is too long: 200020 tokens > 200000 maximum"},
   "request_id":"req_011CcFeQK8sU5EubttGUs31K"}
```

The limits are stated inline in the message (`200020 tokens > 200000 maximum`). A retryable error (e.g. a `429`)
would instead carry a `Retry-After` header, which becomes the `retryAfter` attribute.

## Rate-Limit Preemption

The provider keeps an in-memory `map[model]blockedUntil` (mutex-guarded). On a `retryAfter`-bearing throttle it
records `blockedUntil[model] = now + retryAfter`, and at the top of `Turn` it preempts a call to a still-blocked model
with a synthetic `429` (carrying the remaining wait as `retryAfter`) *without* dialing Anthropic. This stops every
in-flight caller from each eating its own real `429` before backing off.

The gate lives in the provider, not llm.core, because the provider holds the API key - it unambiguously *is* one
account and can gate before dialing, and a gate in `Turn` covers every caller (`Chat`, `CallLLM`, and direct
`ForHost`), not just llm.core-routed traffic. It is keyed by **model** because Anthropic's limits are per-model; an
account-wide gate would over-block sibling models. Only `retryAfter`-bearing errors arm it (poison/permanent never
do). Per-replica, no cross-replica gossip.
