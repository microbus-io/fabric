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
	"time"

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

func TestCompress_NotTransformable(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	text := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 100)
	testCases := []struct {
		name       string
		value      string
		statusCode int
		compressed bool
	}{
		{"Cache-Control", "max-age=60", http.StatusOK, true},
		{"Cache-Control", "no-transform", http.StatusOK, false},
		{"Cache-Control", "max-age=60, No-Transform", http.StatusOK, false},
		{"Content-Digest", "sha-256=:AAAA:", http.StatusOK, false},
		{"Repr-Digest", "sha-256=:AAAA:", http.StatusOK, false},
		{"Content-Range", "bytes 0-4499/9000", http.StatusPartialContent, false},
		{"Content-Type", "multipart/byteranges; boundary=x", http.StatusPartialContent, false},
		{"Content-Type", "image/png", http.StatusOK, false},
		{"Content-Type", "image/svg+xml", http.StatusOK, true},
		{"Content-Encoding", "br", http.StatusOK, false},
	}
	for _, tc := range testCases {
		handler := Compress()(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set(tc.name, tc.value)
			w.WriteHeader(tc.statusCode)
			w.Write([]byte(text))
			return nil
		})
		req, _ := http.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httpx.NewResponseRecorder()
		err := handler(rec, req)
		assert.NoError(err)
		res := rec.Result()
		assert.Equal(tc.statusCode, res.StatusCode, tc.value)
		assert.Equal(tc.value, res.Header.Get(tc.name), tc.value)
		assert.Equal(tc.compressed, res.Header.Get("Content-Encoding") == "gzip", tc.value)
		if !tc.compressed {
			b, _ := io.ReadAll(res.Body)
			assert.Equal(text, string(b), tc.value)
		}
	}
}

func TestCompress_ETag(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	text := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 100)
	for eTag, compressedETag := range map[string]string{
		`"abc"`:   `"abc--gzip"`,
		`abc`:     `abc--gzip`, // Not quoted, as it should be
		`W/"abc"`: `W/"abc"`,
	} {
		// The handler compares the tags as text
		handler := Compress()(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("ETag", eTag)
			if ifMatch := r.Header.Get("If-Match"); ifMatch != "" && ifMatch != eTag {
				w.WriteHeader(http.StatusPreconditionFailed)
				return nil
			}
			if r.Header.Get("If-None-Match") == eTag {
				w.WriteHeader(http.StatusNotModified)
				return nil
			}
			w.Write([]byte(text))
			return nil
		})
		send := func(headers ...string) *http.Response {
			req, _ := http.NewRequest("GET", "/", nil)
			for i := 0; i+1 < len(headers); i += 2 {
				req.Header.Set(headers[i], headers[i+1])
			}
			rec := httpx.NewResponseRecorder()
			err := handler(rec, req)
			assert.NoError(err)
			return rec.Result()
		}

		// The two representations have different tags, unless they are weak
		assert.Equal(eTag, send().Header.Get("ETag"))
		assert.Equal(compressedETag, send("Accept-Encoding", "gzip").Header.Get("ETag"))

		// Each is revalidated with its own tag
		for _, tag := range []string{eTag, compressedETag} {
			res := send("Accept-Encoding", "gzip", "If-None-Match", tag)
			assert.Equal(http.StatusNotModified, res.StatusCode, tag)
			assert.Equal(tag, res.Header.Get("ETag"))
		}
		res := send("Accept-Encoding", "gzip", "If-None-Match", `"other--gzip"`)
		assert.Equal(http.StatusOK, res.StatusCode)

		// Either names the state of the resource that a conditional write is based on
		assert.Equal(http.StatusOK, send("If-Match", eTag).StatusCode)
		assert.Equal(http.StatusOK, send("If-Match", compressedETag).StatusCode)
		assert.Equal(http.StatusPreconditionFailed, send("If-Match", `"other--gzip"`).StatusCode)
	}

	assert.Equal(`"a", W/"b", "c"`, originalETags(`"a--br", W/"b", "c--deflate"`))
	assert.Equal("*", originalETags("*"))
}

// TestCompress_ResumedDownload verifies that a client that got the start of a compressed response and resumes it is
// sent the whole response, rather than the rest of the original.
func TestCompress_ResumedDownload(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	text := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 100)
	handler := Compress()(func(w http.ResponseWriter, r *http.Request) (err error) {
		w.Header().Set("ETag", `"v1"`)
		http.ServeContent(w, r, "fox.txt", time.Time{}, strings.NewReader(text))
		return nil
	})
	send := func(ifRange string) *http.Response {
		req, _ := http.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		if ifRange != "" {
			req.Header.Set("Range", "bytes=1000-")
			req.Header.Set("If-Range", ifRange)
		}
		rec := httpx.NewResponseRecorder()
		err := handler(rec, req)
		assert.NoError(err)
		return rec.Result()
	}

	res := send("")
	assert.Equal("gzip", res.Header.Get("Content-Encoding"))
	res = send(res.Header.Get("ETag"))
	assert.Equal(http.StatusOK, res.StatusCode)
	assert.Equal("gzip", res.Header.Get("Content-Encoding"))

	// A client that has the start of the original is sent the rest of it
	res = send(`"v1"`)
	assert.Equal(http.StatusPartialContent, res.StatusCode)
	assert.Equal("", res.Header.Get("Content-Encoding"))
	b, _ := io.ReadAll(res.Body)
	assert.Equal(text[1000:], string(b))
}

// TestCompress_DetectedContentType checks that a response without a Content-Type gets the one that net/http gives it when it
// is not compressed.
func TestCompress_DetectedContentType(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, tc := range []struct {
		body        string
		contentType string
		compressed  bool
	}{
		{"<html><body>" + strings.Repeat("<p>text</p>", 200), "text/html; charset=utf-8", true},
		{"\x89PNG\x0D\x0A\x1A\x0A" + strings.Repeat("x", 2000), "image/png", false},
	} {
		req, _ := http.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httpx.NewResponseRecorder()
		err := Compress()(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.Write([]byte(tc.body))
			return nil
		})(rec, req)
		assert.NoError(err)
		assert.Equal(tc.contentType, rec.Header().Get("Content-Type"))
		assert.Equal(tc.compressed, rec.Header().Get("Content-Encoding") == "gzip", tc.contentType)
	}
}
