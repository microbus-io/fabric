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

import (
	"time"

	"github.com/microbus-io/errors"
)

/*
LastAssistantMessage returns the text of the last message of the assistant in the items, or an empty string if there is
none. The answer to the last message of the user may have no text, such as if the model declined to answer. If the items
hold earlier answers, the last of those is then returned.
*/
func LastAssistantMessage(items []Item) string {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Message != nil && items[i].Message.Role == "assistant" {
			return items[i].Message.Content
		}
	}
	return ""
}

/*
RetryAfter reports whether err, an error of Chat or Turn, is a rate limit or an overload of the provider that may pass,
and how long to wait before making the same call again. The err must not be nil. The wait can be 0, also if the error
holds one that cannot be read, so choose a minimum of your own.

If retryable is false, the error is not known to pass with time. Do not go by a status of 429 instead, since a request
that is too large for the rate limit of the provider is a 429 as well, and never succeeds.

Limit the attempts, or how long you keep trying, in case the provider stays overloaded. With LiteLLM, any 429 is
retryable, even that of a request that never succeeds. Calling Chat again starts the conversation over and runs its
tools again. The ChatLoop workflow retries by itself, and keeps the conversation.

A provider microservice of your own signals such an error with a property named retryAfter, whose value is a duration
string such as 30s. Set the property retryAfter! as well to show the wait to external clients.
*/
func RetryAfter(err error) (wait time.Duration, retryable bool) {
	ra, ok := errors.Convert(err).Properties["retryAfter"].(string)
	if !ok || ra == "" {
		return 0, false
	}
	d, parseErr := time.ParseDuration(ra)
	if parseErr != nil || d < 0 {
		return 0, true
	}
	return d, true
}
