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

// Message is a message of the user, the assistant or the system in a conversation, with text, attachments or both. The
// assistant is the LLM, and the messages of the system are the instructions for it.
type Message struct {
	Role    string `json:"role,omitzero" jsonschema_description:"Role is the message role: user, assistant, or system"`
	Content string `json:"content,omitzero" jsonschema_description:"Content is the text content of the message"`
	// Attachments are the images, audio, video and documents of the message, which the model is shown in this order. One
	// that the provider or the model does not take fails the turn with a 400. No provider takes attachments in a message
	// of the system, and Claude takes them only in those of the user.
	Attachments []Attachment `json:"attachments,omitzero" jsonschema_description:"Attachments are non-text parts (images/audio/video/documents) attached to this message; refused by providers or models that do not take them"`
}

// NewMessage creates a message of a role, which is user, assistant or system. Call [Message.AsItem] on it to place it
// in a conversation.
func NewMessage(role, content string) *Message {
	return &Message{Role: role, Content: content}
}

/*
AsItem returns the message as an item of a conversation:

	items := []llmapi.Item{llmapi.NewMessage("user", "hi").AsItem()}
*/
func (m Message) AsItem() Item {
	return Item{Message: &m}
}
