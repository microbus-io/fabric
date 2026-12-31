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

package toolschema

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"mime"
	"strconv"

	"github.com/invopop/jsonschema"
)

// Attachment is a file, such as an image, that TakeAttachments took out of the reply of a tool.
type Attachment struct {
	Label     string // Its name, or else where it was in the reply, e.g. "cover" or "chapters[0]", empty for the whole reply
	MediaType string // In lowercase and without parameters, e.g. "image/png", or as the tool gave it if it is not valid
	Data      string // As the tool gave it, which should be base64 but is not checked, or empty if it has a URI instead
	URI       string // Empty if it has Data
}

/*
TakeAttachments takes the attachments out of the JSON that a tool replied with, whose schema is the one that [Output]
returned.

An attachment is an object whose schema has a string mediaType and a data in base64, and which has a data, or else a uri.
If it has both, the uri is dropped. It is taken if it is the reply itself or a field of it, alone or in a list or a map,
but not from deeper in the reply.

The rest is the reply without the attachments, its fields in the same order, or nil if nothing else is left. The other
fields of an attachment stay in it, such as its name, which tells where the attachment was. In a list of which something
is left, {} stands for an element that was taken whole, so that the positions match the labels.

If the reply has no attachments or is not JSON, or the schema is nil, the rest is the reply as it is.
*/
func TakeAttachments(schema *jsonschema.Schema, reply []byte) (rest []byte, taken []Attachment) {
	if schema == nil || !jsontext.Value(reply).IsValid() {
		return reply, nil
	}
	for key, definition := range schema.Definitions {
		if schema.Ref == defPrefix+escapePointer(key) {
			schema = definition // The reply is of a type that refers to itself
			break
		}
	}
	t := &taker{}
	rest = t.take(schema, reply, "")
	if len(t.taken) == 0 && isObject(reply) && schema.Properties != nil {
		rest = mapFields(reply, func(name string, field jsontext.Value) jsontext.Value {
			fieldSchema, _ := schema.Properties.Get(name)
			return t.take(fieldSchema, field, name)
		})
	}
	if len(t.taken) == 0 {
		return reply, nil
	}
	return rest, t.taken
}

// taker collects the attachments of a reply.
type taker struct {
	taken []Attachment
}

// take returns the value without its attachments if it is one, or a list or a map of them, or nil if nothing else is left.
// Any other value is returned as it is.
func (t *taker) take(schema *jsonschema.Schema, value jsontext.Value, label string) (rest jsontext.Value) {
	switch {
	case schema == nil:
		return value
	case isAttachment(schema) && isObject(value):
		return t.takeOne(value, label)
	case isAttachment(schema.AdditionalProperties) && isObject(value):
		return mapFields(value, func(name string, field jsontext.Value) jsontext.Value {
			return t.takeOne(field, label+"["+name+"]")
		})
	case isAttachment(schema.Items):
		var elements []jsontext.Value
		err := json.Unmarshal(value, &elements)
		if err != nil || len(elements) == 0 {
			return value
		}
		anyLeft := false
		for i, element := range elements {
			elements[i] = t.takeOne(element, label+"["+strconv.Itoa(i)+"]")
			if elements[i] == nil {
				elements[i] = jsontext.Value("{}")
			} else {
				anyLeft = true
			}
		}
		if !anyLeft {
			return nil
		}
		rest, _ = json.Marshal(elements)
		return rest
	}
	return value
}

// takeOne returns the fields of an attachment other than those that make it one, or nil if it has no others. One without
// data or a URI is returned as it is.
func (t *taker) takeOne(value jsontext.Value, label string) (rest jsontext.Value) {
	var attachment struct {
		MediaType string `json:"mediaType"`
		Data      string `json:"data"`
		URI       string `json:"uri"`
		Name      any    `json:"name"` // Another type can have one that is not a string
	}
	err := json.Unmarshal(value, &attachment)
	if err != nil || attachment.Data == "" && attachment.URI == "" {
		return value
	}
	if attachment.Data != "" {
		attachment.URI = ""
	}
	mediaType, _, err := mime.ParseMediaType(attachment.MediaType)
	if err != nil {
		mediaType = attachment.MediaType
	}
	named, _ := attachment.Name.(string)
	if named != "" {
		label = named
	}
	t.taken = append(t.taken, Attachment{
		Label:     label,
		MediaType: mediaType,
		Data:      attachment.Data,
		URI:       attachment.URI,
	})
	return mapFields(value, func(name string, field jsontext.Value) jsontext.Value {
		if name == "mediaType" || name == "data" || name == "uri" {
			return nil
		}
		return field
	})
}

// isAttachment reports whether the schema is of an attachment.
func isAttachment(schema *jsonschema.Schema) bool {
	if schema == nil || schema.Properties == nil {
		return false
	}
	mediaType, _ := schema.Properties.Get("mediaType")
	data, _ := schema.Properties.Get("data")
	return mediaType != nil && mediaType.Type == "string" &&
		data != nil && data.Type == "string" && data.ContentEncoding == "base64"
}

// isObject reports whether the valid JSON is an object.
func isObject(value jsontext.Value) bool {
	return bytes.HasPrefix(bytes.TrimSpace(value), []byte("{"))
}

// mapFields returns the object, which is valid JSON, with each field replaced by f of it, in the same order. It leaves out
// a field for which f returns nil, and returns nil if that leaves none.
func mapFields(object jsontext.Value, f func(name string, field jsontext.Value) jsontext.Value) jsontext.Value {
	dec := jsontext.NewDecoder(bytes.NewReader(object))
	dec.ReadToken() // The opening brace
	empty := dec.PeekKind() == '}'
	var buf bytes.Buffer
	for kind := dec.PeekKind(); kind != '}' && kind != 0; kind = dec.PeekKind() {
		token, _ := dec.ReadToken()
		name := token.String()
		value, err := dec.ReadValue()
		if err != nil {
			break
		}
		field := f(name, value.Clone()) // The decoder reuses the bytes of a value it read
		if field == nil {
			continue
		}
		if buf.Len() > 0 {
			buf.WriteByte(',')
		}
		key, _ := json.Marshal(name)
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(field)
	}
	if buf.Len() == 0 && !empty {
		return nil
	}
	return jsontext.Value("{" + buf.String() + "}")
}
