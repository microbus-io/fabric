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

package chatgptllmapi

import (
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "chatgpt.llm.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "ChatGPTLLM"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 15

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The ChatGPT LLM provider microservice lets llm.core converse with the models of OpenAI, through the OpenAI Responses API.`

// ResponsesURL is the URL of the responses endpoint of the OpenAI API.
var ResponsesURL = define.Config{ // MARKER: ResponsesURL
	Name:       "ResponsesURL",
	Value:      string(""),
	Default:    "https://api.openai.com/v1/responses",
	Validation: "url",
}

// ModelsURL is the URL of the list of models of the OpenAI API, which tells the current models that the tiers and the
// aliases stand for.
var ModelsURL = define.Config{ // MARKER: ModelsURL
	Name:       "ModelsURL",
	Value:      string(""),
	Default:    "https://api.openai.com/v1/models",
	Validation: "url",
}

// APIKey is the API key for the OpenAI API. Without a key, llm.core uses this provider only for a call that names it.
var APIKey = define.Config{ // MARKER: APIKey
	Name:   "APIKey",
	Value:  string(""),
	Secret: true,
}

// RefreshModels periodically updates the models that the tiers and the aliases stand for from the list of models of the
// OpenAI API. If that fails, the earlier ones stay in use.
var RefreshModels = define.Ticker{ // MARKER: RefreshModels
	Name:     "RefreshModels",
	Interval: "6h",
}

/*
OnResolveProvider is fired by llm.core to find a provider for a model, if the call does not name one. This provider
answers ok=true if it has an API key and recognizes the model, which is a tier (fast, default or smart), an alias
(gpt-astra-latest, gpt-sol-latest, gpt-terra-latest or gpt-luna-latest), or a name that starts with gpt- or o and a
digit, e.g. gpt-5.5 or o3. A tier or an alias is recognized only if OpenAI lists a model for it. To use any other model,
name this provider in the call.
*/
var OnResolveProvider = define.InboundEvent{ // MARKER: OnResolveProvider
	Name:   "OnResolveProvider",
	Source: llmapi.OnResolveProvider,
}

/*
Turn sends a conversation to a model of OpenAI for a single reply, without running the tools that the model calls. It is
meant to be called by llm.core: use its Chat or ChatLoop instead, which run the tools too. The effort is left out for a
model whose name tells that it does not reason, such as gpt-4o.
*/
var Turn = define.Function{ // MARKER: Turn
	Name: "Turn",
	Host: Hostname, Method: "POST", Route: ":444/turn",
	In: TurnIn{}, Out: TurnOut{},
}

// TurnIn are the input arguments of Turn.
type TurnIn struct { // MARKER: Turn
	Model   string              `json:"model,omitzero"`
	Items   []llmapi.Item       `json:"items,omitzero"`
	Tools   []llmapi.Tool       `json:"tools,omitzero"`
	Options *llmapi.TurnOptions `json:"options,omitzero"`
}

// TurnOut are the output arguments of Turn.
type TurnOut struct { // MARKER: Turn
	ItemsOut   []llmapi.Item `json:"items"`
	StopReason string        `json:"stopReason"`
	Usage      llmapi.Usage  `json:"usage"`
}
