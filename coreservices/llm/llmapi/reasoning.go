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

/*
Reasoning is what a provider returns of the reasoning of a model, for the model to pick up in the next turn. Pass it
back as it is and where it is, right before the message or the tool call that it belongs to. What it holds depends on
the provider:

  - ChatGPT and LiteLLM: the ID, the EncryptedContent, and if an effort is set, a Summary to display
  - Gemini: the Signature, or in an item of its own, a Summary to display, which is not sent back to the model
  - Claude: its reasoning is neither returned nor sent back

A provider leaves out an item that does not hold what it needs.
*/
type Reasoning struct {
	ID               string   `json:"id,omitzero" jsonschema_description:"ID identifies the reasoning at the provider (OpenAI and LiteLLM); empty for others"`
	Summary          []string `json:"summary,omitzero" jsonschema_description:"Summary is the parts of a readable text of the reasoning (OpenAI, LiteLLM and Gemini)"`
	Signature        string   `json:"signature,omitzero" jsonschema_description:"Signature is an opaque token that stands for the reasoning when it is sent back (Gemini)"`
	EncryptedContent string   `json:"encryptedContent,omitzero" jsonschema_description:"EncryptedContent is the encrypted reasoning to send back (OpenAI and LiteLLM)"`
}

// AsItem returns the reasoning as an item of a conversation.
func (r Reasoning) AsItem() Item {
	return Item{Reasoning: &r}
}
