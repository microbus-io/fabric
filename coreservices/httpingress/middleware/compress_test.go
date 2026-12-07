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

package middleware

import (
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestCompress_AcceptedEncoding(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	testCases := map[string]string{
		"":                            "",
		"gzip":                        "gzip",
		"GZip":                        "gzip",
		"x-gzip":                      "gzip",
		"deflate":                     "deflate",
		"gzip, deflate":               "gzip",
		"deflate, gzip":               "gzip",
		"gzip, deflate, br, zstd":     "br",
		"br;q=0, gzip":                "gzip",
		"br; q=0, gzip":               "gzip",
		"gzip;q=1.0, br;q=0.5":        "gzip",
		"deflate;q=0.5, gzip;q=0.4":   "deflate",
		"*":                           "br",
		"*;q=0.5, br;q=0":             "gzip",
		"identity":                    "",
		"compress, zstd":              "",
		"gzip;q=abc":                  "",
		"gzip;q=2":                    "",
		"gzip;q=0":                    "",
		"gzip;level=1":                "gzip",
		" , gzip ; q=0.1 ,, deflate;": "deflate",
	}
	for header, expected := range testCases {
		assert.Equal(expected, acceptedEncoding(header), header)
	}
}

func TestCompress_Response(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	text := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 100)
	handler := Compress()(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(text))
		return nil
	})
	send := func(acceptEncoding string) *http.Response {
		req, _ := http.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", acceptEncoding)
		rec := httpx.NewResponseRecorder()
		err := handler(rec, req)
		assert.NoError(err)
		return rec.Result()
	}
	decode := func(res *http.Response) string {
		var rdr io.Reader
		switch res.Header.Get("Content-Encoding") {
		case "br":
			rdr = brotli.NewReader(res.Body)
		case "gzip":
			rdr, _ = gzip.NewReader(res.Body)
		case "deflate":
			rdr, _ = zlib.NewReader(res.Body)
		default:
			rdr = res.Body
		}
		b, _ := io.ReadAll(rdr)
		return string(b)
	}

	// Each coding round-trips, deflate in the zlib format, and the response varies by Accept-Encoding
	for _, coding := range []string{"br", "gzip", "deflate"} {
		res := send(coding)
		assert.Equal(coding, res.Header.Get("Content-Encoding"))
		assert.Contains(res.Header.Values("Vary"), "Accept-Encoding")
		assert.Equal(text, decode(res))
	}

	// A refused coding is not used, and a compressible response varies by Accept-Encoding even when not compressed
	for _, acceptEncoding := range []string{"br;q=0, gzip;q=0", "identity", ""} {
		res := send(acceptEncoding)
		assert.Equal("", res.Header.Get("Content-Encoding"), acceptEncoding)
		assert.Contains(res.Header.Values("Vary"), "Accept-Encoding", acceptEncoding)
		assert.Equal(text, decode(res))
	}

	// Every Accept-Encoding line is read
	req, _ := http.NewRequest("GET", "/", nil)
	req.Header.Add("Accept-Encoding", "br;q=0")
	req.Header.Add("Accept-Encoding", "gzip")
	rec := httpx.NewResponseRecorder()
	err := handler(rec, req)
	if assert.NoError(err) {
		assert.Equal("gzip", rec.Result().Header.Get("Content-Encoding"))
	}

	// A response too small to compress does not vary
	small := Compress()(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.Write([]byte("hello"))
		return nil
	})
	req, _ = http.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httpx.NewResponseRecorder()
	err = small(rec, req)
	if assert.NoError(err) {
		assert.Len(rec.Result().Header.Values("Vary"), 0)
	}
}

func TestCompress_HeadersBeforeStatus(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Writing to a ResponseWriter that sends its headers with the status code, the compressed response carries its
	// Content-Encoding and Vary, and not the length of the uncompressed body
	text := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 100)
	handler := Compress()(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(text))
		return nil
	})
	req, _ := http.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	err := handler(rec, req)
	if assert.NoError(err) {
		res := rec.Result()
		assert.Equal("gzip", res.Header.Get("Content-Encoding"))
		assert.Contains(res.Header.Values("Vary"), "Accept-Encoding")
		assert.Equal("", res.Header.Get("Content-Length"))
		zr, err := gzip.NewReader(res.Body)
		if assert.NoError(err) {
			b, _ := io.ReadAll(zr)
			assert.Equal(text, string(b))
		}
	}
}
