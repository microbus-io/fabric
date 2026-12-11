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

// Compress returns a middleware that compresses a response of 1KB or more that is not already encoded, nor an image,
// video or audio, using brotli, gzip or deflate, whichever the request's Accept-Encoding gives the highest quality,
// preferring them in that order when the qualities are equal.
// A response it can compress varies by Accept-Encoding, whether or not the request accepted a coding.
func Compress() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			// Delegate the request downstream
			ww := httpx.NewResponseRecorder()
			err = next(ww, r)
			if err != nil {
				return err // No trace
			}
			res := ww.Result()

			size := res.ContentLength
			if r.Method == http.MethodHead {
				// The size of the body that a GET would have
				size, _ = strconv.ParseInt(res.Header.Get("Content-Length"), 10, 64)
			}
			if res.Body == nil || size < (1<<10) {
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

			// The response is compressible, so its representation depends on Accept-Encoding
			res.Header.Add("Vary", "Accept-Encoding")
			encoding := acceptedEncoding(strings.Join(r.Header.Values("Accept-Encoding"), ","))
			if encoding == "" {
				// No compression
				err = httpx.Copy(w, res)
				return errors.Trace(err)
			}

			// Set the headers before the status code, then compress the body
			for k, vv := range res.Header {
				for _, v := range vv {
					w.Header().Add(k, v)
				}
			}
			w.Header().Del("Content-Length")
			w.Header().Set("Content-Encoding", encoding)
			w.WriteHeader(res.StatusCode)
			if r.Method == http.MethodHead {
				// The headers of the compressed GET, whose length is not known without its body
				return nil
			}
			var compressor io.WriteCloser
			switch encoding {
			case "br":
				compressor = brotli.NewWriterLevel(w, brotli.BestSpeed)
			case "gzip":
				compressor = gzip.NewWriter(w)
			case "deflate":
				compressor = zlib.NewWriter(w)
			}
			_, err = io.Copy(compressor, res.Body)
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
