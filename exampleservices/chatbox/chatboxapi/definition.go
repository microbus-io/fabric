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

package chatboxapi

import (
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "chatbox.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Chatbox"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 10

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Chatbox is a simulated LLM provider that needs no API key. It answers simple math questions, to demonstrate how an LLM calls tools.`

/*
Turn sends a conversation to the simulated model for a single reply, without running the tools that the model calls. It is
meant to be called by llm.core: use its Chat or ChatLoop instead, which run the tools too, and name chatbox.example as
the provider, since llm.core does not choose it by itself.

The model replies to a math question, such as "what is 6 * 7", with a call to the calculator if it is one of the tools,
and with the answer if not.
*/
var Turn = define.Function{ // MARKER: Turn
	Name: "Turn",
	Host: Hostname, Method: "POST", Route: ":444/turn",
	In: TurnIn{}, Out: TurnOut{},
}

// TurnIn are the input arguments of Turn.
type TurnIn struct { // MARKER: Turn
	Model   string              `json:"model,omitzero" jsonschema_description:"Model is the model identifier"`
	Items   []llmapi.Item       `json:"items,omitzero" jsonschema_description:"Items is the conversation history"`
	Tools   []llmapi.Tool       `json:"tools,omitzero" jsonschema_description:"Tools is the list of tools available to the LLM"`
	Options *llmapi.TurnOptions `json:"options,omitzero" jsonschema_description:"Options configures the turn"`
}

// TurnOut are the output arguments of Turn.
type TurnOut struct { // MARKER: Turn
	ItemsOut   []llmapi.Item `json:"items" jsonschema_description:"Items are the messages and the tool calls of the reply"`
	StopReason string        `json:"stopReason" jsonschema_description:"StopReason is why the turn ended: tool_use if the model calls a tool, or else end_turn"`
	Usage      llmapi.Usage  `json:"usage" jsonschema_description:"Usage counts the turn, but no tokens, since the model is simulated"`
}

// Demo serves a page on which to chat with the simulated model or with a real one. The page posts each message to the same
// URL, and gets the conversation back as JSON.
var Demo = define.Web{ // MARKER: Demo
	Name: "Demo",
	Host: Hostname, Method: "ANY", Route: "//chatbox.example/demo",
}
