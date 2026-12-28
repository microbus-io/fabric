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
	"encoding"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"reflect"
	"unicode"
	"unicode/utf8"

	"github.com/microbus-io/errors"
)

/*
SocketLabels are the labels of a WebSocket connection, by which a [SocketSelector] finds it. A label has a name and one or more
values. A value is a string, a number, a bool, or anything that writes itself as text, such as a UUID, or a slice of them for several
values.

	httpingressapi.SocketLabels{"room": room, "user": userID}
	httpingressapi.SocketLabels{"room": []string{"lobby", "annex"}} // In both rooms
	httpingressapi.SocketLabels{"room": []string{}}                 // In no room any more, where labels are set

A name is made of letters, digits, hyphens, underscores and periods. A value is text in UTF-8, not empty, without control
characters. Values match byte for byte, so normalize text that users type, which can write an accented letter in more than
one way.

Every microservice can give, change and select every label. Name one that is of a single microservice after its hostname, such as
chatroom.example.room, so that it is not mistaken for the room of another one.
*/
type SocketLabels map[string]any

// Values returns the values of a label as text, or nil if there is no such label or its value is not valid.
func (l SocketLabels) Values(name string) []string {
	values, _ := labelValues(l[name])
	return values
}

// Validate checks the names and the values of the labels.
func (l SocketLabels) Validate() error {
	_, err := normalizeLabels(l)
	return errors.Trace(err)
}

// MarshalJSON writes each label as a list of its values.
func (l SocketLabels) MarshalJSON() ([]byte, error) {
	return marshalLabels(l)
}

// UnmarshalJSON reads each label as a list of its values, or as one value.
func (l *SocketLabels) UnmarshalJSON(data []byte) error {
	labels, err := unmarshalLabels(data)
	if err != nil {
		return errors.Trace(err)
	}
	*l = labels
	return nil
}

/*
SocketSelector selects WebSocket connections by their labels. A connection matches if it has every name of the selector, with
one of the values that are given for it.

	httpingressapi.SocketSelector{"room": "lobby", "role": "admin"}   // In the lobby, and an admin
	httpingressapi.SocketSelector{"room": []string{"lobby", "annex"}} // In the lobby, or in the annex

Labels are a means to find a connection, and not a security boundary.
*/
type SocketSelector map[string]any

// Values returns the values that the selector accepts for a label as text, or nil if it names no such label or its value
// is not valid.
func (s SocketSelector) Values(name string) []string {
	values, _ := labelValues(s[name])
	return values
}

// Validate checks the names and the values of the selector, which must name at least one label.
func (s SocketSelector) Validate() error {
	if len(s) == 0 {
		return errors.New("a WebSocket selector must name at least one label")
	}
	normalized, err := normalizeLabels(s)
	if err != nil {
		return errors.Trace(err)
	}
	for name, values := range normalized {
		if len(values) == 0 {
			return errors.New("no values of WebSocket label '%s'", name)
		}
	}
	return nil
}

// MarshalJSON writes each label as a list of its values.
func (s SocketSelector) MarshalJSON() ([]byte, error) {
	return marshalLabels(s)
}

// UnmarshalJSON reads each label as a list of its values, or as one value.
func (s *SocketSelector) UnmarshalJSON(data []byte) error {
	labels, err := unmarshalLabels(data)
	if err != nil {
		return errors.Trace(err)
	}
	*s = SocketSelector(labels)
	return nil
}

// marshalLabels writes each label as a list of its values.
func marshalLabels(labels map[string]any) ([]byte, error) {
	normalized, err := normalizeLabels(labels)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return json.Marshal(normalized)
}

// unmarshalLabels reads each label as a list of its values, or as one value, and keeps the values as a list of strings.
// A number keeps the text it is written with.
func unmarshalLabels(data []byte) (SocketLabels, error) {
	var raw map[string]jsontext.Value
	err := json.Unmarshal(data, &raw)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if raw == nil {
		return nil, nil
	}
	values := make(map[string]any, len(raw))
	for name, value := range raw {
		if value.Kind() != '[' {
			values[name], err = labelOfJSON(name, value)
			if err != nil {
				return nil, errors.Trace(err)
			}
			continue
		}
		var elems []jsontext.Value
		err = json.Unmarshal(value, &elems)
		if err != nil {
			return nil, errors.Trace(err)
		}
		list := make([]any, len(elems))
		for i, elem := range elems {
			list[i], err = labelOfJSON(name, elem)
			if err != nil {
				return nil, errors.Trace(err)
			}
		}
		values[name] = list
	}
	normalized, err := normalizeLabels(values)
	if err != nil {
		return nil, errors.Trace(err)
	}
	labels := make(SocketLabels, len(normalized))
	for name, values := range normalized {
		labels[name] = values
	}
	return labels, nil
}

// labelOfJSON returns one value of a label read from JSON as labelValue takes it: a string, a number with its text, a
// bool, or nil for a null, which labelValue refuses. An object or a list is an error.
func labelOfJSON(name string, value jsontext.Value) (any, error) {
	switch value.Kind() {
	case '"':
		var s string
		err := json.Unmarshal(value, &s)
		return s, errors.Trace(err)
	case '0':
		return jsonv1.Number(value), nil
	case 't', 'f':
		return value.Kind() == 't', nil
	case 'n':
		return nil, nil
	}
	return nil, errors.New("invalid value of WebSocket label '%s': an object or a list in a list", name, http.StatusBadRequest)
}

// normalizeLabels checks the names and values of the labels, and returns the values of each as text.
func normalizeLabels(labels map[string]any) (map[string][]string, error) {
	normalized := make(map[string][]string, len(labels))
	for name, value := range labels {
		if !validLabelName(name) {
			return nil, errors.New("invalid name of WebSocket label '%s'", name, http.StatusBadRequest)
		}
		values, err := labelValues(value)
		if err != nil {
			return nil, errors.New("invalid value of WebSocket label '%s': %w", name, err, http.StatusBadRequest)
		}
		normalized[name] = values
	}
	return normalized, nil
}

// labelValues returns the values of a label as text: one for a single value, or one for each element of a slice.
func labelValues(value any) ([]string, error) {
	ref := reflect.ValueOf(value)
	isList := ref.Kind() == reflect.Slice || ref.Kind() == reflect.Array
	switch value.(type) {
	case encoding.TextMarshaler, fmt.Stringer:
		isList = false // One value that is made of others, such as a UUID or an IP address
	}
	if !isList || ref.Type().Elem() == reflect.TypeFor[byte]() { // Bytes are not a list of numbers, and are refused as a value
		s, err := labelValue(value)
		if err != nil {
			return nil, errors.Trace(err)
		}
		return []string{s}, nil
	}
	values := make([]string, ref.Len())
	for i := range values {
		s, err := labelValue(ref.Index(i).Interface())
		if err != nil {
			return nil, errors.Trace(err)
		}
		values[i] = s
	}
	return values, nil
}

// labelValue returns one value of a label as text.
func labelValue(value any) (string, error) {
	ref := reflect.ValueOf(value)
	if !ref.IsValid() || ref.Kind() == reflect.Pointer && ref.IsNil() {
		return "", errors.New("no value")
	}
	var s string
	switch v := value.(type) {
	case string:
		s = v
	case encoding.TextMarshaler:
		text, err := v.MarshalText()
		if err != nil {
			return "", errors.Trace(err)
		}
		s = string(text)
	case fmt.Stringer:
		s = v.String()
	default:
		switch ref.Kind() {
		case reflect.String, reflect.Bool,
			reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
			reflect.Float32, reflect.Float64:
			s = fmt.Sprint(value)
		default:
			return "", errors.New("a value of type %T", value)
		}
	}
	if !validLabelValue(s) {
		return "", errors.New("an empty value, a value that is not UTF-8, or a control character")
	}
	return s, nil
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
