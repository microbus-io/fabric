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
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestHttpx_DeepObject(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type Point struct {
		X int
		Y int
	}
	type Doc struct {
		I       int       `json:"i"`
		LI      int       `json:"li"`
		Zero    int       `json:"z,omitzero"`
		B       bool      `json:"b"`
		F       float32   `json:"f"`
		LF      float32   `json:"lf"`
		S       string    `json:"s"`
		Pt      Point     `json:"pt"`
		Empty   *Point    `json:"e,omitzero"`
		Null    *Point    `json:"n"`
		Special string    `json:"sp"`
		T       time.Time `json:"t"`
	}

	// Encode
	d1 := Doc{
		I:       5,
		LI:      10000000,
		B:       true,
		F:       5.67,
		LF:      8.9e23,
		S:       "Hello",
		Special: "Q&A",
		Pt:      Point{X: 3, Y: 4},
		T:       time.Date(2001, 10, 1, 12, 0, 0, 0, time.UTC),
	}
	values, err := EncodeDeepObject(d1)
	if assert.NoError(err) {
		assert.Equal("5", values.Get("i"))
		assert.Equal("10000000", values.Get("li"))
		assert.Equal("true", values.Get("b"))
		assert.Equal("5.67", values.Get("f"))
		assert.Equal("8.9e+23", values.Get("lf"))
		assert.Equal("Hello", values.Get("s"))
		assert.Equal("Q&A", values.Get("sp"))
		assert.Equal("3", values.Get("pt[X]"))
		assert.Equal("4", values.Get("pt[Y]"))
		assert.Equal("2001-10-01T12:00:00Z", values.Get("t"))
	}

	var d2 Doc
	err = DecodeDeepObject(values, &d2)
	if assert.NoError(err) {
		assert.Equal(d1, d2)
	}
}

func TestHttpx_DeepObjectRequestPath(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var data struct {
		X struct {
			A int `json:"a"`
			B int `json:"b"`
			Y struct {
				C int `json:"c"`
				D int `json:"d"`
			} `json:"y"`
		} `json:"x"`
		S string `json:"s"`
		B bool   `json:"b"`
		E string `json:"e"`
	}
	r, err := http.NewRequest("GET", `/path?x.a=5&x[b]=3&x.y.c=1&x[y][d]=2&s=str&b=true&e=`, nil)
	assert.NoError(err)
	err = DecodeDeepObject(r.URL.Query(), &data)
	assert.NoError(err)
	assert.Equal(5, data.X.A)
	assert.Equal(3, data.X.B)
	assert.Equal(1, data.X.Y.C)
	assert.Equal(2, data.X.Y.D)
	assert.Equal("str", data.S)
	assert.Equal(true, data.B)
	assert.Equal("", data.E)
}

func TestHttpx_DeepObjectConflicts(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name     string
		values   url.Values
		conflict string
	}{
		{"bracket and dot", url.Values{"a[b]": {"1"}, "a.b": {"2"}}, "a.b"},
		{"bracket and dot same value", url.Values{"a[b]": {"1"}, "a.b": {"1"}}, "a.b"},
		{"array index", url.Values{"x[0]": {"a"}, "x.0": {"b"}}, "x.0"},
		{"value and nested", url.Values{"a": {"1"}, "a[b]": {"2"}}, "a"},
		{"null and nested", url.Values{"a": {"null"}, "a.b": {"2"}}, "a"},
		{"deep value and nested", url.Values{"a[b]": {"1"}, "a.b.c": {"2"}}, "a.b"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := testarossa.For(t)
			// Map iteration order varies, so repeat to see the keys in both orders
			for range 50 {
				var out map[string]any
				err := DecodeDeepObject(test.values, &out)
				if !assert.Error(err) {
					return
				}
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
				assert.Contains(err.Error(), "'"+test.conflict+"'")
			}
		})
	}

	t.Run("no_conflict", func(t *testing.T) {
		assert := testarossa.For(t)
		var data struct {
			A struct {
				B int `json:"b"`
				C int `json:"c"`
			} `json:"a"`
			D int `json:"d"`
		}
		for range 50 {
			err := DecodeDeepObject(url.Values{"a[b]": {"1"}, "a.c": {"2"}, "d": {"3", "4"}}, &data)
			if assert.NoError(err) {
				assert.Equal(1, data.A.B)
				assert.Equal(2, data.A.C)
				assert.Equal(4, data.D)
			}
		}
	})
}

func TestHttpx_DeepObjectNestingLimit(t *testing.T) {
	t.Parallel()

	type Node struct {
		Next *Node `json:"n"`
	}
	type Decoder struct {
		Raw jsontext.Value `json:"n"`
	}
	nested := func(segments int) string {
		return "n" + strings.Repeat(".n", segments-1)
	}
	targets := map[string]func() any{
		"any":     func() any { return &map[string]any{} },
		"struct":  func() any { return &Node{} },
		"decoder": func() any { return &Decoder{} },
	}
	for name, target := range targets {
		t.Run(name, func(t *testing.T) {
			assert := testarossa.For(t)

			err := DecodeDeepObject(url.Values{nested(maxDeepNesting): {"null"}}, target())
			assert.NoError(err)

			// A million levels overflow the stack when they are walked, which ends the process
			for _, segments := range []int{maxDeepNesting + 1, 1_000_000} {
				err = DecodeDeepObject(url.Values{nested(segments): {"null"}}, target())
				assert.Error(err)
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
				assert.True(len(err.Error()) < 1024)
			}
		})
	}

	t.Run("json_body_not_limited", func(t *testing.T) {
		assert := testarossa.For(t)

		depth := 10 * maxDeepNesting
		body := strings.Repeat(`{"n":`, depth) + "1" + strings.Repeat("}", depth)
		r, err := NewRequest("POST", "https://example.com/x", body)
		assert.NoError(err)
		var in map[string]any
		err = ReadInputPayload(r, "/x", &in)
		assert.NoError(err)
		levels := 0
		for node, ok := in, true; ok; levels++ {
			node, ok = node["n"].(map[string]any)
		}
		assert.Equal(depth, levels)
	})

	t.Run("brackets_in_form", func(t *testing.T) {
		assert := testarossa.For(t)

		body := url.Values{"n" + strings.Repeat("[n]", 1_000_000): {"1"}}
		r, err := NewRequest("POST", "https://example.com/x", body)
		assert.NoError(err)
		var in map[string]any
		err = ReadInputPayload(r, "/x", &in)
		assert.Error(err)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})
}

func TestHttpx_DeepObjectArrays(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Simple string array
	var simple struct {
		Tags []string `json:"tags"`
	}
	vals := url.Values{
		"tags[0]": {"alpha"},
		"tags[1]": {"beta"},
		"tags[2]": {"gamma"},
	}
	err := DecodeDeepObject(vals, &simple)
	if assert.NoError(err) {
		assert.Equal(3, len(simple.Tags))
		assert.Equal("alpha", simple.Tags[0])
		assert.Equal("beta", simple.Tags[1])
		assert.Equal("gamma", simple.Tags[2])
	}

	// Array of objects
	type Item struct {
		Name  string `json:"name"`
		Value int    `json:"value"`
	}
	var items struct {
		Items []Item `json:"items"`
	}
	vals = url.Values{
		"items[0][name]":  {"foo"},
		"items[0][value]": {"10"},
		"items[1][name]":  {"bar"},
		"items[1][value]": {"20"},
	}
	err = DecodeDeepObject(vals, &items)
	if assert.NoError(err) {
		assert.Equal(2, len(items.Items))
		assert.Equal("foo", items.Items[0].Name)
		assert.Equal(10, items.Items[0].Value)
		assert.Equal("bar", items.Items[1].Name)
		assert.Equal(20, items.Items[1].Value)
	}

	// Non-sequential keys are not treated as arrays
	var nonSeq struct {
		M map[string]string `json:"m"`
	}
	vals = url.Values{
		"m[0]": {"a"},
		"m[2]": {"b"},
	}
	err = DecodeDeepObject(vals, &nonSeq)
	if assert.NoError(err) {
		assert.Equal("a", nonSeq.M["0"])
		assert.Equal("b", nonSeq.M["2"])
	}

	// Dot notation arrays
	var dotArr struct {
		X []int `json:"x"`
	}
	vals = url.Values{
		"x.0": {"100"},
		"x.1": {"200"},
		"x.2": {"300"},
	}
	err = DecodeDeepObject(vals, &dotArr)
	if assert.NoError(err) {
		assert.Equal(3, len(dotArr.X))
		assert.Equal(100, dotArr.X[0])
		assert.Equal(200, dotArr.X[1])
		assert.Equal(300, dotArr.X[2])
	}
}

func TestHttpx_DeepObjectTypeDetection(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var data struct {
		S    string  `json:"s"`
		I    int     `json:"i"`
		F    float64 `json:"f"`
		B    bool    `json:"b"`
		Null *string `json:"null"`
		E    string  `json:"e"`
		LI   int     `json:"li"`
		LF   float32 `json:"lf"`
	}

	vals := url.Values{
		"s":    {"hello"},
		"i":    {"42"},
		"f":    {"3.14"},
		"b":    {"true"},
		"null": {"null"},
		"e":    {""},
		"li":   {"10000000"},
		"lf":   {"8.9e+23"},
	}
	err := DecodeDeepObject(vals, &data)
	if assert.NoError(err) {
		assert.Equal("hello", data.S)
		assert.Equal(42, data.I)
		assert.Equal(3.14, data.F)
		assert.Equal(true, data.B)
		assert.Nil(data.Null)
		assert.Equal("", data.E)
		assert.Equal(10000000, data.LI)
		assert.Equal(float32(8.9e+23), data.LF)
	}

	// Number into string field
	var strNum struct {
		S string `json:"s"`
	}
	err = DecodeDeepObject(url.Values{"s": {"5"}}, &strNum)
	if assert.NoError(err) {
		assert.Equal("5", strNum.S)
	}

	// Boolean false
	var boolFalse struct {
		B bool `json:"b"`
	}
	err = DecodeDeepObject(url.Values{"b": {"false"}}, &boolFalse)
	if assert.NoError(err) {
		assert.Equal(false, boolFalse.B)
	}
}

func TestHttpx_DeepObjectNesting(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Mixed bracket and dot notation
	var data struct {
		X struct {
			A int `json:"a"`
			B int `json:"b"`
			Y struct {
				C int `json:"c"`
				D int `json:"d"`
			} `json:"y"`
		} `json:"x"`
		S string `json:"s"`
	}
	r, err := http.NewRequest("GET", `/path?x.a=5&x[b]=3&x.y.c=1&x[y][d]=2&s=str`, nil)
	assert.NoError(err)
	err = DecodeDeepObject(r.URL.Query(), &data)
	if assert.NoError(err) {
		assert.Equal(5, data.X.A)
		assert.Equal(3, data.X.B)
		assert.Equal(1, data.X.Y.C)
		assert.Equal(2, data.X.Y.D)
		assert.Equal("str", data.S)
	}
}

type deepTestVersion struct {
	Major int
	Minor int
}

func (v *deepTestVersion) UnmarshalText(b []byte) error {
	major, minor, _ := strings.Cut(string(b), ".")
	var err error
	v.Major, err = strconv.Atoi(major)
	if err != nil {
		return err
	}
	v.Minor, err = strconv.Atoi(minor)
	return err
}

type deepTestBase struct {
	Code string `json:"code"`
}

func TestHttpx_DeepObjectTargetTypes(t *testing.T) {
	t.Parallel()

	type Item struct {
		Name string `json:"name"`
		Qty  int    `json:"qty"`
	}
	type In struct {
		deepTestBase
		Zip     string            `json:"zip"`
		Count   int               `json:"count"`
		Flag    string            `json:"flag"`
		On      bool              `json:"on"`
		Tags    []string          `json:"tags"`
		Nums    []int             `json:"nums"`
		M       map[string]string `json:"m"`
		Bytes   []byte            `json:"bytes"`
		Quoted  int               `json:"quoted,string"`
		Version deepTestVersion   `json:"version"`
		Ptr     *string           `json:"ptr"`
		Raw     jsontext.Value    `json:"raw"`
		Any     any               `json:"any"`
		Items   []Item            `json:"items"`
	}
	assert := testarossa.For(t)
	var in In
	err := DecodeDeepObject(url.Values{
		"zip":           {"94110"},
		"count":         {"5"},
		"flag":          {"true"},
		"on":            {"true"},
		"tags[0]":       {"1"},
		"tags[1]":       {"a"},
		"nums[0]":       {"7"},
		"m[k]":          {"3"},
		"bytes":         {"1234"},
		"quoted":        {"9"},
		"version":       {"1.2"},
		"ptr":           {"7"},
		"raw":           {"5"},
		"any":           {"5"},
		"code":          {"12"},
		"items[0].name": {"1"},
		"items[0].qty":  {"2"},
	}, &in)
	if assert.NoError(err) {
		assert.Equal("94110", in.Zip)
		assert.Equal(5, in.Count)
		assert.Equal("true", in.Flag)
		assert.Equal(true, in.On)
		assert.Equal([]string{"1", "a"}, in.Tags)
		assert.Equal([]int{7}, in.Nums)
		assert.Equal(map[string]string{"k": "3"}, in.M)
		assert.Equal([]byte{0xd7, 0x6d, 0xf8}, in.Bytes)
		assert.Equal(9, in.Quoted)
		assert.Equal(deepTestVersion{Major: 1, Minor: 2}, in.Version)
		if assert.NotNil(in.Ptr) {
			assert.Equal("7", *in.Ptr)
		}
		assert.Equal(jsontext.Value("5"), in.Raw)
		assert.Equal(float64(5), in.Any)
		assert.Equal("12", in.Code)
		assert.Equal([]Item{{Name: "1", Qty: 2}}, in.Items)
	}

	var nulls In
	err = DecodeDeepObject(url.Values{"ptr": {"null"}, "zip": {"null"}}, &nulls)
	if assert.NoError(err) {
		assert.Nil(nulls.Ptr)
		assert.Equal("null", nulls.Zip)
	}

	for _, value := range []string{"abc", "1.5", ""} {
		var bad In
		err = DecodeDeepObject(url.Values{"count": {value}, "zip": {"94110"}}, &bad)
		assert.Error(err, value)
	}
}

func TestHttpx_DeepObjectNull(t *testing.T) {
	t.Parallel()

	type Point struct {
		X int `json:"x"`
	}
	type In struct {
		Text     string            `json:"text"`
		ID       deepTestID        `json:"id"`
		Texts    []string          `json:"texts"`
		TextMap  map[string]string `json:"textMap"`
		PText    *string           `json:"ptext"`
		PTexts   []*string         `json:"ptexts"`
		PColor   *deepTestColor    `json:"pcolor"`
		StructID deepTestStructID  `json:"structID"`
		Inner    deepTestInner     `json:"inner"`
		Any      any               `json:"any"`
		Anys     []any             `json:"anys"`

		List   []string       `json:"list"`
		Map    map[string]int `json:"map"`
		Bytes  []byte         `json:"bytes"`
		Number jsonv1.Number  `json:"number"`
		Count  int            `json:"count"`
		On     bool           `json:"on"`
		PCount *int           `json:"pcount"`
		PPoint *Point         `json:"ppoint"`
		PTime  *time.Time     `json:"ptime"`
	}
	word := "null"

	t.Run("word_where_never_nil", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, val := range []string{`null`, `"null"`} {
			var in In
			err := DecodeDeepObject(url.Values{
				"text": {val}, "id": {val}, "texts[0]": {val}, "textMap[k]": {val},
			}, &in)
			if assert.NoError(err) {
				assert.Equal(In{
					Text:    word,
					ID:      "null",
					Texts:   []string{word},
					TextMap: map[string]string{"k": word},
				}, in)
			}
		}
	})

	t.Run("plain_is_nil", func(t *testing.T) {
		assert := testarossa.For(t)
		count, color := 5, deepTestColor("red")
		in := In{
			PText:    &word,
			PColor:   &color,
			StructID: deepTestStructID{Value: "a"},
			Any:      "a",
			List:     []string{"a"},
			Map:      map[string]int{"a": 1},
			Bytes:    []byte("a"),
			Number:   "5",
			Count:    count,
			On:       true,
			PCount:   &count,
			PPoint:   &Point{X: 1},
			PTime:    &time.Time{},
		}
		err := DecodeDeepObject(url.Values{
			"ptext": {"null"}, "pcolor": {"null"}, "structID": {"null"}, "any": {"null"},
			"ptexts[0]": {"null"}, "anys[0]": {"null"},
			"list": {"null"}, "map": {"null"}, "bytes": {"null"}, "number": {"null"}, "count": {"null"}, "on": {"null"},
			"pcount": {"null"}, "ppoint": {"null"}, "ptime": {"null"},
		}, &in)
		if assert.NoError(err) {
			assert.Equal(In{
				PTexts: []*string{nil},
				Anys:   []any{nil},
			}, in)
		}
	})

	t.Run("quoted_is_the_word", func(t *testing.T) {
		assert := testarossa.For(t)
		var in In
		err := DecodeDeepObject(url.Values{
			"ptext": {`"null"`}, "structID": {`"null"`}, "inner[name]": {`"null"`}, "any": {`"null"`},
			"ptexts[0]": {`"null"`}, "anys[0]": {`"null"`},
		}, &in)
		if assert.NoError(err) {
			assert.Equal(In{
				PText:    &word,
				StructID: deepTestStructID{Value: word},
				Inner:    deepTestInner{Name: word},
				Any:      word,
				PTexts:   []*string{&word},
				Anys:     []any{word},
			}, in)
		}
		for _, name := range []string{"list", "map", "number", "count", "on", "pcount", "ppoint", "ptime", "pcolor"} {
			err := DecodeDeepObject(url.Values{name: {`"null"`}}, &in)
			if assert.Error(err, name) {
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
			}
		}
	})

	t.Run("other_quotes_kept", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, val := range []string{`"red shoes"`, `""`, `"`, `"null`, `null"`, `'null'`, `"NULL"`, `"null" `, `"42"`} {
			var in In
			err := DecodeDeepObject(url.Values{"text": {val}, "ptext": {val}, "any": {val}}, &in)
			if assert.NoError(err, val) {
				assert.Equal(In{Text: val, PText: &val, Any: val}, in)
			}
		}
	})

	t.Run("round_trip", func(t *testing.T) {
		assert := testarossa.For(t)
		a, quoted, twice := "a", `"null"`, `""null""`
		for _, text := range []string{word, quoted, twice, `"`, `""`, `"a"`} {
			sent := In{
				Text:     text,
				ID:       deepTestID(text),
				Texts:    []string{text},
				TextMap:  map[string]string{"k": text},
				PText:    &text,
				PTexts:   []*string{&a, nil, &text},
				StructID: deepTestStructID{Value: text},
				Inner:    deepTestInner{Name: text},
				Any:      text,
				Anys:     []any{"a", nil, text},
				Bytes:    []byte("b"), // A nil []byte is written as "", which is read back as an empty one
				Number:   "0",
			}
			values, err := EncodeDeepObject(sent)
			if !assert.NoError(err) {
				continue
			}
			var received In
			err = DecodeDeepObject(values, &received)
			if assert.NoError(err, text) {
				assert.Equal(sent, received)
			}
		}
		// Bytes whose base64 is the word
		sent := In{Bytes: []byte{0x9e, 0xe9, 0x65}, Number: "0"}
		values, err := EncodeDeepObject(sent)
		assert.NoError(err)
		var received In
		err = DecodeDeepObject(values, &received)
		assert.NoError(err)
		assert.Equal(sent, received)
	})

	t.Run("nil_map_entry", func(t *testing.T) {
		assert := testarossa.For(t)
		type Maps struct {
			Texts map[string]*string        `json:"texts"`
			Anys  map[string]any            `json:"anys"`
			Deep  map[string]map[string]any `json:"deep"`
			Lists map[string][]string       `json:"lists"`
			Nil   map[string]*string        `json:"nil"`
			Zero  map[string]*string        `json:"zero,omitzero"`
		}
		text := "null"
		sent := Maps{
			Texts: map[string]*string{"nil": nil, "text": &text},
			Anys:  map[string]any{"nil": nil, "text": "null"},
			Deep:  map[string]map[string]any{"a": {"nil": nil}},
			Lists: map[string][]string{"a": {"b"}},
		}
		values, err := EncodeDeepObject(sent)
		assert.NoError(err)
		assert.False(values.Has("nil")) // A nil map is an empty one, which is left out
		assert.False(values.Has("zero"))
		var received Maps
		err = DecodeDeepObject(values, &received)
		if assert.NoError(err) {
			assert.Equal(sent, received)
		}
	})
}

func TestHttpx_DeepObjectEmptyLiterals(t *testing.T) {
	t.Parallel()

	type Point struct {
		X int `json:"x,omitzero"`
	}
	type In struct {
		Text  string            `json:"text,omitzero"`
		Texts []string          `json:"texts,omitzero"`
		Map   map[string]string `json:"map,omitzero"`
		Inner deepTestInner     `json:"inner,omitzero"`
		Any   any               `json:"any,omitzero"`
		Anys  []any             `json:"anys,omitzero"`
	}

	t.Run("text_outside_a_list", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, text := range []string{"[]", "{}", `"[]"`} {
			sent := In{
				Text:  text,
				Map:   map[string]string{"0": text},
				Inner: deepTestInner{Name: text},
				Any:   text,
				Anys:  []any{map[string]any{"a": text}},
			}
			values, err := EncodeDeepObject(sent)
			assert.NoError(err)
			for name, vals := range values {
				assert.Equal(text, vals[0], name) // Not quoted, so that any receiver takes it as it is
			}
			var received In
			err = DecodeDeepObject(values, &received)
			if assert.NoError(err) {
				assert.Equal(sent, received)
			}
		}
	})

	t.Run("element_of_a_list", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, text := range []string{"[]", "{}", `"[]"`, `""{}""`, "[ ]", "[1]"} {
			sent := In{
				Texts: []string{text, "a"},
				Anys:  []any{text, []any{}, map[string]any{}, nil, []any{text}},
			}
			values, err := EncodeDeepObject(sent)
			assert.NoError(err)
			var received In
			err = DecodeDeepObject(values, &received)
			if assert.NoError(err) {
				assert.Equal(sent, received)
			}
		}
	})

	t.Run("plain_in_a_list", func(t *testing.T) {
		assert := testarossa.For(t)
		var in struct {
			Texts  []string `json:"texts"`
			Points []*Point `json:"points"`
			Grid   [][]int  `json:"grid"`
			Pair   [2]Point `json:"pair"`
			Any    any      `json:"any"`
		}
		err := DecodeDeepObject(url.Values{
			"texts[0]": {"[]"}, "points[0]": {"{}"}, "grid[0]": {"[]"}, "pair[1]": {"{}"}, "any[0]": {"{}"}, "any[1]": {"[]"},
		}, &in)
		if assert.NoError(err) {
			assert.Equal([]string{"[]"}, in.Texts) // A string is never an empty list
			assert.Equal([]*Point{{}}, in.Points)
			assert.Equal([][]int{{}}, in.Grid)
			assert.Equal([]any{map[string]any{}, []any{}}, in.Any)
		}
	})

	t.Run("plain_where_text_does_not_fit", func(t *testing.T) {
		assert := testarossa.For(t)
		var in struct {
			List  []int          `json:"list"`
			Map   map[string]int `json:"map"`
			Point *Point         `json:"point"`
			Count int            `json:"count"`
		}
		err := DecodeDeepObject(url.Values{"list": {"[]"}, "map": {"{}"}, "point": {"{}"}}, &in)
		if assert.NoError(err) {
			assert.Equal([]int{}, in.List)
			assert.Equal(map[string]int{}, in.Map)
			assert.Equal(&Point{}, in.Point)
		}
		for name, val := range map[string]string{"list": "{}", "map": "[]", "point": "[]", "count": "[]"} {
			err := DecodeDeepObject(url.Values{name: {val}}, &in)
			if assert.Error(err, name) {
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
			}
		}
	})
}

// deepTestColor is a string type that takes only one text.
type deepTestColor string

func (c *deepTestColor) UnmarshalText(b []byte) error {
	if string(b) != "red" {
		return errors.New("unknown color '%s'", string(b))
	}
	*c = deepTestColor(b)
	return nil
}

// deepTestStructID is a struct that encodes and decodes itself as text.
type deepTestStructID struct {
	Value string
}

func (id deepTestStructID) MarshalText() ([]byte, error) {
	return []byte(id.Value), nil
}

func (id *deepTestStructID) UnmarshalText(b []byte) error {
	id.Value = string(b)
	return nil
}

// deepTestInner is a struct with text that decodes itself from a JSON object.
type deepTestInner struct {
	Name string `json:"name,omitzero"`
}

func (in *deepTestInner) UnmarshalJSON(b []byte) error {
	type plain deepTestInner
	return json.Unmarshal(b, (*plain)(in))
}

// deepTestID is a string type that decodes itself from a JSON string only.
type deepTestID string

func (id *deepTestID) UnmarshalJSON(b []byte) error {
	var s string
	err := json.Unmarshal(b, &s)
	if err != nil {
		return err
	}
	*id = deepTestID(s)
	return nil
}

// deepTestCountedCalls counts the calls to deepTestCountedID.UnmarshalJSON.
var deepTestCountedCalls atomic.Int64

// deepTestCountedID is a deepTestID that counts how often it is decoded.
type deepTestCountedID string

func (id *deepTestCountedID) UnmarshalJSON(b []byte) error {
	deepTestCountedCalls.Add(1)
	return (*deepTestID)(id).UnmarshalJSON(b)
}

// DeepTestCode is a string type that a struct can embed as a field.
type DeepTestCode string

func TestHttpx_DeepObjectValueParsing(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// A type that decodes itself from a string gets the string
	var ids struct {
		ID  deepTestID   `json:"id"`
		On  deepTestID   `json:"on"`
		IDs []deepTestID `json:"ids"`
	}
	err := DecodeDeepObject(url.Values{"id": {"123"}, "on": {"true"}, "ids[0]": {"1"}, "ids[1]": {"x"}}, &ids)
	if assert.NoError(err) {
		assert.Equal(deepTestID("123"), ids.ID)
		assert.Equal(deepTestID("true"), ids.On)
		assert.Equal([]deepTestID{"1", "x"}, ids.IDs)
	}

	// An embedded string type, inside a slice and inside a map
	type Item struct {
		DeepTestCode
	}
	var nested struct {
		Items []Item          `json:"items"`
		M     map[string]Item `json:"m"`
	}
	err = DecodeDeepObject(url.Values{"items[0][DeepTestCode]": {"1"}, "m[k][DeepTestCode]": {"2"}}, &nested)
	if assert.NoError(err) {
		assert.Equal([]Item{{DeepTestCode: "1"}}, nested.Items)
		assert.Equal(map[string]Item{"k": {DeepTestCode: "2"}}, nested.M)
	}

	// The arguments under one map value update it together
	type Place struct {
		Zip   string `json:"zip"`
		Count int    `json:"count"`
	}
	var merged struct {
		M map[string]Place `json:"m"`
	}
	err = DecodeDeepObject(url.Values{"m[k][zip]": {"94110"}, "m[k][count]": {"5"}}, &merged)
	if assert.NoError(err) {
		assert.Equal(map[string]Place{"k": {Zip: "94110", Count: 5}}, merged.M)
	}

	// A number is a float64 in an interface, and one beyond float64 is a string
	var untyped struct {
		QA  any `json:"qa"`
		Big any `json:"big"`
	}
	err = DecodeDeepObject(url.Values{"qa": {"5"}, "big": {"1e400"}}, &untyped)
	if assert.NoError(err) {
		assert.Equal(float64(5), untyped.QA)
		assert.Equal("1e400", untyped.Big)
	}
	var tooBig struct {
		F float64 `json:"f"`
	}
	err = DecodeDeepObject(url.Values{"f": {"1e400"}}, &tooBig)
	assert.Error(err)

	// Each value is parsed once at its path, so a type's own decoder runs at most twice per value
	const n = 100
	values := url.Values{}
	for i := range n {
		values.Set(fmt.Sprintf("items[%d][id]", i), strconv.Itoa(i))
	}
	var counted struct {
		Items []struct {
			ID deepTestCountedID `json:"id"`
		} `json:"items"`
	}
	deepTestCountedCalls.Store(0)
	err = DecodeDeepObject(values, &counted)
	if assert.NoError(err) && assert.Equal(n, len(counted.Items)) {
		assert.Equal(deepTestCountedID("99"), counted.Items[99].ID)
	}
	calls := deepTestCountedCalls.Load()
	assert.True(calls <= 2*n, calls)
}

// deepTestShared is embedded twice at the same depth by deepTestAmbiguous, which makes its field ambiguous.
type deepTestShared struct {
	Code string `json:"code"`
}

type deepTestSharedA struct{ deepTestShared }

type deepTestSharedB struct{ deepTestShared }

type deepTestAmbiguous struct {
	deepTestSharedA
	deepTestSharedB
	Other string `json:"other"`
}

func TestHttpx_DeepObjectMatchesBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// A field promoted ambiguously is left unset
	var ambiguousQuery, ambiguousBody deepTestAmbiguous
	err := DecodeDeepObject(url.Values{"code": {"x"}, "other": {"y"}}, &ambiguousQuery)
	assert.NoError(err)
	err = json.Unmarshal([]byte(`{"code":"x","other":"y"}`), &ambiguousBody)
	assert.NoError(err)
	assert.Equal(ambiguousBody, ambiguousQuery)
	assert.Equal("", ambiguousQuery.deepTestSharedA.Code)
	assert.Equal("y", ambiguousQuery.Other)

	// A name matches exactly, and regardless of case, dashes and underscores only with the case:ignore option
	type Cased struct {
		Name   string `json:"name"`
		Region string `json:"home_region,case:ignore"`
	}
	var casedQuery, casedBody Cased
	err = DecodeDeepObject(url.Values{"NAME": {"Ada"}, "HomeRegion": {"EU"}}, &casedQuery)
	assert.NoError(err)
	err = json.Unmarshal([]byte(`{"NAME":"Ada","HomeRegion":"EU"}`), &casedBody)
	assert.NoError(err)
	assert.Equal(casedBody, casedQuery)
	assert.Expect(casedQuery.Name, "", casedQuery.Region, "EU")

	// Letters that are the same regardless of case, such as the long s and the Kelvin sign, match as in the body
	type Folded struct {
		Status string `json:"status,case:ignore"`
		Kind   string `json:"kind,case:ignore"`
	}
	var foldedQuery, foldedBody Folded
	err = DecodeDeepObject(url.Values{"\u017ftatus": {"on"}, "\u212aind": {"x"}}, &foldedQuery)
	assert.NoError(err)
	err = json.Unmarshal([]byte(`{"\u017ftatus":"on","\u212aind":"x"}`), &foldedBody)
	assert.NoError(err)
	assert.Equal(foldedBody, foldedQuery)
	assert.Expect(foldedQuery.Status, "on", foldedQuery.Kind, "x")

	// A struct field with the embed option is inlined, and a non-struct one is skipped
	type Address struct {
		City string `json:"city"`
	}
	type Embedded struct {
		Name    string         `json:"name"`
		Address Address        `json:",embed"`
		Rest    map[string]any `json:",embed"`
	}
	var embedQuery, embedBody Embedded
	err = DecodeDeepObject(url.Values{"name": {"Ada"}, "city": {"London"}}, &embedQuery)
	assert.NoError(err)
	err = json.Unmarshal([]byte(`{"name":"Ada","city":"London"}`), &embedBody)
	assert.NoError(err)
	assert.Equal(embedBody.Address, embedQuery.Address)
	assert.Expect(embedQuery.Name, "Ada", embedQuery.Address.City, "London")

	// A jsonv1.Number takes only a number
	var num struct {
		N jsonv1.Number `json:"n"`
	}
	err = DecodeDeepObject(url.Values{"n": {"12.5"}}, &num)
	if assert.NoError(err) {
		assert.Equal(jsonv1.Number("12.5"), num.N)
	}
	for _, value := range []string{"alpha", "", "1."} {
		err = DecodeDeepObject(url.Values{"n": {value}}, &num)
		if assert.Error(err, value) {
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		}
	}
}

// deepTestUpper is a map key that decodes itself from text, in upper case.
type deepTestUpper string

func (u *deepTestUpper) UnmarshalText(b []byte) error {
	*u = deepTestUpper(strings.ToUpper(string(b)))
	return nil
}

// deepTestMoney decodes itself from a JSON object.
type deepTestMoney struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	viaJSON  bool
}

func (m *deepTestMoney) UnmarshalJSON(b []byte) error {
	type plain deepTestMoney
	err := json.Unmarshal(b, (*plain)(m))
	m.viaJSON = true
	return err
}

func TestHttpx_DeepObjectTargetedUpdates(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type XY struct{ X, Y int }
	var in struct {
		M    map[string]int            `json:"m"`
		MS   map[string]XY             `json:"ms"`
		MM   map[string]map[string]int `json:"mm"`
		Any  any                       `json:"any"`
		Tags []string                  `json:"tags"`
		Objs []XY                      `json:"objs"`
		P    *XY                       `json:"p"`
	}
	// Each argument sets only its path, so the values that the body set stay
	err := json.Unmarshal([]byte(`{"m":{"y":1},"ms":{"k":{"X":1}},"mm":{"k":{"a":1}},"any":{"y":1},`+
		`"tags":["a","b","c"],"objs":[{"X":1},{"X":2}],"p":{"X":1}}`), &in)
	assert.NoError(err)
	err = DecodeDeepObject(url.Values{
		"m.x": {"5"}, "ms.k.Y": {"2"}, "mm.k.b": {"2"}, "any.x": {"5"},
		"tags.1": {"B"}, "tags.3": {"d"}, "objs.0.Y": {"5"}, "p.Y": {"2"},
	}, &in)
	if assert.NoError(err) {
		assert.Equal(map[string]int{"x": 5, "y": 1}, in.M)
		assert.Equal(map[string]XY{"k": {X: 1, Y: 2}}, in.MS)
		assert.Equal(map[string]map[string]int{"k": {"a": 1, "b": 2}}, in.MM)
		assert.Equal(map[string]any{"x": float64(5), "y": float64(1)}, in.Any)
		assert.Equal([]string{"a", "B", "c", "d"}, in.Tags)
		assert.Equal([]XY{{X: 1, Y: 5}, {X: 2}}, in.Objs)
		assert.Equal(&XY{X: 1, Y: 2}, in.P)
	}

	// A slice grows one element at a time
	err = DecodeDeepObject(url.Values{"tags.9": {"x"}}, &in)
	if assert.Error(err) {
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	}

	// Other than in a string, null works as in a JSON body: it sets a map element to its zero value, and a pointer,
	// slice or map to nil
	err = DecodeDeepObject(url.Values{"m.x": {"null"}, "p": {"null"}, "tags": {"null"}}, &in)
	if assert.NoError(err) {
		assert.Equal(map[string]int{"x": 0, "y": 1}, in.M)
		assert.Nil(in.P)
		assert.Nil(in.Tags)
	}

	// and sets any other value to zero, other than a string, in which it is the text
	var counted struct {
		Count int    `json:"count"`
		Name  string `json:"name"`
	}
	counted.Count = 9
	counted.Name = "kept"
	err = DecodeDeepObject(url.Values{"count": {"null"}, "name": {"null"}}, &counted)
	if assert.NoError(err) {
		assert.Equal(0, counted.Count)
		assert.Equal("null", counted.Name)
	}

	// A pointer that an interface holds is followed
	var target struct {
		Zip string `json:"zip"`
	}
	holder := struct {
		Val   any `json:"val"`
		Count int `json:"count"`
	}{Val: &target}
	err = DecodeDeepObject(url.Values{"val[zip]": {"94110"}, "count": {"5"}}, &holder)
	if assert.NoError(err) {
		assert.Equal("94110", target.Zip)
		assert.Equal(5, holder.Count)
	}

	// A key that looks like an index is a key of a map
	var keyed struct {
		M  map[string]string     `json:"m"`
		MI map[int]string        `json:"mi"`
		MU map[deepTestUpper]int `json:"mu"`
	}
	err = DecodeDeepObject(url.Values{"m[0]": {"x"}, "mi[0]": {"y"}, "mi[7]": {"z"}, "mu[abc]": {"1"}}, &keyed)
	if assert.NoError(err) {
		assert.Equal(map[string]string{"0": "x"}, keyed.M)
		assert.Equal(map[int]string{0: "y", 7: "z"}, keyed.MI)
		assert.Equal(map[deepTestUpper]int{"ABC": 1}, keyed.MU)
	}

	// A type that decodes itself takes the arguments under it as one JSON object
	var priced struct {
		Price deepTestMoney `json:"price"`
	}
	err = DecodeDeepObject(url.Values{"price[amount]": {"5.5"}, "price[currency]": {"USD"}}, &priced)
	if assert.NoError(err) {
		assert.Equal(deepTestMoney{Amount: 5.5, Currency: "USD", viaJSON: true}, priced.Price)
	}

	// A fixed-size array ignores the elements beyond its length, as encoding/json does
	var fixed struct {
		A [2]int `json:"a"`
	}
	err = DecodeDeepObject(url.Values{"a[0]": {"1"}, "a[1]": {"2"}, "a[2]": {"3"}}, &fixed)
	if assert.NoError(err) {
		assert.Equal([2]int{1, 2}, fixed.A)
	}
}

// deepTestKeptJSON keeps the bytes its UnmarshalJSON is given, which the json.Unmarshaler contract forbids.
type deepTestKeptJSON []byte

func (k *deepTestKeptJSON) UnmarshalJSON(b []byte) error {
	*k = b
	return nil
}

// deepTestKeptText keeps the bytes its UnmarshalText is given, which the encoding.TextUnmarshaler contract forbids.
type deepTestKeptText []byte

func (k *deepTestKeptText) UnmarshalText(b []byte) error {
	*k = b
	return nil
}

func TestHttpx_DeepObjectUnmarshalerKeepsInput(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type target struct {
		J deepTestKeptJSON `json:"j"`
		T deepTestKeptText `json:"t"`
	}
	var first target
	err := DecodeDeepObject(url.Values{"j": {"secret-of-user-A"}, "t": {"secret-of-user-A"}}, &first)
	assert.NoError(err)
	// Later decodes must not write over the bytes the first one handed out
	for range 16 {
		var later target
		err = DecodeDeepObject(url.Values{"j": {"XXXXXXXXXXXXXXXX"}, "t": {"XXXXXXXXXXXXXXXX"}}, &later)
		assert.NoError(err)
	}
	assert.Equal(`"secret-of-user-A"`, string(first.J))
	assert.Equal("secret-of-user-A", string(first.T))
}

var deepTestNumberRegexp = regexp.MustCompile(`^(\-?)(0|([1-9][0-9]*))(\.[0-9]+)?([eE][\+\-]?[0-9]+)?$`)

// decodeDeepObjectReference decodes by building a tree and passing it through encoding/json, as a reference for
// DecodeDeepObject. A number beyond float64 is kept as a string, as the decoder does for an untyped target.
func decodeDeepObjectReference(values url.Values, obj any) error {
	tree := make(map[string]any)
	for k, vv := range values {
		if !utf8.ValidString(k) {
			return errors.New("invalid UTF-8") // Dropping a bracket can make it valid
		}
		var segments []string
		for i, part := range strings.Split(k, "[") {
			name, rest, closed := strings.Cut(part, "]")
			switch {
			case i == 0:
				segments = strings.Split(strings.ReplaceAll(part, "]", ""), ".")
			case !closed:
				segments = append(segments, part)
			default:
				more := strings.Split(strings.ReplaceAll(rest, "]", ""), ".")
				segments = append(segments, name+more[0])
				segments = append(segments, more[1:]...)
			}
		}
		if len(segments) > maxDeepNesting {
			return errors.New("too deep")
		}
		v := vv[len(vv)-1]
		node := tree
		for i, seg := range segments {
			leaf := i == len(segments)-1
			cur, exists := node[seg]
			next, isMap := cur.(map[string]any)
			if exists && (leaf || !isMap) {
				return errors.New("conflict")
			}
			if leaf {
				switch {
				case v == "null":
					node[seg] = nil
				case v == `"null"` || v == `""null""`:
					node[seg] = v[1 : len(v)-1]
				case v == "true":
					node[seg] = true
				case v == "false":
					node[seg] = false
				case deepTestNumberRegexp.MatchString(v):
					_, err := strconv.ParseFloat(v, 64)
					if err != nil {
						node[seg] = v
					} else {
						node[seg] = jsonv1.Number(v)
					}
				default:
					node[seg] = v
				}
			} else {
				if !exists {
					next = make(map[string]any)
					node[seg] = next
				}
				node = next
			}
		}
	}
	var toSlices func(v any) any
	toSlices = func(v any) any {
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		for k, child := range m {
			m[k] = toSlices(child)
		}
		for i := range len(m) {
			_, ok := m[strconv.Itoa(i)]
			if !ok {
				return m
			}
		}
		s := make([]any, len(m))
		for i := range s {
			s[i] = m[strconv.Itoa(i)]
			switch s[i] {
			case "[]":
				s[i] = []any{}
			case "{}":
				s[i] = map[string]any{}
			case `"[]"`, `"{}"`:
				s[i] = s[i].(string)[1:3]
			}
		}
		return s
	}
	buf, err := json.Marshal(toSlices(tree))
	if err != nil {
		return err
	}
	return json.Unmarshal(buf, obj)
}

func FuzzHttpx_DeepObject(f *testing.F) {
	for _, seed := range []string{
		"a=1&b=x",
		"a[b]=1&a.c=2&a[d][e]=null",
		"a=[]&b={}&c[0]=[]&c[1]={}&c[2]=\"[]\"&c[3]=\"{}\"&c[4][x]=[]",
		"a=\"null\"&b=\"\"null\"\"&c=\"x\"&d=\"null&e=\"",
		"x[0]=a&x[1]=b&x[2]=c",
		"x.1=a&x.0=b&x.10=c",
		"0=a&1=b",
		"a=1&a[b]=2",
		"q=\"\\\x01\n\t&r=\xff\xfe&s= <>&&t=-0.5e10&u=007&v=1.",
		"k\x00=v&[=1&]=2&.=3&a..b=4&a[]=5",
		"a[b.c]=1&a.b.c=2&a[b.c].d[e.f]=3&a[b.c=4&a[b[c.d]e.f]=5",
		"A=1&a=2&\xff=1&�=2",
		"\xf4.0&\xf6.",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, query string) {
		values := url.Values{}
		for pair := range strings.SplitSeq(query, "&") {
			k, v, _ := strings.Cut(pair, "=")
			values.Add(k, v)
			if isJSONNumber(v) != deepTestNumberRegexp.MatchString(v) {
				t.Fatalf("number check disagrees on %q", v)
			}
		}
		var got, want any
		errGot := DecodeDeepObject(values, &got)
		errWant := decodeDeepObjectReference(values, &want)
		if (errGot == nil) != (errWant == nil) {
			t.Fatalf("error mismatch: got %v, want %v", errGot, errWant)
		}
		if errGot == nil && !reflect.DeepEqual(got, want) {
			t.Fatalf("result mismatch:\n got %#v\nwant %#v", got, want)
		}
	})
}

func BenchmarkHttpx_DecodeDeepObject(b *testing.B) {
	type In struct {
		X   int    `json:"x"`
		Y   int    `json:"y"`
		Zip string `json:"zip"`
		A   struct {
			B int    `json:"b"`
			C string `json:"c"`
		} `json:"a"`
	}
	for _, bench := range []struct {
		name   string
		values url.Values
	}{
		{"empty", nil},
		{"flat", url.Values{"x": {"5"}, "y": {"6"}}},
		{"nested", url.Values{"a[b]": {"1"}, "a.c": {"hi"}, "x": {"5"}}},
		{"numeric_string", url.Values{"zip": {"94110"}, "x": {"5"}}},
	} {
		b.Run(bench.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var in In
				_ = DecodeDeepObject(bench.values, &in)
			}
		})
	}
}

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

// streamedElsewhere has a method by the name of the streaming decoder's that is not one.
type streamedElsewhere struct {
	Zip string `json:"zip"`
}

func (s *streamedElsewhere) UnmarshalJSONFrom(path string) error {
	return errors.New("not a decoder")
}

func TestHttpx_DeepObjectStreamingDecoderNameOnly(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var query struct {
		Address streamedElsewhere `json:"address"`
	}
	err := DecodeDeepObject(url.Values{"address[zip]": {"94110"}}, &query)
	if assert.NoError(err) {
		assert.Equal("94110", query.Address.Zip)
	}
}

func TestHttpx_DeepObjectDotInKey(t *testing.T) {
	t.Parallel()

	type payload struct {
		Hosts map[string]int                       `json:"hosts"`
		Any   map[string]any                       `json:"any"`
		Deep  map[string]map[string]map[string]int `json:"deep"`
	}
	t.Run("round_trip", func(t *testing.T) {
		assert := testarossa.For(t)
		in := payload{
			Hosts: map[string]int{"www.example.com": 1, "www": 2, "a@b.co": 3, ".": 4, "1.5": 5},
			Any:   map[string]any{"report.pdf": "x", "0.1": []any{"y"}},
			Deep:  map[string]map[string]map[string]int{"a.b": {"c": {"d.e": 1}}},
		}
		values, err := EncodeDeepObject(in)
		assert.NoError(err)
		assert.Equal("1", values.Get("hosts[www.example.com]"))
		var out payload
		err = DecodeDeepObject(values, &out)
		assert.NoError(err)
		assert.Equal(in, out)
	})

	t.Run("notations", func(t *testing.T) {
		assert := testarossa.For(t)
		var out payload
		err := DecodeDeepObject(url.Values{"hosts[a.b]": {"1"}, "hosts.c": {"2"}, "deep.x[y.z].w": {"3"}}, &out)
		assert.NoError(err)
		assert.Equal(map[string]int{"a.b": 1, "c": 2}, out.Hosts)
		assert.Equal(3, out.Deep["x"]["y.z"]["w"])
	})

	t.Run("not_encodable", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, obj := range []any{
			payload{Hosts: map[string]int{"a[b]": 1}},
			map[string]int{"a[b]": 1},
			map[string]int{"a.b": 1},
			struct {
				Flag int `json:"feature.flag"`
			}{7},
		} {
			_, err := EncodeDeepObject(obj)
			assert.Error(err)
		}
	})
}
