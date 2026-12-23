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

package httpegressapi

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
)

// checkHost returns an error for a request without a URL, or whose Host is not that of its URL.
func checkHost(req *http.Request) (err error) {
	if req.URL == nil {
		return errors.New("request has no URL", http.StatusBadRequest)
	}
	// WriteProxy would send the request to its Host rather than to the host of its URL
	if req.Host != "" {
		host := &url.URL{
			Scheme: req.URL.Scheme,
			Host:   req.Host,
		}
		if !strings.EqualFold(host.Hostname(), req.URL.Hostname()) ||
			httpx.EffectivePort(host) != httpx.EffectivePort(req.URL) {
			return errors.New("host '%s' of request differs from host '%s' of its URL", req.Host, req.URL.Host,
				http.StatusBadRequest,
			)
		}
	}
	return nil
}

// send has the egress make the request. It closes the body of the request, also when it does not send it.
func (c Client) send(ctx context.Context, req *http.Request) (resp *http.Response, err error) {
	err = checkHost(req)
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, errors.Trace(err)
	}
	// WriteProxy leaves out the user and password of the URL
	if user := req.URL.User; user != nil && req.Header.Get("Authorization") == "" {
		req = req.WithContext(req.Context()) // Leave the caller's request as it is
		req.Header = req.Header.Clone()
		if req.Header == nil {
			req.Header = http.Header{}
		}
		password, _ := user.Password()
		req.SetBasicAuth(user.Username(), password)
	}
	var buf bytes.Buffer
	err = req.WriteProxy(&buf)
	if err != nil {
		return nil, errors.Trace(err)
	}
	resp, err = c.MakeRequest(ctx, "", &buf)
	return resp, errors.Trace(err)
}

// Get makes a GET request to a URL, respecting the timeout set in the context.
// A larger response than the egress relays by default needs the option described in [Client.Do].
func (c Client) Get(ctx context.Context, url string) (resp *http.Response, err error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.Trace(err, http.StatusBadRequest)
	}
	resp, err = c.send(ctx, req)
	return resp, errors.Trace(err)
}

// Post makes a POST request to a URL, respecting the timeout set in the context.
// A larger response than the egress relays by default needs the option described in [Client.Do].
func (c Client) Post(ctx context.Context, url string, contentType string, body any) (resp *http.Response, err error) {
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return nil, errors.Trace(err, http.StatusBadRequest)
	}
	err = httpx.SetRequestBody(req, body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err = c.send(ctx, req)
	return resp, errors.Trace(err)
}

/*
Do makes a request to a URL, respecting the timeout set in the context.

A response whose body is larger than the MaxResponseSize config of the egress, 4MB by default, is refused with a 502. To
get a larger one, or to refuse a smaller one, set the header Max-Response-Size of the request to the limit, in bytes. It is
not sent to the destination:

	req.Header.Set("Max-Response-Size", strconv.Itoa(500<<20)) // 500MB

[Client.Get] and [Client.Post] take it as an option of the client:

	client := httpegressapi.NewClient(svc).WithOptions(pub.Header("Max-Response-Size", strconv.Itoa(500<<20)))

The response is held in memory whole, and refused with a 502 also when it does not fit the memory that the egress has for
all responses. Fetch a very large file in parts, with the Range header, if the destination supports it.

As with [http.Client], the ContentLength of the response to a HEAD request is the length that its Content-Length
header declares, that of the representation the server selected, compressed if its Content-Encoding says so, or -1
when it declares none.
Unlike with [http.Client], the Host of the request must be empty or that of its URL, and the response has neither its
Request nor its Trailer set.
*/
func (c Client) Do(ctx context.Context, req *http.Request) (resp *http.Response, err error) {
	resp, err = c.send(ctx, req)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if req.Method == http.MethodHead {
		resp.ContentLength = -1
		declared, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
		if err == nil && declared >= 0 {
			resp.ContentLength = declared
		}
	}
	return resp, nil
}
