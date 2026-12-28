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
	jsonv1 "encoding/json"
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

// ParseRequestBody parses the body of an incoming request and populates the fields of a data object.
// It supports JSON and URL-encoded form data, including media type parameters.
// Missing and unsupported content types are ignored. Invalid Content-Type syntax and errors decoding a
// supported payload return Bad Request.
// Use json tags to designate the name of the argument to map to each field.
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
		return errors.Trace(json.Unmarshal(b, data, jsonv1.FormatDurationAsNano(true)), http.StatusBadRequest)
	case "application/x-www-form-urlencoded":
		err = r.ParseForm()
		if err != nil {
			return errors.Trace(err, http.StatusBadRequest)
		}
		return errors.Trace(DecodeDeepObject(r.PostForm, data), http.StatusBadRequest)
	default:
		return nil
	}
}

// ReadInputPayload parses the body, path arguments, and query arguments of an incoming request and populates them into an object.
// The body can contain a JSON payload or URL-encoded form data. Use JSON tags to designate the name of the argument to map to each field.
// An argument name can be hierarchical using either notation "a[b][c]" or "a.b.c", in which case it is read into the corresponding nested field.
// An argument given in more than one place is taken from the path, else from the query, else from the body. An empty
// path argument is not given. A query that cannot be parsed is an error with status 400.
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

// MethodWithBody returns true if the HTTP method typically accepts a request body.
func MethodWithBody(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodDelete, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	default:
		return true
	}
}

// WriteInputPayload determines how to deliver the input payload, via query arguments or the body of the request.
// It enables the HTTPRequestBody magic argument, which must be tagged json:"-" to stay out of the query.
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
						encoded, err := json.Marshal(bodySource, json.Deterministic(true), jsonv1.FormatDurationAsNano(true))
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

// ReadOutputPayload reads the HTTP response into the output payload.
// It enables the HTTPResponseBody and HTTPStatusCode magic arguments.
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
		err = json.UnmarshalRead(res.Body, _decodeTarget, jsonv1.FormatDurationAsNano(true))
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

// WriteOutputPayload writes the output payload to the HTTP response as JSON.
// It enables the HTTPStatusCode and HTTPResponseBody magic arguments. A zero status uses the default response status.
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
	b, err := json.Marshal(body, json.Deterministic(true), jsonv1.FormatDurationAsNano(true))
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
