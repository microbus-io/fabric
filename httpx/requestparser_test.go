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
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestHttpx_RequestParserOverrideJSON(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var data struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
	var buf bytes.Buffer
	buf.WriteString(`{"x":1,"y":1}`)

	r, err := http.NewRequest("POST", "/path", &buf)
	r.Header.Set("Content-Type", "application/json")
	assert.NoError(err)
	err = ReadInputPayload(r, "/path", &data)
	assert.NoError(err)
	assert.Equal(1, data.X)
	assert.Equal(1, data.Y)

	r, err = http.NewRequest("POST", "/path?x=2", &buf)
	assert.NoError(err)
	err = ReadInputPayload(r, "/path", &data)
	assert.NoError(err)
	assert.Equal(2, data.X)
	assert.Equal(1, data.Y)
}

// An argument is taken from the path, else from the query, else from the body, and an empty path argument is not given,
// as in the requests of a generated client, which sends it in the body.
func TestHttpx_ReadInputPayloadPrecedence(t *testing.T) {
	t.Parallel()

	const bodyJSON = `{"name":"body","category":"body","price":1}`
	for _, tc := range []struct {
		name     string
		target   string
		category string
		item     string
		price    int
	}{
		{"all_given", "/path/items/path?name=query&category=query&price=2", "path", "path", 2},
		{"path_and_body", "/path/items/path", "path", "path", 1},
		{"query_and_body", "//items/?name=query", "body", "query", 1},
		{"body_alone", "//items/", "body", "body", 1},
		{"one_path_argument", "//items/path", "body", "path", 1},
	} {
		for contentType, body := range map[string]string{
			"application/json":                  bodyJSON,
			"application/x-www-form-urlencoded": "name=body&category=body&price=1",
		} {
			t.Run(tc.name+"/"+contentType, func(t *testing.T) {
				assert := testarossa.For(t)

				const route = "/{category}/items/{name}"
				var in struct {
					Category string `json:"category"`
					Name     string `json:"name"`
					Price    int    `json:"price"`
				}
				r, err := http.NewRequest("PUT", "https://host"+tc.target, strings.NewReader(body))
				assert.NoError(err)
				r.Header.Set("Content-Type", contentType)
				err = SetPathValues(r, route)
				assert.NoError(err)
				err = ReadInputPayload(r, route, &in)
				if assert.NoError(err) {
					assert.Expect(
						in.Category, tc.category,
						in.Name, tc.item,
						in.Price, tc.price,
					)
				}
			})
		}
	}
}

// A query that cannot be parsed is refused, rather than have the arguments that it names left as they were.
func TestHttpx_ReadInputPayloadMalformedQuery(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, query := range []string{"name=%ZZ&count=3", "name=100%", "name=a;count=3", "name=%FF", "%FF=1"} {
		var in struct {
			Name  string `json:"name"`
			Count int    `json:"count"`
		}
		r, err := http.NewRequest("GET", "https://host/items?"+query, nil)
		assert.NoError(err)
		err = ReadInputPayload(r, "/items", &in)
		if assert.Error(err, query) {
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err), query)
		}
	}
}

func TestHttpx_WriteInputPayload(t *testing.T) {
	t.Parallel()

	t.Run("lowercase_method", func(t *testing.T) {
		assert := testarossa.For(t)

		type In struct {
			X int `json:"x,omitzero"`
		}
		query, body, err := WriteInputPayload("get", In{X: 3})
		assert.NoError(err)
		assert.Equal("3", query.Get("x"))
		assert.Nil(body)
	})

	t.Run("post_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type In struct {
			X int `json:"x,omitzero"`
			Y int `json:"y,omitzero"`
		}
		query, body, err := WriteInputPayload("POST", In{X: 3, Y: 4})
		assert.NoError(err)
		assert.Nil(query)
		in, ok := body.(In)
		assert.Equal(true, ok)
		assert.Equal(3, in.X)
		assert.Equal(4, in.Y)
	})

	t.Run("get_query", func(t *testing.T) {
		assert := testarossa.For(t)

		type In struct {
			X int `json:"x,omitzero"`
			Y int `json:"y,omitzero"`
		}
		query, body, err := WriteInputPayload("GET", In{X: 3, Y: 4})
		assert.NoError(err)
		assert.Nil(body)
		assert.Equal("3", query.Get("x"))
		assert.Equal("4", query.Get("y"))
	})

	t.Run("http_request_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type In struct {
			HTTPRequestBody []int `json:"-"`
		}
		query, body, err := WriteInputPayload("POST", In{HTTPRequestBody: []int{1, 2, 3}})
		assert.NoError(err)
		assert.Len(query, 0)
		slice, ok := body.([]int)
		assert.Equal(true, ok)
		assert.Equal([]int{1, 2, 3}, slice)
	})

	t.Run("http_request_body_with_other_args", func(t *testing.T) {
		assert := testarossa.For(t)

		type In struct {
			HTTPRequestBody []int  `json:"-"`
			Name            string `json:"name,omitzero"`
		}
		query, body, err := WriteInputPayload("POST", In{HTTPRequestBody: []int{1, 2}, Name: "alice"})
		assert.NoError(err)
		slice, ok := body.([]int)
		assert.Equal(true, ok)
		assert.Equal([]int{1, 2}, slice)
		assert.Equal("alice", query.Get("name"))
		assert.Equal("", query.Get("HTTPRequestBody"))
	})
}

func TestHttpx_ReadInputPayload(t *testing.T) {
	t.Parallel()

	t.Run("json_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type In struct {
			X int `json:"x,omitzero"`
			Y int `json:"y,omitzero"`
		}
		var in In
		r, err := http.NewRequest("POST", `/path`, strings.NewReader(`{"x":10,"y":20}`))
		assert.NoError(err)
		r.Header.Set("Content-Type", "application/json")
		err = ReadInputPayload(r, "/path", &in)
		assert.NoError(err)
		assert.Equal(10, in.X)
		assert.Equal(20, in.Y)
	})

	t.Run("query_args", func(t *testing.T) {
		assert := testarossa.For(t)

		type In struct {
			X int `json:"x,omitzero"`
			Y int `json:"y,omitzero"`
		}
		var in In
		r, err := http.NewRequest("GET", `/path?x=5&y=6`, nil)
		assert.NoError(err)
		err = ReadInputPayload(r, "/path", &in)
		assert.NoError(err)
		assert.Equal(5, in.X)
		assert.Equal(6, in.Y)
	})

	t.Run("http_request_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type In struct {
			HTTPRequestBody []int `json:"-"`
		}
		var in In
		r, err := http.NewRequest("POST", `/path`, strings.NewReader(`[1,2,3]`))
		assert.NoError(err)
		r.Header.Set("Content-Type", "application/json")
		err = ReadInputPayload(r, "/path", &in)
		assert.NoError(err)
		assert.Equal([]int{1, 2, 3}, in.HTTPRequestBody)
	})
}

func TestHttpx_ReadInputPayloadContentType(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, contentType, body string
		wantValue, wantStatus   int
	}{
		{"parameterized JSON", "Application/JSON; charset=utf-8", `{"value":7}`, 7, 0},
		{"parameterized form", "application/x-www-form-urlencoded; charset=utf-8", "value=7", 7, 0},
		{"unsupported type", "text/plain; charset=utf-8", "value=7", 0, 0},
		{"missing type", "", "value=7", 0, 0},
		{"malformed type", "application/json; charset=", `{"value":7}`, 0, http.StatusBadRequest},
		{"malformed JSON", "application/json; charset=utf-8", `{"value":`, 0, http.StatusBadRequest},
		{"malformed form", "application/x-www-form-urlencoded; charset=utf-8", "value=%", 0, http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := testarossa.For(t)
			var in struct {
				Value int `json:"value"`
			}
			r := httptest.NewRequest(http.MethodPost, "/path", strings.NewReader(test.body))
			r.Header.Set("Content-Type", test.contentType)
			err := ReadInputPayload(r, "/path", &in)
			assert.Equal(test.wantStatus, errors.StatusCode(err))
			assert.Equal(test.wantValue, in.Value)
		})
	}
}

func TestHttpx_ReadInputPayloadArgumentErrors(t *testing.T) {
	t.Parallel()

	type In struct {
		ID    int `json:"id"`
		Value int `json:"value"`
	}
	for _, test := range []struct {
		name, target, pathValue string
	}{
		{"query type mismatch", "/path/1?value=abc", "1"},
		{"query conflict", "/path/1?value=1&value[x]=2", "1"},
		{"path type mismatch", "/path/abc", "abc"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := testarossa.For(t)
			var in In
			r := httptest.NewRequest(http.MethodGet, test.target, nil)
			r.SetPathValue("id", test.pathValue)
			err := ReadInputPayload(r, "/path/{id}", &in)
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		})
	}
}

func TestHttpx_InputPayloadQueryRoundTrip(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type In struct {
		Zip    string `json:"zip,omitzero"`
		Count  int    `json:"count,omitzero"`
		On     bool   `json:"on,omitzero"`
		Label  string `json:"label,omitzero"`
		Amount int    `json:"amount,string,omitzero"`
	}
	sent := In{Zip: "94110", Count: 5, On: true, Label: "true", Amount: 7}
	query, _, err := WriteInputPayload(http.MethodGet, &sent)
	if !assert.NoError(err) {
		return
	}
	r := httptest.NewRequest(http.MethodGet, "/path?"+query.Encode(), nil)
	var received In
	err = ReadInputPayload(r, "/path", &received)
	if assert.NoError(err) {
		assert.Equal(sent, received)
	}
}

func TestHttpx_InputPayloadRoundTripKinds(t *testing.T) {
	t.Parallel()

	type Point struct {
		X int `json:"x,omitzero"`
		Y int `json:"y,omitzero"`
	}
	type In struct {
		HTTPRequestBody string `json:"-"`

		ID      int64            `json:"id,omitzero"`
		Max     uint64           `json:"max,omitzero"`
		Ratio   float64          `json:"ratio,omitzero"`
		Wait    time.Duration    `json:"wait,omitzero"`
		At      time.Time        `json:"at,omitzero"`
		Raw     []byte           `json:"raw,omitzero"`
		Tags    []string         `json:"tags,omitzero"`
		IDs     []int64          `json:"ids,omitzero"`
		Points  []Point          `json:"points,omitzero"`
		PPoints []*Point         `json:"ppoints,omitzero"`
		Grid    [][]int          `json:"grid,omitzero"`
		Pair    [2]int           `json:"pair,omitzero"`
		ByName  map[string]Point `json:"byName,omitzero"`
		Lists   map[string][]int `json:"lists,omitzero"`
		Any     any              `json:"any,omitzero"`
	}
	tests := map[string]In{
		"int64_past_2^53": {ID: 9007199254740993},
		"min_int64":       {ID: math.MinInt64},
		"max_uint64":      {Max: math.MaxUint64},
		"duration":        {Wait: 9007199254740993},
		"max_duration":    {Wait: math.MaxInt64},
		"min_duration":    {Wait: math.MinInt64},
		"floats":          {Ratio: 1.5e300},
		"whole_float":     {Ratio: 1e30},
		"time":            {At: time.Date(2001, 10, 1, 12, 0, 0, 5, time.UTC)},
		"bytes":           {Raw: []byte{0, 1, 255}},
		"strings":         {Tags: []string{"a", "", "b,c", "d&e=[f]", "42", "true"}},
		"twelve":          {IDs: []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 9007199254740993}},
		"structs":         {Points: []Point{{X: 1, Y: 2}, {Y: 3}}},
		"zero_structs":    {Points: []Point{{}, {X: 1}, {}}},
		"pointers":        {PPoints: []*Point{{}, nil, {X: 1}}},
		"lists_of_lists":  {Grid: [][]int{{}, {1, 2}, {}, {3}}}, // A nil element is written as []
		"array":           {Pair: [2]int{0, 7}},
		"map_of_structs":  {ByName: map[string]Point{"a": {X: 1}, "0": {Y: 2}}},
		"map_of_lists":    {Lists: map[string][]int{"a": {1, 2}}},
		"word_null":       {Tags: []string{"null"}, Any: "null"},
		"null_elements":   {Any: []any{"a", nil, "null"}},
		"any_list":        {Any: []any{"a", map[string]any{"b": []any{true, "null"}}, map[string]any{}, []any{}}},
	}
	for name, sent := range tests {
		// The arguments travel in the query of a GET, and beside the body of a POST
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			t.Run(name+"/"+method, func(t *testing.T) {
				assert := testarossa.For(t)

				query, _, err := WriteInputPayload(method, &sent)
				if !assert.NoError(err) {
					return
				}
				r := httptest.NewRequest(method, "/path?"+query.Encode(), nil)
				var received In
				err = ReadInputPayload(r, "/path", &received)
				if assert.NoError(err) {
					assert.Equal(sent, received)
				}
			})
		}
	}

	t.Run("empty_left_out", func(t *testing.T) {
		assert := testarossa.For(t)

		query, _, err := WriteInputPayload(http.MethodGet, &In{Tags: []string{}, ByName: map[string]Point{}})
		assert.NoError(err)
		assert.Equal(0, len(query))
	})
}

func TestHttpx_InputPayloadRequestBodyKinds(t *testing.T) {
	t.Parallel()

	roundTrip := func(t *testing.T, sent any, received any) {
		assert := testarossa.For(t)
		_, body, err := WriteInputPayload(http.MethodPost, sent)
		if !assert.NoError(err) {
			return
		}
		r, err := NewRequest(http.MethodPost, "https://example.com/path", body)
		if !assert.NoError(err) {
			return
		}
		err = ReadInputPayload(r, "/path", received)
		if assert.NoError(err) {
			assert.Equal(sent, received)
		}
	}
	t.Run("string", func(t *testing.T) {
		type In struct {
			HTTPRequestBody string `json:"-"`
		}
		for _, s := range []string{"hello", "", `{"a":1}`, "[1]", "null", "5", "<a&b>"} {
			roundTrip(t, &In{HTTPRequestBody: s}, &In{})
		}
	})
	t.Run("bytes", func(t *testing.T) {
		type In struct {
			HTTPRequestBody []byte `json:"-"`
		}
		for _, b := range [][]byte{[]byte("hello"), {}, nil, {0, 255}, []byte(`{"a":1}`)} {
			roundTrip(t, &In{HTTPRequestBody: b}, &In{})
		}
	})
	t.Run("any", func(t *testing.T) {
		type In struct {
			HTTPRequestBody any `json:"-"`
		}
		for _, v := range []any{"hello", 5.0, nil, []any{"a"}} {
			roundTrip(t, &In{HTTPRequestBody: v}, &In{})
		}
	})
	t.Run("url_values", func(t *testing.T) {
		type In struct {
			HTTPRequestBody url.Values `json:"-"`
		}
		roundTrip(t, &In{HTTPRequestBody: url.Values{"a": {"1", "2"}}}, &In{})
	})
	t.Run("raw_message", func(t *testing.T) {
		type In struct {
			HTTPRequestBody jsontext.Value `json:"-"`
		}
		roundTrip(t, &In{HTTPRequestBody: jsontext.Value(`{"a":1}`)}, &In{})
	})
}

func TestHttpx_InputPayloadPathArguments(t *testing.T) {
	t.Parallel()

	type In struct {
		Category int    `json:"category,omitzero"`
		Name     string `json:"name,omitzero"`
	}
	tests := []struct {
		route string
		sent  In
		path  string
	}{
		{"/load/{category}/{name...}", In{Category: 5, Name: "a/b/c"}, "/load/5/a/b/c"},
		{"/load/{category}/{name...}", In{Category: 5, Name: "a b"}, "/load/5/a%20b"},
		{"/load/{category}/{name}", In{Category: 5, Name: "a"}, "/load/5/a"},
		{"/{category}/{name...}", In{Category: 5, Name: "b/c"}, "/5/b/c"},
		{"//other.example:444/{name...}", In{Name: "a/b"}, "/a/b"},
	}
	for _, tt := range tests {
		t.Run(tt.route+" "+tt.path, func(t *testing.T) {
			assert := testarossa.For(t)

			query, _, err := WriteInputPayload(http.MethodGet, &tt.sent)
			if !assert.NoError(err) {
				return
			}
			u, err := FillPathArguments(JoinHostAndPath("example.com", tt.route) + "?" + query.Encode())
			if !assert.NoError(err) {
				return
			}
			r, err := http.NewRequest(http.MethodGet, u, nil)
			if !assert.NoError(err) {
				return
			}
			assert.Equal(tt.path, r.URL.EscapedPath())
			assert.Equal("", r.URL.RawQuery)

			routeURL, err := url.Parse(JoinHostAndPath("example.com", tt.route))
			if !assert.NoError(err) {
				return
			}
			err = SetPathValues(r, routeURL.Path)
			assert.NoError(err)
			var received In
			err = ReadInputPayload(r, tt.route, &received)
			if assert.NoError(err) {
				assert.Equal(tt.sent, received)
			}
		})
	}
}

func TestHttpx_ParseRequestBodyEmptyJSON(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for _, body := range []io.Reader{nil, http.NoBody} {
		r, err := http.NewRequest(http.MethodPost, "/path", body)
		if !assert.NoError(err) {
			continue
		}
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		err = ParseRequestBody(r, &struct{}{})
		assert.True(errors.Is(err, io.EOF))
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	}
}

func TestHttpx_WriteOutputPayload(t *testing.T) {
	t.Parallel()

	t.Run("standard", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			Sum int `json:"sum,omitzero"`
		}
		w := httptest.NewRecorder()
		err := WriteOutputPayload(w, Out{Sum: 42})
		assert.NoError(err)
		assert.Equal("application/json", w.Header().Get("Content-Type"))
		assert.Equal(http.StatusOK, w.Code)

		var out Out
		err = json.Unmarshal(w.Body.Bytes(), &out)
		assert.NoError(err)
		assert.Equal(42, out.Sum)
	})

	t.Run("http_status_code", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			Sum            int `json:"sum,omitzero"`
			HTTPStatusCode int `json:"-"`
		}
		w := httptest.NewRecorder()
		err := WriteOutputPayload(w, Out{Sum: 0, HTTPStatusCode: http.StatusBadRequest})
		assert.NoError(err)
		assert.Equal(http.StatusBadRequest, w.Code)

		// HTTPStatusCode should not appear in the JSON body
		var raw map[string]any
		err = json.Unmarshal(w.Body.Bytes(), &raw)
		assert.NoError(err)
		_, hasStatusCode := raw["HTTPStatusCode"]
		assert.Equal(false, hasStatusCode)
	})

	t.Run("default_http_status", func(t *testing.T) {
		assert := testarossa.For(t)
		out := struct {
			Sum            int `json:"sum"`
			HTTPStatusCode int `json:"-"`
		}{Sum: 42}
		recorder := NewResponseRecorder()
		standard := httptest.NewRecorder()
		assert.NoError(WriteOutputPayload(recorder, out))
		assert.NoError(WriteOutputPayload(standard, out))
		res := recorder.Result()
		assert.Equal(http.StatusOK, res.StatusCode)
		assert.Equal(http.StatusOK, standard.Code)
		body, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Equal(`{"sum":42}`, strings.TrimSpace(string(body)))
	})

	t.Run("invalid_http_status", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, status := range []int{-1, 99, 101, 103, 199, 1000} { // An interim status is not that of a response
			out := struct {
				HTTPStatusCode int `json:"-"`
			}{HTTPStatusCode: status}
			w := httptest.NewRecorder()
			assert.Error(WriteOutputPayload(w, out), status)
			assert.Zero(w.Body.Len())
			assert.Equal("", w.Header().Get("Content-Type"))
		}
	})

	t.Run("http_response_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			HTTPResponseBody []int `json:"-"`
		}
		w := httptest.NewRecorder()
		err := WriteOutputPayload(w, Out{HTTPResponseBody: []int{10, 20, 30}})
		assert.NoError(err)

		var result []int
		err = json.Unmarshal(w.Body.Bytes(), &result)
		assert.NoError(err)
		assert.Equal([]int{10, 20, 30}, result)
	})

	t.Run("http_status_code_and_response_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			HTTPResponseBody []int `json:"-"`
			HTTPStatusCode   int   `json:"-"`
		}
		w := httptest.NewRecorder()
		err := WriteOutputPayload(w, Out{HTTPResponseBody: []int{1}, HTTPStatusCode: http.StatusCreated})
		assert.NoError(err)
		assert.Equal(http.StatusCreated, w.Code)

		var result []int
		err = json.Unmarshal(w.Body.Bytes(), &result)
		assert.NoError(err)
		assert.Equal([]int{1}, result)
	})
}

func TestHttpx_ReadOutputPayload(t *testing.T) {
	t.Parallel()

	t.Run("standard", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			Sum int `json:"sum,omitzero"`
		}
		var out Out
		res := &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"sum":42}`)),
		}
		err := ReadOutputPayload(res, &out)
		assert.NoError(err)
		assert.Equal(42, out.Sum)
	})

	t.Run("http_status_code", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			Sum            int `json:"sum,omitzero"`
			HTTPStatusCode int `json:"-"`
		}
		var out Out
		res := &http.Response{
			StatusCode: http.StatusBadRequest,
			Body:       io.NopCloser(strings.NewReader(`{"sum":0}`)),
		}
		err := ReadOutputPayload(res, &out)
		assert.NoError(err)
		assert.Equal(0, out.Sum)
		assert.Equal(http.StatusBadRequest, out.HTTPStatusCode)
	})

	t.Run("http_response_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			HTTPResponseBody []int `json:"-"`
		}
		var out Out
		res := &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`[10,20,30]`)),
		}
		err := ReadOutputPayload(res, &out)
		assert.NoError(err)
		assert.Equal([]int{10, 20, 30}, out.HTTPResponseBody)
	})

	t.Run("http_status_code_and_response_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			HTTPResponseBody []int `json:"-"`
			HTTPStatusCode   int   `json:"-"`
		}
		var out Out
		res := &http.Response{
			StatusCode: http.StatusCreated,
			Body:       io.NopCloser(strings.NewReader(`[1,2]`)),
		}
		err := ReadOutputPayload(res, &out)
		assert.NoError(err)
		assert.Equal(http.StatusCreated, out.HTTPStatusCode)
		assert.Equal([]int{1, 2}, out.HTTPResponseBody)
	})

	t.Run("nil_body", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			Sum int `json:"sum,omitzero"`
		}
		var out Out
		res := &http.Response{
			StatusCode: http.StatusOK,
			Body:       nil,
		}
		err := ReadOutputPayload(res, &out)
		assert.NoError(err)
		assert.Equal(0, out.Sum)
	})

	t.Run("http_status_code_not_signed_integer", func(t *testing.T) {
		assert := testarossa.For(t)

		type Out struct {
			HTTPStatusCode string `json:"-"`
		}
		var out Out
		res := &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
		}
		err := ReadOutputPayload(res, &out)
		assert.Error(err)
	})
}

func TestHttpx_RequestParserOverrideFormData(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var data struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
	var buf bytes.Buffer
	buf.WriteString(`x=1&y=1`)

	r, err := http.NewRequest("POST", "/path", &buf)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	assert.NoError(err)
	err = ReadInputPayload(r, "/path", &data)
	assert.NoError(err)
	assert.Equal(1, data.X)
	assert.Equal(1, data.Y)

	r, err = http.NewRequest("POST", "/path?x=2", &buf)
	assert.NoError(err)
	err = ReadInputPayload(r, "/path", &data)
	assert.NoError(err)
	assert.Equal(2, data.X)
	assert.Equal(1, data.Y)
}

func TestHttpx_ReadOutputPayloadNotStruct(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	response := func(body string) *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       NewBodyReader([]byte(body)),
		}
	}
	var m map[string]int
	err := ReadOutputPayload(response(`{"a":1}`), &m)
	assert.NoError(err)
	assert.Equal(map[string]int{"a": 1}, m)
	var list []string
	err = ReadOutputPayload(response(`["a"]`), &list)
	assert.NoError(err)
	assert.Equal([]string{"a"}, list)

	// An empty body is the end of the input, and one cut short is an unexpected end
	for _, body := range []string{"", " \n"} {
		err = ReadOutputPayload(response(body), &m)
		assert.True(errors.Is(err, io.EOF), body)
	}
	err = ReadOutputPayload(response(`{"a":`), &m)
	assert.True(errors.Is(err, io.ErrUnexpectedEOF))
}

// TestHttpx_OutputPayloadBytes checks that an HTTPResponseBody of type []byte is JSON, as one of any other type.
func TestHttpx_OutputPayloadBytes(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type bytesOut struct {
		HTTPResponseBody []byte `json:"-"`
	}
	w := NewResponseRecorder()
	err := WriteOutputPayload(w, bytesOut{HTTPResponseBody: []byte("\x89PNG")})
	assert.NoError(err)
	res := w.Result()
	assert.Equal("application/json", res.Header.Get("Content-Type"))
	body, err := io.ReadAll(res.Body)
	assert.NoError(err)
	assert.Equal(`"iVBORw=="`, strings.TrimSpace(string(body)))

	res.Body = io.NopCloser(bytes.NewReader(body))
	var out bytesOut
	err = ReadOutputPayload(res, &out)
	assert.NoError(err)
	assert.Equal([]byte("\x89PNG"), out.HTTPResponseBody)
}

// TestHttpx_ParseFormOfAnyMethod checks that a form in the body is parsed whatever the method, as JSON is.
func TestHttpx_ParseFormOfAnyMethod(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE", "GET", "OPTIONS"} {
		for contentType, body := range map[string]string{
			"application/x-www-form-urlencoded": "a=1&b[c]=x",
			"application/json":                  `{"a":1,"b":{"c":"x"}}`,
		} {
			r, err := http.NewRequest(method, "https://example.com/path?a=2", strings.NewReader(body))
			assert.NoError(err)
			r.Header.Set("Content-Type", contentType)
			var data struct {
				A int `json:"a"`
				B struct {
					C string `json:"c"`
				} `json:"b"`
			}
			err = ParseRequestBody(r, &data)
			if assert.NoError(err, "%s %s", method, contentType) {
				assert.Equal(1, data.A, "%s %s", method, contentType)
				assert.Equal("x", data.B.C, "%s %s", method, contentType)
			}
		}
		r, err := http.NewRequest(method, "https://example.com/path", strings.NewReader("a=%zz"))
		assert.NoError(err)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		err = ParseRequestBody(r, &struct{}{})
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err), method)

		r, err = http.NewRequest(method, "https://example.com/path", http.NoBody)
		assert.NoError(err)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		err = ParseRequestBody(r, &struct{}{})
		assert.NoError(err, method)
	}
}

// TestHttpx_QueryOverridesAnyOfBody checks that a query argument replaces what the body set in an empty interface,
// whatever the type of either.
func TestHttpx_QueryOverridesAnyOfBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, body := range []string{`{"x":1}`, `[1,2]`, `"s"`, `5`, `true`, `null`} {
		for query, expected := range map[string]any{"5": 5.0, "text": "text", "true": true, "null": nil} {
			r, err := http.NewRequest("POST", "https://example.com/path?v="+query, strings.NewReader(`{"v":`+body+`}`))
			assert.NoError(err)
			r.Header.Set("Content-Type", "application/json")
			var in struct {
				V any `json:"v"`
			}
			err = ReadInputPayload(r, "/path", &in)
			if assert.NoError(err, "%s then %s", body, query) {
				assert.Equal(expected, in.V, "%s then %s", body, query)
			}
		}
	}
}
