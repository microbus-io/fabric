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
	"strconv"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/httpx"
)

// Compress returns a middleware that compresses textual responses using brotli, gzip or deflate, whichever the
// request's Accept-Encoding gives the highest quality, preferring them in that order when the qualities are equal.
// A compressed response varies by Accept-Encoding.
func Compress() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			acceptEncoding := r.Header.Get("Accept-Encoding")
			if acceptEncoding == "" {
				// Client does not accept compression
				return next(w, r) // No trace
			}

			// Delegate the request downstream
			ww := httpx.NewResponseRecorder()
			err = next(ww, r)
			if err != nil {
				return err // No trace
			}
			res := ww.Result()

			if res.Body == nil || res.ContentLength < (1<<10) {
				// Don't bother with less than 1KB
				err = httpx.Copy(w, res)
				return errors.Trace(err)
			}

			contentEncoding := res.Header.Get("Content-Encoding")
			if contentEncoding != "" && contentEncoding != "identity" {
				// Already compressed?
				err = httpx.Copy(w, res)
				return errors.Trace(err)
			}

			contentType := res.Header.Get("Content-Type")
			if strings.HasPrefix(contentType, "image/") || strings.HasPrefix(contentType, "video/") || strings.HasPrefix(contentType, "audio/") {
				// Images, videos and audio are already compressed
				err = httpx.Copy(w, res)
				return errors.Trace(err)
			}

			// Compress the body
			var compressor io.WriteCloser
			encoding := acceptedEncoding(acceptEncoding)
			switch encoding {
			case "br":
				compressor = brotli.NewWriterLevel(w, brotli.BestSpeed)
			case "gzip":
				compressor = gzip.NewWriter(w)
			case "deflate":
				compressor = zlib.NewWriter(w)
			default:
				// No compression
				err = httpx.Copy(w, res)
				return errors.Trace(err)
			}

			// Copy status code and headers, without the body
			body := res.Body
			res.Body = nil
			httpx.Copy(w, res)
			// Set content headers
			w.Header().Del("Content-Length")
			w.Header().Set("Content-Encoding", encoding)
			w.Header().Add("Vary", "Accept-Encoding")
			// Compress the body
			_, err = io.Copy(compressor, body)
			compressor.Close()
			return errors.Trace(err)
		}
	}
}

// acceptedEncoding returns the coding of br, gzip and deflate that the Accept-Encoding header accepts with the highest
// quality, preferring them in that order when the qualities are equal, or "" when it accepts none of them.
func acceptedEncoding(acceptEncoding string) string {
	qualities := map[string]float64{}
	for entry := range strings.SplitSeq(acceptEncoding, ",") {
		coding, params, _ := strings.Cut(entry, ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding == "" {
			continue
		}
		if coding == "x-gzip" {
			coding = "gzip"
		}
		quality := 1.0
		for param := range strings.SplitSeq(params, ";") {
			name, value, ok := strings.Cut(param, "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(name), "q") {
				continue
			}
			q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || !(q >= 0 && q <= 1) {
				q = 0 // Not a valid quality
			}
			quality = q
		}
		qualities[coding] = quality
	}
	best := ""
	bestQuality := 0.0
	for _, coding := range []string{"br", "gzip", "deflate"} {
		quality, ok := qualities[coding]
		if !ok {
			quality = qualities["*"] // Zero without a wildcard
		}
		if quality > bestQuality {
			best = coding
			bestQuality = quality
		}
	}
	return best
}
