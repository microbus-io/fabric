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
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
)

// WriteResponse writes the response in HTTP/1.1 wire format, as [http.Response.Write] does. A response without a body
// is written with the length its Content-Length header declares, or with none when it declares none, so that
// [ReadResponse] gives back the declared length, or its absence.
func WriteResponse(w io.Writer, res *http.Response) error {
	if res.ContentLength != 0 || (res.Body != nil && res.Body != http.NoBody) {
		err := res.Write(w)
		return errors.Trace(err)
	}
	major, minor := res.ProtoMajor, res.ProtoMinor
	if major == 0 {
		major, minor = 1, 1
	}
	text := strings.TrimPrefix(res.Status, strconv.Itoa(res.StatusCode)+" ")
	if text == "" {
		text = http.StatusText(res.StatusCode)
	}
	_, err := fmt.Fprintf(w, "HTTP/%d.%d %03d %s\r\n", major, minor, res.StatusCode, text)
	if err != nil {
		return errors.Trace(err)
	}
	err = res.Header.WriteSubset(w, bodilessExcludeHeader)
	if err != nil {
		return errors.Trace(err)
	}
	declared, ok := declaredContentLength(res.Header)
	if ok {
		_, err = fmt.Fprintf(w, "Content-Length: %d\r\n", declared)
		if err != nil {
			return errors.Trace(err)
		}
	}
	_, err = io.WriteString(w, "\r\n")
	return errors.Trace(err)
}

// bodilessExcludeHeader are the headers that [WriteResponse] does not copy as they are to a response without a body.
var bodilessExcludeHeader = map[string]bool{
	"Content-Length":    true,
	"Transfer-Encoding": true,
	"Trailer":           true,
}

// ReadResponse parses an HTTP response from a byte buffer emitted by the Microbus transport. The body comes back as a
// [BodyReader] with an exact length, which makes it reusable ([BodyReader.Reset]) and hands its raw bytes to the
// fast paths in [Copy] and [NewFragResponse]. A body framed by Content-Length is not copied.
//
// The buffer must hold exactly one complete response. A body must have exactly the length that its Content-Length
// header declares. A response without a body keeps the Content-Length header it declares, or has none when it declares
// none, while its ContentLength field is 0. A response whose status has no body (1xx, 204 and 304) has none, whatever
// follows its header. A chunked body must end the buffer and carry no trailers. The Close field is always false, since
// it describes a connection, which a response on the bus does not have.
func ReadResponse(data []byte) (*http.Response, error) {
	src := bytes.NewReader(data)
	buf := bufio.NewReader(src)
	res, err := http.ReadResponse(buf, nil)
	if err != nil {
		return nil, errors.Trace(err)
	}
	res.Close = false
	if res.ContentLength < 0 {
		// Chunked, or delimited by the end of the buffer
		body, err := io.ReadAll(res.Body)
		if err != nil {
			return nil, errors.Trace(err)
		}
		if buf.Buffered() > 0 || src.Len() > 0 {
			return nil, errors.New("unexpected bytes after chunked body")
		}
		if len(res.Trailer) > 0 {
			return nil, errors.New("response trailers are not supported")
		}
		res.TransferEncoding = nil
		if len(body) == 0 {
			// A response without a body that declares no length
			res.Body = http.NoBody
			res.ContentLength = 0
			return res, nil
		}
		res.Body = NewBodyReader(body)
		res.ContentLength = int64(len(body))
		res.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return res, nil
	}
	// The body starts where the parser stopped reading the header
	body := data[len(data)-src.Len()-buf.Buffered():]
	if len(body) == 0 || !statusHasBody(res.StatusCode) {
		// A status that has no body, such as 204 or 304, ignores the bytes after the header, as net/http does
		res.Body = http.NoBody
		res.ContentLength = 0
		return res, nil
	}
	if res.ContentLength != int64(len(body)) {
		return nil, errors.New("declared content length %d doesn't match body length %d",
			res.ContentLength, len(body),
		)
	}
	res.Body = NewBodyReader(body)
	return res, nil
}

// statusHasBody reports whether a response with the status may have a body.
func statusHasBody(status int) bool {
	return status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified
}

// declaredContentLength returns the length that the Content-Length header declares, and false when it declares none
// or one that is not a valid length.
func declaredContentLength(header http.Header) (int64, bool) {
	n, err := strconv.ParseInt(header.Get("Content-Length"), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
