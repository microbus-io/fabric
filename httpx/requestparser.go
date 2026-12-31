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
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/internal/utils"
)

/*
ParseRequestBody decodes the body of an incoming request into data, which must be a pointer. It reads application/json
and application/x-www-form-urlencoded, whatever the method. Use json tags to name the fields of a struct. Other content
types and a missing Content-Type are ignored.

A malformed Content-Type or a decoding failure returns 400. An empty JSON body is a decoding failure. Form decoding
uses [http.Request.ParseForm], including its default 10 MB body limit when no other limit is set.
*/
func ParseRequestBody(r *http.Request, data any) error {
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return errors.New("invalid Content-Type", http.StatusBadRequest)
	}
	switch mediaType {
	case "application/json":
		if r.Body == nil {
			return errors.Trace(io.EOF, http.StatusBadRequest)
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return errors.Trace(err, http.StatusBadRequest)
		}
		if len(bytes.TrimSpace(b)) == 0 {
			return errors.Trace(io.EOF, http.StatusBadRequest)
		}
		return errors.Trace(json.Unmarshal(b, data, payloadOptions), http.StatusBadRequest)
	case "application/x-www-form-urlencoded":
		form, err := parseFormBody(r)
		if err != nil {
			return errors.Trace(err, http.StatusBadRequest)
		}
		return errors.Trace(DecodeDeepObject(form, data), http.StatusBadRequest)
	default:
		return nil
	}
}

// parseFormBody parses the URL-encoded form in the body of a request of any method. [http.Request.ParseForm] reads the body
// of a POST, PUT or PATCH only, so it is given a request of any other method as a POST.
func parseFormBody(r *http.Request) (form url.Values, err error) {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		if r.Body == nil {
			return nil, nil
		}
		post := *r
		post.Method = http.MethodPost
		post.Form, post.PostForm = nil, nil // Set if the form was parsed already, without the body
		r = &post
	}
	err = r.ParseForm()
	return r.PostForm, errors.Trace(err)
}

/*
ReadInputPayload reads the arguments of an incoming request into the fields of a struct, which in points to. Arguments
are read from the path, the query and the body, which can be JSON or URL-encoded form data. An argument given in more
than one place is taken from the path, else from the query, else from the body. An empty path argument counts as not
given. If the struct has a field named HTTPRequestBody, the body is read into that field alone.

Name the argument that each field is read from with a json tag. The name of an argument in the query, the path or a form
can lead to a nested field, in either notation: a[b][c] or a.b.c. Input that cannot be parsed, or that does not fit the
type of its field, is an error with status 400.

The path values must have been set on the request, as the framework does before it calls a handler.
*/
func ReadInputPayload(r *http.Request, route string, in any) (err error) {
	// If body has an HTTPRequestBody field, parse into that field instead
	bodyTarget := in
	v := reflect.ValueOf(in)
	if v.Kind() == reflect.Ptr && !v.IsNil() {
		v = v.Elem()
		if v.Kind() == reflect.Struct {
			f := v.FieldByName("HTTPRequestBody")
			if f.IsValid() && f.CanAddr() {
				bodyTarget = f.Addr().Interface()
			}
		}
	}
	err = ParseRequestBody(r, bodyTarget)
	if err != nil {
		return errors.Trace(err)
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return errors.Trace(err, http.StatusBadRequest)
	}
	err = DecodeDeepObject(query, in)
	if err != nil {
		return errors.Trace(err, http.StatusBadRequest)
	}
	pathValues, err := PathValues(r, JoinHostAndPath("host", route))
	if err != nil {
		return errors.Trace(err)
	}
	err = DecodeDeepObject(pathValues, in)
	if err != nil {
		return errors.Trace(err, http.StatusBadRequest)
	}
	return nil
}

// MethodWithBody reports whether a request with the method typically has a body. That is any method other than GET, DELETE,
// HEAD, OPTIONS and TRACE, regardless of case.
func MethodWithBody(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodDelete, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	default:
		return true
	}
}

/*
WriteInputPayload divides the input of a function, a struct, between the query and the body of a request. If the method
takes a body, as [MethodWithBody] reports, the input is the body. Otherwise, it is encoded as query arguments.

If the struct has a field named HTTPRequestBody and the method takes a body, that field is the body and the other fields
are query arguments. The body is then sent as JSON, even if it is a string or a []byte. The field must be tagged
json:"-" to stay out of the query.
*/
func WriteInputPayload(method string, in any) (query url.Values, body any, err error) {
	if MethodWithBody(method) {
		bodySource := in
		v := reflect.ValueOf(in)
		if v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		if v.Kind() == reflect.Struct {
			if f := v.FieldByName("HTTPRequestBody"); f.IsValid() {
				bodySource = f.Interface()
				query, err = EncodeDeepObject(in)
				if err != nil {
					return nil, nil, errors.Trace(err)
				}
				switch bodySource.(type) {
				case string, []byte, url.Values, QArgs:
					// Sent as JSON like any other type, rather than as raw bytes or a form
					if !utils.IsNil(bodySource) {
						encoded, err := json.Marshal(bodySource, payloadOptions)
						if err != nil {
							return nil, nil, errors.Trace(err)
						}
						bodySource = jsontext.Value(encoded)
					}
				}
			}
		}
		body = bodySource
	} else {
		query, err = EncodeDeepObject(in)
		if err != nil {
			return nil, nil, errors.Trace(err)
		}
	}
	return query, body, nil
}

// ReadOutputPayload reads the JSON body of a response into the output of a function, a struct that out points to. If the
// struct has a field named HTTPResponseBody, the body is read into that field alone. A field named HTTPStatusCode, which
// must be a signed integer, is set to the status code of the response.
func ReadOutputPayload(res *http.Response, out any) (err error) {
	_decodeTarget := any(out)
	v := reflect.ValueOf(out)
	if v.Kind() == reflect.Ptr && v.Elem().Kind() == reflect.Struct {
		if f := v.Elem().FieldByName("HTTPResponseBody"); f.IsValid() && f.CanAddr() {
			_decodeTarget = f.Addr().Interface()
		}
		if f := v.Elem().FieldByName("HTTPStatusCode"); f.IsValid() && f.CanSet() {
			if !f.CanInt() {
				return errors.New("HTTPStatusCode must be a signed integer")
			}
			f.SetInt(int64(res.StatusCode))
		}
	}
	if res.Body != nil && res.Body != http.NoBody {
		b, err := io.ReadAll(res.Body)
		if err != nil {
			return errors.Trace(err)
		}
		if len(bytes.TrimSpace(b)) == 0 {
			return errors.Trace(io.EOF)
		}
		err = json.Unmarshal(b, _decodeTarget, payloadOptions)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

// WriteOutputPayload writes the output of a function, a struct, to the response as JSON. If the struct has a field named
// HTTPResponseBody, that field alone is the body. A field named HTTPStatusCode sets the status code of the response, unless
// it is zero. The field must be a signed integer, and a status code below 200 or above 999 is an error. Nothing is written
// if the status code is not valid or the output cannot be encoded.
func WriteOutputPayload(w http.ResponseWriter, out any) (err error) {
	v := reflect.ValueOf(out)
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}
	var statusCode int64
	if v.Kind() == reflect.Struct {
		if f := v.FieldByName("HTTPStatusCode"); f.IsValid() {
			if !f.CanInt() {
				return errors.New("HTTPStatusCode must be a signed integer")
			}
			statusCode = f.Int()
			if statusCode != 0 && (statusCode < 200 || statusCode > 999) {
				return errors.New("invalid HTTPStatusCode %d", statusCode)
			}
		}
	}
	body := out
	if v.Kind() == reflect.Struct {
		if f := v.FieldByName("HTTPResponseBody"); f.IsValid() {
			body = f.Interface()
		}
	}
	// Encoded whole before it is written, so that a failure leaves the response untouched
	b, err := json.Marshal(body, payloadOptions)
	if err != nil {
		return errors.Trace(err)
	}
	w.Header().Set("Content-Type", "application/json")
	if statusCode != 0 {
		w.WriteHeader(int(statusCode))
	}
	_, err = w.Write(b)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}
