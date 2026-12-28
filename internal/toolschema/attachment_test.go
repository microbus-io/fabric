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
	"encoding/json/v2"
	"testing"

	"github.com/invopop/jsonschema"
	"github.com/microbus-io/testarossa"
)

func TestToolSchema_TakeAttachments(t *testing.T) {
	t.Parallel()

	const attachment = `{"type":"object","properties":{"mediaType":{"type":"string"},"caption":{"type":"string"},
		"data":{"type":"string","contentEncoding":"base64"},"uri":{"type":"string"}}}`
	const object = `{"type":"object","properties":{
		"title":{"type":"string"},"id":{"type":"integer"},"cover":` + attachment + `,
		"chapters":{"type":"array","items":` + attachment + `},
		"sections":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"image":` + attachment + `}}},
		"byName":{"type":"object","additionalProperties":` + attachment + `},
		"lookalike":{"type":"object","properties":{"mediaType":{"type":"string"},"data":{"type":"string"}}}}}`
	const recursive = `{"$ref":"#/$defs/a~1Node","$defs":{"a/Node":{"type":"object","properties":{
		"image":` + attachment + `,"next":{"$ref":"#/$defs/a~1Node"}}}}}`
	png := func(label string) Attachment {
		return Attachment{
			Label:     label,
			MediaType: "image/png",
			Data:      "AAAA",
		}
	}
	for _, tc := range []struct {
		name   string
		schema string
		reply  string
		rest   string
		taken  []Attachment
	}{
		{"none", object, `{"title": "T", "id":856049323422744577}`, `{"title": "T", "id":856049323422744577}`, nil},
		{"field", object, `{"title":"T","cover":{"mediaType":"image/png","data":"AAAA"},"id":856049323422744577}`,
			`{"title":"T","id":856049323422744577}`, []Attachment{png("cover")}},
		{"only_field", object, `{"cover":{"mediaType":"image/png","data":"AAAA"}}`, ``, []Attachment{png("cover")}},
		{"other_fields_stay", object, `{"cover":{"mediaType":"image/png","caption":"C","data":"AAAA"}}`,
			`{"cover":{"caption":"C"}}`, []Attachment{png("cover")}},
		{"list", object, `{"title":"T","chapters":[{"mediaType":"image/png","data":"AAAA"},{"mediaType":"image/png","data":"AAAA"}]}`,
			`{"title":"T"}`, []Attachment{png("chapters[0]"), png("chapters[1]")}},
		{"list_with_empty", object, `{"chapters":[{"mediaType":"image/png"},{"mediaType":"image/png","data":"AAAA"}]}`,
			`{"chapters":[{"mediaType":"image/png"},{}]}`, []Attachment{png("chapters[1]")}},
		{"map", object, `{"title":"T","byName":{"x":{"mediaType":"image/png","data":"AAAA"},"a b":{"mediaType":"image/png","data":"AAAA"}}}`,
			`{"title":"T"}`, []Attachment{png("byName[x]"), png("byName[a b]")}},
		{"deeper_stays", object, `{"sections":[{"name":"B","image":{"mediaType":"image/png","data":"AAAA"}}]}`,
			`{"sections":[{"name":"B","image":{"mediaType":"image/png","data":"AAAA"}}]}`, nil},
		{"uri", object, `{"title":"T","cover":{"mediaType":"image/png","uri":"https://x"}}`, `{"title":"T"}`,
			[]Attachment{{Label: "cover", MediaType: "image/png", URI: "https://x"}}},
		{"name", object, `{"chapters":[{"name":"Loomings","mediaType":"image/png","data":"AAAA"},{"name":"","mediaType":"image/png","data":"AAAA"}]}`,
			`{"chapters":[{"name":"Loomings"},{"name":""}]}`, []Attachment{png("Loomings"), png("chapters[1]")}},
		{"name_is_not_a_string", object, `{"cover":{"name":7,"mediaType":"image/png","data":"AAAA"}}`, `{"cover":{"name":7}}`, []Attachment{png("cover")}},
		{"data_before_uri", object, `{"cover":{"mediaType":"image/png","data":"AAAA","uri":"https://x"}}`, ``, []Attachment{png("cover")}},
		{"nothing", object, `{"cover":null,"chapters":[],"byName":{}}`, `{"cover":null,"chapters":[],"byName":{}}`, nil},
		{"nothing_stays", object, `{"title":"T","cover":{"mediaType":"image/png","data":"AAAA"},"chapters":[]}`,
			`{"title":"T","chapters":[]}`, []Attachment{png("cover")}},
		{"empty_map_stays", object, `{"cover":{"mediaType":"image/png","data":"AAAA"},"byName":{}}`, `{"byName":{}}`, []Attachment{png("cover")}},
		{"positions_stay", object, `{"chapters":[{"mediaType":"image/png","caption":"A","data":"AAAA"},{"mediaType":"image/png","data":"AAAA"},{"mediaType":"image/png","caption":"C","data":"AAAA"}]}`,
			`{"chapters":[{"caption":"A"},{},{"caption":"C"}]}`, []Attachment{png("chapters[0]"), png("chapters[1]"), png("chapters[2]")}},
		{"key_of_a_named_one_stays", object, `{"byName":{"sku-1":{"name":"Front","mediaType":"image/png","data":"AAAA"}}}`,
			`{"byName":{"sku-1":{"name":"Front"}}}`, []Attachment{png("Front")}},
		{"media_type_is_not_valid", object, `{"cover":{"mediaType":"My Photo","data":"AAAA"}}`, ``, []Attachment{{Label: "cover", MediaType: "My Photo", Data: "AAAA"}}},
		{"lookalike", object, `{"lookalike":{"mediaType":"image/png","data":"AAAA"}}`,
			`{"lookalike":{"mediaType":"image/png","data":"AAAA"}}`, nil},
		{"media_type_is_normalized", object, `{"cover":{"mediaType":"IMAGE/PNG; x=1","data":"AAAA"}}`, ``, []Attachment{png("cover")}},
		{"media_type_is_missing", object, `{"cover":{"data":"AAAA"}}`, ``, []Attachment{{Label: "cover", Data: "AAAA"}}},
		{"whole_reply", attachment, `{"mediaType":"image/png","data":"AAAA"}`, ``, []Attachment{png("")}},
		{"whole_list", `{"type":"array","items":` + attachment + `}`, `[{"mediaType":"image/png","data":"AAAA"}]`, ``, []Attachment{png("[0]")}},
		{"recursive_type", recursive, `{"image":{"mediaType":"image/png","data":"AAAA"}}`, ``, []Attachment{png("image")}},
		{"not_json", object, `{"cover":`, `{"cover":`, nil},
		{"empty", object, ``, ``, nil},
		{"unexpected_type", object, `{"cover":{"mediaType":1,"data":"AAAA"},"chapters":"x"}`,
			`{"cover":{"mediaType":1,"data":"AAAA"},"chapters":"x"}`, nil},
		{"any_schema", `true`, `{"mediaType":"image/png","data":"AAAA"}`, `{"mediaType":"image/png","data":"AAAA"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			var schema jsonschema.Schema
			err := json.Unmarshal([]byte(tc.schema), &schema)
			assert.NoError(err)
			rest, taken := TakeAttachments(&schema, []byte(tc.reply))
			assert.Equal(tc.rest, string(rest))
			assert.Equal(tc.taken, taken)
		})
	}

	rest, taken := TakeAttachments(nil, []byte(`{}`))
	testarossa.Equal(t, `{}`, string(rest))
	testarossa.Len(t, taken, 0)
}
