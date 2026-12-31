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

package utils

import "cmp"

// AttachmentNote returns the text that tells an LLM of an attachment that its provider does not take, such as
// "chart: image/tiff, not shown". If the attachment has a URI, the text gives the URI, as in "image/tiff at https://...".
// The name, the media type and the URI may be empty.
func AttachmentNote(name string, mediaType string, uri string) string {
	note := cmp.Or(mediaType, "attachment")
	if uri != "" {
		note += " at " + uri
	} else {
		note += ", not shown"
	}
	if name != "" {
		note = name + ": " + note
	}
	return note
}
