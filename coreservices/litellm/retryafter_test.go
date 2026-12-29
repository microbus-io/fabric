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

package litellm

import (
	"net/http"
	"testing"
	"time"

	"github.com/microbus-io/testarossa"
)

func TestRetryAfterSeconds(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	wait := func(v string) string {
		d, ok := retryAfterSeconds(v)
		if !ok {
			return "none"
		}
		return d.String()
	}
	assert.Equal("none", wait(""))
	assert.Equal("5s", wait("5"))
	assert.Equal("0s", wait("0"))
	assert.Equal("none", wait("-1"))
	assert.Equal("none", wait("1.5")) // Whole seconds only
	assert.Equal("none", wait("soon"))
	// At most 24 hours, including a value that would overflow a duration
	assert.Equal("24h0m0s", wait("1000000000"))
	assert.Equal("24h0m0s", wait("9223372037"))
	// An HTTP date, in the past or the future
	assert.Equal("0s", wait("Wed, 21 Oct 2015 07:28:00 GMT"))
	d, ok := retryAfterSeconds(time.Now().Add(time.Minute).UTC().Format(http.TimeFormat))
	assert.True(ok && d > 59*time.Second && d <= time.Minute, d) // An HTTP date has whole seconds
	assert.Equal("24h0m0s", wait(time.Now().Add(48*time.Hour).UTC().Format(http.TimeFormat)))
	// A date under a second away keeps what remains of it
	date := time.Now().Truncate(time.Second).Add(time.Second)
	d, ok = retryAfterSeconds(date.UTC().Format(http.TimeFormat))
	if time.Now().Before(date) {
		assert.True(ok && d > 0 && d <= time.Second, d)
	}
}

func TestRetryAfterMillis(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	wait := func(v string) string {
		d, ok := retryAfterMillis(v)
		if !ok {
			return "none"
		}
		return d.String()
	}
	assert.Equal("none", wait(""))
	assert.Equal("250ms", wait("250"))
	assert.Equal("2ms", wait("1.2")) // Rounded up to a whole millisecond
	assert.Equal("1ms", wait("0.4"))
	assert.Equal("0s", wait("0"))
	assert.Equal("none", wait("-1"))
	assert.Equal("none", wait("NaN"))
	assert.Equal("none", wait("Inf"))
	assert.Equal("24h0m0s", wait("1e18"))
}

func TestLitellmRetryAfter(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal("1m0s", litellmRetryAfter(header(), time.Minute))
	assert.Equal("5s", litellmRetryAfter(header("Retry-After", "5"), time.Minute))
	assert.Equal("250ms", litellmRetryAfter(header("Retry-After-Ms", "250", "Retry-After", "5"), time.Minute))
	assert.Equal("7s", litellmRetryAfter(header("Retry-After", "-1", "llm_provider-retry-after", "7"), time.Minute))
	assert.Equal("300ms", litellmRetryAfter(header("llm_provider-retry-after-ms", "300", "llm_provider-retry-after", "7"), time.Minute))
	assert.Equal("6m0s", litellmRetryAfter(header("X-Ratelimit-Reset-Tokens", "6m", "X-Ratelimit-Reset-Requests", "1s"), time.Minute))
	assert.Equal("24h0m0s", litellmRetryAfter(header("X-Ratelimit-Reset-Tokens", "1000h"), time.Minute))
}

// header builds a header from name-value pairs.
func header(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}
