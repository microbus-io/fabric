/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package llm

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/openapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ llmapi.Client
)

/*
Service implements the llm.core microservice.

The LLM microservice lets other microservices converse with the large language models (LLMs) of several providers, and
lets the models call Microbus endpoints as tools.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

// logPrompt logs the tail of the conversation being sent to the LLM, at Debug level. The tail is the
// new input for this turn: a user/system message on the first turn, or the tool_result items on a
// tool-calling round - so it is labeled by what it actually is rather than always "prompt". Content can
// carry sensitive data and every turn hits this path, so it stays out of the default (INFO) stream;
// enable with MICROBUS_LOG_DEBUG=1 when diagnosing. Logged in full (no truncation).
func (svc *Service) logPrompt(ctx context.Context, items []llmapi.Item) {
	for i := len(items) - 1; i >= 0; i-- {
		switch items[i].Type() {
		case llmapi.ItemMessage:
			svc.LogDebug(ctx, "Calling LLM", "lastMessage", items[i].Message.Content)
			return
		case llmapi.ItemToolResult:
			svc.LogDebug(ctx, "Calling LLM", "lastToolResult", items[i].ToolResult.Output)
			return
		}
	}
}

// logCompletion emits the LLMTokens metric and logs the LLM's response turn at Debug level. The reply
// can carry sensitive content and every turn hits this path, so the content log is Debug-only; the
// prod-observable signal is the LLMTokens metric below, not a per-call INFO line.
func (svc *Service) logCompletion(ctx context.Context, provider string, turnItems []llmapi.Item, usage llmapi.Usage) {
	var toolNames []string
	for _, item := range turnItems {
		if item.ToolCall != nil {
			toolNames = append(toolNames, item.ToolCall.Name)
		}
	}
	svc.LogDebug(ctx, "LLM answered",
		"reply", llmapi.LastAssistantMessage(turnItems),
		"toolCalls", toolNames,
		"inputTokens", usage.InputTokens,
		"outputTokens", usage.OutputTokens,
	)

	model := usage.Model
	if usage.InputTokens > 0 {
		svc.IncrementLLMTokens(ctx, usage.InputTokens, provider, model, "input")
	}
	if usage.OutputTokens > 0 {
		svc.IncrementLLMTokens(ctx, usage.OutputTokens, provider, model, "output")
	}
	if usage.CacheReadTokens > 0 {
		svc.IncrementLLMTokens(ctx, usage.CacheReadTokens, provider, model, "cacheRead")
	}
	if usage.CacheWriteTokens > 0 {
		svc.IncrementLLMTokens(ctx, usage.CacheWriteTokens, provider, model, "cacheWrite")
	}
}

// resolveProvider selects the provider host for a Chat/ChatLoop call and normalizes the model. An explicit host
// (not empty and not "any") is used as-is. Otherwise it fires OnResolveProvider with the model and picks at random
// among the providers that answer ok, reading each responder's verified hostname from the response frame. An empty
// model defaults to "default". Resolution never falls back to the simulated provider (chatbox does not subscribe):
// if no provider answers ok, it returns a 503 so a missing key surfaces loudly.
func (svc *Service) resolveProvider(ctx context.Context, provider string, model string) (resolvedProvider string, resolvedModel string, err error) {
	resolvedModel = model
	if resolvedModel == "" {
		resolvedModel = llmapi.ModelDefault
	}
	if provider != "" && provider != llmapi.ProviderAny {
		return provider, resolvedModel, nil
	}
	var candidates []string
	for r := range llmapi.NewMulticastTrigger(svc).OnResolveProvider(ctx, resolvedModel) {
		ok, err := r.Get()
		if err != nil || !ok || r.HTTPResponse == nil {
			continue
		}
		host := frame.Of(r.HTTPResponse).FromHost()
		if host != "" {
			candidates = append(candidates, host)
		}
	}
	if len(candidates) == 0 {
		if ctx.Err() != nil {
			return "", "", errors.Trace(ctx.Err()) // Not for lack of a provider
		}
		return "", "", errors.New("no LLM provider configured for model", http.StatusServiceUnavailable, "model", resolvedModel)
	}
	return candidates[rand.IntN(len(candidates))], resolvedModel, nil
}

// turn calls the provider's Turn endpoint over the bus. A turn that did not complete, such as one that was truncated, is an
// error, so that it does not pass for an answer.
func (svc *Service) turn(ctx context.Context, provider string, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (turnItems []llmapi.Item, stopReason string, usage llmapi.Usage, err error) {
	svc.logPrompt(ctx, items)
	turnItems, stopReason, usage, err = llmapi.NewClient(svc).ForHost(provider).Turn(ctx, model, items, tools, options)
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	svc.logCompletion(ctx, provider, turnItems, usage)
	err = stopReasonError(stopReason, provider, model)
	if err != nil {
		return nil, "", llmapi.Usage{}, errors.Trace(err)
	}
	return turnItems, stopReason, usage, nil
}

// turnOptions returns the options of a chat that apply to each of its turns, or nil if none is set.
func turnOptions(options *llmapi.ChatOptions) *llmapi.TurnOptions {
	if options == nil || options.MaxTokens <= 0 && options.Temperature == nil && options.Effort == "" {
		return nil
	}
	return &llmapi.TurnOptions{
		MaxTokens:   options.MaxTokens,
		Temperature: options.Temperature,
		Effort:      options.Effort,
	}
}

// stopReasonError returns nil when the turn's stop reason is a normal completion
// (end_turn / stop_sequence / refusal / tool_use), and an error otherwise. Truncation
// (max_tokens), provider extensions (pause_turn), and unknown values fall through to
// the error path so silent partial responses cannot flow downstream.
func stopReasonError(stopReason, provider, model string) error {
	switch stopReason {
	case llmapi.StopReasonEndTurn, llmapi.StopReasonStopSequence, llmapi.StopReasonRefusal, llmapi.StopReasonToolUse:
		return nil
	case llmapi.StopReasonMaxTokens:
		return errors.New("LLM response truncated at max_tokens",
			http.StatusInsufficientStorage,
			"provider", provider,
			"model", model,
		)
	case llmapi.StopReasonPauseTurn:
		return errors.New("LLM returned pause_turn (provider extension not handled)",
			http.StatusBadGateway,
			"provider", provider,
			"model", model,
		)
	default:
		return errors.New("LLM returned unknown stop reason",
			http.StatusBadGateway,
			"provider", provider,
			"model", model,
			"stopReason", stopReason,
		)
	}
}

// requestedToolCalls returns the tool calls that the LLM made in a turn and awaits the results of, in order. A turn
// that did not stop to use tools, such as one that was refused, awaits none.
func requestedToolCalls(turnItems []llmapi.Item, stopReason string) (toolCalls []llmapi.ToolCall) {
	if stopReason != llmapi.StopReasonToolUse {
		return nil
	}
	for _, item := range turnItems {
		if item.ToolCall != nil {
			toolCalls = append(toolCalls, *item.ToolCall)
		}
	}
	return toolCalls
}

// skippedToolCalls returns a result for each tool call of a turn that did not stop to use tools, which says that it was
// not executed. Providers refuse a conversation that holds a call without a result.
func skippedToolCalls(turnItems []llmapi.Item, stopReason string) (results []llmapi.Item) {
	if stopReason == llmapi.StopReasonToolUse {
		return nil
	}
	for _, item := range turnItems {
		if item.ToolCall != nil {
			results = append(results, llmapi.NewToolResult(item.ToolCall.ID, `{"error":"tool call not executed"}`).AsItem())
		}
	}
	return results
}

// finalTurnError returns an error if the LLM called a tool in the final turn of a conversation, which offers it none.
// The LLM has not given its answer, and cannot be given the result of the call.
func finalTurnError(turnItems []llmapi.Item, stopReason, provider, model string) error {
	if len(requestedToolCalls(turnItems, stopReason)) == 0 {
		return nil
	}
	return errors.New("LLM called a tool after the limit of tool rounds",
		http.StatusBadGateway,
		"provider", provider,
		"model", model,
	)
}

/*
Turn sends a conversation to an LLM for a single reply, without running the tools that the LLM calls. The reply is the
items that the turn adds, and not the whole conversation. Each provider microservice implements it, and llm.core itself
only returns a 501. Use Chat or ChatLoop instead, which choose the provider and run the tools. To call a provider
directly nonetheless, address its hostname with ForHost, e.g. claude.llm.core.
*/
func (svc *Service) Turn(ctx context.Context, model string, items []llmapi.Item, tools []llmapi.Tool, options *llmapi.TurnOptions) (itemsOut []llmapi.Item, stopReason string, usage llmapi.Usage, err error) { // MARKER: Turn
	return nil, "", llmapi.Usage{}, errors.New("stub, not implemented on llm.core", http.StatusNotImplemented)
}

/*
Chat sends a conversation to an LLM and returns it with the reply added to its end. If the LLM calls any of the tools
that it is offered, Chat runs them and sends back their results, until the LLM gives its final answer.

The provider is the hostname of a provider microservice, e.g. claude.llm.core. If the provider is empty or "any", Chat
picks one at random among the providers that have an API key and recognize the model, and fails with a 503 if there is
none. The model is a tier (fast, default or smart), the alias of a provider for the latest model of a family (e.g.
claude-opus-latest), or the name of a model. An empty model means default. To keep the same provider in the next call,
pass the resolvedProvider that this one returns.

Each of the toolURLs names a function by its method and URL, e.g. GET https://my.service/path, as the MethodURL of its
definition returns them. Without a method, or with ANY, it is POST. Chat fails before it calls the LLM if a tool cannot
be found, is not a function, or is not allowed by the claims of the caller. A workflow is refused with a 400: run the
ChatLoop workflow to use one as a tool.

A tool that fails does not fail Chat: the LLM is told of the error instead. Outside LOCAL and TESTING, it is given the
message of a 4xx, but only the standard text of any other status. After the limit of tool rounds, the LLM is asked for
its answer without tools.

A reply that is cut off by the limit of tokens is a 507. A model that declines to answer is not an error, and its reply
can be empty. An error comes without the items of the turns before it, so a retry starts the conversation over and runs
its tools again. llmapi.RetryAfter tells whether the error is a rate limit or an overload that may pass, and how long
to wait. Run the ChatLoop workflow for a conversation that must survive a failure.
*/
func (svc *Service) Chat(ctx context.Context, provider string, model string, items []llmapi.Item, toolURLs []string, options *llmapi.ChatOptions) (itemsOut []llmapi.Item, usage llmapi.Usage, resolvedProvider string, err error) { // MARKER: Chat
	// Resolve the provider once, up front, so the whole conversation runs against one provider. An empty or "any"
	// provider is resolved via OnResolveProvider from the model; an empty model becomes "default".
	resolvedProvider, model, err = svc.resolveProvider(ctx, provider, model)
	if err != nil {
		return nil, llmapi.Usage{}, "", errors.Trace(err)
	}

	tools, err := svc.fetchTools(ctx, toolURLs)
	if err != nil {
		return nil, llmapi.Usage{}, "", errors.Trace(err)
	}
	for _, tool := range tools {
		if tool.Type == openapi.FeatureWorkflow {
			return nil, llmapi.Usage{}, "", errors.New("workflow tool requires ChatLoop",
				"url", tool.URL,
				http.StatusBadRequest,
			)
		}
	}

	maxRounds := svc.MaxToolRounds()
	if options != nil && options.MaxToolRounds > 0 {
		maxRounds = options.MaxToolRounds
	}
	turnOpts := turnOptions(options)

	itemsOut = slices.Clone(items)
	for round := 0; ; round++ {
		// Past the limit of tool rounds, a final turn without tools gets a text answer
		finalTurn := round == maxRounds
		if finalTurn {
			tools = nil
		}
		turnItems, stopReason, turnUsage, err := svc.turn(ctx, resolvedProvider, model, itemsOut, tools, turnOpts)
		if err != nil {
			return nil, llmapi.Usage{}, "", errors.Trace(err)
		}
		if finalTurn {
			err = finalTurnError(turnItems, stopReason, resolvedProvider, model)
			if err != nil {
				return nil, llmapi.Usage{}, "", errors.Trace(err)
			}
		}
		usage.Add(turnUsage)
		itemsOut = append(itemsOut, turnItems...)

		// The LLM is done if it awaits no tools. A tool_use without any tool calls is a bug of the provider, and is
		// taken for done too.
		toolCalls := requestedToolCalls(turnItems, stopReason)
		if len(toolCalls) == 0 {
			itemsOut = append(itemsOut, skippedToolCalls(turnItems, stopReason)...)
			return itemsOut, usage, resolvedProvider, nil
		}
		for _, tc := range toolCalls {
			result, err := svc.executeTool(ctx, tc, tools)
			if err != nil {
				return nil, llmapi.Usage{}, "", errors.Trace(err)
			}
			itemsOut = append(itemsOut, result.AsItem())
		}
	}
}

/*
InitChat is the first step of the ChatLoop workflow, and is not meant for other workflows. It chooses the provider
and looks up the tools that the LLM can call.
*/
func (svc *Service) InitChat(ctx context.Context, flow *workflow.Flow, provider string, model string, items []llmapi.Item, toolURLs []string, options *llmapi.ChatOptions) (err error) { // MARKER: InitChat
	// Resolve the provider once for the whole workflow and persist it, plus the normalized model, into flow state so
	// every CallLLM in the loop dispatches to the same provider. Doing it here rather than per CallLLM keeps
	// resolution a single, persisted, retryable step and avoids mid-conversation provider drift.
	resolvedProvider, resolvedModel, err := svc.resolveProvider(ctx, provider, model)
	if err != nil {
		return errors.Trace(err)
	}
	flow.Set("provider", resolvedProvider)
	flow.Set("model", resolvedModel)

	// InitChat is a pure setup step: it seeds the ambient flow state the rest of the loop reads
	// (toolSchemas, turnOptions, maxToolRounds) and the tool-round counter (toolRounds), and declares
	// no output arguments.
	tools, err := svc.fetchTools(ctx, toolURLs)
	if err != nil {
		return errors.Trace(err)
	}
	if len(tools) > 0 {
		flow.Set("toolSchemas", tools)
	}
	maxToolRounds := svc.MaxToolRounds()
	if options != nil && options.MaxToolRounds > 0 {
		maxToolRounds = options.MaxToolRounds
	}
	flow.Set("maxToolRounds", maxToolRounds)
	turnOpts := turnOptions(options)
	if turnOpts != nil {
		flow.Set("turnOptions", turnOpts)
	}
	flow.Set("toolRounds", 0)
	return nil
}

/*
CallLLM is the step of the ChatLoop workflow that calls the LLM, and is not meant for other workflows. It adds the
results of the tools that ran before it, and the reply of the LLM, to the conversation. If the provider limits the rate,
is overloaded or is not on the bus, the step is tried again for as long as the RateLimitHorizon config allows.
*/
func (svc *Service) CallLLM(ctx context.Context, flow *workflow.Flow, provider string, model string, items []llmapi.Item, toolResults []llmapi.ToolResult) (itemsOut []llmapi.Item, pendingToolCalls []llmapi.ToolCall, turnUsage llmapi.Usage, err error) { // MARKER: CallLLM
	// Fold the prior round's tool results (appended into toolResults by the fan-in reducer) into the
	// conversation. On the first call (FirstLLM) there are none.
	convo := slices.Clip(items)
	for _, tr := range toolResults {
		convo = append(convo, tr.AsItem())
	}

	// Read tool schemas
	var tools []llmapi.Tool
	flow.Get("toolSchemas", &tools)

	// Read turn options
	var turnOpts *llmapi.TurnOptions
	flow.Get("turnOptions", &turnOpts)

	// finalCall is set by ProcessResponse once the tool-round limit is reached. On the final call we
	// offer no tools, forcing the model to produce a text answer instead of another (unexecutable)
	// round of tool calls. Mirrors the live Chat loop's post-limit "one final call without tools".
	var finalCall bool
	flow.Get("finalCall", &finalCall)
	if finalCall {
		tools = nil
	}

	// Call the LLM. An error fails the step, so that the OnError route of the workflow, if any, handles it.
	turnItems, stopReason, turnUsage, err := svc.turn(ctx, provider, model, convo, tools, turnOpts)
	if err != nil {
		// A rate-limited error carries a retryAfter, whose presence is the signal to retry, whatever the status code.
		// The step backs off from a second, doubling to an hour, each delay shortened at random by up to a fifth so that the
		// steps that a throttle held do not all arrive together, and also waits for retryAfter, which neither the jitter
		// shortens nor the horizon counts.
		//
		// A provider that is off the bus, such as while it restarts, is waited for in the same way. Nothing ran.
		wait, retryable := llmapi.RetryAfter(err)
		if retryable || errors.FaultCode(err) == "undelivered" {
			yield, err := flow.Retry(time.Second, 2.0, time.Hour, 0.2, svc.RateLimitHorizon())
			if err != nil {
				return nil, nil, llmapi.Usage{}, errors.Trace(err)
			}
			if yield {
				flow.Sleep(wait)
				// Leave items as they were, and toolResults untouched so the next run folds them in again
				return items, nil, llmapi.Usage{}, nil
			}
		}
		return nil, nil, llmapi.Usage{}, errors.Trace(err)
	}
	if finalCall {
		err = finalTurnError(turnItems, stopReason, provider, model)
		if err != nil {
			return nil, nil, llmapi.Usage{}, errors.Trace(err)
		}
	}

	// Commit: the fold is now permanent, so clear the reduced toolResults key (else the next round's
	// fan-in would fold onto this round's results), and write the whole conversation back to `items`
	if len(toolResults) > 0 {
		flow.Del("toolResults")
	}
	itemsOut = append(convo, turnItems...)
	itemsOut = append(itemsOut, skippedToolCalls(turnItems, stopReason)...)
	return itemsOut, requestedToolCalls(turnItems, stopReason), turnUsage, nil
}

/*
ProcessResponse is the step of the ChatLoop workflow that follows each reply of the LLM, and is not meant for other
workflows. It adds up the usage, and either has the tools that the LLM called run or ends the workflow.
*/
func (svc *Service) ProcessResponse(ctx context.Context, flow *workflow.Flow, pendingToolCalls []llmapi.ToolCall, turnUsage llmapi.Usage, toolRounds int) (toolsRequested bool, toolRoundsOut int, usageOut llmapi.Usage, err error) { // MARKER: ProcessResponse
	// maxToolRounds is ambient config seeded once by InitChat.
	var maxToolRounds int
	flow.Get("maxToolRounds", &maxToolRounds)

	flow.Get("usage", &usageOut)
	usageOut.Add(turnUsage)

	toolRoundsOut = toolRounds

	// ProcessResponse does not touch the `items` state key - CallLLM is its sole writer. This step only
	// accumulates usage and routes: fan out to execute the pending tool calls, or end the loop. The
	// ExecuteTool branches write the `toolResults` state key (Append-reduced at the fan-in), which the
	// next CallLLM folds into `items`.

	// Done when the model returned no tool calls (natural completion). The round limit is a failsafe against
	// an unbounded loop: CallLLM fails if the final tool-less call still comes back with tool calls.
	done := len(pendingToolCalls) == 0 || toolRounds >= maxToolRounds
	if done {
		toolsRequested = false
		// Delete what is of this run alone: Continue starts from the final state, where a finalCall, or the tools
		// and options that InitChat does not set again, would affect the turns of the next run.
		flow.Del(
			"toolSchemas",
			"turnOptions",
			"pendingToolCalls",
			"maxToolRounds",
			"turnUsage",
			"toolResults",
			"finalCall",
		)
		flow.Goto(workflow.End)
		return toolsRequested, toolRoundsOut, usageOut, nil
	}

	// Tool calls present and under the limit: fan out to execute them.
	toolsRequested = true
	toolRoundsOut = toolRounds + 1
	// When this is the last permitted tool round, arm finalCall so the following CallLLM omits tools
	// and the model must return a text answer, rather than the loop ending on dangling, unexecuted
	// tool_use items. Mirrors the live Chat loop's post-limit "one final call without tools".
	if toolRoundsOut >= maxToolRounds {
		flow.Set("finalCall", true)
	}

	return toolsRequested, toolRoundsOut, usageOut, nil
}

/*
ExecuteTool is the step of the ChatLoop workflow that runs one tool that the LLM called, and is not meant for other
workflows. If the tool fails, its result tells the LLM so, and the conversation goes on.
*/
func (svc *Service) ExecuteTool(ctx context.Context, flow *workflow.Flow, currentTool llmapi.ToolCall) (toolResults []llmapi.ToolResult, err error) { // MARKER: ExecuteTool
	// toolSchemas is ambient flow state set once by InitChat, not a per-branch argument.
	var toolSchemas []llmapi.Tool
	flow.Get("toolSchemas", &toolSchemas)

	// Find the tool definition. executeTool tells the LLM if there is none.
	var def llmapi.Tool
	for _, t := range toolSchemas {
		if t.Name == currentTool.Name {
			def = t
			break
		}
	}

	// Workflow tools are executed as dynamic subgraphs. flow.Subgraph parks the step on the first
	// call (yield) and returns the child's final state on re-entry.
	if def.Type == openapi.FeatureWorkflow {
		arguments, err := toolArguments(currentTool)
		if err != nil {
			svc.IncrementToolCalls(ctx, 1, def.URL, def.Type, "error")
			return []llmapi.ToolResult{{CallID: currentTool.ID, Output: string(svc.toolErrorResult(err))}}, nil
		}
		// The state of a flow can hold any field, so only those that the workflow declares pass to and from the LLM
		var in map[string]jsontext.Value
		err = json.Unmarshal(arguments, &in)
		if err != nil {
			return nil, errors.Trace(err)
		}
		in, err = declaredFields(in, def.InputSchema)
		if err != nil {
			return nil, errors.Trace(err)
		}
		var out map[string]jsontext.Value
		yield, err := flow.Subgraph(def.URL, in, &out)
		if err != nil {
			svc.IncrementToolCalls(ctx, 1, def.URL, def.Type, "error")
			// Return the error as a tool result rather than failing the whole conversation
			return []llmapi.ToolResult{{CallID: currentTool.ID, Output: string(svc.toolErrorResult(err))}}, nil
		}
		if yield {
			return nil, nil // parked, child workflow running; counted on re-entry
		}
		out, err = declaredFields(out, def.OutputSchema)
		if err != nil {
			return nil, errors.Trace(err)
		}
		svc.IncrementToolCalls(ctx, 1, def.URL, def.Type, "ok")
		// Re-entry: the child's declared outputs are the tool result. Return a single-element delta that the
		// fan-in appends into the `toolResults` state key (Append-reduced).
		if len(out) == 0 {
			out = map[string]jsontext.Value{"status": jsontext.Value(`"completed"`)}
		}
		resultJSON, _ := json.Marshal(out, json.Deterministic(true))
		result, err := toolResult(currentTool.ID, resultJSON, def.OutputSchema)
		if err != nil {
			return nil, errors.Trace(err)
		}
		return []llmapi.ToolResult{result}, nil
	}

	// Regular endpoint tools are executed via direct bus call
	result, err := svc.executeTool(ctx, currentTool, toolSchemas)
	if err != nil {
		return nil, errors.Trace(err)
	}

	// Single-element delta; the fan-in appends it into the `toolResults` state key (Append-reduced).
	return []llmapi.ToolResult{result}, nil
}

/*
ChatLoop is a workflow that sends a conversation to an LLM and runs the tools that the LLM calls, until it gives its
final answer. Unlike the Chat function, it keeps the conversation when a microservice restarts, waits out the rate
limits of the provider, and can run workflows as tools.

The provider is the hostname of a provider microservice, e.g. claude.llm.core. If the provider is empty or "any",
ChatLoop picks one at random among the providers that have an API key and recognize the model, and fails with a 503 if
there is none. The model is a tier (fast, default or smart), the alias of a provider for the latest model of a family
(e.g. claude-opus-latest), or the name of a model. An empty model means default.

Each of the toolURLs names a function or a workflow by its method and URL, e.g. GET https://my.service/path, as the
MethodURL of its definition returns them. Without a method, or with ANY, it is POST. ChatLoop fails before it calls the
LLM if a tool cannot be found, is neither of these, or is not allowed by the claims of the actor.

A tool that fails does not fail the workflow: the LLM is told of the error instead. Outside LOCAL and TESTING, it is
given the message of a 4xx, but only the standard text of any other status. After the limit of tool rounds, the LLM is
asked for its answer without tools.

A tool can run more than once for one call of the LLM, since the foreman runs a task again if it was cut off, such as by
a shutdown. So expose an operation that must not be repeated as a workflow, whose tasks can key it by their step key.

A reply that is cut off by the limit of tokens fails the workflow with a 507. A model that declines to answer does not
fail it, and its reply can be empty.
*/
func (svc *Service) ChatLoop(ctx context.Context) (graph *workflow.Graph, err error) { // MARKER: ChatLoop
	graph = workflow.NewGraph("ChatLoop")
	graph.SetURL("InitChat", llmapi.InitChat.URL())
	// FirstLLM and NextLLM are two graph positions sharing one task URL. FirstLLM is the
	// initial sequential call after InitChat; NextLLM is the fan-in nexus for the per-round
	// tool cohort. Both dispatch to the same CallLLM task. Splitting them lets the lineage
	// validator pop the cohort frame at NextLLM without conflicting with the initial entry,
	// which has no frame to pop.
	graph.SetURL("FirstLLM", llmapi.CallLLM.URL())
	graph.SetURL("NextLLM", llmapi.CallLLM.URL())
	graph.SetURL("ProcessResponse", llmapi.ProcessResponse.URL())
	graph.SetURL("ExecuteTool", llmapi.ExecuteTool.URL())
	graph.SetFanIn("NextLLM")
	// Each forEach branch (ExecuteTool) gives one tool_result, and the reducer concatenates them at the
	// NextLLM fan-in. The next CallLLM folds the assembled toolResults into the conversation and clears the
	// key. No branch writes items: their reducer is for Continue, whose items are added to the conversation.
	graph.SetReducer("toolResults", workflow.ReducerAppend)
	graph.SetReducer("items", workflow.ReducerAppend)
	graph.AddTransition("InitChat", "FirstLLM")
	graph.AddTransition("FirstLLM", "ProcessResponse")
	// When ProcessResponse decides the conversation is done (no tools requested or round
	// limit exceeded), it calls flow.Goto(workflow.End) to exit the loop.
	graph.AddTransitionGoto("ProcessResponse", workflow.End)
	// Otherwise the forEach fans out one ExecuteTool per pending tool call; all branches
	// converge at NextLLM via the fan-in.
	graph.AddTransitionForEach("ProcessResponse", "ExecuteTool", "pendingToolCalls", "currentTool")
	graph.AddTransition("ExecuteTool", "NextLLM")
	graph.AddTransition("NextLLM", "ProcessResponse")
	return graph, nil
}
