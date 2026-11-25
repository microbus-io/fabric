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
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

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
			A int
			B int
			Y struct {
				C int
				D int
			}
		}
		S string
		B bool
		E string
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
		Raw     json.RawMessage   `json:"raw"`
		Any     any               `json:"any"`
		Items   []Item            `json:"items"`
	}
	assert := testarossa.For(t)
	var in In
	err := DecodeDeepObject(url.Values{
		"ZIP":           {"94110"},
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
		assert.Equal(json.RawMessage("5"), in.Raw)
		assert.Equal(float64(5), in.Any)
		assert.Equal("12", in.Code)
		assert.Equal([]Item{{Name: "1", Qty: 2}}, in.Items)
	}

	var nulls In
	err = DecodeDeepObject(url.Values{"ptr": {"null"}, "zip": {"null"}}, &nulls)
	if assert.NoError(err) {
		assert.Nil(nulls.Ptr)
		assert.Equal("", nulls.Zip)
	}

	for _, value := range []string{"abc", "1.5", ""} {
		var bad In
		err = DecodeDeepObject(url.Values{"count": {value}, "zip": {"94110"}}, &bad)
		assert.Error(err, value)
	}
}

func TestHttpx_DeepObjectRetype(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// The interface hides the target type, so only the type error reveals that zip takes a string
	var target struct {
		Zip string `json:"zip"`
	}
	in := struct {
		Val   any `json:"val"`
		Count int `json:"count"`
	}{Val: &target}
	err := DecodeDeepObject(url.Values{"val[zip]": {"94110"}, "count": {"5"}}, &in)
	if assert.NoError(err) {
		assert.Equal("94110", target.Zip)
		assert.Equal(5, in.Count)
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

// decodeDeepObjectReference is the decoder that preceded the direct JSON writer, without its string retry.
func decodeDeepObjectReference(values url.Values, obj any) error {
	tree := make(map[string]any)
	for k, vv := range values {
		k = strings.ReplaceAll(k, "]", "")
		k = strings.ReplaceAll(k, "[", ".")
		segments := strings.Split(k, ".")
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
				case v == "true":
					node[seg] = true
				case v == "false":
					node[seg] = false
				case deepTestNumberRegexp.MatchString(v):
					node[seg] = json.Number(v)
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
		"x[0]=a&x[1]=b&x[2]=c",
		"x.1=a&x.0=b&x.10=c",
		"0=a&1=b",
		"a=1&a[b]=2",
		"q=\"\\\x01\n\t&r=\xff\xfe&s= <>&&t=-0.5e10&u=007&v=1.",
		"k\x00=v&[=1&]=2&.=3&a..b=4&a[]=5",
		"A=1&a=2&\xff=1&�=2",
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
