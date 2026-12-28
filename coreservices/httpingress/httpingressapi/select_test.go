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
	"net"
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
		Select("room", []string{"lobby", "caf\u00e9 & bar"}, "vip", true, "floor", 3),
	)
	if !assert.NoError(err) {
		return
	}
	selector, err := SelectorOf(&http.Request{Header: req.Header})
	if assert.NoError(err) {
		assert.Len(selector, 3)
		assert.Equal([]string{"lobby", "caf\u00e9 & bar"}, selector.Values("room"))
		assert.Equal([]string{"true"}, selector.Values("vip"))
		assert.Equal([]string{"3"}, selector.Values("floor"))
	}
	for _, c := range req.Header.Get(headerSocketSelect) {
		assert.True(c > ' ' && c < 127, "a header holds only ASCII")
	}

	// What is not valid fails the request before it is sent
	for _, labels := range [][]any{
		{"room"},
		{"room", "lobby", "vip"},
		{1, "lobby"},
		{"", "lobby"},
		{"no spaces", "lobby"},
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

// userID is an array of bytes that writes itself as text, as a UUID is.
type userID [16]byte

func (u userID) MarshalText() ([]byte, error) {
	return []byte("user-" + string('a'+rune(u[0]))), nil
}

// role is a number that has a name.
type role uint8

func (r role) String() string {
	return [...]string{"guest", "admin"}[r]
}

// TestHttpingressapi_LabelValues checks that a value which is made of others, such as a UUID, is one value, and not a list. As a list of
// bytes, the ID of one user would match that of another with one byte in common.
func TestHttpingressapi_LabelValues(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, tc := range []struct {
		value any
		want  []string
	}{
		{"lobby", []string{"lobby"}},
		{7, []string{"7"}},
		{[]int{7, 8}, []string{"7", "8"}},
		{userID{1, 9}, []string{"user-b"}},
		{[]userID{{1, 9}, {2, 9}}, []string{"user-b", "user-c"}},
		{net.IPv4(10, 0, 0, 1), []string{"10.0.0.1"}},
		{role(1), []string{"admin"}},
		{[]role{0, 1}, []string{"guest", "admin"}},
		{[]byte("lobby"), nil},
		{[4]byte{1, 2, 3, 4}, nil},
	} {
		assert.Equal(tc.want, SocketLabels{"x": tc.value}.Values("x"), tc.value)
		assert.Equal(tc.want == nil, SocketSelector{"x": tc.value}.Validate() != nil, tc.value)
	}
}

// TestHttpingressapi_LabelsFromJSON checks that labels read from JSON keep the text of their values, numbers included.
func TestHttpingressapi_LabelsFromJSON(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var labels SocketLabels
	err := json.Unmarshal([]byte(`{"id":856049323422744577,"ratio":1.50,"on":true,"room":"lobby","rooms":["a",7]}`), &labels)
	if assert.NoError(err) {
		assert.Expect(
			labels.Values("id"), []string{"856049323422744577"},
			labels.Values("ratio"), []string{"1.50"},
			labels.Values("on"), []string{"true"},
			labels.Values("room"), []string{"lobby"},
			labels.Values("rooms"), []string{"a", "7"},
		)
	}
	for _, bad := range []string{`{"x":{"a":1}}`, `{"x":[[1]]}`, `{"x":null}`, `{"x":""}`} {
		var selector SocketSelector
		err = json.Unmarshal([]byte(bad), &selector)
		if err == nil {
			err = selector.Validate()
		}
		assert.Error(err, bad)
	}
}
