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
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/internal/utils"
)

/*
SetRequestBody sets the body of the request, in place of any earlier one, by its type:
  - A nil body, including a nil pointer, map or slice, sets no body, and neither does an empty string, []byte or form.
  - An [io.Reader], []byte or string is sent as is. A reader is read to its end, and closed if it is an [io.Closer],
    even if the read fails.
  - [url.Values] and [QArgs] are serialized as form data.
  - All other types are serialized as JSON.

The Content-Type header is set to match the body, unless the request already has one or there is no body, in which case
the header stays as it is. That of an [io.Reader], []byte or string is detected from its content. The Content-Length header is set to the length of the body,
or removed if there is none. GetBody is set too, so that an HTTP client can send the body again when it follows a
redirect.

A []byte or a [BodyReader] is not copied: the request takes ownership of its bytes, and they must not be modified or
reused afterwards. A [BodyReader] is sent whole, including any bytes that were already read.
*/
func SetRequestBody(r *http.Request, body any) error {
	if body == nil || body == http.NoBody {
		setBufferedBody(r, nil)
		return nil
	}
	hasContentType := r.Header.Get("Content-Type") != ""
	switch v := body.(type) {
	case io.Reader:
		if utils.IsNil(v) {
			return SetRequestBody(r, nil)
		}
		// Buffer the reader so that the body can be read more than once
		if bodyReader, ok := v.(*BodyReader); ok {
			return SetRequestBody(r, bodyReader.Bytes())
		}
		b, err := io.ReadAll(v)
		if closer, ok := v.(io.Closer); ok {
			_ = closer.Close()
		}
		if err != nil {
			return errors.Trace(err)
		}
		return SetRequestBody(r, b)
	case string:
		return SetRequestBody(r, []byte(v))
	case []byte:
		if len(v) == 0 {
			return SetRequestBody(r, nil) // No content type for an empty body
		}
		if !hasContentType {
			detected := ""
			if len(v) >= 2 && ((v[0] == '{' && v[len(v)-1] == '}') || (v[0] == '[' && v[len(v)-1] == ']')) &&
				jsontext.Value(v).IsValid(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) {
				// Labeled JSON whatever its names and text, so that the receiver refuses what it does not take
				detected = "application/json"
			}
			if detected == "" {
				detected = http.DetectContentType(v)
			}
			r.Header.Set("Content-Type", detected)
		}
		setBufferedBody(r, v)
	case url.Values:
		if len(v) == 0 {
			return SetRequestBody(r, nil)
		}
		if !hasContentType {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		setBufferedBody(r, []byte(v.Encode()))
	case QArgs:
		if len(v) == 0 {
			return SetRequestBody(r, nil)
		}
		if !hasContentType {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		setBufferedBody(r, []byte(v.Encode()))
	default:
		if utils.IsNil(v) {
			return SetRequestBody(r, nil)
		}
		j, err := json.Marshal(body, payloadOptions)
		if err != nil {
			return errors.Trace(err)
		}
		if !hasContentType {
			r.Header.Set("Content-Type", "application/json")
		}
		setBufferedBody(r, j)
	}
	return nil
}

// setBufferedBody sets the body of the request to the bytes, with the fields that describe it. An empty body is
// [http.NoBody], without a Content-Length header.
func setBufferedBody(r *http.Request, b []byte) {
	r.TransferEncoding = nil // The length of the body is known, and its framing is that of its length
	r.Trailer = nil
	if len(b) == 0 {
		r.Body = http.NoBody
		r.GetBody = func() (io.ReadCloser, error) {
			return http.NoBody, nil
		}
		r.Header.Del("Content-Length")
		r.ContentLength = 0
		return
	}
	r.Body = NewBodyReader(b)
	r.GetBody = func() (io.ReadCloser, error) {
		return NewBodyReader(b), nil
	}
	r.Header.Set("Content-Length", strconv.Itoa(len(b)))
	r.ContentLength = int64(len(b))
}

/*
NewRequestWithContext returns a new [http.Request] with the method, the URL and an optional body, which is sent by its
type:
  - A nil body, including a nil pointer, map or slice, sets no body, and neither does an empty string, []byte or form.
  - An [io.Reader], []byte or string is sent as is. A reader is read to its end, and closed if it is an [io.Closer],
    even if the read fails.
  - [url.Values] and [QArgs] are serialized as form data.
  - All other types are serialized as JSON.

The Content-Type and Content-Length headers are set to match the body, or left out if there is none. The content type of
an [io.Reader], []byte or string is detected from its content.

A []byte or a [BodyReader] is not copied: the request takes ownership of its bytes, and they must not be modified or
reused afterwards. A [BodyReader] is sent whole, including any bytes that were already read.

If the method or the URL is not valid, NewRequestWithContext returns an error and neither reads nor closes the body.
*/
func NewRequestWithContext(ctx context.Context, method string, url string, body any) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, errors.Trace(err)
	}
	err = SetRequestBody(r, body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return r, nil
}

/*
MustNewRequestWithContext returns a new [http.Request] with the method, the URL and an optional body, and panics if it
cannot. The body is sent by its type:
  - A nil body, including a nil pointer, map or slice, sets no body, and neither does an empty string, []byte or form.
  - An [io.Reader], []byte or string is sent as is. A reader is read to its end, and closed if it is an [io.Closer],
    even if the read fails.
  - [url.Values] and [QArgs] are serialized as form data.
  - All other types are serialized as JSON.

The Content-Type and Content-Length headers are set to match the body, or left out if there is none. The content type of
an [io.Reader], []byte or string is detected from its content.

A []byte or a [BodyReader] is not copied: the request takes ownership of its bytes, and they must not be modified or
reused afterwards. A [BodyReader] is sent whole, including any bytes that were already read.
*/
func MustNewRequestWithContext(ctx context.Context, method string, url string, body any) *http.Request {
	r, err := NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		panic(err)
	}
	return r
}

// NewRequest returns a new [http.Request] with the background context. The body is optional and may be of any type: an
// [io.Reader], []byte or string is sent as is, [url.Values] and [QArgs] as form data, and all other types as JSON. The
// Content-Type header is set to match. A []byte or a [BodyReader] is not copied, and must not be modified afterwards.
// Use [NewRequestWithContext] to give the request a context.
func NewRequest(method string, url string, body any) (*http.Request, error) {
	return NewRequestWithContext(context.Background(), method, url, body)
}

// MustNewRequest returns a new [http.Request] with the background context, and panics if it cannot. The body is optional
// and may be of any type: an [io.Reader], []byte or string is sent as is, [url.Values] and [QArgs] as form data, and all
// other types as JSON. The Content-Type header is set to match. A []byte or a [BodyReader] is not copied, and must not be
// modified afterwards. Use [MustNewRequestWithContext] to give the request a context.
func MustNewRequest(method string, url string, body any) *http.Request {
	r, err := NewRequestWithContext(context.Background(), method, url, body)
	if err != nil {
		panic(err)
	}
	return r
}

/*
ReadRequest parses an HTTP request from a byte buffer emitted by the Microbus transport. The body comes back as a
[BodyReader] with an exact length, which makes it reusable ([BodyReader.Reset]) and lets [Copy] and
[NewFragRequest] use its bytes without copying them. A body framed by Content-Length is not copied.

The buffer must hold exactly one complete request, or the request is rejected with a 400. A body framed by
Content-Length must have exactly its declared length. A chunked body must end the buffer and carry no trailers.
*/
func ReadRequest(data []byte) (*http.Request, error) {
	src := bytes.NewReader(data)
	buf := bufio.NewReader(src)
	req, err := http.ReadRequest(buf)
	if err != nil {
		return nil, errors.Trace(err, http.StatusBadRequest)
	}
	if req.ContentLength < 0 {
		// Chunked
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, errors.Trace(err, http.StatusBadRequest)
		}
		if buf.Buffered() > 0 || src.Len() > 0 {
			return nil, errors.New("unexpected bytes after chunked body", http.StatusBadRequest)
		}
		if len(req.Trailer) > 0 {
			return nil, errors.New("request trailers are not supported", http.StatusBadRequest)
		}
		req.Body = NewBodyReader(body)
		req.ContentLength = int64(len(body))
		req.TransferEncoding = nil
		req.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return req, nil
	}
	// The body starts where the parser stopped reading the header
	body := data[len(data)-src.Len()-buf.Buffered():]
	if req.ContentLength != int64(len(body)) {
		return nil, errors.New("declared content length %d doesn't match body length %d",
			req.ContentLength, len(body),
			http.StatusBadRequest,
		)
	}
	req.Body = NewBodyReader(body)
	return req, nil
}
