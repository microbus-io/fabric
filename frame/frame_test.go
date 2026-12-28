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

package frame

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/testarossa"
)

// signTestJWT signs the given claims into a JWT using a throwaway Ed25519 key.
func signTestJWT(t *testing.T, claims map[string]any) string {
	assert := testarossa.For(t)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	jwtClaims := jwt.MapClaims{}
	for k, v := range claims {
		jwtClaims[k] = v
	}
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwtClaims)
	signed, err := token.SignedString(priv)
	assert.NoError(err)
	return signed
}

func TestFrame_Of(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// http.Request
	httpRequest, err := http.NewRequest("GET", "https://www.example.com", nil)
	assert.NoError(err)
	httpRequest.Header.Set(HeaderMsgId, "123")
	assert.Equal("123", Of(httpRequest).MessageID())

	// httptest.ResponseRecorder and http.Response
	httpRecorder := httptest.NewRecorder()
	httpRecorder.Header().Set(HeaderMsgId, "123")
	assert.Equal("123", Of(httpRecorder).MessageID())
	httpResponse := httpRecorder.Result()
	assert.Equal("123", Of(httpResponse).MessageID())

	// http.Header
	hdr := make(http.Header)
	hdr.Set(HeaderMsgId, "123")
	assert.Equal("123", Of(hdr).MessageID())

	// context.Context
	ctx := context.WithValue(context.Background(), contextKey, hdr)
	assert.Equal("123", Of(ctx).MessageID())

	// Empty context.Context should not panic
	assert.Equal("", Of(context.Background()).MessageID())
}

func TestFrame_GetSet(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	f := Of(make(http.Header))

	assert.Equal("", f.OpCode())
	f.SetOpCode(OpCodeError)
	assert.Equal(OpCodeError, f.OpCode())
	f.SetOpCode("")
	assert.Equal("", f.OpCode())

	assert.Zero(f.CallDepth())
	f.SetCallDepth(123)
	assert.Equal(123, f.CallDepth())
	f.SetCallDepth(0)
	assert.Zero(f.CallDepth())
	f.h.Set(HeaderCallDepth, "-1000")
	assert.Zero(f.CallDepth())

	assert.Equal("", f.FromHost())
	f.SetFromHost("www.example.com")
	assert.Equal("www.example.com", f.FromHost())
	f.SetFromHost("")
	assert.Equal("", f.FromHost())

	assert.Equal("", f.FromID())
	f.SetFromID("1234567890")
	assert.Equal("1234567890", f.FromID())
	f.SetFromID("")
	assert.Equal("", f.FromID())

	assert.Zero(f.FromVersion())
	f.SetFromVersion(12345)
	assert.Equal(12345, f.FromVersion())
	f.SetFromVersion(0)
	assert.Zero(f.FromVersion())

	assert.Equal("", f.MessageID())
	f.SetMessageID("1234567890")
	assert.Equal("1234567890", f.MessageID())
	f.SetMessageID("")
	assert.Equal("", f.MessageID())

	budget := f.TimeBudget()
	assert.Equal(time.Duration(0), budget)
	f.SetTimeBudget(123 * time.Second)
	assert.Equal("123000", f.h.Get(HeaderTimeBudget)) // A whole number of milliseconds
	budget = f.TimeBudget()
	assert.Equal(123*time.Second, budget)
	f.SetTimeBudget(5*time.Millisecond + 900*time.Microsecond) // Rounded down
	assert.Equal("5", f.h.Get(HeaderTimeBudget))
	assert.Equal(5*time.Millisecond, f.TimeBudget())
	f.SetTimeBudget(time.Microsecond) // Under a millisecond, but not none
	assert.Equal("1", f.h.Get(HeaderTimeBudget))
	assert.Equal(time.Millisecond, f.TimeBudget())
	f.SetTimeBudget(0)
	budget = f.TimeBudget()
	assert.Equal(time.Duration(0), budget)
	f.SetTimeBudget(-time.Second)
	assert.Equal("", f.h.Get(HeaderTimeBudget))
	// A duration string, as earlier versions send
	f.h.Set(HeaderTimeBudget, "2m3s")
	assert.Equal(123*time.Second, f.TimeBudget())
	// A budget past what a 32-bit int holds, and one past what a duration holds
	f.SetTimeBudget(30 * 24 * time.Hour)
	assert.Equal("2592000000", f.h.Get(HeaderTimeBudget))
	assert.Equal(30*24*time.Hour, f.TimeBudget())
	f.h.Set(HeaderTimeBudget, "9223372036854775807")
	assert.Equal(time.Duration(math.MaxInt64), f.TimeBudget())
	// No budget
	f.h.Set(HeaderTimeBudget, "-5")
	assert.Zero(f.TimeBudget())
	f.h.Set(HeaderTimeBudget, "2.5") // A fraction is not a whole number of milliseconds, nor a duration
	assert.Zero(f.TimeBudget())
	// Garbage values yield 0, no panic.
	f.h.Set(HeaderTimeBudget, "garbage")
	assert.Equal(time.Duration(0), f.TimeBudget())
	f.h.Del(HeaderTimeBudget)

	assert.Equal("", f.Queue())
	f.SetQueue("1234567890")
	assert.Equal("1234567890", f.Queue())
	f.SetQueue("")
	assert.Equal("", f.Queue())

	assert.Equal("", f.OnBehalfOf())
	f.SetOnBehalfOf("ext-client.proxy.host")
	assert.Equal("ext-client.proxy.host", f.Get(HeaderOnBehalfOf))
	assert.Equal("ext-client.proxy.host", f.OnBehalfOf())
	f.SetOnBehalfOf("")
	assert.Equal("", f.OnBehalfOf())

	fi, fm := f.Fragment()
	assert.Equal(1, fi)
	assert.Equal(1, fm)
	f.SetFragment(2, 5)
	fi, fm = f.Fragment()
	assert.Equal(fi, 2)
	assert.Equal(fm, 5)
	f.SetFragment(0, 0)
	fi, fm = f.Fragment()
	assert.Equal(fi, 1)
	assert.Equal(fm, 1)

	assert.Zero(f.Heartbeat())
	f.SetHeartbeat(5 * time.Second)
	assert.Equal("5000", f.h.Get(HeaderHeartbeat))
	assert.Equal(5*time.Second, f.Heartbeat())
	f.SetHeartbeat(time.Microsecond) // Not rounded down to none
	assert.Equal(time.Millisecond, f.Heartbeat())
	f.SetHeartbeat(0)
	assert.Zero(f.Heartbeat())
	for _, v := range []string{"garbage", "-5", "2.5", "5s"} {
		f.h.Set(HeaderHeartbeat, v)
		assert.Zero(f.Heartbeat(), v)
	}
}

func TestFrame_NilWrites(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	token := signTestJWT(t, map[string]any{"sub": "harry"})
	for _, x := range []any{nil, context.Background(), 123} {
		f := Of(x)
		assert.True(f.IsNil())

		f.Set("X-Custom", "value")
		f.SetOpCode(OpCodeRequest)
		f.SetFromHost("www.example.com")
		f.SetFromID("1234567890")
		f.SetFromVersion(123)
		f.SetMessageID("1234567890")
		f.SetCallDepth(123)
		f.SetTimeBudget(time.Second)
		f.SetQueue("queue")
		f.SetFragment(2, 5)
		f.SetBaggage("name", "value")
		f.SetLanguages("en", "fr")
		f.SetLocality("az1.dc2.west.us")
		f.SetClientIP("2001:db8::1")
		err := f.SetActor(map[string]any{"sub": "harry"})
		assert.NoError(err)
		err = f.SetToken(token)
		assert.NoError(err)

		assert.True(f.IsNil())
		assert.Equal("", f.Get("X-Custom"))
		assert.Equal("", f.OpCode())
		assert.Equal("", f.FromHost())
		assert.Zero(f.CallDepth())
		assert.Zero(f.TimeBudget())
		assert.Equal("", f.Baggage("name"))
		assert.Len(f.Languages(), 0)
		assert.Equal("", f.ClientIP())
		ok, err := f.ParseActor(&map[string]any{})
		assert.NoError(err)
		assert.False(ok)
	}
}

func TestFrame_ClientIP(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	httpRequest, err := http.NewRequest("GET", "https://www.example.com", nil)
	assert.NoError(err)
	frame := Of(httpRequest)
	assert.Equal("", frame.ClientIP())

	frame.SetClientIP("2001:db8::1")
	assert.Equal("2001:db8::1", frame.ClientIP())
	assert.Equal("2001:db8::1", httpRequest.Header.Get("Microbus-Client-Ip"))

	frame.SetClientIP("")
	assert.Equal("", frame.ClientIP())
	assert.Len(httpRequest.Header.Values("Microbus-Client-Ip"), 0)
}

func TestFrame_Languages(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	testCases := []string{
		"", "",
		"en", "en",
		"EN", "EN",
		"da, en-gb;q=0.8, en;q=0.7", "da,en-gb,en",
		"da, en-gb;q=0.7, en;q=0.8", "da,en,en-gb",
		"da,en-gb;q=0.7,en;q=0.8", "da,en,en-gb",
		" en ;q=1   , es ; q = 0.5 ", "en,es",
	}
	h := http.Header{}
	for i := 0; i < len(testCases); i += 2 {
		h.Set("Accept-Language", testCases[i])
		langs := Of(h).Languages()
		var expected []string
		if testCases[i+1] != "" {
			expected = strings.Split(testCases[i+1], ",")
		}
		assert.Equal(expected, langs)
	}
}

func TestFrame_ParseActor(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	f := Of(make(http.Header))

	// Map
	m1 := map[string]any{"iss": "my_issuer", "number": 6.0, "string": "example", "array": []any{"x", "y", "z"}}
	var m2 map[string]any
	f.SetToken(signTestJWT(t, m1))
	ok, err := f.ParseActor(&m2)
	if assert.NoError(err) && assert.True(ok) {
		assert.Equal("my_issuer", m2["iss"])
		assert.Equal(6.0, m2["number"])
		assert.Equal("example", m2["string"])
	}

	// Object
	type Obj struct {
		Iss    string   `json:"iss"`
		Number float64  `json:"number"`
		String string   `json:"string"`
		Array  []string `json:"array"`
	}
	var o2 Obj
	f.SetToken(signTestJWT(t, map[string]any{"iss": "my_issuer", "number": 6.0, "string": "example", "array": []any{"x", "y", "z"}}))
	ok, err = f.ParseActor(&o2)
	if assert.NoError(err) && assert.True(ok) {
		assert.Equal("my_issuer", o2.Iss)
		assert.Equal(6.0, o2.Number)
		assert.Equal("example", o2.String)
		assert.Equal([]string{"x", "y", "z"}, o2.Array)
	}

	// Overwrite with another object
	f.SetToken(signTestJWT(t, map[string]any{"iss": "another_issuer", "number": 8.0, "string": "foo", "array": []any{"a", "b", "c"}}))
	ok, err = f.ParseActor(&o2)
	if assert.NoError(err) && assert.True(ok) {
		assert.Equal("another_issuer", o2.Iss)
		assert.Equal(8.0, o2.Number)
		assert.Equal("foo", o2.String)
		assert.Equal([]string{"a", "b", "c"}, o2.Array)
	}

	// Plain JSON is ignored
	f.Header().Set(HeaderActor, `{"iss":"plain"}`)
	ok, err = f.ParseActor(&m2)
	assert.NoError(err)
	assert.False(ok)
}

func TestFrame_IfActor(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	f := Of(make(http.Header))

	// False before setting actor
	ok, err := f.IfActor("anything")
	if assert.NoError(err) {
		assert.False(ok)
	}
	ok, err = f.IfActor("first_issuer")
	if assert.NoError(err) {
		assert.False(ok)
	}
	ok, err = f.IfActor("iss=='first_issuer' && super_user")
	if assert.NoError(err) {
		assert.False(ok)
	}
	ok, err = f.IfActor("iss=='first_issuer' && sub")
	if assert.NoError(err) {
		assert.False(ok)
	}

	// Set actor
	f.SetToken(signTestJWT(t, map[string]any{
		"iss":        "first_issuer",
		"sub":        "subject@first.com",
		"super_user": true,
		"roles":      []string{"admin", "manager", "user"},
		"groups":     []any{"sales", "engineering"},
	}))

	// True
	ok, err = f.IfActor("iss=='first_issuer'")
	if assert.NoError(err) {
		assert.True(ok)
	}
	ok, err = f.IfActor("iss=='first_issuer' && super_user")
	if assert.NoError(err) {
		assert.True(ok)
	}
	ok, err = f.IfActor("iss=='first_issuer' && sub")
	if assert.NoError(err) {
		assert.True(ok)
	}
	ok, err = f.IfActor("roles->'manager' && sub!~'example.com'")
	if assert.NoError(err) {
		assert.True(ok)
	}
	ok, err = f.IfActor("groups->'sales' && groups->'engineering' && !(groups->'hr')")
	if assert.NoError(err) {
		assert.True(ok)
	}

	// False
	ok, err = f.IfActor("iss=='second_issuer'")
	if assert.NoError(err) {
		assert.False(ok)
	}
	ok, err = f.IfActor("groups->'hr' || roles->'director'")
	if assert.NoError(err) {
		assert.False(ok)
	}
}

func TestFrame_Answer(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	f := Of(http.Header{})
	for _, test := range []struct {
		index  int
		max    int
		header string
	}{
		{2, -1, "2/?"},
		{1, -1, "1/?"},
		{3, 3, "3/3"},
		{1, 1, ""},
	} {
		f.SetAnswer(test.index, test.max)
		assert.Equal(test.header, f.Get(HeaderAnswer))
		index, max := f.Answer()
		assert.Equal(test.index, index)
		assert.Equal(test.max, max)
	}

	// One that cannot be read is an only reply
	for _, header := range []string{"", "2", "x/?", "0/?", "-1/?", "2/x", "3/2", "2/-1", "2/0"} {
		f.Set(HeaderAnswer, header)
		index, max := f.Answer()
		assert.Equal(1, index)
		assert.Equal(1, max, "%s", header)
	}
}

// TestFrame_ActorLargeIntegers checks that an integer claim beyond 2^53 keeps its digits, in IfActor and in ParseActor.
func TestFrame_ActorLargeIntegers(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	f := Of(make(http.Header))
	f.SetToken(signTestJWT(t, map[string]any{
		"iss": "my_issuer",
		"id":  int64(856049323422744577),
		"ids": []int64{856049323422744577},
	}))

	// 856049323422744578 rounds to the same float64
	ok, err := f.IfActor("id==856049323422744577 && ids->856049323422744577")
	if assert.NoError(err) {
		assert.True(ok)
	}
	ok, err = f.IfActor("id==856049323422744578 || ids->856049323422744578")
	if assert.NoError(err) {
		assert.False(ok)
	}

	var actor struct {
		ID  int64   `json:"id"`
		IDs []int64 `json:"ids"`
	}
	ok, err = f.ParseActor(&actor)
	if assert.NoError(err) && assert.True(ok) {
		assert.Expect(actor.ID, int64(856049323422744577), actor.IDs, []int64{856049323422744577})
	}
}
