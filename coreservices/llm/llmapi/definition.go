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

package llmapi

import (
	"time"

	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "llm.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "LLM"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 38

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The LLM microservice lets other microservices converse with the large language models (LLMs) of several providers, and lets the models call Microbus endpoints as tools.`

// ProviderAny is the provider to pass to Chat or ChatLoop to use any provider that has an API key and recognizes the
// model. An empty provider means the same.
const ProviderAny = "any"

/*
Tiers of models, from the least to the most capable, to pass as the model of Chat or ChatLoop in place of the name of a
model. Each provider maps them to current models of its own. The models behind LiteLLM have only the tiers that its
proxy lists as models by these names. An empty model means ModelDefault.
*/
const (
	ModelFast    = "fast"
	ModelDefault = "default"
	ModelSmart   = "smart"
)

/*
RateLimitHorizon is how long the ChatLoop workflow keeps trying a provider that limits its rate, is overloaded, or is
not on the bus, such as while it restarts or because its name is mistyped. Past it, the workflow fails with the error of
the last attempt.

The wait between attempts starts at about a second and doubles up to an hour. If the provider says how long to wait,
that time is added, but does not count toward the horizon. The default of 96 hours covers a quota that resets daily and
the backlog after it. The Chat function does not retry.
*/
var RateLimitHorizon = define.Config{ // MARKER: RateLimitHorizon
	Name:       "RateLimitHorizon",
	Value:      time.Duration(0),
	Default:    "96h",
	Validation: "dur [1s,]",
}

// MaxToolRounds is how many rounds of tool calls an LLM can make in one Chat or ChatLoop. After the last one, it must
// give its answer without tools. The LLM can call several tools in one round. The options of a call can override the
// limit.
var MaxToolRounds = define.Config{ // MARKER: MaxToolRounds
	Name:       "MaxToolRounds",
	Value:      int(0),
	Default:    "10",
	Validation: "int [1,50]",
}

// LLMTokens counts the tokens of each LLM turn. The direction is input, output, cacheRead or cacheWrite. The input
// leaves out the tokens read from or written to the cache, and the output includes those spent on reasoning.
var LLMTokens = define.Metric{ // MARKER: LLMTokens
	Name: "LLMTokens",
	Kind: define.Counter, Value: int(0), Labels: []string{"provider", "model", "direction"},
	OTelName: "microbus_llm_tokens",
}

// ToolCalls counts the tools that LLMs called, by the URL of the tool, its type (function or workflow) and the outcome
// (ok or error). A call of a tool that does not exist is not counted.
var ToolCalls = define.Metric{ // MARKER: ToolCalls
	Name: "ToolCalls",
	Kind: define.Counter, Value: int(0), Labels: []string{"tool_url", "tool_type", "outcome"},
	OTelName: "microbus_llm_tool_calls",
}

/*
OnResolveProvider is fired to find a provider for a model when Chat or ChatLoop is not told which one to use. A provider
microservice handles it, and answers ok=true if it has an API key and recognizes the model, which can be a tier, an
alias or a name. One of those that do is chosen at random, and its Turn is called. A provider that does not handle the
event, such as the simulated chatbox.example, is used only if the call names it.
*/
var OnResolveProvider = define.OutboundEvent{ // MARKER: OnResolveProvider
	Name: "OnResolveProvider",
	Host: Hostname, Method: "POST", Route: ":417/on-resolve-provider",
	In: OnResolveProviderIn{}, Out: OnResolveProviderOut{},
}

// OnResolveProviderIn are the input arguments of OnResolveProvider.
type OnResolveProviderIn struct { // MARKER: OnResolveProvider
	Model string `json:"model,omitzero"`
}

// OnResolveProviderOut are the output arguments of OnResolveProvider.
type OnResolveProviderOut struct { // MARKER: OnResolveProvider
	OK bool `json:"ok"`
}

/*
Chat sends a conversation to an LLM, runs its requested function tools, and returns the conversation with the new
turns appended. Tool failures become results for the model. In LAB and PROD, only 4xx errors keep their full
message. When the tool-round limit is reached, Chat asks for one final answer without tools.

Set provider to a provider hostname. An empty value or "any" selects a provider at random from those that report
support for the model, or returns 503 if none do. The model can be a tier (fast, default or smart), an alias or a
model name. An empty model uses the default tier. Pass resolvedProvider back to keep the same provider on a later call.

Supply function toolURLs as method and URL pairs, as their definitions' MethodURL methods return them. A missing
method or ANY means POST. Chat resolves the tools against the caller's claims before sending the conversation.
Workflow tools return 400. Use ChatLoop to call them.

A truncated reply returns 507. A refusal can return an empty answer. On an error, Chat returns no partial
conversation. Retrying can execute tools again. Use llmapi.RetryAfter to check for a provider retry delay, or use
ChatLoop to keep the conversation in a durable flow.
*/
var Chat = define.Function{ // MARKER: Chat
	Name: "Chat",
	Host: Hostname, Method: "POST", Route: ":444/chat",
	In: ChatIn{}, Out: ChatOut{},
}

// ChatIn are the input arguments of Chat.
type ChatIn struct { // MARKER: Chat
	Provider string       `json:"provider,omitzero" jsonschema_description:"provider is the hostname of a provider microservice, e.g. claude.llm.core; empty or any auto-selects a configured provider"`
	Model    string       `json:"model,omitzero" jsonschema_description:"model is a tier (fast, default, smart), a provider family alias, or a concrete model name; empty means default"`
	Items    []Item       `json:"items,omitzero" jsonschema_description:"items is the conversation history to send to the LLM"`
	ToolURLs []string     `json:"toolURLs,omitzero" jsonschema_description:"toolURLs is the list of Microbus endpoints exposed to the LLM, each its method and URL, e.g. GET https://my.service/path"`
	Options  *ChatOptions `json:"options,omitzero" jsonschema_description:"options sets the limit of tool rounds, the max tokens, the temperature and the reasoning effort; leave it out for the defaults"`
}

// ChatOut are the output arguments of Chat.
type ChatOut struct { // MARKER: Chat
	ItemsOut         []Item `json:"items" jsonschema_description:"items is the full conversation including new items produced by the LLM"`
	Usage            Usage  `json:"usage" jsonschema_description:"usage is the aggregate token consumption across all turns"`
	ResolvedProvider string `json:"resolvedProvider" jsonschema_description:"resolvedProvider is the provider hostname that served the conversation, resolved when the caller passed an empty or any provider"`
}

/*
Turn sends a conversation to an LLM for a single reply, without running the tools that the LLM calls. The reply is the
items that the turn adds, and not the whole conversation. Each provider microservice implements it, and llm.core itself
only returns a 501. Use Chat or ChatLoop instead, which choose the provider and run the tools. To call a provider
directly nonetheless, address its hostname with ForHost, e.g. claude.llm.core.
*/
var Turn = define.Function{ // MARKER: Turn
	Name: "Turn",
	Host: Hostname, Method: "POST", Route: ":444/turn",
	In: TurnIn{}, Out: TurnOut{},
}

// TurnIn are the input arguments of Turn.
type TurnIn struct { // MARKER: Turn
	Model   string       `json:"model,omitzero" jsonschema_description:"model is a tier (fast, default, smart), a family alias of the provider, or a concrete model name; required"`
	Items   []Item       `json:"items,omitzero" jsonschema_description:"items is the conversation history to send to the LLM"`
	Tools   []Tool       `json:"tools,omitzero" jsonschema_description:"tools is the resolved tool definitions with schemas"`
	Options *TurnOptions `json:"options,omitzero" jsonschema_description:"options sets the max tokens, the temperature and the reasoning effort; leave it out for the defaults of the provider"`
}

// TurnOut are the output arguments of Turn.
type TurnOut struct { // MARKER: Turn
	ItemsOut   []Item `json:"items" jsonschema_description:"items is the LLM's response turn: reasoning, message, and tool_call items in order"`
	StopReason string `json:"stopReason" jsonschema_description:"stopReason is why the reply ended: end_turn, tool_use, max_tokens, stop_sequence, refusal, pause_turn, or empty if unknown"`
	Usage      Usage  `json:"usage" jsonschema_description:"usage is the token consumption for this single turn"`
}

// InitChat is the first step of the ChatLoop workflow, and is not meant for other workflows. It chooses the provider
// and looks up the tools that the LLM can call.
var InitChat = define.Task{ // MARKER: InitChat
	Name: "InitChat",
	Host: Hostname, Method: "POST", Route: ":428/init-chat",
	In: InitChatIn{}, Out: InitChatOut{},
}

// InitChatIn are the input arguments of InitChat.
type InitChatIn struct { // MARKER: InitChat
	Provider string       `json:"provider,omitzero" jsonschema_description:"provider is the hostname of a provider microservice, e.g. claude.llm.core; empty or any auto-selects a configured provider"`
	Model    string       `json:"model,omitzero" jsonschema_description:"model is a tier (fast, default, smart), a provider family alias, or a concrete model name; empty means default"`
	Items    []Item       `json:"items,omitzero" jsonschema_description:"items is the initial conversation history sent to the LLM"`
	ToolURLs []string     `json:"toolURLs,omitzero" jsonschema_description:"toolURLs is the list of Microbus endpoints exposed to the LLM, each its method and URL, e.g. GET https://my.service/path"`
	Options  *ChatOptions `json:"options,omitzero" jsonschema_description:"options sets the limit of tool rounds, the max tokens, the temperature and the reasoning effort; leave it out for the defaults"`
}

// InitChatOut are the output arguments of InitChat, which has none.
type InitChatOut struct { // MARKER: InitChat
}

/*
CallLLM is the step of the ChatLoop workflow that calls the LLM, and is not meant for other workflows. It adds the
results of the tools that ran before it, and the reply of the LLM, to the conversation. If the provider limits the rate,
is overloaded or is not on the bus, the step is tried again for as long as the RateLimitHorizon config allows.
*/
var CallLLM = define.Task{ // MARKER: CallLLM
	Name: "CallLLM",
	Host: Hostname, Method: "POST", Route: ":428/call-llm",
	In: CallLLMIn{}, Out: CallLLMOut{},
}

// CallLLMIn are the input arguments of CallLLM.
type CallLLMIn struct { // MARKER: CallLLM
	Provider    string       `json:"provider,omitzero"`
	Model       string       `json:"model,omitzero"`
	Items       []Item       `json:"items,omitzero"`
	ToolResults []ToolResult `json:"toolResults,omitzero"`
}

// CallLLMOut are the output arguments of CallLLM. ItemsOut is the whole conversation, and PendingToolCalls are the
// tools to run next.
type CallLLMOut struct { // MARKER: CallLLM
	ItemsOut         []Item     `json:"items"`
	PendingToolCalls []ToolCall `json:"pendingToolCalls"`
	TurnUsage        Usage      `json:"turnUsage"`
}

// ProcessResponse is the step of the ChatLoop workflow that follows each reply of the LLM, and is not meant for other
// workflows. It adds up the usage, and either has the tools that the LLM called run or ends the workflow.
var ProcessResponse = define.Task{ // MARKER: ProcessResponse
	Name: "ProcessResponse",
	Host: Hostname, Method: "POST", Route: ":428/process-response",
	In: ProcessResponseIn{}, Out: ProcessResponseOut{},
}

// ProcessResponseIn are the input arguments of ProcessResponse.
type ProcessResponseIn struct { // MARKER: ProcessResponse
	PendingToolCalls []ToolCall `json:"pendingToolCalls,omitzero"`
	TurnUsage        Usage      `json:"turnUsage,omitzero"`
	ToolRounds       int        `json:"toolRounds,omitzero"`
}

// ProcessResponseOut are the output arguments of ProcessResponse.
type ProcessResponseOut struct { // MARKER: ProcessResponse
	ToolsRequested bool  `json:"toolsRequested"`
	ToolRoundsOut  int   `json:"toolRounds"`
	UsageOut       Usage `json:"usage"`
}

// ExecuteTool is the step of the ChatLoop workflow that runs one tool that the LLM called, and is not meant for other
// workflows. If the tool fails, its result tells the LLM so, and the conversation goes on.
var ExecuteTool = define.Task{ // MARKER: ExecuteTool
	Name: "ExecuteTool",
	Host: Hostname, Method: "POST", Route: ":428/execute-tool",
	In: ExecuteToolIn{}, Out: ExecuteToolOut{},
}

// ExecuteToolIn are the input arguments of ExecuteTool.
type ExecuteToolIn struct { // MARKER: ExecuteTool
	CurrentTool ToolCall `json:"currentTool,omitzero"`
}

// ExecuteToolOut are the output arguments of ExecuteTool. ToolResults holds the result of the one tool.
type ExecuteToolOut struct { // MARKER: ExecuteTool
	ToolResults []ToolResult `json:"toolResults"`
}

/*
ChatLoop sends a conversation to an LLM and runs its requested function or workflow tools in a durable flow, which
survives a restart. It tries again when the provider limits the rate, is overloaded or is not on the bus, for as long as
the RateLimitHorizon config allows.

Set provider to a provider hostname. An empty value or "any" selects a provider at random from those that report support
for the model, or fails with a 503 if none do. The model can be a tier (fast, default or smart), an alias or a model
name. An empty model uses the default tier.

Supply toolURLs as method and URL pairs. A missing method or ANY means POST. ChatLoop resolves them against the
flow actor's claims before the first turn. Tool failures become results for the model. In LAB and PROD, only 4xx
errors keep their full message. After the tool-round limit, the model gets one final turn without tools. A truncated
reply fails the flow with 507. A refusal can return an empty answer.

A tool can run more than once for one call of the LLM, such as after a shutdown cut it off, so make tools with side
effects safe to repeat. The tasks of a workflow tool can key their work by their step key, which stays the same when a
step runs again.
*/
var ChatLoop = define.Workflow{ // MARKER: ChatLoop
	Name: "ChatLoop",
	Host: Hostname, Method: "GET", Route: ":428/chat-loop",
	In: ChatLoopIn{}, Out: ChatLoopOut{},
}

// ChatLoopIn are the input arguments of ChatLoop.
type ChatLoopIn struct { // MARKER: ChatLoop
	Provider string       `json:"provider,omitzero"`
	Model    string       `json:"model,omitzero"`
	Items    []Item       `json:"items,omitzero"`
	ToolURLs []string     `json:"toolURLs,omitzero" jsonschema_description:"toolURLs is the list of Microbus endpoints exposed to the LLM, each its method and URL, e.g. GET https://my.service/path"`
	Options  *ChatOptions `json:"options,omitzero"`
}

// ChatLoopOut are the output arguments of ChatLoop. If the flow continues an earlier one, both the items and the usage
// are those of the whole conversation, the earlier flow included.
type ChatLoopOut struct { // MARKER: ChatLoop
	ItemsOut []Item `json:"items"`
	Usage    Usage  `json:"usage"`
}
