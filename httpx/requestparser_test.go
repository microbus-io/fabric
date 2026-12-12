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
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestHttpx_RequestParserOverrideJSON(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var data struct {
		X int
		Y int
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
		Zip    string  `json:"zip,omitzero"`
		Count  int     `json:"count,omitzero"`
		On     bool    `json:"on,omitzero"`
		Label  string  `json:"label,omitzero"`
		Code   string  `json:"code,string,omitzero"`
		PCode  *string `json:"pcode,string,omitzero"`
		Amount int     `json:"amount,string,omitzero"`
	}
	pcode := "02134"
	sent := In{Zip: "94110", Count: 5, On: true, Label: "true", Code: "94110", PCode: &pcode, Amount: 7}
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
		out := struct {
			HTTPStatusCode int `json:"-"`
		}{HTTPStatusCode: 1000}
		w := httptest.NewRecorder()
		assert.Error(WriteOutputPayload(w, out))
		assert.Zero(w.Body.Len())
		assert.Equal("", w.Header().Get("Content-Type"))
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
		X int
		Y int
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
