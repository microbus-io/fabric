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

package httpingressapi

import (
	"net/http"
	"unicode"
	"unicode/utf8"

	"github.com/microbus-io/errors"
)

/*
SocketLabels are the labels of a WebSocket connection, by which a [SocketSelector] finds it. A label has a name and one or
more values.

	httpingressapi.SocketLabels{"room": {room}, "user": {userID}}
	httpingressapi.SocketLabels{"room": {"lobby", "annex"}} // In both rooms
	httpingressapi.SocketLabels{"room": {}}                 // In no room any more, where labels are set

A name is made of ASCII letters, digits, hyphens, underscores and periods. A value is text in UTF-8, not empty, without
control characters. Values match byte for byte, so normalize text that users type, since an accented letter can be written
in more than one way, and always write a number in the same way, such as with [strconv.Itoa].

Every microservice can give, change and select every label. If a label belongs to a single microservice, start its name
with the hostname, such as chatroom.example.room, so that it is not mistaken for the room of another microservice.
*/
type SocketLabels map[string][]string

// Validate returns an error with a 400 status if a name or a value is not valid. A label without values is valid.
func (l SocketLabels) Validate() error {
	return errors.Trace(validateLabels(l))
}

/*
SocketSelector selects WebSocket connections by their labels. A connection matches if it has every name of the selector, with
one of the values that are given for it.

	httpingressapi.SocketSelector{"room": {"lobby"}, "role": {"admin"}} // In the lobby, and an admin
	httpingressapi.SocketSelector{"room": {"lobby", "annex"}}           // In the lobby, or in the annex

Labels are a means to find a connection, and not a security boundary. A connection can keep a label after its user lost
access to what the label stands for.
*/
type SocketSelector map[string][]string

// Validate returns an error with a 400 status if a name or a value is not valid, if the selector names no label, or if a
// label has no values.
func (s SocketSelector) Validate() error {
	if len(s) == 0 {
		return errors.New("a WebSocket selector must name at least one label", http.StatusBadRequest)
	}
	err := validateLabels(s)
	if err != nil {
		return errors.Trace(err)
	}
	for name, values := range s {
		if len(values) == 0 {
			return errors.New("no values of WebSocket label '%s'", name, http.StatusBadRequest)
		}
	}
	return nil
}

// validateLabels checks the names and the values of labels.
func validateLabels(labels map[string][]string) error {
	for name, values := range labels {
		if !validLabelName(name) {
			return errors.New("invalid name of WebSocket label '%s'", name, http.StatusBadRequest)
		}
		for _, value := range values {
			if !validLabelValue(value) {
				return errors.New(
					"invalid value of WebSocket label '%s': an empty value, a value that is not UTF-8, or a control character",
					name, http.StatusBadRequest,
				)
			}
		}
	}
	return nil
}

// validLabelName reports whether a name of a label is made of letters, digits, hyphens, underscores and periods.
func validLabelName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// validLabelValue reports whether a value of a label is text in UTF-8, not empty, without control characters.
func validLabelValue(value string) bool {
	if value == "" || !utf8.ValidString(value) {
		return false
	}
	for _, c := range value {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}
