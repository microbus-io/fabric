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
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// Tool is a Microbus endpoint in the form in which a provider microservice offers it to an LLM. You do not need to
// create one to use [Client.Chat], which takes the URLs of the endpoints and looks up the rest.
type Tool struct {
	Name           string         `json:"name,omitzero" jsonschema_description:"Name is the tool name presented to the LLM"`
	Description    string         `json:"description,omitzero" jsonschema_description:"Description is the natural-language description shown to the LLM"`
	InputSchema    jsontext.Value `json:"inputSchema,omitzero" jsonschema_description:"InputSchema is the JSON Schema for the tool's input parameters"`
	QueryArguments []string       `json:"queryArguments,omitzero" jsonschema_description:"QueryArguments are the names of the arguments that a call sends in the query of its request. It sends the others in the body"`
	OutputSchema   jsontext.Value `json:"outputSchema,omitzero" jsonschema_description:"OutputSchema is the JSON Schema of what the tool returns, if it is known"`
	URL            string         `json:"url,omitzero" jsonschema_description:"URL is the Microbus endpoint URL invoked when the LLM calls this tool"`
	Method         string         `json:"method,omitzero" jsonschema_description:"Method is the HTTP method used to invoke the endpoint"`
	Type           string         `json:"type,omitzero" jsonschema_description:"Type is the endpoint kind (function/workflow). Workflow tools are dispatched as dynamic subgraphs"`
}

// ToolCall is the request of an LLM to run a tool. The result of the tool is a [ToolResult] with the same ID, in an
// item of its own. A conversation that has a call without its result is refused by the providers.
type ToolCall struct {
	ID        string         `json:"id,omitzero" jsonschema_description:"ID is a unique identifier for this tool call"`
	Name      string         `json:"name,omitzero" jsonschema_description:"Name is the tool name the LLM wants to invoke"`
	Arguments jsontext.Value `json:"arguments,omitzero" jsonschema_description:"Arguments is the JSON-encoded arguments for the tool call"`
}

/*
ToolArguments converts the text that an LLM wrote as the arguments of a tool to the Arguments of a [ToolCall]. It is for
a provider microservice whose API gives the arguments as text rather than as JSON. An empty text becomes an empty
object, and a text that is not valid JSON becomes a JSON string. llm.core does not run a tool with arguments that are
not an object, and tells the LLM of the error.
*/
func ToolArguments(text string) jsontext.Value {
	if text == "" {
		return jsontext.Value("{}")
	}
	if jsontext.Value(text).IsValid() {
		return jsontext.Value(text)
	}
	encoded, _ := json.Marshal(text)
	return encoded
}

// AsItem returns the tool call as an item of a conversation.
func (tc ToolCall) AsItem() Item {
	return Item{ToolCall: &tc}
}

// ToolResult is what a tool returned to the LLM that called it, or the error if the tool failed.
type ToolResult struct {
	CallID string `json:"callId,omitzero" jsonschema_description:"CallID correlates this result with the ToolCall.ID that requested it"`
	Output string `json:"output,omitzero" jsonschema_description:"Output is the serialized result returned to the model"`
	// Attachments are the images, audio, video and documents that the tool returned, which are not in Output. If the
	// provider does not take the media type of one, the model is shown a note in its place, with the URI if it has one.
	// LiteLLM is an exception: the provider behind it may refuse the attachment, which fails the turn.
	Attachments []Attachment `json:"attachments,omitzero" jsonschema_description:"Attachments are the non-text parts (images/audio/video/documents) that the tool returned"`
}

// NewToolResult creates the result of the tool call with the ID. Call [ToolResult.AsItem] on it to place it in a
// conversation.
func NewToolResult(callID, output string) *ToolResult {
	return &ToolResult{CallID: callID, Output: output}
}

// AsItem returns the tool result as an item of a conversation.
func (tr ToolResult) AsItem() Item {
	return Item{ToolResult: &tr}
}
