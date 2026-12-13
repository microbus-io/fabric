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

package smtpingress

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
)

// structureLimits bound the structure of a message.
type structureLimits struct {
	maxHeaderSize int // In bytes
	maxParts      int
	maxNesting    int
}

// exceededLimit returns the snake_case name of the config whose limit the structure of the message exceeds, or an empty
// string if there is none. The delivery header is not counted. A malformed message is left for the parser to refuse.
func exceededLimit(deliveryHeader string, data []byte, limits structureLimits) string {
	if headerSize(data) > limits.maxHeaderSize {
		return "max_header_size"
	}
	msg, err := mail.ReadMessage(messageReader(deliveryHeader, data))
	if err != nil {
		return ""
	}
	parts := 0
	return limits.exceededByParts(msg.Body, msg.Header.Get("Content-Type"), 1, &parts)
}

// exceededByParts counts the parts of a body of the content type, and of the multiparts nested in it, toward the
// limits, and returns the snake_case name of the config whose limit they exceed, if any.
func (l structureLimits) exceededByParts(body io.Reader, contentType string, nesting int, parts *int) string {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if !strings.HasPrefix(mediaType, "multipart/") {
		return ""
	}
	if nesting > l.maxNesting {
		return "max_nesting"
	}
	reader := multipart.NewReader(body, params["boundary"])
	for {
		part, err := reader.NextPart()
		if err != nil {
			return "" // The end of the multipart, or an error that the parser runs into too
		}
		*parts++
		if *parts > l.maxParts {
			return "max_parts"
		}
		exceeded := l.exceededByParts(part, part.Header.Get("Content-Type"), nesting+1, parts)
		if exceeded != "" {
			return exceeded
		}
	}
}

// headerSize returns the size of the message's header section, up to its first empty line.
func headerSize(data []byte) int {
	size := 0
	for size < len(data) {
		line := bytes.IndexByte(data[size:], '\n')
		if line < 0 {
			return len(data)
		}
		if line == 0 || line == 1 && data[size] == '\r' {
			return size
		}
		size += line + 1
	}
	return size
}

// messageReader reads the message with the delivery header prepended.
func messageReader(deliveryHeader string, data []byte) io.Reader {
	return io.MultiReader(strings.NewReader(deliveryHeader), bytes.NewReader(data))
}
