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

// Option configures an outgoing request. Pass options to Connector.Request, to Connector.Publish or to the WithOptions
// method of a generated client, which apply them in order.
type Option func(req *Request) error

// Method sets the method of the request, which is POST by default. The method is case-insensitive.
func Method(method string) Option {
	method = strings.ToUpper(method)
	return func(req *Request) error {
		req.Method = method
		return nil
	}
}

/*
URL sets the URL of the request, such as https://orders.example/orders/{id}. The URL must include a hostname. Without a
port, the request goes to port 443, or to port 80 if the URL starts with http://.

A path argument in curly braces, such as {id}, is filled with the value of the query argument of the same name, which
[QueryArg] sets. The argument is then left out of the query. If there is no such query argument, the path argument is
left empty.

URL replaces the URL that an earlier option set, but keeps the query arguments that [QueryArg], [QueryString] and
[Query] added.
*/
func URL(url string) Option {
	return func(req *Request) error {
		u, err := httpx.ParseURL(url)
		if err != nil {
			return errors.Trace(err)
		}
		if u.RawQuery != "" && req.queryArgs != "" {
			u.RawQuery += "&"
		}
		u.RawQuery += req.queryArgs
		req.URL = utils.UnescapeBraces(u.String())
		return nil
	}
}

/*
RelativeURL changes the URL that an earlier option set by resolving a reference against it, such as "?page=2" or
"../other", as a browser resolves a link. The reference may change the path, query and fragment, but one that names a
scheme, host or port is an error. An empty reference leaves the URL as it is.

The query of the URL is replaced with that of the reference, unless the reference is empty or only a fragment. This
drops the arguments that earlier options added to the query, including those meant to fill path arguments, so place
[QueryArg] after RelativeURL.
*/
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
Confine refuses the request unless it goes to the endpoint at the route on the host, with the endpoint's method. The
request must keep the endpoint's host and port, and a path that the route matches once its path arguments are filled. A
route on port 0 admits any port but 127 and 666, and the method ANY or an empty method admits any method. The host must
be a hostname alone, without a port, user, path, query or fragment.

Confine checks the request as the options before it left it, so it must follow every option that sets the method or the
URL. It is meant for the generated clients, which add it to each of their requests, after the options that you give to
WithOptions. An option that points a generated client at another endpoint is therefore an error.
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
		portOK := port == endpointPort || (endpointPort == "0" && utils.IsOrdinaryPort(port))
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
endpoint is given by its method and its URL, as the MethodURL of its definition returns them:

	pub.GrantURL("GET https://orders.example/orders/{id}", "ANY https://*:0/{path...}")

The scheme may be left out. The method ANY admits any method, the host * any host, and port 0 any port but 127 and 666.
A path argument such as {id}, or a segment that is *, admits any segment, and a greedy one such as {path...} at its end
one or more. If the URL of the request addresses one instance or locality of a microservice, only the hostname of the
microservice is compared. For the address of a WebSocket client, that is the hostname of the HTTP ingress. Without any
endpoints, GrantURL refuses every request.

If the code does not show the URL of the request, cmd/gencreds derives the NATS permissions of the microservice from the
endpoints declared here. The options of a request may include more than one grant, and the request must then match each
of them. A grant may come before or after the options that set the method and the URL.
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

/*
Grant declares the endpoints that the request may go to, by their definitions, and refuses the request unless it goes to
one of them:

	pub.Grant(ordersapi.Load, ordersapi.Store)

If the code does not show the URL of the request, cmd/gencreds derives the NATS permissions of the microservice from the
endpoints declared here. The options of a request may include more than one grant, and the request must then match each
of them. A grant may come before or after the options that set the method and the URL. Without any endpoints, Grant
refuses every request.
*/
func Grant(endpoints ...interface{ MethodURL() string }) Option {
	methodURLs := make([]string, len(endpoints))
	for i, endpoint := range endpoints {
		methodURLs[i] = endpoint.MethodURL()
	}
	return GrantURL(methodURLs...)
}

// GET sets the method of the request to GET, and sets its URL, which must include a hostname. A path argument in the
// URL, such as {id}, is filled with the value of the query argument of the same name.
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

// DELETE sets the method of the request to DELETE, and sets its URL, which must include a hostname. A path argument in
// the URL, such as {id}, is filled with the value of the query argument of the same name.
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

// HEAD sets the method of the request to HEAD, and sets its URL, which must include a hostname. A path argument in the
// URL, such as {id}, is filled with the value of the query argument of the same name.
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

// POST sets the method of the request to POST, and sets its URL, which must include a hostname. A path argument in the
// URL, such as {id}, is filled with the value of the query argument of the same name.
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

// PUT sets the method of the request to PUT, and sets its URL, which must include a hostname. A path argument in the
// URL, such as {id}, is filled with the value of the query argument of the same name.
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

// PATCH sets the method of the request to PATCH, and sets its URL, which must include a hostname. A path argument in
// the URL, such as {id}, is filled with the value of the query argument of the same name.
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

// Header sets a header of the request. It replaces any previously set values, including those that the request takes
// from its context, such as Accept-Language. An empty value removes the header. The framework ignores a Host header,
// since the host is that of the URL, and replaces the control headers that identify the request and its sender, such as
// Microbus-From-Host.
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

// AddHeader adds a value to a header of the request, after any values that the header already has. An empty value adds
// nothing.
func AddHeader(name string, value string) Option {
	return func(req *Request) error {
		if value != "" {
			req.Header.Add(name, value)
		}
		return nil
	}
}

/*
CopyHeaders copies all the given headers to the request, such as those of an incoming request. A header that is copied
replaces the values that the request has for it, and the other headers of the request remain. Names are made canonical,
so that two spellings of one name become one header.

The header values are not copied: the request takes ownership of them, and they must not be modified afterwards, even
after the call returns.
*/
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

// Baggage sets a name=value pair that is passed to the microservice that handles the request, and on to the
// microservices that it calls in turn. The microservices read it with [frame.Frame.Baggage]. The name is
// case-insensitive. Baggage replaces any previously set value of the name, including one that the request takes from
// its context. An empty value removes it.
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

// ContentLength sets the Content-Length header of the request. There is no need for it with [Body]: when the request is
// sent, the header of a request with a body is set to the actual length of the body.
func ContentLength(len int) Option {
	return func(req *Request) error {
		req.Header.Set("Content-Length", strconv.Itoa(len))
		return nil
	}
}

/*
QueryArg adds an argument to the query of the request. The same argument may have multiple values: adding it again adds
a value and keeps the earlier one. An empty string adds nothing.

A value that is not a string is converted with its MarshalText or String method, or else formatted as fmt.Sprint does.
The name and the value are escaped as needed. If the URL has a path argument of the same name, such as {id}, the
argument fills it instead, with the last value if there are several.
*/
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
			req.URL = utils.UnescapeBraces(u.String())
		}
		return nil
	}
}

// QueryString adds query arguments that are already encoded, such as "a=1&b=2", without a leading question mark, to
// those that the request has. The same argument may have multiple values. An empty string adds nothing. Whitespace that
// is not escaped is an error.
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
			req.URL = utils.UnescapeBraces(u.String())
		}
		return nil
	}
}

// Query adds arguments to those that the query of the request has. The same argument may have multiple values. The
// names and values are escaped as needed.
func Query(args url.Values) Option {
	if len(args) == 0 {
		return Noop()
	}
	return QueryString(args.Encode())
}

/*
Body sets the body of the request, in place of any earlier one, by its type:
  - A nil body, including a nil pointer, map or slice, sends no body.
  - An io.Reader, []byte or string is sent as is. A reader is read to its end, and closed if it is an io.Closer.
  - [url.Values] and [httpx.QArgs] are serialized as form data.
  - All other types are serialized as JSON.

The Content-Type header is set to match the body unless the request already has one. That of an io.Reader, []byte or
string is detected from its content. The Content-Length header is set to the length of the body, or removed if the body
is empty.

A []byte or an [httpx.BodyReader] is not copied: the request takes ownership of its bytes, and they must not be modified
or reused afterwards, even after the call returns. Pass a clone to keep using the original.
*/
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

// ContentType sets the Content-Type header of the request, in place of the type that [Body] determines. An empty value
// removes the header.
func ContentType(contentType string) Option {
	return Header("Content-Type", contentType)
}

// Languages sets the Accept-Language header of the request to the languages, in order of preference, such as "fr-CA",
// "en". It replaces the languages that the request takes from its context. Without any languages, it removes the
// header.
func Languages(language ...string) Option {
	return Header("Accept-Language", strings.Join(language, ", "))
}

// Unicast makes Connector.Publish expect a single response to the request, and wait for it before it returns. If
// several arrive, Publish yields the first. Connector.Request always makes a unicast.
func Unicast() Option {
	return func(req *Request) error {
		req.Multicast = false
		return nil
	}
}

// Multicast lets any number of microservices respond to the request, or none. This is the default of Connector.Publish.
// The option has no effect on Connector.Request, which always makes a unicast.
func Multicast() Option {
	return func(req *Request) error {
		req.Multicast = true
		return nil
	}
}

// Noop returns an option that does nothing.
func Noop() Option {
	return func(_ *Request) error {
		return nil
	}
}

/*
Actor sets the actor of the request as an unsigned JWT with the given claims, in place of the actor that the request
takes from its context. The claims are marshaled to JSON and used as the JWT payload. Passing nil clears the actor, but a
nil map or pointer sets an actor without claims.

Unsigned tokens are for tests: they are only accepted in the TESTING deployment, and the request fails with a 401 error
in any other. Use [Token] with a signed JWT from the access token service in production code.

Claims that do not marshal to a JSON object are an error, and so is a claim that holds a number of magnitude 2^53 or
more, which the access token service refuses too. Write such a number as a string.
*/
func Actor(claims any) Option {
	return func(req *Request) error {
		if claims == nil {
			req.Header.Del(frame.HeaderActor)
			return nil
		}
		normalized, err := utils.NormalizeClaims(claims)
		if err != nil {
			return errors.Trace(err)
		}
		var buf bytes.Buffer
		err = httpx.MarshalPayload(&buf, normalized)
		if err != nil {
			return errors.Trace(err)
		}
		b := buf.Bytes()
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
		payload := base64.RawURLEncoding.EncodeToString(b)
		req.Header.Set(frame.HeaderActor, header+"."+payload+".")
		return nil
	}
}

/*
Token sets the actor of the request to that of a signed JWT that the access token service minted. It replaces any
previously set actor, including the one that the request takes from its context. An empty string clears the actor.

A string that does not have the form of a JWT is an error. The token is verified by the microservice that receives the
request, which refuses one that is not valid with a 401 error. That includes the JWT of another issuer, such as an
external identity provider.
*/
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

// Options combines a list of options into one, which applies them in order and stops at the first one that is in error.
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

/*
Timeout sets the time budget of the request, which is the most time that sending it and waiting for its responses may
take. The time budget starts once the options are applied, so the time that [Body] takes to read a reader does not
count. If the deadline of the context comes sooner, it applies instead, and the time budget is never longer than 15
minutes. Without a timeout, the time budget is the time left until the deadline of the context, or 15 minutes if it has
none.

If the time budget runs out, the request fails with a 504 error, though the handler may still complete the work. A
multicast still yields the responses that arrived in time. A timeout that leaves too little time for a network round
trip and the reply fails the request with a 504 error without sending it. The framework estimates that time at about 320
milliseconds on a NATS cluster, and from the measured latency on a single NATS server.

Timeout replaces the timeout that an earlier option set. A zero timeout stands for none, and a negative one is ignored.
*/
func Timeout(timeout time.Duration) Option {
	return func(req *Request) error {
		if timeout >= 0 {
			req.Timeout = timeout
		}
		return nil
	}
}
