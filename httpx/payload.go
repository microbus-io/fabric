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
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"io"

	"github.com/microbus-io/errors"
)

// payloadOptions are the options of the JSON of payloads: keys in a fixed order, and a time.Duration as an integer
// of nanoseconds.
var payloadOptions = json.JoinOptions(json.Deterministic(true), jsonv1.FormatDurationAsNano(true))

/*
MarshalPayload writes the payload as JSON, as Microbus writes the bodies of requests and responses: with the keys of
maps in a fixed order, and a time.Duration as an integer of nanoseconds. The payload is encoded whole before it is
written, so that nothing is written if it fails to encode.
*/
func MarshalPayload(w io.Writer, payload any) error {
	b, err := json.Marshal(payload, payloadOptions)
	if err != nil {
		return errors.Trace(err)
	}
	_, err = w.Write(b)
	return errors.Trace(err)
}

/*
UnmarshalPayload reads JSON into the payload, as Microbus reads the bodies of requests and responses: with a
time.Duration as an integer of nanoseconds. It reads to the end of the reader, and fails on anything after the value.
*/
func UnmarshalPayload(r io.Reader, payload any) error {
	return errors.Trace(json.UnmarshalRead(r, payload, payloadOptions))
}
