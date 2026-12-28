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

package llmapi

import (
	"encoding/json/v2"
	"testing"

	"github.com/microbus-io/fabric/internal/toolschema"
	"github.com/microbus-io/fabric/openapi"
	"github.com/microbus-io/testarossa"
)

// TestAttachment_IsRecognized pins the names and the types of the fields by which an Attachment in the reply of a tool is
// recognized, from its schema in the OpenAPI document.
func TestAttachment_IsRecognized(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type out struct {
		Title string        `json:"title,omitzero"`
		Cover Attachment    `json:"cover,omitzero"`
		Pages []*Attachment `json:"pages,omitzero"`
	}
	doc := openapi.Render(&openapi.Service{
		ServiceName: "book.test",
		Endpoints: []*openapi.Endpoint{
			{
				Type:       openapi.FeatureFunction,
				Name:       "Read",
				Method:     "POST",
				Route:      ":443/read",
				InputArgs:  struct{}{},
				OutputArgs: out{},
			},
		},
	})
	// The document is read back from JSON, as by those that fetch it
	b, err := json.Marshal(doc)
	assert.NoError(err)
	doc = &openapi.Document{}
	err = json.Unmarshal(b, doc)
	assert.NoError(err)
	schema := toolschema.Output(doc, doc.Paths["/book.test:443/read"]["post"])

	cover, ok := schema.Properties.Get("cover")
	if assert.True(ok) {
		mediaType, ok := cover.Properties.Get("mediaType")
		if assert.True(ok) {
			assert.Equal("string", mediaType.Type)
		}
		data, ok := cover.Properties.Get("data")
		if assert.True(ok) {
			assert.Equal("string", data.Type)
			assert.Equal("base64", data.ContentEncoding)
		}
		uri, ok := cover.Properties.Get("uri")
		if assert.True(ok) {
			assert.Equal("string", uri.Type)
		}
	}

	png := Attachment{
		MediaType: "image/png",
		Data:      []byte("\x89PNG"),
	}
	reply, err := json.Marshal(out{
		Title: "T",
		Cover: png,
		Pages: []*Attachment{&png},
	})
	assert.NoError(err)
	rest, taken := toolschema.TakeAttachments(schema, reply)
	assert.Equal(`{"title":"T"}`, string(rest))
	assert.Equal([]toolschema.Attachment{
		{Label: "cover", MediaType: "image/png", Data: "iVBORw=="},
		{Label: "pages[0]", MediaType: "image/png", Data: "iVBORw=="},
	}, taken)

	reply, err = json.Marshal(out{
		Cover: Attachment{
			MediaType: "image/png",
			URI:       "https://www.example.com/cover.png",
		},
	})
	assert.NoError(err)
	_, taken = toolschema.TakeAttachments(schema, reply)
	assert.Equal([]toolschema.Attachment{
		{Label: "cover", MediaType: "image/png", URI: "https://www.example.com/cover.png"},
	}, taken)
}
