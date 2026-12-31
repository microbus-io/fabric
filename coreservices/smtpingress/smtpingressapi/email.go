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

import "github.com/go-letters/letters"

// Email is a message that the SMTP ingress received, parsed into its headers, texts and files, along with its envelope.
type Email struct {
	letters.Email
	Envelope Envelope `json:"envelope,omitzero" jsonschema_description:"Envelope is what the sending server said about the message"`
}
