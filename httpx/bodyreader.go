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

// BodyReader is an [io.ReadCloser] over a byte slice, for the body of a request or a response. It can be read more than
// once, and gives access to the underlying bytes. The body of a request that a microservice receives may be of another
// type, so check for a BodyReader before you use it as one.
type BodyReader struct {
	bytes  []byte
	reader *bytes.Reader
}

// NewBodyReader creates a [BodyReader] over the bytes, which it does not copy.
func NewBodyReader(b []byte) *BodyReader {
	return &BodyReader{
		bytes:  b,
		reader: bytes.NewReader(b),
	}
}

// Read reads the bytes that were not read yet. It implements the [io.Reader] interface.
func (br *BodyReader) Read(p []byte) (n int, err error) {
	return br.reader.Read(p)
}

// Close does nothing, and the body can still be read after it. It implements the [io.Closer] interface.
func (br *BodyReader) Close() error {
	return nil
}

// Bytes returns the underlying bytes, including any that were already read. The bytes may be shared with the sender and
// with other recipients of the same message, and must not be modified.
func (br *BodyReader) Bytes() []byte {
	return br.bytes
}

// Reset moves the reader back to the first byte, so that the body can be read again.
func (br *BodyReader) Reset() {
	br.reader = bytes.NewReader(br.bytes)
}

// Len returns the number of underlying bytes, including any that were already read.
func (br *BodyReader) Len() int {
	return len(br.bytes)
}

// take returns the bytes not yet read and moves the reader to the end. Appending to them reallocates.
func (br *BodyReader) take() []byte {
	unread := br.bytes[len(br.bytes)-br.reader.Len():]
	br.reader.Seek(0, io.SeekEnd)
	return slices.Clip(unread)
}
