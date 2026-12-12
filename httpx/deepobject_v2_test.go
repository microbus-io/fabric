//go:build goexperiment.jsonv2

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
	"encoding/json"
	"encoding/json/jsontext"
	"net/url"
	"strings"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

// streamedID decodes itself only through the streaming method of encoding/json/v2.
type streamedID string

func (id *streamedID) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	token, err := decoder.ReadToken()
	if err != nil {
		return err
	}
	value, ok := strings.CutPrefix(token.String(), "d")
	if !ok {
		return errors.New("invalid ID")
	}
	*id = streamedID("D" + value)
	return nil
}

func TestHttpx_DeepObjectStreamingDecoder(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type In struct {
		ID  streamedID            `json:"id"`
		IDs []*streamedID         `json:"ids"`
		Map map[string]streamedID `json:"map"`
	}
	var body, query In
	err := json.Unmarshal([]byte(`{"id":"d1","ids":["d2"],"map":{"a":"d3"}}`), &body)
	assert.NoError(err)
	err = DecodeDeepObject(url.Values{"id": {"d1"}, "ids[0]": {"d2"}, "map[a]": {"d3"}}, &query)
	assert.NoError(err)
	assert.Equal(streamedID("D1"), query.ID)
	assert.Equal(body, query)

	err = DecodeDeepObject(url.Values{"id": {"x1"}}, &query)
	assert.Error(err)
}
