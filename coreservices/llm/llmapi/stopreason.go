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
The reasons for which a reply of an LLM ends, as Turn returns them. They are the same for all providers. Chat and
ChatLoop return the reply after StopReasonEndTurn, StopReasonStopSequence and StopReasonRefusal, run the tools after
StopReasonToolUse, and fail after any other.
*/
const (
	StopReasonEndTurn      = "end_turn"      // Model finished naturally.
	StopReasonToolUse      = "tool_use"      // Model called tools, whose results it needs in the next turn.
	StopReasonMaxTokens    = "max_tokens"    // Reply was cut off at the limit of tokens.
	StopReasonStopSequence = "stop_sequence" // Model reached a stop string.
	StopReasonRefusal      = "refusal"       // Model declined to respond (content policy).
	StopReasonPauseTurn    = "pause_turn"    // Provider paused the turn, which only Claude does.
	StopReasonUnknown      = ""              // Provider gave no reason, or one that is not among these.
)
