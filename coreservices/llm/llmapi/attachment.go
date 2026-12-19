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

// Attachment is a non-text piece of content (image, audio, video, document) that is attached to a Message, or that a
// function returns. Set one of Data or URI. If both are set, Data is used:
//   - Data carries the raw bytes inline. They are base64-encoded for transport; callers pass raw bytes and never need to
//     encode them themselves.
//   - URI is an address outside the application: a public HTTPS URL, or an artifact uploaded to the provider's file store
//     (e.g. Gemini's File API). The URL of an endpoint on the bus is not one, since neither an LLM nor an MCP client can
//     reach it. Give its external URL, by way of the HTTP ingress, or its content as Data.
//
// Name is optional. The model is shown it as a label before the attachment, e.g. "cover:". That of one that a function
// returns is by default the name of the result, e.g. "cover", or "chapters[0]" in a list.
//
// MediaType is the IANA mime type (e.g. "image/png", "image/jpeg", "application/pdf", "audio/mp3"). Required for both
// shapes.
//
// A function can return one, or a list or a map of them, under any name. A client of the MCP portal then gets it as an
// image, audio, a file or a link, rather than as JSON. Chat and ChatLoop show it to the model if the provider takes its
// media type in the result of a tool, and otherwise tell the model that it is there.
// An address that the provider cannot fetch fails the turn, and as long as the attachment is in the conversation, each
// turn after it. So the address must last as long as the conversation.
//
// The attachments of a Message are sent to the model in the form that its API has for their media type. Images, PDFs and
// text are taken by all, other than text by its URI by Claude. Audio and video depend on the provider and the model. One
// that the provider, its API or the model does not take fails the turn with a 400.
type Attachment struct {
	Name      string `json:"name,omitzero" jsonschema_description:"Name is the label that the model is shown before the attachment"`
	MediaType string `json:"mediaType,omitzero" jsonschema_description:"MediaType is the IANA mime type (e.g. image/png, image/jpeg, application/pdf)"`
	Data      []byte `json:"data,omitzero" jsonschema_description:"Data carries inline raw bytes; mutually exclusive with URI"`
	URI       string `json:"uri,omitzero" jsonschema_description:"URI is a public HTTPS URL, or an artifact uploaded to the LLM provider (Gemini File API URI); mutually exclusive with Data"`
}
