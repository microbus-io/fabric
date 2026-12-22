/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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

package smtpingressapi

/*
Envelope is what the server that sent a message said about it, which the headers of the message need not agree with. They are
written by its author, a Delivered-To header included, and leave out the recipients of a blind copy or a mailing list.

The sender and the recipients are not verified: any client can name any address. The client's IP and TLS are what the email
server saw.
*/
type Envelope struct {
	From       string   `json:"from,omitzero" jsonschema_description:"From is the address that a failure to deliver is reported to, and is empty for such a report"`
	Recipients []string `json:"recipients,omitzero" jsonschema_description:"Recipients are the addresses to deliver the message to"`
	ClientIP   string   `json:"clientIP,omitzero" jsonschema_description:"ClientIP is the IP address of the client that sent the message"`
	TLS        bool     `json:"tls,omitzero" jsonschema_description:"TLS indicates that the message was sent over TLS"`
}
