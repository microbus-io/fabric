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
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
)

/*
Decompress returns a middleware that decodes a request body sent with a Content-Encoding of gzip, deflate or br. It
passes the request on without Content-Encoding, with a body that decodes as it is read and with an unknown
ContentLength, so the middleware after it read and count the decoded bytes. A Content-Encoding of any other coding,
or of more than one, is refused with a 415. A body that fails to decode fails its read.
*/
func Decompress() Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			var codings []string
			for _, value := range r.Header.Values("Content-Encoding") {
				for coding := range strings.SplitSeq(value, ",") {
					coding = strings.ToLower(strings.TrimSpace(coding))
					if coding != "" && coding != "identity" {
						codings = append(codings, coding)
					}
				}
			}
			r.Header.Del("Content-Encoding")
			if len(codings) == 0 {
				return next(w, r) // No trace
			}
			if len(codings) > 1 || !decodable(codings[0]) {
				return errors.New("content encoding must be one of gzip, deflate or br", http.StatusUnsupportedMediaType)
			}
			if r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
				r.Body = &decodedBody{
					body:   r.Body,
					coding: codings[0],
				}
				r.ContentLength = -1
				r.Header.Del("Content-Length")
			}
			return next(w, r) // No trace
		}
	}
}

// decodable reports whether the coding is one that Decompress decodes.
func decodable(coding string) bool {
	switch coding {
	case "gzip", "x-gzip", "deflate", "br":
		return true
	}
	return false
}

// decodedBody decodes a body as it is read. Its decoder is created on the first read, so that an error reading the
// coding's header is returned by Read.
type decodedBody struct {
	body    io.ReadCloser
	coding  string
	decoder io.Reader
	err     error
}

// Read implements the io.Reader interface.
func (db *decodedBody) Read(p []byte) (n int, err error) {
	if db.decoder == nil && db.err == nil {
		decoder, err := newDecoder(db.coding, db.body)
		if err != nil {
			db.err = err
		} else {
			db.decoder = decoder
		}
	}
	if db.err != nil {
		return 0, db.err
	}
	return db.decoder.Read(p)
}

// Close implements the io.Closer interface. It closes the decoder and the body.
func (db *decodedBody) Close() error {
	if closer, ok := db.decoder.(io.Closer); ok {
		closer.Close()
	}
	return db.body.Close()
}

// newDecoder returns a reader that decodes the body from the coding. A deflate body is read as zlib when it begins
// with a zlib header, and as raw deflate otherwise.
func newDecoder(coding string, body io.Reader) (io.Reader, error) {
	switch coding {
	case "gzip", "x-gzip":
		return gzip.NewReader(body)
	case "br":
		return brotli.NewReader(body), nil
	case "deflate":
		buffered := bufio.NewReader(body)
		header, _ := buffered.Peek(2)
		if len(header) == 2 && header[0]&0x0F == 8 && (uint16(header[0])<<8|uint16(header[1]))%31 == 0 {
			return zlib.NewReader(buffered)
		}
		return flate.NewReader(buffered), nil
	}
	return nil, errors.New("unsupported content encoding", http.StatusUnsupportedMediaType)
}
