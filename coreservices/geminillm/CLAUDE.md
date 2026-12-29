## Design Rationale

This microservice implements the `Turn` endpoint for the Google Gemini LLM provider. It translates between the Microbus LLM message format and the Gemini generateContent API format, handling functionCall/functionResponse parts and role mapping (assistant→model).

The provider ships no typed model catalog and **no shipped default alias table**: provider model IDs rotate, so any maintained list would go stale. Instead `resolveModel` (in `service.go`) resolves a capability tier (`fast`/`default`/`smart`) through a `svc.modelAliases` table populated lazily from the live models-list API on first use. Each tier resolves to a Gemini floating `-latest` pointer (`fast` -> `gemini-flash-lite-latest`, `default` -> `gemini-flash-latest`, `smart` -> `gemini-pro-latest`), which self-updates to the current model with no code change. Only the cross-provider tiers are aliased - generic family words like `pro`/`flash` are deliberately **not** global aliases, since they would collide across providers under `"any"` resolution; a caller wanting a specific Gemini family uses its `gemini-`-prefixed floating-pointer name (`gemini-pro-latest`), which passes through by prefix. A `gemini-` prefixed name (a concrete id or a `-latest` pointer) passes through *without* the table, so a concrete `Turn` never depends on the models-list fetch and a newly released model works before it is listed. Anything unrecognized returns `""`. **Consequence of dropping defaults:** until a fetch succeeds, only concrete `gemini-` names resolve - a tier/family alias returns `""` (and `OnResolveProvider` answers `ok=false`) rather than a stale default. This is an accepted hard dependency: resolving an alias needs the same API and key as the chat call itself.

## Model Alias Refresh

The alias table is populated by `RefreshModels`, which fetches the Gemini models-list API (the base `ModelsURL`, `https://generativelanguage.googleapis.com/v1beta/models`) and rebuilds `svc.modelAliases`. It runs three ways: an eager warm at startup (launched from `OnStartup` via `svc.Go`, non-blocking), a 6h ticker, and a lazy fetch on the first alias resolve. The lazy path is `ensureAliases`: a **retryable "once"** - concurrent resolves are serialized by `fetchMu` and a populated table short-circuits, but a *failed* fetch leaves the table empty so the next call retries (a plain `sync.Once` is deliberately avoided so a wedged first fetch does not break alias resolution until the ticker). The table is swapped under `aliasMu` (an `RWMutex`; `resolveModel` reads under `RLock`).

`buildGeminiAliases` (pure, unit-tested) builds the table from the live list. Unlike the Claude and OpenAI providers there is no newest-by-timestamp selection to do: Gemini's per-family `-latest` pointers already float, so each alias maps to its family's pointer (from the `geminiLatestTargets` naming map), kept only when that pointer is present among the live text-generation models. `geminiTextModelIDs` filters the noisy list to text models (advertising `generateContent`, not named like a non-text family such as image/tts/embedding). An alias whose pointer is absent is dropped rather than guessed. A missing key is a no-op; a fetch failure is returned by `RefreshModels` (never swallowed) and logged by the framework from both its `svc.Go` warm-up and the 6h ticker, so a `401`/`403` surfaces in the log shortly after startup rather than only on first use.

`OnResolveProvider` is this provider's sink for the `llm.core` resolve event: it answers `ok = APIKey configured && resolveModel(model) != ""`, so `llm.core` selects this provider under an empty/`"any"` request only when Gemini holds a key and recognizes the model. See `coreservices/llm/CLAUDE.md` "Provider and Model Resolution".

`Turn` populates `llmapi.Usage` from the Gemini `usageMetadata` block. Gemini reports `promptTokenCount`, `candidatesTokenCount`, `cachedContentTokenCount`, and (on 2.5 thinking models) `thoughtsTokenCount`. We map the cached portion to `CacheReadTokens` and report the remainder as `InputTokens`; `OutputTokens` is `candidatesTokenCount + thoughtsTokenCount` (so it reflects total billed completion, the cross-provider invariant for `llmapi.Usage`) and `ReasoningTokens` breaks out the thoughts portion for observability. Gemini does not expose write counts so `CacheWriteTokens` is left at zero.

Types (`Message`, `Tool`, `ToolCall`, `Usage`, `TurnOptions`) are imported from `llmapi` to ensure a uniform interface across all provider microservices.

## System Instructions

Gemini has a dedicated `systemInstruction` field on the request, separate from the `contents` array. The provider hoists every `role: "system"` message out of the message list and concatenates them (blank-line separated) into a single `systemInstruction.parts[0].text`. They are not also emitted as `contents` entries — doing so would create user/user adjacency at the start (system-as-user followed by the real user turn) and isn't the contract Gemini documents. If callers rely on system messages appearing in the visible transcript, that's the LLM-core layer's responsibility, not ours.

## Thinking and Thought Signatures

Gemini 2.5 models (`gemini-2.5-flash`, `gemini-2.5-pro`) ship with thinking enabled and add two new shapes the provider has to handle:

- **Thought parts** — `{"text": "...", "thought": true}` parts in the response that carry the model's internal reasoning, not the answer. The parser sets `Thought` on `geminiPart` and skips thought parts when accumulating `content`. Letting them through would leak reasoning into the assistant message body and confuse downstream parsers expecting a clean final answer.
- **Thought signatures** — opaque base64-encoded tokens attached to parts (text or functionCall) that the caller is expected to echo back on subsequent turns to preserve reasoning continuity across a multi-turn tool-calling conversation. Without round-trip, 2.5 models can lose the thread after a few rounds of tool use and return an empty STOP response (i.e. give up).

We carry the signature via `llmapi.Reasoning` items (`Reasoning.Signature`). In the item model there is
no per-part signature field; instead a signature is a standalone reasoning item positioned immediately
before the item it binds to:
- A function call or a text part carrying a `thoughtSignature` is emitted as a `Reasoning{Signature}` item just before
  its tool_call or message item.
- A `thought:true` part (the model's internal reasoning text) becomes a `Reasoning{Summary}` item, for display. It is not
  sent back, so its signature, if it has one, is not kept.

On the next `Turn`, the input converter puts the signature of a reasoning item on the part of the very next item, and on no
other.

If you're touching the conversion code, the invariant to preserve is: **a signature goes back on the part that it came on, or
not at all**. By Google's documentation, the one of the first function call of each step is required, and a request without
it fails with a `400`. Any other is optional, and a part with a signature must not be merged with one without. So a
signature is dropped where it has no part of its own to return on:
- **A last part with neither text nor a function call.** To send the signature on another part would misplace it.
- **An answer in several text parts.** They become one message, since `LastAssistantMessage` would otherwise return only the
  end of the answer.

## Reasoning Effort

`TurnOptions.Effort`, when non-empty, is written verbatim to `generationConfig.thinkingConfig.thinkingLevel`
(`geminiThinkingConfig`); the `generationConfig` object is built whenever any of `MaxTokens`/`Temperature`/`Effort` is
set. The value is passed through unchanged (llm.core does not normalize effort). `thinkingLevel` is a Gemini 3.x
feature - the models list advertises only a `thinking` bool, no level metadata - so an effort value sent to a
non-3.x/non-thinking model returns Gemini's `400`. Gemini accepts `minimal`/`low`/`medium`/`high`/`xhigh` (a per-family
subset) and has no `max`.

## Multimodal Attachments

The provider supports outbound `llmapi.Message.Attachments` (images, audio, video, documents) sent to Gemini, but does **not** yet surface inbound multimodal parts back through `Turn`. The asymmetry is intentional:

- **Outbound** (common case — send a screenshot to Gemini for analysis): each `llmapi.Attachment` is converted to a `geminiPart`. If `Data` is set, the bytes go into `inlineData` (Go's `encoding/json` handles base64 transparently). If `URI` is set, the reference goes into `fileData` (works with Gemini File API URIs or public HTTPS URLs). Order is preserved within the message's parts.
- **Inbound** (image-generation models like `gemini-2.5-flash-image-preview` that return `inlineData` parts containing produced media): the response decoder counts such parts and logs a `Debug` message indicating they were dropped. Surfacing them requires widening the `Turn` return signature across all four providers and the client stub, which is a deliberate future refactor — when an agent needs to consume produced media, do that change as one intentional cross-provider PR rather than ad-hoc here.

The attachments of a tool's result are parts of the content right after its `functionResponse`, each after its name. A
`functionResponse` can hold media itself, but no text, so a label would have no place in it. `takesInToolResult` lists the
types that are sent, and the model is told of any other. Its images are those that the API took in a test, which are more
than its documentation lists. Text of any type is sent as `text/plain`, since the API refuses types such as `text/calendar`.

An attachment with neither data nor a URI, or of a system message, is refused with a `400` rather than ignored. Media types are left to the API, which refuses those that it does not support.

Messages with neither `Content` nor attachments are silently skipped to avoid hitting Gemini's INVALID_ARGUMENT for empty `parts` arrays.

## Empty Response Diagnostics

When a turn returns no text and no tool calls (the smoking-gun shape for downstream "LLM returned no final assistant content" errors), the provider emits a `Debug` log with the model, finishReason, normalized stopReason, and the raw response body. An empty response with `finishReason: STOP` legitimately maps to `end_turn`, and the caller decides what to do — this isn't a failure, just a diagnostic. Enable via `MICROBUS_LOG_DEBUG=1` when investigating. The raw body is the load-bearing field: if Gemini ever starts returning a field we don't decode, it shows up here without needing a separate capture step.

## Stop-Reason Mapping

`Turn` returns a normalized `stopReason` (constants in `llmapi/stopreason.go`). `mapFinishReason`
in `service.go` translates Gemini's `finishReason` field:

| Gemini                                                              | Normalized               |
|---------------------------------------------------------------------|--------------------------|
| `STOP` + tool calls present                                         | `StopReasonToolUse`      |
| `STOP` + no tool calls                                              | `StopReasonEndTurn`      |
| `MAX_TOKENS`                                                        | `StopReasonMaxTokens`    |
| `SAFETY` / `RECITATION` / `BLOCKLIST` / `PROHIBITED_CONTENT` / `SPII` | `StopReasonRefusal`    |
| No candidates, and a `promptFeedback.blockReason`                   | `StopReasonRefusal`      |
| `""` / anything else (`OTHER`, `MALFORMED_FUNCTION_CALL`, `LANGUAGE`, ...) | `StopReasonUnknown` |

Gemini is unique in that `STOP` covers both natural end and tool-call turns — the API doesn't have
a `tool_use`-equivalent finish reason. `mapFinishReason` therefore takes a `hasToolCalls bool` and
disambiguates from the parsed response. The safety-family reasons all collapse to `refusal`
because the caller-facing meaning is the same: the model declined to respond, and the orchestrator
should fail rather than emit a possibly-policy-flagged partial.

`llm.core` interprets these — see `coreservices/llm/CLAUDE.md` "Stop-Reason Branching". An empty or
unrecognized value reaches `llm.core` as `StopReasonUnknown` and surfaces as a `502` rather than as
a silent completion. `MALFORMED_FUNCTION_CALL` deliberately falls into `Unknown` rather than being
mapped to a completion or a refusal — a malformed call is a provider/data bug, not a routine
outcome, and surfacing it lets the operator notice.

## Error Classification

The provider-to-ChatLoop contract is a single attribute, **`retryAfter`**: present => retryable (and that is the
wait), absent => permanent. ChatLoop holds no policy and never inspects the status code; the provider makes the call.
The API's status code is kept, except that a refusal of the API key or of its account (`401`, `402`, `403`, `407`, or a
`400` whose `ErrorInfo` has the reason `API_KEY_INVALID`) becomes a `502`. The key is a config of this microservice, so
its refusal is not the fault of the caller: passed on as a `401`, it would tell a signed-in user to sign in, and the
ingress would show them the provider's message, which is meant for the owner of the key.

On a non-OK response the text of the error is the `error.message` of Gemini's body. The attributes are the
status code, `retryAfter` when the error is retryable, and the raw response: `headers`, all of them but those that the
egress proxy adds, and `body`, cut to 16KB. A caller of `Chat` can make its own decision from those.
Gemini returns
**no rate-limit headers** - the wait and the quota detail live only in the body's `details[]` array, a heterogeneous list of
typed objects keyed by `@type` (`google.rpc.Help`, `google.rpc.QuotaFailure`, `google.rpc.RetryInfo`).

### Poison vs transient: the request's token count decides whether to attach retryAfter

This is the hard case. **Gemini returns the same `429 RESOURCE_EXHAUSTED` whether the request is unfixable or merely
transiently throttled**, and unlike OpenAI the body carries no requested-token count to compare against the limit. So
the provider obtains the request's token count and compares it to `QuotaFailure.quotaValue`.

**Cheap short-circuit first.** A token spans at least one byte, so the marshaled request's byte length is a hard
ceiling on its token count (`tokens <= bytes`, true even for byte-level tokenizers - rune count is *not* a safe
ceiling, since a rare multi-byte character can tokenize to several tokens). When that ceiling already fits the quota
(`len(body) < quotaValue`), the request provably cannot be poison, so it is classified retryable without any further
call. This covers the common case - most requests are far under a 1M-tokens/minute quota - and the byte length of the
full request also folds in the system instruction and tools, so nothing sent is missed.

**Only a quota of tokens is compared.** A response lists each quota that was exceeded, and the value of one such as
`GenerateRequestsPerMinutePerProjectPerModel-FreeTier` is a number of requests. A single request always fits it, so it is
left out: compared with the tokens, a quota of 15 requests a minute would make every request poison. If several quotas
of tokens were exceeded, the lowest counts.

The ceiling does not hold for media, so a request with an attachment always asks for the count. The tokens of an image do
not depend on its bytes, and a `URI` of a few bytes can stand for a long video.

**Exact count only when it might matter.** When the byte ceiling reaches the quota (a genuinely huge request, the only
place poison is possible), the count comes from Gemini's **`countTokens` endpoint** (`countInputTokens`), which
returns the exact input token count for the same request without generating. Exact (not a heuristic) because
tokens-per-word varies too much for a never-retry decision: ~1.3 for English prose but 2-3 for code/JSON, higher for
non-Latin scripts, dictionary varying by model. `countTokens` runs on a separate, free quota, so it still answers
while generation is rate-limited, and it is wrapped in a `generateContentRequest` so the system instruction and tools
are counted, not just `contents`.

If `countTokens` itself fails, the provider does not estimate the count itself - it treats the request as
non-retryable (fail closed). The byte ceiling already showed the request might exceed the quota, and the only unsafe
mistake is retrying a permanently-too-large request forever, so when the exact count is unavailable we decline to
retry rather than guess. The sound `bytes >= tokens` short-circuit is the only token arithmetic the provider does
itself.

The comparison:

- count > quota (poison): a single request larger than the entire per-minute budget, can never succeed. **No**
  `retryAfter`; ChatLoop will not retry.
- a `quotaId` with `PerDay` in it, in any of the violations (daily-quota exhaustion): a give-up, not a per-minute throttle. **No** `retryAfter`.
- otherwise (count <= quota, per-minute quota): a genuine transient overflow - an earlier request in the same
  minute filled the window. `retryAfter` is attached.

Because Google returns `429` in both poison and transient cases, the authentic status is `429` either way; the only
difference is whether `retryAfter` is present, and that verdict is ours, not Google's. The raw `body` shows a caller of
`Chat` the full picture regardless.

### Why `retryAfter` adds a 1s margin

`RetryInfo.retryDelay` is **truncated to whole seconds**. Verified against live responses: when the precise wait was
`42.921954507s` (stated in the prose `message`), the structured `retryDelay` read `42s`; an earlier capture showed
`1.466…s` reported as `1s`. Following the structured value as-is therefore retries up to ~1s early and risks
immediately re-tripping the same 429. The provider parses `retryDelay` and adds a 1s margin before storing it as
`retryAfter`. The structured field is used (not the precise prose value) because it is stable; the prose format is
not a contract. The 1s margin is the cheap, robust correction for its truncation. The wait is capped at 24 hours, since
the preemption gate refuses every call to the model for as long as it says.

### Example A: single oversized request (poison, no retryAfter)

A ~1.5M-token request against the 1,000,000/min quota. The single request alone exceeds the whole budget, so no wait
helps. `countTokens` returns ~1.5M > `quotaValue`, so **no** `retryAfter` is attached and ChatLoop will not retry.

```
status 429   (authentic; no retryAfter attached because countTokens > quotaValue)
headers: (no rate-limit headers; X-Gemini-Service-Tier: standard only)
body:
  {"error":{"code":429,"status":"RESOURCE_EXHAUSTED",
    "message":"You exceeded your current quota ... limit: 1000000, model: gemini-2.5-flash\nPlease retry in 1.466542669s.",
    "details":[
      {"@type":"type.googleapis.com/google.rpc.QuotaFailure",
       "violations":[{"quotaId":"GenerateContentPaidTierInputTokensPerModelPerMinute","quotaValue":"1000000"}]},
      {"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1s"}]}}
```

### Example B: burst overflow (transient, retryAfter attached)

Several ~360k-token requests back-to-back in the same minute. The first ones succeed; the overflowing one is rejected
because they together exceed the window, even though no single request exceeds the quota. `countTokens` returns
~360k <= `quotaValue`, so `retryAfter` is attached (raw `retryDelay` + 1s margin) and ChatLoop retries.

```
status 429   (authentic; retryAfter attached)
body:
  {"error":{"code":429,"status":"RESOURCE_EXHAUSTED",
    "message":"You exceeded your current quota ... limit: 1000000, model: gemini-2.5-flash\nPlease retry in 42.921954507s.",
    "details":[
      {"@type":"type.googleapis.com/google.rpc.QuotaFailure",
       "violations":[{"quotaId":"GenerateContentPaidTierInputTokensPerModelPerMinute","quotaValue":"1000000"}]},
      {"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"42s"}]}}
```

### 503 UNAVAILABLE

A `503 UNAVAILABLE` is a transient overload (the model is momentarily swamped), not a permanent failure, and Gemini
attaches no `retryDelay` to it. The provider therefore retries it with a modest default wait (5s) rather than the
body-derived value, arming the same preemption gate. This keeps Gemini symmetric with Anthropic's retryable `529`
overload, where the `429` poison/transient distinction above does not apply.

## Rate-Limit Preemption

The provider keeps an in-memory `map[model]blockedUntil` (mutex-guarded). On a `retryAfter`-bearing throttle it
records `blockedUntil[model] = now + retryAfter`, and at the top of `Turn` it preempts a call to a still-blocked model
with a synthetic `429` (carrying the remaining wait as `retryAfter`) *without* dialing Gemini. This stops every
in-flight caller from each eating its own real `429` before backing off.

The gate lives in the provider, not llm.core, because the provider holds the API key - it unambiguously *is* one
account and can gate before dialing, and a gate in `Turn` covers every caller (`Chat`, `CallLLM`, and direct
`ForHost`), not just llm.core-routed traffic. It is keyed by **model** because Gemini's quota is per-model
(`quotaId` is `...PerModelPerMinute`); an account-wide gate would over-block sibling models. Only `retryAfter`-bearing
errors arm it (poison and `PerDay` give-ups never do). Per-replica, no cross-replica gossip.

### Tool schemas go in `parametersJsonSchema`

Do not send the input schema of a tool in `parameters`. That field takes Google's own `Schema` object, and Gemini fails
the whole request with a `400` over a keyword that it does not list, such as the `$ref` of a recursive type, the
`additionalProperties` of a map, or the `true` of an untyped field. `parametersJsonSchema` takes JSON Schema:
`gemini-2.5-flash` and `gemini-flash-latest` accepted all of these in it, and filled them in.

### A tool call that Gemini did not make gets a placeholder signature

Gemini fails a request with a `400` if the first function call of a turn in the history has no signature. A conversation
that another provider started has none, so the converter puts `skip_thought_signature_validator` there, the placeholder that
Google documents. The other calls of the turn need none: Gemini signs only the first of its own parallel calls.

### Tool calls go by ID

A model can call one function several times in a turn. Gemini matches each result to its call by `id`, and by the name and the
order if there is none. Not every model gives its calls an ID, and other parts of the application, or another provider
that continues the conversation, need one that is unique, so a call without one gets a random ID. A result also names the
function of its call, which the converter looks up by that ID.

### Gemini rounds numbers, so tool results are sent as text

Gemini's API holds the numbers of a function call and of a function response in a `float64`, which holds integers exactly
only up to 2^53, about 9 * 10^15. A larger one, such as a 64-bit ID, is rounded.

- **The result of a tool** is sent as text, `{"result": "<output>"}`, and not as the JSON object that it usually is. Given
  an object, the models answered with other IDs than those in it, and given the text, with the same.
- **The arguments of a call** are passed on as Gemini wrote them. It writes an integer from about 10^17 on as `8.56e+17`,
  which an integer field refuses, so the model gets an error. Do not write it out as an integer: the digits are not those
  that the model meant, and the tool would act on another record. Smaller ones beyond 2^53 arrive rounded, which nothing
  here can detect. An ID that a tool takes as a string arrives whole.
