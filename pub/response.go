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

package pub

import (
	"net/http"
)

// Response is a union of an http.Response and an error.
// An error that a responder returned comes with the http.Response it was decoded from, whose frame identifies the
// responder, such as by frame.Of(res).FromHost().
type Response struct {
	res *http.Response
	err error
}

// Get returns the http.Response and the error stored in the composite Response.
// The http.Response of an error is that of the reply it was decoded from, or nil if no responder returned it.
func (r *Response) Get() (*http.Response, error) {
	return r.res, r.err
}

// NewErrorResponse creates a new response containing the http.Response of the reply an error was decoded from, or nil
// if no responder returned it, and the error.
func NewErrorResponse(res *http.Response, err error) *Response {
	return &Response{res: res, err: err}
}

// NewHTTPResponse creates a new response containing an http.Response.
func NewHTTPResponse(res *http.Response) *Response {
	return &Response{res: res}
}
