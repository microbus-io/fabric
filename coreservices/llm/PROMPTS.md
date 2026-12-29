## LLM Core Service

Create a core microservice at hostname `llm.core` that bridges LLM tool-calling with Microbus endpoint invocations. It is provider-agnostic: each call names the provider microservice (e.g. `claude.llm.core`) and the model, and `llm.core` delegates the actual LLM call to that provider's `Turn` endpoint.

### Config Properties

- `MaxToolRounds` - maximum number of tool-call round-trips per invocation, default `10`, range `[1, 50]`. A caller can override per call via `ChatOptions.MaxToolRounds`.
- `RateLimitHorizon` - how long `CallLLM` keeps trying a provider that rate-limits it or that is not on the bus, default `96h`, at least `1s`.

### Metrics

- `LLMTokens` - a counter of the tokens of each turn, by `provider`, `model` and `direction` (`input`, `output`, `cacheRead`, `cacheWrite`).
- `ToolCalls` - a counter of tool calls, by `tool_url`, `tool_type` and `outcome` (`ok`, `error`). A workflow tool counts when it ends, and not when it starts.

### Provider Resolution

The outbound event `OnResolveProvider(model string) (ok bool)` asks the providers which of them serve a model. When the caller names no provider, or `any`, pick at random among those that answer `ok`, by the verified hostname of the response, and fail with a `503` if there is none. An empty model is `default`. Pass the model on to the provider as it is. If the `ctx` was cancelled, return that instead of the `503`.

### Functional Endpoints (both on `:444`)

**`Turn(model string, items []Item, tools []Tool, options *TurnOptions) (itemsOut []Item, stopReason string, usage Usage)`** - a single LLM turn. On `llm.core` this is a stub returning 501; the real implementation lives in each provider microservice (`claudellm`, `chatgptllm`, `geminillm`, `litellm`). The conversation is an ordered `[]Item` (message / tool_call / tool_result / reasoning); `Turn` returns only the assistant turn's new items.

**`Chat(provider, model string, items []Item, toolURLs []string, options *ChatOptions) (itemsOut []Item, usage Usage, resolvedProvider string)`** - the full multi-turn chat loop with tool execution. `toolURLs` are Microbus endpoints, each its method and canonical URL (e.g. `calculatorapi.Arithmetic.MethodURL()`), resolved to `[]llmapi.Tool` via `fetchTools`. A resolved workflow tool fails the call with a `400`, since a workflow is asynchronous and only `ChatLoop` can run it. It iterates up to `MaxToolRounds` turns; after each turn that returns tool calls, it executes each via `executeTool` and appends `tool_result` items. When no tool calls remain it returns; after exhausting `MaxToolRounds` it makes one final call without tools to force a text answer. `itemsOut` is the full conversation - the input `items` plus every item the LLM produced - so a caller can resume by re-invoking with it.

### Tool Resolution (`fetchTools`)

Group tool URLs by `host:port` (default port `443`). Fetch each host's OpenAPI document in parallel via `controlapi.NewClient(svc).ForHost(host).OpenAPI(ctx)` (the `:888/openapi.json` endpoint). Reject a URL that has query arguments with a `400`. For each requested URL, canonicalize path arguments (strip `...` from greedy args) to match the OpenAPI document's path keys, then resolve the operation by the method that precedes the URL. No method is the same as `ANY`, which is `POST`. Reject an endpoint that does not take the method with a `400` that lists those that it does. Only `FeatureFunction` and `FeatureWorkflow` operations are accepted. Name each tool `utils.ToolName(operationName, method, pathKey)`, passing the path key without its leading slash (e.g. `Arithmetic_770e749299d7`). Record each name with `utils.ToolNames.Claim`: include an operation repeated by a URL listed twice only once, and fail the call if a name already stands for a different operation.

### Tool Execution (`executeTool`)

Execute the tool calls of a turn only if it stopped with `tool_use`, and all of them, wherever the turn's text is. Do not run a call whose arguments are not a JSON object, and return an error as its result; a call without arguments has `{}`. Give the calls of any other turn a result of `{"error":"tool call not executed"}`. A final turn, which offers no tools, that stops with `tool_use` and a tool call fails the conversation with a `502`.

Invoke the endpoint over the bus using `svc.Request` with the tool's URL, method, and JSON arguments as the body. On transport error, or when no tool has the name that the LLM called, return the error as a JSON tool result rather than failing the whole chat. If the `ctx` was cancelled, such as by a shutdown, return that as an error instead, so that the foreman runs the task again. On HTTP 4xx/5xx, return the response body as a JSON error result.

### ChatLoop Workflow (on `:428`)

The `ChatLoop` workflow orchestrates multi-turn LLM conversations as durable workflow steps:

```
InitChat -> FirstLLM -> ProcessResponse
                             |- (no tool calls, or round limit) -> END
                             |- forEach(pendingToolCalls, currentTool) -> ExecuteTool -> NextLLM -> ProcessResponse
```

`FirstLLM` and `NextLLM` are two graph positions dispatching to the same `CallLLM` task (the split lets `NextLLM` be the fan-in nexus). A `ReducerAppend` reducer on `toolResults` merges the parallel `ExecuteTool` branches at the fan-in, and a second one on `items` lets `Continue` add to the conversation. `CallLLM` is the sole writer of `items`: it folds the assembled `toolResults` into the conversation, calls the provider, and writes the whole conversation back with the new turn.

**Task endpoints (all on `:428`):**

- `InitChat(provider, model string, items []Item, toolURLs []string, options *ChatOptions)` - a pure setup step with no outputs; resolves the provider, and `toolURLs` to tool schemas via each host's OpenAPI document and seeds the ambient flow state the rest of the loop reads - `toolSchemas`, `turnOptions`, `maxToolRounds`, and the `toolRounds` counter (0) - all via `flow.Set`.
- `CallLLM(provider, model string, items []Item, toolResults []ToolResult) (itemsOut []Item, pendingToolCalls []ToolCall, turnUsage Usage)` - folds `toolResults` (the fan-in's assembled results) into the conversation and clears the key, reads `toolSchemas`/`turnOptions`/`finalCall` ambiently, calls the provider, and returns the whole conversation, ending with the folded tool results and the new turn, as `itemsOut` (json:"items"). On a rate-limit retry it returns `items` unchanged.
- `ProcessResponse(pendingToolCalls []ToolCall, turnUsage Usage, toolRounds int) (toolsRequested bool, toolRoundsOut int, usageOut Usage)` - accumulates usage and routes; it does not touch `items`. If no pending calls or the round limit was already reached, sets `toolsRequested=false` and `flow.Goto(workflow.End)`. Otherwise increments `toolRoundsOut`, sets `toolsRequested=true` to trigger the `forEach` over `pendingToolCalls`, and on the last permitted round sets the ambient `finalCall` flag so the next `CallLLM` omits tools and forces a text answer.
- `ExecuteTool(currentTool ToolCall) (toolResults []ToolResult)` - executes the single tool call named by the `currentTool` forEach variable. The failure of a workflow tool is a JSON tool result too. Workflow tools run as dynamic subgraphs via `flow.Subgraph` (parks on the first call, returns the child's final state on re-entry); other tools run via a direct bus call, with the `QueryArguments` of the tool in the query, the other arguments in the body, and the path arguments of the URL empty. Moves the attachments that the tool returned from the output to the `Attachments` of the result. Returns its own single-element `toolResults`, which the append reducer merges into the `toolResults` state key. Pass to the workflow only the arguments that its `In` declares, and to the LLM only the fields of its final state that its `Out` declares, by the `InputSchema` and `OutputSchema` of the tool.
