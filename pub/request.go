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
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/grant"
)

// Request is an outgoing request that options configure. It is meant for the framework. Rather than construct one, pass
// the options to Connector.Request or Connector.Publish.
type Request struct {
	Method        string
	URL           string
	Header        http.Header
	Body          io.Reader
	Multicast     bool
	ContentLength int
	Timeout       time.Duration

	queryArgs string
	grants    [][]grant.Endpoint // the endpoints that each GrantURL admits
}

// NewRequest creates a request and applies the options to it, as [Request.Apply] does. Unless an option says otherwise,
// the request is a multicast and its method is POST.
func NewRequest(options ...Option) (*Request, error) {
	req := &Request{
		Method:    "POST",
		Header:    make(http.Header),
		Multicast: true,
	}
	err := req.Apply(options...)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return req, nil
}

// Apply applies the options to the request in order, and stops at the first one that returns an error. It then fills
// the path arguments of the URL from the query arguments of the same names. A URL left with whitespace in its query is
// an error with status 400. A request that does not match each of its grants, which [Grant] and [GrantURL] declare, is
// an error too.
func (req *Request) Apply(options ...Option) error {
	for _, opt := range options {
		err := opt(req)
		if err != nil {
			return errors.Trace(err)
		}
	}
	filled, err := httpx.FillPathArguments(req.URL)
	if err != nil {
		return errors.Trace(err)
	}
	req.URL = filled
	if strings.ContainsAny(req.URL, " \t\r\n") {
		return errors.New("URL has whitespace in its query: escape it, or use pub.QueryArg", http.StatusBadRequest)
	}
	if len(req.grants) > 0 {
		u, err := httpx.ParseURL(req.URL)
		if err != nil {
			return errors.Trace(err)
		}
		for _, grants := range req.grants {
			if !slices.ContainsFunc(grants, func(g grant.Endpoint) bool { return g.Admits(req.Method, u) }) {
				sent, _, _ := strings.Cut(req.URL, "?")
				texts := make([]string, len(grants))
				for i, g := range grants {
					texts[i] = "'" + g.Text + "'"
				}
				return errors.New("request '%s %s' is not granted by %s", req.Method, sent, strings.Join(texts, ", "))
			}
		}
	}
	return nil
}

// Canonical returns the full URL of the request, including its hostname, without the query arguments.
func (req *Request) Canonical() string {
	qm := strings.Index(req.URL, "?")
	if qm >= 0 {
		return req.URL[:qm]
	}
	return req.URL
}
