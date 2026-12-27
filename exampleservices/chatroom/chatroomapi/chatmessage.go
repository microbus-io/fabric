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

package chatroomapi

// ChatMessage is a message that was sent to a room.
type ChatMessage struct {
	ID   int    `json:"id,omitzero" jsonschema_description:"ID tells the message apart, and grows with each message"`
	User string `json:"user,omitzero" jsonschema_description:"User is the name of whoever sent the message"`
	Text string `json:"text,omitzero" jsonschema_description:"Text is what the message says"`
}
