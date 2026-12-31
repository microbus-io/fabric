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
MarshalPayload writes the payload of a request or a response between microservices, such as the body of a call that is
made or served by hand rather than by generated code. It writes JSON as the bus carries it: with encoding/json/v2, a
time.Duration as an integer of nanoseconds, and the keys of maps in a fixed order. The payload is encoded whole before
it is written, so that nothing is written if it fails to encode.

Use [UnmarshalPayload] to read it back. JSON in a format of its own, such as that of a remote API, is not a payload.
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
UnmarshalPayload reads the payload of a request or a response between microservices, as [MarshalPayload] writes it:
JSON, with encoding/json/v2 and a time.Duration as an integer of nanoseconds. It reads to the end of the reader, and
fails on anything after the value.

The error has no status code of its own. A web handler that reads the body of a request this way should add one to the
error that it returns, such as 400, or else its caller gets a 500.
*/
func UnmarshalPayload(r io.Reader, payload any) error {
	return errors.Trace(json.UnmarshalRead(r, payload, payloadOptions))
}
