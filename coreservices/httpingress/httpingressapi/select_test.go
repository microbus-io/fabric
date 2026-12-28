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
	"encoding/json/v2"
	"net/http"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
)

func TestHttpingressapi_Select(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	req, err := pub.NewRequest(pub.POST("https://chatroom.example:435/on-message"),
		Select("room", "lobby", "vip", "true", "room", "caf\u00e9 & bar"),
	)
	if !assert.NoError(err) {
		return
	}
	selector, err := SelectorOf(&http.Request{Header: req.Header})
	if assert.NoError(err) {
		assert.Equal(SocketSelector{"room": {"lobby", "caf\u00e9 & bar"}, "vip": {"true"}}, selector)
	}
	for _, c := range req.Header.Get(headerSocketSelect) {
		assert.True(c > ' ' && c < 127, "a header holds only ASCII")
	}

	// What is not valid fails the request before it is sent
	for _, labels := range [][]string{
		{"room"},
		{"room", "lobby", "vip"},
		{"", "lobby"},
		{"no spaces", "lobby"},
		{"room", ""},
		{"room", "a\nb"},
		{"room", "\xff"},
	} {
		_, err = pub.NewRequest(pub.POST("https://chatroom.example:435/on-message"), Select(labels...))
		assert.Error(err, "%v", labels)
	}
	_, err = pub.NewRequest(pub.POST("https://chatroom.example:435/on-message"), Select("room", "a"), Select("vip", "true"))
	assert.Error(err)

	// It is the ingress that refuses an event without labels
	req, err = pub.NewRequest(pub.POST("https://chatroom.example:435/on-message"), Select())
	if assert.NoError(err) {
		_, err = SelectorOf(&http.Request{Header: req.Header})
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	}

	for _, header := range []string{"", "%zz", "room=", "no spaces=x"} {
		_, err = SelectorOf(&http.Request{Header: http.Header{headerSocketSelect: []string{header}}})
		assert.Error(err, "%s", header)
	}
}

// TestHttpingressapi_LabelsFromJSON checks that labels read from JSON are lists of strings, and that a selector needs a value
// of each label.
func TestHttpingressapi_LabelsFromJSON(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var labels SocketLabels
	err := json.Unmarshal([]byte(`{"room":["lobby","annex"],"user":["856049323422744577"],"seat":[],"team":null}`), &labels)
	if assert.NoError(err) {
		assert.Expect(
			labels["room"], []string{"lobby", "annex"},
			labels["user"], []string{"856049323422744577"},
			len(labels["seat"]), 0,
			len(labels["team"]), 0,
			labels.Validate(), nil,
			SocketSelector(labels).Validate() != nil, true,
		)
	}
	for _, bad := range []string{`{"x":"lobby"}`, `{"x":[7]}`, `{"x":[true]}`, `{"x":{"a":"b"}}`, `{"x":[["a"]]}`} {
		var selector SocketSelector
		err = json.Unmarshal([]byte(bad), &selector)
		assert.Error(err, bad)
	}
	for _, bad := range []string{`{"x":[""]}`, `{"x y":["a"]}`, `{"x":["a\nb"]}`} {
		var selector SocketSelector
		err = json.Unmarshal([]byte(bad), &selector)
		if assert.NoError(err, bad) {
			assert.Error(selector.Validate(), bad)
		}
	}
}
