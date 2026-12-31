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
	"regexp"
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
)

// hostOfURL matches a URL up to its path or query, if it starts with a well-formed hostname and an optional port.
var hostOfURL = regexp.MustCompile(`(?i)^https?://([a-z0-9-]+(?:\.[a-z0-9-]+)*)(?::[0-9]+)?(?:[/?#]|$)`)

// invalidURL returns the error of a URL that does not parse. It tells no more of the URL than its hostname, since the rest
// can hold a secret, and leaves out the hostname too if it may be part of a user and password.
func invalidURL(url string) error {
	match := hostOfURL.FindStringSubmatch(url)
	if match == nil || strings.Contains(url, "@") || strings.Contains(url, "%40") {
		return errors.New("invalid URL", http.StatusBadRequest)
	}
	return errors.New("invalid URL of host '%s'", match[1], http.StatusBadRequest)
}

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

/*
Get makes a GET request to a URL outside the application and returns the response, whatever its status. The deadline of
ctx bounds the request. The errors are those that [Client.Do] describes.

A response whose body is larger than the MaxResponseSize config of the egress, 4MB by default, is refused with a 502 error.
To set another limit, in bytes, give the client the header Max-Response-Size as an option:

	client := httpegressapi.NewClient(svc).WithOptions(pub.Header("Max-Response-Size", strconv.Itoa(500<<20))) // 500MB
*/
func (c Client) Get(ctx context.Context, url string) (resp *http.Response, err error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.Trace(invalidURL(url))
	}
	resp, err = c.Do(ctx, req)
	return resp, errors.Trace(err)
}

/*
Post makes a POST request to a URL outside the application and returns the response, whatever its status. The deadline of
ctx bounds the request. The errors are those that [Client.Do] describes.

The body can be nil, or an io.Reader, []byte or string, which are sent as they are. [url.Values] are sent as form data,
and any other type as JSON. If contentType is empty, the Content-Type header is set to match the body.

A response whose body is larger than the MaxResponseSize config of the egress, 4MB by default, is refused with a 502 error.
To set another limit, in bytes, give the client the header Max-Response-Size as an option:

	client := httpegressapi.NewClient(svc).WithOptions(pub.Header("Max-Response-Size", strconv.Itoa(500<<20))) // 500MB
*/
func (c Client) Post(ctx context.Context, url string, contentType string, body any) (resp *http.Response, err error) {
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return nil, errors.Trace(invalidURL(url))
	}
	err = httpx.SetRequestBody(req, body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err = c.Do(ctx, req)
	return resp, errors.Trace(err)
}

/*
Do makes a request to a URL outside the application and returns the response, whatever its status. The deadline of ctx
bounds the request. The context of the request itself is ignored.

If there is no response to return, Do returns an error. Its status tells the usual causes apart:
  - 400 if the request is not valid, such as one whose URL is neither http nor https.
  - 403 if the destination is not public, such as a private or loopback address. The LOCAL and TESTING deployments allow
    these destinations.
  - 404 with the fault code undelivered if the egress is not in the application.
  - 502 if the destination cannot be reached, or the egress refuses its response, such as one that is too large.
  - 504 if the time runs out. The destination may have done the work.

A response whose body is larger than the MaxResponseSize config of the egress, 4MB by default, is refused with a 502. To
get a larger one, or to refuse a smaller one, set the header Max-Response-Size of the request to the limit, in bytes. It
is not sent to the destination:

	req.Header.Set("Max-Response-Size", strconv.Itoa(500<<20)) // 500MB

The response is held in memory whole, so you do not have to close its body. It is refused with a 502 also when it does
not fit the memory that the egress has for all responses. Fetch a very large file in parts, with the Range header, if the
destination supports it.

The headers of the bus, such as those that begin with Microbus-, are not sent to the destination. All others are,
including Cookie and Authorization, so remove these if you pass on the headers of an incoming request.

As with [http.Client], redirects are followed, and the ContentLength of the response to a HEAD request is the length that
its Content-Length header declares, or -1 if it declares none. That length is of the compressed body if the response has
a Content-Encoding. Unlike with [http.Client], the Host of the request must be empty or that of its URL, and the
response has neither its Request nor its Trailer set.
*/
func (c Client) Do(ctx context.Context, req *http.Request) (resp *http.Response, err error) {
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
