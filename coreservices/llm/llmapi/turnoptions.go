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
TurnOptions are the options of a Turn. A field that is left at its zero value takes the default of the provider.

MaxTokens limits the reply. If the reply reaches the limit, Turn returns what there is of it with the stop reason
[StopReasonMaxTokens]. By default, Claude is given the limit of the model, and the other providers apply their own.

Effort is how much the model reasons before it answers. Use a level that the model supports, such as low, medium or
high, since a model can refuse any other. Claude, Gemini and LiteLLM are sent the value as it is, and ChatGPT only for a
model whose name it recognizes as one that reasons. By default, the provider decides.
*/
type TurnOptions struct {
	MaxTokens   int      `json:"maxTokens,omitzero" jsonschema_description:"MaxTokens is the most tokens that the reply can have"`
	Temperature *float64 `json:"temperature,omitzero" jsonschema_description:"Temperature is how random the answers are, and 0 is the least random. Leave it out for the default of the provider. Claude ignores it"`
	Effort      string   `json:"effort,omitzero" jsonschema_description:"Effort is a reasoning level that the model supports, such as low, medium or high. Leave it out for the default of the provider"`
}
