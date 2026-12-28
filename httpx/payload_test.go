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

package httpx

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/microbus-io/testarossa"
)

// TestHttpx_PayloadRoundTrip checks that a payload reads back as it was written, with an integer of any size, a duration
// at its bounds, and the keys of a map in a fixed order.
func TestHttpx_PayloadRoundTrip(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type Payload struct {
		ID    int64          `json:"id"`
		Max   uint64         `json:"max"`
		Wait  time.Duration  `json:"wait"`
		Least time.Duration  `json:"least"`
		Map   map[string]int `json:"map"`
	}
	sent := Payload{
		ID:    856049323422744577,
		Max:   math.MaxUint64,
		Wait:  math.MaxInt64,
		Least: math.MinInt64,
		Map:   map[string]int{"c": 3, "a": 1, "b": 2},
	}
	var buf bytes.Buffer
	err := MarshalPayload(&buf, sent)
	if !assert.NoError(err) {
		return
	}
	assert.Contains(buf.String(), `"id":856049323422744577`)
	assert.Contains(buf.String(), `"wait":9223372036854775807`)
	assert.Contains(buf.String(), `"map":{"a":1,"b":2,"c":3}`)
	var received Payload
	err = UnmarshalPayload(&buf, &received)
	if assert.NoError(err) {
		assert.Equal(sent, received)
	}

	// Nothing is written of a payload that fails to encode, and anything after the value fails to decode
	buf.Reset()
	err = MarshalPayload(&buf, map[string]any{"a": 1, "b": make(chan int)})
	assert.Error(err)
	assert.Equal(0, buf.Len())
	err = UnmarshalPayload(strings.NewReader(`{"id":1} {}`), &received)
	assert.Error(err)
}
