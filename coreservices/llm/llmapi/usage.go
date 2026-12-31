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
Usage is the consumption of tokens of an LLM. Turn returns that of one turn, and Chat and ChatLoop the sum of all their
turns.

InputTokens leaves out the tokens that were read from or written to the cache of the provider, so the size of the prompt
is the sum of InputTokens, CacheReadTokens and CacheWriteTokens. Only Claude reports CacheWriteTokens. OutputTokens
includes the ReasoningTokens, which are 0 if the provider does not report them.
*/
type Usage struct {
	InputTokens      int    `json:"inputTokens,omitzero" jsonschema_description:"InputTokens is the number of prompt tokens, other than those read from or written to the cache"`
	OutputTokens     int    `json:"outputTokens,omitzero" jsonschema_description:"OutputTokens is the number of billed completion tokens (includes ReasoningTokens)"`
	ReasoningTokens  int    `json:"reasoningTokens,omitzero" jsonschema_description:"ReasoningTokens is the subset of OutputTokens spent on internal reasoning (0 when the provider exposes no breakdown)"`
	CacheReadTokens  int    `json:"cacheReadTokens,omitzero" jsonschema_description:"CacheReadTokens is the number of tokens served from the provider's prompt cache"`
	CacheWriteTokens int    `json:"cacheWriteTokens,omitzero" jsonschema_description:"CacheWriteTokens is the number of tokens written to the provider's prompt cache"`
	Model            string `json:"model,omitzero" jsonschema_description:"Model is the provider's model identifier that produced this completion"`
	Turns            int    `json:"turns,omitzero" jsonschema_description:"Turns is the number of LLM turns aggregated in this Usage"`
}

// Add adds the other usage to this one. The Model becomes that of the other, unless it is empty.
func (u *Usage) Add(other Usage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.ReasoningTokens += other.ReasoningTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	u.Turns += other.Turns
	if other.Model != "" {
		u.Model = other.Model
	}
}
