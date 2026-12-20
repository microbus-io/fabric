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
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/grant"
	"github.com/microbus-io/fabric/internal/utils"
)

// Option is used to construct a request in Connector.Publish.
type Option func(req *Request) error

// Method sets the method of the request.
func Method(method string) Option {
	method = strings.ToUpper(method)
	return func(req *Request) error {
		req.Method = method
		return nil
	}
}

// URL sets the URL of the request.
func URL(url string) Option {
	return func(req *Request) error {
		u, err := httpx.ParseURL(url)
		if err != nil {
			return errors.Trace(err)
		}
		u.RawQuery += req.queryArgs
		req.URL = u.String()
		req.URL = strings.ReplaceAll(req.URL, "%7B", "{")
		req.URL = strings.ReplaceAll(req.URL, "%7D", "}")
		return nil
	}
}

// RelativeURL sets the URL of the request in relation to one already set earlier.
// It may change the path, query and fragment, but not the scheme, host or port.
func RelativeURL(relative string) Option {
	return func(req *Request) error {
		ref, err := url.Parse(relative)
		if err != nil {
			return errors.Trace(err)
		}
		if ref.Scheme != "" || ref.Host != "" || ref.User != nil {
			return errors.New("relative URL '%s' may not name a scheme or host", relative)
		}
		resolved, err := httpx.ResolveURL(req.URL, relative)
		if err != nil {
			return errors.Trace(err)
		}
		req.URL = resolved
		return nil
	}
}

/*
Confine refuses the request unless it goes to the endpoint at the route on the host, with the endpoint's method.
The request must keep the endpoint's host and port, and a path that the route matches once its path arguments are
filled. A route on port 0 admits any port but 666, and the method ANY or an empty method admits any method. The host
must be a hostname alone, without a port, user, path, query or fragment.

Confine checks the request as the options before it left it, so it must follow every option that sets the method or
the URL.
*/
func Confine(method string, host string, route string) Option {
	return func(req *Request) error {
		if strings.Contains(host, ":") {
			return errors.New("host '%s' may not name a port", host)
		}
		hostURL, err := url.Parse("https://" + host)
		if err != nil || hostURL.Host != host {
			return errors.New("invalid host '%s'", host)
		}
		endpoint, err := httpx.ParseURL(httpx.JoinHostAndPath(host, route))
		if err != nil {
			return errors.Trace(err)
		}
		endpointURL := func() string {
			return strings.NewReplacer("%7B", "{", "%7D", "}").Replace(endpoint.String())
		}
		// Check the path as it is sent, after Apply fills its arguments
		filled, err := httpx.FillPathArguments(req.URL)
		if err != nil {
			return errors.Trace(err)
		}
		u, err := httpx.ParseURL(filled)
		if err != nil {
			return errors.Trace(err)
		}
		port := httpx.EffectivePort(u)
		endpointPort := httpx.EffectivePort(endpoint)
		portOK := port == endpointPort || (endpointPort == "0" && port != "666")
		// Compare the host and the method as the connector writes them, since strings.EqualFold equates more
		sentHost, endpointHost := strings.ToLower(u.Hostname()), strings.ToLower(endpoint.Hostname())
		if sentHost != endpointHost || !portOK || !grant.MatchPath(endpoint.Path, u.Path) {
			sent, _, _ := strings.Cut(filled, "?")
			return errors.New("URL '%s' is outside endpoint '%s'", sent, endpointURL())
		}
		sentMethod, endpointMethod := strings.ToUpper(req.Method), strings.ToUpper(method)
		if endpointMethod != "" && endpointMethod != "ANY" && sentMethod != endpointMethod {
			return errors.New("method '%s' is not the method '%s' of endpoint '%s'",
				req.Method, method, endpointURL())
		}
		return nil
	}
}

/*
GrantURL declares the endpoints that the request may go to, and refuses the request unless it goes to one of them. Each
is given by its method and its URL, as the MethodURL of an endpoint gives them:

	pub.GrantURL("GET https://orders.example/orders/{id}", "ANY https://*:0/{path...}")

The scheme may be left out. The method ANY admits any method, the host * any host, and port 0 any port but 666. A path
argument such as {id} admits any segment, and a greedy one such as {path...} at its end one or more. The host of the
request is compared as the connector routes it, without the segments of an instance ID or a locality in front.

NATS credentials that cmd/gencreds derives from the code grant the request the endpoints that it declares, where the
code does not show the URL. The options of a request may grant more than once, and the request must then match each.
The order of the options does not matter.
*/
func GrantURL(methodURLs ...string) Option {
	return func(req *Request) error {
		grants := make([]grant.Endpoint, 0, len(methodURLs))
		for _, methodURL := range methodURLs {
			g, err := grant.Parse(methodURL)
			if err != nil {
				return errors.Trace(err)
			}
			grants = append(grants, g)
		}
		req.grants = append(req.grants, grants)
		return nil
	}
}

// Grant declares the endpoints that the request may go to, as [GrantURL] does, by their definitions, such as
// pub.Grant(ordersapi.Load, ordersapi.Store).
func Grant(endpoints ...interface{ MethodURL() string }) Option {
	methodURLs := make([]string, len(endpoints))
	for i, endpoint := range endpoints {
		methodURLs[i] = endpoint.MethodURL()
	}
	return GrantURL(methodURLs...)
}

// GET sets the method and URL of the request.
func GET(url string) Option {
	return func(req *Request) error {
		err := URL(url)(req)
		if err != nil {
			return errors.Trace(err)
		}
		req.Method = "GET"
		return nil
	}
}

// DELETE sets the method and URL of the request.
func DELETE(url string) Option {
	return func(req *Request) error {
		err := URL(url)(req)
		if err != nil {
			return errors.Trace(err)
		}
		req.Method = "DELETE"
		return nil
	}
}

// HEAD sets the method and URL of the request.
func HEAD(url string) Option {
	return func(req *Request) error {
		err := URL(url)(req)
		if err != nil {
			return errors.Trace(err)
		}
		req.Method = "HEAD"
		return nil
	}
}

// POST sets the method and URL of the request.
func POST(url string) Option {
	return func(req *Request) error {
		err := URL(url)(req)
		if err != nil {
			return errors.Trace(err)
		}
		req.Method = "POST"
		return nil
	}
}

// PUT sets the method and URL of the request.
func PUT(url string) Option {
	return func(req *Request) error {
		err := URL(url)(req)
		if err != nil {
			return errors.Trace(err)
		}
		req.Method = "PUT"
		return nil
	}
}

// PATCH sets the method and URL of the request.
func PATCH(url string) Option {
	return func(req *Request) error {
		err := URL(url)(req)
		if err != nil {
			return errors.Trace(err)
		}
		req.Method = "PATCH"
		return nil
	}
}

// Header sets the header of the request. It overwrites any previously set values.
func Header(name string, value string) Option {
	return func(req *Request) error {
		if value != "" {
			req.Header.Set(name, value)
		} else {
			req.Header.Del(name)
		}
		return nil
	}
}

// AddHeader adds a value to the header of the request. It is appended to any previously added values.
func AddHeader(name string, value string) Option {
	return func(req *Request) error {
		if value != "" {
			req.Header.Add(name, value)
		}
		return nil
	}
}

// CopyHeaders copies all headers from an upstream request, under their canonical names, so that two spellings of one
// name become one header.
// The header values are not copied: the request takes ownership of them, and they must not be modified afterwards,
// even after the call returns.
func CopyHeaders(headers http.Header) Option {
	return func(req *Request) error {
		copied := make(http.Header, len(headers))
		for h, vv := range headers {
			name := http.CanonicalHeaderKey(h)
			if copied[name] == nil {
				copied[name] = vv
			} else {
				copied[name] = append(slices.Clip(copied[name]), vv...)
			}
		}
		for h, vv := range copied {
			req.Header[h] = vv
		}
		return nil
	}
}

// Baggage sets a baggage header of the request. It overwrites any previously set value.
func Baggage(name string, value string) Option {
	return func(req *Request) error {
		if value != "" {
			req.Header.Set(frame.HeaderBaggagePrefix+name, value)
		} else {
			req.Header.Del(frame.HeaderBaggagePrefix + name)
		}
		return nil
	}
}

// ContentLength sets the Content-Length header of the request.
func ContentLength(len int) Option {
	return func(req *Request) error {
		req.Header.Set("Content-Length", strconv.Itoa(len))
		return nil
	}
}

// QueryArg adds the query argument to the request.
// The same argument may have multiple values.
func QueryArg(name string, value any) Option {
	if value == "" {
		return Noop()
	}
	return func(req *Request) error {
		if len(req.queryArgs) > 0 {
			req.queryArgs += "&"
		}
		v := utils.AnyToString(value)
		req.queryArgs += url.QueryEscape(name) + "=" + url.QueryEscape(v)
		if req.URL != "" {
			u, err := httpx.ParseURL(req.URL)
			if err != nil {
				return errors.Trace(err)
			}
			if len(u.RawQuery) > 0 {
				u.RawQuery += "&"
			}
			u.RawQuery += url.QueryEscape(name) + "=" + url.QueryEscape(v)
			req.URL = u.String()
			req.URL = strings.ReplaceAll(req.URL, "%7B", "{")
			req.URL = strings.ReplaceAll(req.URL, "%7D", "}")
		}
		return nil
	}
}

// Query adds the encoded query arguments to the request.
// The same argument may have multiple values.
func QueryString(encodedQueryArgs string) Option {
	if encodedQueryArgs == "" {
		return Noop()
	}
	return func(req *Request) error {
		if len(req.queryArgs) > 0 {
			req.queryArgs += "&"
		}
		req.queryArgs += encodedQueryArgs
		if req.URL != "" {
			u, err := httpx.ParseURL(req.URL)
			if err != nil {
				return errors.Trace(err)
			}
			if len(u.RawQuery) > 0 {
				u.RawQuery += "&"
			}
			u.RawQuery += encodedQueryArgs
			req.URL = u.String()
			req.URL = strings.ReplaceAll(req.URL, "%7B", "{")
			req.URL = strings.ReplaceAll(req.URL, "%7D", "}")
		}
		return nil
	}
}

// Query adds arguments to the request.
func Query(args url.Values) Option {
	if len(args) == 0 {
		return Noop()
	}
	return QueryString(args.Encode())
}

// Body sets the body of the request. A nil body sets none.
// Arguments of type io.Reader, io.ReadCloser, []byte and string are serialized in binary form.
// url.Values is serialized as form data.
// All other types are serialized as JSON.
// The Content-Type Content-Length headers will be set to match the body if they can be determined and unless already set.
// A []byte or an [httpx.BodyReader] is not copied: the request takes ownership of its bytes, and they must not be
// modified or reused afterwards, even after the call returns. Pass a clone to keep using the original.
func Body(body any) Option {
	return func(req *Request) error {
		r, _ := http.NewRequest("POST", "", nil)
		err := httpx.SetRequestBody(r, body)
		if err != nil {
			return errors.Trace(err)
		}
		req.Body = r.Body
		if contentType := r.Header.Get("Content-Type"); contentType != "" && req.Header.Get("Content-Type") == "" {
			req.Header.Set("Content-Type", contentType)
		}
		if contentLength := r.Header.Get("Content-Length"); contentLength != "" {
			req.Header.Set("Content-Length", contentLength)
		} else {
			req.Header.Del("Content-Length")
		}
		req.ContentLength = int(r.ContentLength)
		return nil
	}
}

// ContentType sets the Content-Type header.
func ContentType(contentType string) Option {
	return Header("Content-Type", contentType)
}

// Languages sets the Accept-Language header.
func Languages(language ...string) Option {
	return Header("Accept-Language", strings.Join(language, ", "))
}

// Unicast indicates that a single response is expected from this request.
func Unicast() Option {
	return func(req *Request) error {
		req.Multicast = false
		return nil
	}
}

// Multicast indicates that a multiple responses are expected from this request.
func Multicast() Option {
	return func(req *Request) error {
		req.Multicast = true
		return nil
	}
}

// Noop does nothing.
func Noop() Option {
	return func(_ *Request) error {
		return nil
	}
}

// Actor sets the actor of the request as an unsigned JWT with the given claims.
// The claims object is marshaled to JSON and used as the JWT payload.
// A nil claims object clears the actor.
// Unsigned tokens are only accepted in the TESTING deployment.
// Use [Token] with a signed JWT from the access token service in production code.
func Actor(claims any) Option {
	return func(req *Request) error {
		if claims == nil {
			req.Header.Del(frame.HeaderActor)
			return nil
		}
		b, err := json.Marshal(claims)
		if err != nil {
			return errors.Trace(err)
		}
		if !bytes.HasPrefix(b, []byte("{")) || !bytes.HasSuffix(b, []byte("}")) {
			return errors.New("claims must marshal to a JSON object")
		}
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
		payload := base64.RawURLEncoding.EncodeToString(b)
		req.Header.Set(frame.HeaderActor, header+"."+payload+".")
		return nil
	}
}

// Token sets the JWT associated with the actor of the request. It overwrites any previously set value.
// The token must be a signed JWT. An empty string clears the token.
func Token(actorJWT string) Option {
	return func(req *Request) error {
		if actorJWT == "" {
			req.Header.Del(frame.HeaderActor)
			return nil
		}
		if !utils.LooksLikeJWT(actorJWT) {
			return errors.New("actor must be a signed JWT")
		}
		req.Header.Set(frame.HeaderActor, actorJWT)
		return nil
	}
}

// Options is a meta-option that applies a list of options in order.
func Options(opts ...Option) Option {
	return func(req *Request) error {
		for _, opt := range opts {
			err := opt(req)
			if err != nil {
				return errors.Trace(err)
			}
		}
		return nil
	}
}

// Timeout sets a timeout for the request.
func Timeout(timeout time.Duration) Option {
	return func(req *Request) error {
		if timeout >= 0 {
			req.Timeout = timeout
		}
		return nil
	}
}
