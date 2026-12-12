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

package httpx

import (
	"bytes"
	"io"
	"slices"
)

// BodyReader is used to wrap bytes in a closer+reader
// while allowing access to the underlying bytes.
type BodyReader struct {
	bytes  []byte
	reader *bytes.Reader
}

// NewBodyReader creates a new closer+reader for the request body
// while allowing access to the underlying bytes.
func NewBodyReader(b []byte) *BodyReader {
	return &BodyReader{
		bytes:  b,
		reader: bytes.NewReader(b),
	}
}

// Read implements the io.Reader interface.
func (br *BodyReader) Read(p []byte) (n int, err error) {
	return br.reader.Read(p)
}

// Close implements the io.Closer interface.
func (br *BodyReader) Close() error {
	return nil
}

// Bytes gives access to the underlying bytes, including any that were already read.
// The bytes may be shared with the sender and with other recipients of the same message, and must not be modified.
func (br *BodyReader) Bytes() []byte {
	return br.bytes
}

// Reset resets the underlying reader to the beginning.
func (br *BodyReader) Reset() {
	br.reader = bytes.NewReader(br.bytes)
}

// Len is the length of the underlying bytes, regardless of how many were already read.
func (br *BodyReader) Len() int {
	return len(br.bytes)
}

// take returns the bytes not yet read and moves the reader to the end. Appending to them reallocates.
func (br *BodyReader) take() []byte {
	unread := br.bytes[len(br.bytes)-br.reader.Len():]
	br.reader.Seek(0, io.SeekEnd)
	return slices.Clip(unread)
}
