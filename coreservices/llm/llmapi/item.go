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

// ItemType is the kind of an [Item].
type ItemType string

const (
	ItemMessage    ItemType = "message"     // a message of the user, the assistant or the system
	ItemToolCall   ItemType = "tool_call"   // the model's request to invoke a tool
	ItemToolResult ItemType = "tool_result" // the result of a tool invocation
	ItemReasoning  ItemType = "reasoning"   // the reasoning of the model, to send back in the next turn
	ItemUnknown    ItemType = ""            // none of the fields is set, or more than one
)

/*
Item is one entry of a conversation, which is a list of items in the order that they were added. Set exactly one of the
fields: a provider leaves out of the conversation an item with none or with several.

The form of an item does not depend on the provider, other than what a [Reasoning] holds.
*/
type Item struct {
	Message    *Message    `json:"message,omitzero" jsonschema_description:"Message is a message of the user, the assistant or the system"`
	ToolCall   *ToolCall   `json:"toolCall,omitzero" jsonschema_description:"ToolCall is the model's request to invoke a tool"`
	ToolResult *ToolResult `json:"toolResult,omitzero" jsonschema_description:"ToolResult is the result of a tool invocation"`
	Reasoning  *Reasoning  `json:"reasoning,omitzero" jsonschema_description:"Reasoning is the reasoning of the model, to send back in the next turn"`
}

// Type returns which of the fields of the item is set. It is [ItemUnknown] if none is, or more than one.
func (it Item) Type() ItemType {
	t := ItemUnknown
	n := 0
	if it.Message != nil {
		t, n = ItemMessage, n+1
	}
	if it.ToolCall != nil {
		t, n = ItemToolCall, n+1
	}
	if it.ToolResult != nil {
		t, n = ItemToolResult, n+1
	}
	if it.Reasoning != nil {
		t, n = ItemReasoning, n+1
	}
	if n != 1 {
		return ItemUnknown
	}
	return t
}
