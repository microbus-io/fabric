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

// compressCodings are the codings that Compress uses, in order of preference.
var compressCodings = []string{"br", "gzip", "deflate"}

/*
Compress returns a middleware that compresses a response of 1KB or more using brotli, gzip or deflate, whichever the
request's Accept-Encoding gives the highest quality, preferring them in that order when the qualities are equal.
It leaves alone a response that is already encoded, that is video, audio or an image other than SVG, that is part of a
range, that carries a digest of its content, or that forbids the change with Cache-Control: no-transform.

A response it can compress varies by Accept-Encoding, whether or not the request accepted a coding. The strong ETag of a
compressed response names the coding, such as "abc--br" for "abc", and the middleware after Compress sees the original
in the If-None-Match and If-Match of a request.
*/
func Compress() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			// Give the handler its own entity tags back
			ifNoneMatch := strings.Join(r.Header.Values("If-None-Match"), ",")
			for _, name := range []string{"If-None-Match", "If-Match"} {
				for i, v := range r.Header.Values(name) {
					r.Header[name][i] = originalETags(v)
				}
			}

			// Delegate the request downstream
			ww := httpx.NewResponseRecorder()
			err = next(ww, r)
			if err != nil {
				addHeaders(w, ww.Header())
				return err // No trace
			}
			res := ww.Result()

			if res.StatusCode == http.StatusNotModified {
				// The client's copy may be a compressed one, whose headers this response updates
				eTag := res.Header.Get("ETag")
				for _, coding := range compressCodings {
					compressedETag := codedETag(eTag, coding)
					if compressedETag != eTag && strings.Contains(ifNoneMatch, compressedETag) {
						res.Header.Set("ETag", compressedETag)
						res.Header.Add("Vary", "Accept-Encoding")
						break
					}
				}
				err = httpx.Copy(w, res)
				return errors.Trace(err)
			}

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
			if body, ok := res.Body.(*httpx.BodyReader); ok && contentType == "" {
				// net/http detects the type too, but not of a compressed response
				contentType = http.DetectContentType(body.Bytes())
				res.Header.Set("Content-Type", contentType)
			}
			isImage := strings.HasPrefix(contentType, "image/") && !strings.HasPrefix(contentType, "image/svg+xml") // SVG is text
			if isImage || strings.HasPrefix(contentType, "video/") || strings.HasPrefix(contentType, "audio/") {
				// Images, videos and audio are already compressed
				err = httpx.Copy(w, res)
				return errors.Trace(err)
			}

			if !transformable(res) {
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
			addHeaders(w, res.Header)
			w.Header().Del("Content-Length")
			w.Header().Set("Content-Encoding", encoding)
			if eTag := res.Header.Get("ETag"); eTag != "" {
				w.Header().Set("ETag", codedETag(eTag, encoding))
			}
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

// addHeaders adds the headers to those of the response.
func addHeaders(w http.ResponseWriter, headers http.Header) {
	for name, values := range headers {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
}

// transformable reports whether the content of the response can be changed: it is not part of a range, whose position a
// Content-Range states, its digest is not sent, and its Cache-Control does not forbid it with no-transform.
func transformable(res *http.Response) bool {
	if res.StatusCode == http.StatusPartialContent || res.Header.Get("Content-Range") != "" {
		return false
	}
	for _, name := range digestHeaders {
		if res.Header.Get(name) != "" {
			return false
		}
	}
	cacheControl := strings.Join(res.Header.Values("Cache-Control"), ",")
	for directive := range strings.SplitSeq(cacheControl, ",") {
		if strings.EqualFold(strings.TrimSpace(directive), "no-transform") {
			return false
		}
	}
	return true
}

// codedETag returns the entity tag of a response in the coding, given that of the original. A weak tag is returned as
// is, since it may be shared by both.
func codedETag(eTag string, coding string) string {
	if eTag == "" || strings.HasPrefix(eTag, "W/") {
		return eTag
	}
	unquoted, quoted := strings.CutSuffix(eTag, `"`)
	if quoted {
		return unquoted + "--" + coding + `"`
	}
	return eTag + "--" + coding
}

// originalETags returns a list of entity tags with those of codedETag replaced by that of the original.
func originalETags(eTags string) string {
	for _, coding := range compressCodings {
		eTags = strings.ReplaceAll(eTags, "--"+coding+`"`, `"`)
		eTags = strings.TrimSuffix(eTags, "--"+coding) // Some handlers do not quote their tags
	}
	return eTags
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
	for _, coding := range compressCodings {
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
