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
	"io"
	"net/http"
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestHttpx_ResultDeclaredContentLength(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		status   int
		declared string
		written  string
		body     string
		header   []string
	}{
		{"declared_without_body", http.StatusOK, "1234", "", "", []string{"1234"}},
		{"declared_zero_without_body", http.StatusOK, "0", "", "", []string{"0"}},
		{"none_without_body", http.StatusOK, "", "", "", nil},
		{"invalid_without_body", http.StatusOK, "abc", "", "", nil},
		{"negative_without_body", http.StatusOK, "-5", "", "", nil},
		{"declared_with_body", http.StatusOK, "1234", "Lorem Ipsum", "Lorem Ipsum", []string{"11"}},
		{"too_short_with_body", http.StatusOK, "3", "Lorem Ipsum", "Lorem Ipsum", []string{"11"}},
		{"no_content_with_body", http.StatusNoContent, "", "{}\n", "", nil},
		{"no_content_declared", http.StatusNoContent, "3", "{}\n", "", nil},
		{"not_modified_with_body", http.StatusNotModified, "1234", "{}\n", "", []string{"1234"}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			rr := NewResponseRecorder()
			if tc.declared != "" {
				rr.Header().Set("Content-Length", tc.declared)
			}
			rr.WriteHeader(tc.status)
			if tc.written != "" {
				rr.Write([]byte(tc.written))
			}
			res := rr.Result()
			assert.Expect(
				res.Header.Values("Content-Length"), tc.header,
				res.ContentLength, int64(len(tc.body)),
			)
			if tc.body == "" {
				assert.Equal(http.NoBody, res.Body)
			}
		})
	}
}

func TestHttpx_WriteAndReadResponse(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		status   int
		declared string
		body     string
		header   string
	}{
		{"declared_without_body", http.StatusOK, "1234", "", "1234"},
		{"declared_zero_without_body", http.StatusOK, "0", "", "0"},
		{"none_without_body", http.StatusOK, "", "", ""},
		{"accepted_without_body", http.StatusAccepted, "", "", ""},
		{"no_content", http.StatusNoContent, "", "", ""},
		{"not_modified", http.StatusNotModified, "1234", "", "1234"},
		{"not_modified_none", http.StatusNotModified, "", "", ""},
		{"not_modified_zero", http.StatusNotModified, "0", "", "0"},
		{"with_body", http.StatusOK, "1234", "Lorem Ipsum", "11"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			rr := NewResponseRecorder()
			if tc.declared != "" {
				rr.Header().Set("Content-Length", tc.declared)
			}
			rr.WriteHeader(tc.status)
			if tc.body != "" {
				rr.Write([]byte(tc.body))
			}
			var buf bytes.Buffer
			err := WriteResponse(&buf, rr.Result())
			if !assert.NoError(err) {
				return
			}
			res, err := ReadResponse(buf.Bytes())
			if !assert.NoError(err) {
				return
			}
			body, _ := io.ReadAll(res.Body)
			assert.Expect(
				res.StatusCode, tc.status,
				res.Header.Get("Content-Length"), tc.header,
				res.ContentLength, int64(len(tc.body)),
				string(body), tc.body,
				res.Header.Get("Connection"), "",
				res.Close, false,
			)
		})
	}
}

func TestHttpx_ReadResponse(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name   string
		data   string
		ok     bool
		body   string
		header string
	}{
		{"exact", "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello", true, "hello", "5"},
		{"declared_without_body", "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\n", true, "", "5"},
		{"none_without_body", "HTTP/1.1 200 OK\r\n\r\n", true, "", ""},
		{"none_without_body_closed", "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n", true, "", ""},
		{"closed", "HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello", true, "hello", "5"},
		{"shorter_than_declared", "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhel", false, "", ""},
		{"longer_than_declared", "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello world", false, "", ""},
		{"body_on_not_modified", "HTTP/1.1 304 Not Modified\r\nContent-Length: 5\r\n\r\nhello", true, "", "5"},
		{"body_on_no_content", "HTTP/1.1 204 No Content\r\nContent-Length: 3\r\n\r\n{}\n", true, "", "3"},
		{"chunked", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n0\r\n\r\n", true, "hello", "5"},
		{"after_chunked", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\nextra", false, "", ""},
		{"trailers", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: X\r\n\r\n0\r\nX: y\r\n\r\n", false, "", ""},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			res, err := ReadResponse([]byte(tc.data))
			if !tc.ok {
				assert.Error(err)
				return
			}
			if !assert.NoError(err) {
				return
			}
			body, _ := io.ReadAll(res.Body)
			assert.Expect(
				string(body), tc.body,
				res.ContentLength, int64(len(tc.body)),
				res.Header.Get("Content-Length"), tc.header,
				res.Close, false,
			)
		})
	}
}
