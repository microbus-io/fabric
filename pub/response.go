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

// Response is a response to a request: an [http.Response], an error, or both. If the error concerns a particular
// responder, such as one that returned an error or did not respond in time, it comes with an [http.Response] whose
// frame identifies the responder, such as by frame.Of(res).FromHost().
type Response struct {
	res *http.Response
	err error
}

// Get returns the [http.Response] and the error of the response. If the error is not nil, the [http.Response] only
// serves to identify the responder, by its frame, and is nil if the error does not concern a particular responder.
func (r *Response) Get() (*http.Response, error) {
	return r.res, r.err
}

// NewErrorResponse creates a response that holds an error. If the error concerns a particular responder, res is an
// [http.Response] whose frame identifies the responder. Otherwise, res is nil.
func NewErrorResponse(res *http.Response, err error) *Response {
	return &Response{res: res, err: err}
}

// NewHTTPResponse creates a response that holds an [http.Response] and no error.
func NewHTTPResponse(res *http.Response) *Response {
	return &Response{res: res}
}
