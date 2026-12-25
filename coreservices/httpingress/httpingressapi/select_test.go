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
	"testing"

	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
)

func TestHttpingressapi_Select(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := pub.NewRequest(pub.POST("https://chatroom.example:435/on-message"),
		Select("room", []string{"lobby", "caf\u00e9 & bar"}, "vip", true, "floor", 3, "team!", "red"),
	)
	if !assert.NoError(err) {
		return
	}
	selector, err := SelectorOf(&http.Request{Header: req.Header})
	if assert.NoError(err) {
		assert.Len(selector, 4)
		assert.Equal([]string{"lobby", "caf\u00e9 & bar"}, selector.Values("room"))
		assert.Equal([]string{"true"}, selector.Values("vip"))
		assert.Equal([]string{"3"}, selector.Values("floor"))
		assert.Equal([]string{"red"}, selector.Values("team!"))
		assert.Len(selector.Values("team"), 0) // Another label
	}
	for _, c := range req.Header.Get(headerSocketSelect) {
		assert.True(c > ' ' && c < 127, "a header holds only ASCII")
	}

	// What is not valid fails the request before it is sent
	for _, labels := range [][]any{
		{},
		{"room"},
		{"room", "lobby", "vip"},
		{1, "lobby"},
		{"", "lobby"},
		{"no spaces", "lobby"},
		{"!", "lobby"},
		{"room!!", "lobby"},
		{"!room", "lobby"},
		{"room", ""},
		{"room", nil},
		{"room", []string{}},
		{"room", "lobby", "room", "annex"},
	} {
		_, err = pub.NewRequest(pub.POST("https://chatroom.example:435/on-message"), Select(labels...))
		assert.Error(err, "%v", labels)
	}
	_, err = pub.NewRequest(pub.POST("https://chatroom.example:435/on-message"), Select("room", "a"), Select("vip", true))
	assert.Error(err)

	for _, header := range []string{"", "%zz", "room=", "no spaces=x"} {
		_, err = SelectorOf(&http.Request{Header: http.Header{headerSocketSelect: []string{header}}})
		assert.Error(err, "%s", header)
	}
}
