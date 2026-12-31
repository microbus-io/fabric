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
ChatOptions are the options of a Chat or a ChatLoop. A field that is left at its zero value takes its default.

MaxTokens limits each reply of the LLM. A reply that reaches the limit is cut off, which fails the conversation with a
507. By default, Claude is given the limit of the model, and the other providers apply their own.

Effort is how much the model reasons before it answers. Use a level that the model supports, such as low, medium or
high, since a model can refuse any other. ChatGPT is not sent the effort for a model whose name tells that it does not
reason. By default, the provider decides.
*/
type ChatOptions struct {
	MaxToolRounds int      `json:"maxToolRounds,omitzero" jsonschema_description:"MaxToolRounds is how many rounds of tool calls the LLM can make. Leave it out for the limit in the MaxToolRounds config of llm.core"`
	MaxTokens     int      `json:"maxTokens,omitzero" jsonschema_description:"MaxTokens is the most tokens that each reply of the LLM can have. One that is cut off by it fails the conversation"`
	Temperature   *float64 `json:"temperature,omitzero" jsonschema_description:"Temperature is how random the answers are, and 0 is the least random. Leave it out for the default of the provider. Claude ignores it"`
	Effort        string   `json:"effort,omitzero" jsonschema_description:"Effort is a reasoning level that the model supports, such as low, medium or high. Leave it out for the default of the provider"`
}
