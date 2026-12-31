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
Attachment is an image, audio, video or document that is attached to a [Message], or that a function returns.

Set the MediaType, such as image/png or application/pdf, and either Data or URI. If both are set, Data is used:

  - Data is the content itself, as raw bytes. They are encoded in base64 for you when they are sent.
  - URI is an address that the provider can reach: a public HTTPS URL, or a file that was uploaded to the provider, such
    as with the File API of Gemini. The URL of an endpoint on the bus is not one. Use the external URL of the endpoint,
    by way of the HTTP ingress, or send its content as Data.

The provider fetches a URI again in each turn. If it cannot, the turn fails, and so does each later turn for as long as
the attachment is in the conversation. So use an address that lasts as long as the conversation.

The model is shown the optional Name as a label before the attachment, such as "cover:". If a function returns an
attachment without a name, the label is the name of the result, such as "cover", or "chapters[0]" in a list and
"chapters[intro]" in a map.

In a message, all providers take images, PDFs and text, but Claude takes text only as Data. Audio and video depend on
the provider and the model. An attachment that is not taken fails the turn with a 400.

A function can return an attachment, or a list or a map of them, as a result of any name. Chat and ChatLoop then show it
to the model. If the provider does not take its media type in the result of a tool, the model is shown a note in its
place, with the URI if it has one. LiteLLM is an exception: the provider behind it may refuse the attachment, which
fails the turn. A client of the MCP portal gets the attachment as an image, audio, a file or a link. An attachment
deeper in a result stays in its JSON, where the model cannot see it.
*/
type Attachment struct {
	Name      string `json:"name,omitzero" jsonschema_description:"Name is the label that the model is shown before the attachment"`
	MediaType string `json:"mediaType,omitzero" jsonschema_description:"MediaType is the IANA mime type (e.g. image/png, image/jpeg, application/pdf)"`
	Data      []byte `json:"data,omitzero" jsonschema_description:"Data is the raw content. Set either Data or URI"`
	URI       string `json:"uri,omitzero" jsonschema_description:"URI is a public HTTPS URL, or that of a file uploaded to the LLM provider. Set either Data or URI"`
}
