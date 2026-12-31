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

/*
Package frame reads and writes the control headers that accompany the requests and responses on the bus, such as those
that hold the actor, the baggage and the hostname of the sender.

Obtain the frame of a request, a response or a context with [Of]. In a handler, use it to learn about the request and
its caller:

	caller := frame.Of(ctx).FromHost()

The actor, the baggage, the languages and the client IP address that you set on the frame of a context apply to the
requests that you make on the context from then on.
*/
package frame

import (
	"bytes"
	"context"
	"encoding/base64"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/internal/utils"
)

// Names of the control headers of a message. Prefer the methods of [Frame], such as [Frame.FromHost], to reading or writing
// the headers by name. The OpCode constants are the types of messages that [Frame.OpCode] returns.
const (
	HeaderPrefix        = "Microbus-"
	HeaderBaggagePrefix = HeaderPrefix + "Baggage-"
	HeaderMsgId         = HeaderPrefix + "Msg-Id"
	HeaderFromHost      = HeaderPrefix + "From-Host"
	HeaderFromId        = HeaderPrefix + "From-Id"
	HeaderFromVersion   = HeaderPrefix + "From-Version"
	HeaderTimeBudget    = HeaderPrefix + "Time-Budget"
	HeaderCallDepth     = HeaderPrefix + "Call-Depth"
	HeaderOpCode        = HeaderPrefix + "Op-Code"
	HeaderQueue         = HeaderPrefix + "Queue"
	HeaderFragment      = HeaderPrefix + "Fragment"
	HeaderLocality      = HeaderPrefix + "Locality"
	HeaderActor         = HeaderPrefix + "Actor"
	HeaderClientIP      = HeaderPrefix + "Client-Ip"
	HeaderHeartbeat     = HeaderPrefix + "Heartbeat"
	HeaderAnswer        = HeaderPrefix + "Answer"
	HeaderOnBehalfOf    = HeaderPrefix + "On-Behalf-Of"

	OpCodeError    = "Err"
	OpCodeAck      = "Ack"
	OpCodeRequest  = "Req"
	OpCodeResponse = "Res"

	// OpCodeNop marks the reply of a handler that has no answer to the request and did nothing with it, so its caller may
	// send the request again.
	OpCodeNop = "Nop"
)

type contextKeyType struct{}

// contextKey is used to store the request headers in a context.
var contextKey = contextKeyType{}

/*
Frame gives access to the control headers of a request, a response or a context. Obtain one with [Of].

A frame has no state of its own: it reads and writes the headers that it was obtained from. As with any map, do not
modify a frame while other goroutines use the same headers. Give a goroutine that modifies the frame of its context a
context of its own with [CloneContext].
*/
type Frame struct {
	h http.Header
}

/*
Of returns the frame of x, which can be an [http.Request], [http.Response], [http.ResponseWriter], [http.Header],
[context.Context] or [Frame]. Pass a request or a response as a pointer. In a handler, the request and its context have
the same frame.

The frame shares the headers of x, so setting a value on the frame changes x. If x is nil, has nil headers or is of any
other type, or if it is a context without a frame, the frame is nil: its methods return the values of a header that is
not set, such as an empty string, and it ignores the values that are set on it. [Frame.IsNil] tells such a frame apart.
*/
func Of(x any) Frame {
	var h http.Header
	switch v := x.(type) {
	case Frame:
		h = v.h
	case *http.Request:
		if v != nil {
			h = v.Header
		}
	case *http.Response:
		if v != nil {
			h = v.Header
		}
	case http.ResponseWriter:
		if v != nil {
			h = v.Header()
		}
	case http.Header:
		if v != nil {
			h = v
		}
	case map[string][]string:
		if v != nil {
			h = v
		}
	case context.Context:
		if v != nil {
			h, _ = v.Value(contextKey).(http.Header)
		}
	}
	// If h==nil, frame will be read-only, returning empty values
	return Frame{h}
}

// IsNil reports whether the frame has no headers to read or write, because it was obtained from a nil value, from a
// request or response whose headers are nil, from a context without a frame, or from an unsupported type. The methods
// of a nil frame return the values of a header that is not set, such as an empty string, and it ignores the values that
// are set on it.
func (f Frame) IsNil() bool {
	return f.h == nil
}

// CloneContext returns a new context with a copy of the frame of the parent context, or a new frame if it does not have one.
// In either case, the returned context is guaranteed to have a frame.
// Manipulating the frame of the cloned context does not impact the parent's.
func CloneContext(parent context.Context) (cloned context.Context) {
	return ContextWithClonedFrameOf(parent, ContextWithFrame(parent))
}

// ContextWithClonedFrameOf returns a copy of the parent context, setting on it a clone of the frame obtained from x in
// place of the frame of the parent. Manipulating the frame of the returned context does not impact x or the parent. If
// the frame of x is nil, so is that of the returned context, which ignores the values that are set on it.
func ContextWithClonedFrameOf(parent context.Context, x any) (ctx context.Context) {
	return context.WithValue(parent, contextKey, Of(x).h.Clone())
}

// ContextWithFrameOf returns a copy of the parent context, setting on it the frame obtained from x in place of the
// frame of the parent. Use with caution: the frame is shared, so manipulating the frame of the returned context also
// changes x. If the frame of x is nil, so is that of the returned context, which ignores the values that are set on it.
func ContextWithFrameOf(parent context.Context, x any) (ctx context.Context) {
	return context.WithValue(parent, contextKey, Of(x).h)
}

// ContextWithFrame returns the parent if it has a frame, or else a copy of the parent with a new, empty frame. In
// either case, the returned context is guaranteed to have a frame. If the parent has one, the frame is the parent's
// own, and manipulating it impacts the parent.
func ContextWithFrame(parent context.Context) (ctx context.Context) {
	f := Of(parent)
	if f.h == nil {
		return ContextWithClonedFrameOf(parent, make(http.Header))
	}
	return parent
}

// Get returns the first value of an arbitrary header, or an empty string if the header is not set. The name is
// case-insensitive.
func (f Frame) Get(name string) string {
	return f.h.Get(name)
}

// Set sets the value of an arbitrary header. An empty value deletes it. A nil frame ignores the write.
func (f Frame) Set(name string, value string) {
	if f.h == nil {
		return
	}
	if value == "" {
		f.h.Del(name)
	} else {
		f.h.Set(name, value)
	}
}

// Header returns the headers that the frame reads and writes, and not a copy of them. It returns nil if the frame is
// nil.
func (f Frame) Header() http.Header {
	return f.h
}

// ClientIP is the IP address of the client of the request that the HTTP ingress proxy received, without a port.
// It is empty when the request did not come through the ingress, or when the ingress could not verify the client
// behind its trusted proxies. Any microservice in the call chain can set it on the calls it makes, so it suits
// attribution, not authentication.
func (f Frame) ClientIP() string {
	return f.h.Get(HeaderClientIP)
}

// SetClientIP sets the IP address of the client, without a port. An empty value clears it.
func (f Frame) SetClientIP(ip string) {
	f.Set(HeaderClientIP, ip)
}

// OpCode is the type of the message, such as [OpCodeRequest], [OpCodeResponse] or [OpCodeError].
func (f Frame) OpCode() string {
	return f.h.Get(HeaderOpCode)
}

// SetOpCode sets the type of the message. It is meant for the framework. A handler that has no answer calls the
// AnswerNothing method of httpx.Answerer instead.
func (f Frame) SetOpCode(op string) {
	f.Set(HeaderOpCode, op)
}

// FromHost is the hostname of the microservice that made the request or response. The connector sets it to the sender
// of the message, so a handler can rely on it to identify its caller wherever the NATS server enforces the permissions
// of each microservice.
func (f Frame) FromHost() string {
	return f.h.Get(HeaderFromHost)
}

// SetFromHost sets the hostname of the microservice that is making the request or response. It is meant for the
// framework, which replaces any other value when it sends the message.
func (f Frame) SetFromHost(host string) {
	f.Set(HeaderFromHost, host)
}

// FromID is the unique ID of the instance of the microservice that made the request or response.
func (f Frame) FromID() string {
	return f.h.Get(HeaderFromId)
}

// SetFromID sets the unique ID of the instance of the microservice that is making the request or response. It is meant
// for the framework, which replaces any other value when it sends the message.
func (f Frame) SetFromID(id string) {
	f.Set(HeaderFromId, id)
}

// FromVersion is the version number of the microservice that made the request or response, or 0 if it is not known.
func (f Frame) FromVersion() int {
	v := f.h.Get(HeaderFromVersion)
	if v == "" {
		return 0
	}
	ver, err := strconv.Atoi(v)
	if err != nil {
		return 0
	}
	return ver
}

// SetFromVersion sets the version number of the microservice that is making the request or response. A version of 0
// removes it. It is meant for the framework, which replaces any other value when it sends the message.
func (f Frame) SetFromVersion(version int) {
	if version == 0 {
		f.h.Del(HeaderFromVersion)
	} else {
		f.Set(HeaderFromVersion, strconv.Itoa(version))
	}
}

// MessageID is the ID of a request, which each response to it carries too. It tells apart the requests that a
// microservice is waiting on, but is not guaranteed to be unique across microservices or over time.
func (f Frame) MessageID() string {
	return f.h.Get(HeaderMsgId)
}

// SetMessageID sets the ID that matches a response to its request. It is meant for the framework, which replaces any
// other value when it sends the message.
func (f Frame) SetMessageID(id string) {
	f.Set(HeaderMsgId, id)
}

// CallDepth is the depth of the call stack beginning at the original request, whose depth is 1. It is 0 if the frame is
// not that of a request. A request made on a context whose depth is 64 fails with a 508 error, which stops
// microservices that call each other without end.
func (f Frame) CallDepth() int {
	v := f.h.Get(HeaderCallDepth)
	if v == "" {
		return 0
	}
	depth, err := strconv.Atoi(v)
	if err != nil || depth < 0 {
		return 0
	}
	return depth
}

// SetCallDepth sets the depth of the call stack beginning at the original request. A depth of 0 removes it. It is meant
// for the framework, which sets the depth of a request to one more than that of the context it is made on.
func (f Frame) SetCallDepth(depth int) {
	if depth == 0 {
		f.h.Del(HeaderCallDepth)
	} else {
		f.Set(HeaderCallDepth, strconv.Itoa(depth))
	}
}

// TimeBudget is the duration budgeted for the request to complete, or 0 if there is no time budget. In a handler, it is
// the shorter of the caller's budget and that of the endpoint, as of when the request arrived. It does not count down:
// use the deadline of the context to tell how much time is left.
func (f Frame) TimeBudget() time.Duration {
	v := f.h.Get(HeaderTimeBudget)
	if v == "" {
		return 0
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err == nil {
		if ms <= 0 {
			return 0
		}
		if ms > math.MaxInt64/int64(time.Millisecond) {
			return time.Duration(math.MaxInt64)
		}
		return time.Duration(ms) * time.Millisecond
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0
	}
	return d
}

// SetTimeBudget budgets a duration for the request to complete, in whole milliseconds, rounded down but to no less than
// 1. A budget of zero or less removes it. It is meant for the framework, and has no effect on the requests that you
// make: limit their time with the pub.Timeout option, or with the deadline of their context.
func (f Frame) SetTimeBudget(budget time.Duration) {
	if budget <= 0 {
		f.h.Del(HeaderTimeBudget)
		return
	}
	ms := max(budget.Milliseconds(), 1) // Rounded down to 0, a budget would read as none
	f.Set(HeaderTimeBudget, strconv.FormatInt(ms, 10))
}

// Heartbeat is the interval of the signals by which a responder tells the caller that it is still working on the
// request. On a request, it is the interval that the caller asks for, and on the first acknowledgement, the one that
// the responder will use. A value of 0 indicates no heartbeats. It is meant for the framework, which sends and awaits
// the heartbeats.
func (f Frame) Heartbeat() time.Duration {
	ms, err := strconv.ParseInt(f.h.Get(HeaderHeartbeat), 10, 64)
	if err != nil || ms <= 0 || ms > math.MaxInt64/int64(time.Millisecond) {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

// SetHeartbeat sets the interval of the heartbeats of a request. An interval of 0 or less removes it. It is meant for
// the framework.
func (f Frame) SetHeartbeat(interval time.Duration) {
	if interval <= 0 {
		f.h.Del(HeaderHeartbeat)
		return
	}
	f.Set(HeaderHeartbeat, strconv.FormatInt(max(interval.Milliseconds(), 1), 10))
}

// Queue is the queue of the subscription that handled the request. It is set on responses, and is empty if the
// subscription has no queue.
func (f Frame) Queue() string {
	return f.h.Get(HeaderQueue)
}

// SetQueue sets the queue of the subscription that handled the request. It is meant for the framework, which replaces
// any other value when it sends the response.
func (f Frame) SetQueue(queue string) {
	f.Set(HeaderQueue, queue)
}

// Fragment returns the index of a fragment of a large message out of the total number of fragments. Fragments are
// indexed starting at 1. A message that is not in fragments, or whose header is malformed, is 1 out of 1, and so is
// every request that a handler gets, since the framework puts the fragments together first.
func (f Frame) Fragment() (index int, max int) {
	v := f.h.Get(HeaderFragment)
	if v == "" {
		return 1, 1
	}
	parts := strings.Split(v, "/")
	if len(parts) != 2 {
		return 1, 1
	}
	index, err := strconv.Atoi(parts[0])
	if err != nil {
		return 1, 1
	}
	max, err = strconv.Atoi(parts[1])
	if err != nil {
		return 1, 1
	}
	return index, max
}

// SetFragment sets the index of a fragment of a large message out of the total number of fragments. Fragments are
// indexed starting at 1. It is meant for the framework, which splits large messages into fragments.
func (f Frame) SetFragment(index int, max int) {
	if index < 1 || max < 1 || (index == 1 && max == 1) {
		f.h.Del(HeaderFragment)
	} else {
		f.Set(HeaderFragment, strconv.Itoa(index)+"/"+strconv.Itoa(max))
	}
}

// Answer returns the index of a reply out of the total number of replies that its responder sends to the request, or a
// total of -1 if the responder does not know it yet. Replies are indexed starting at 1. The one whose index is the
// total ends the replies of the responder. If the header is not set or is malformed, the reply is 1 out of 1.
func (f Frame) Answer() (index int, max int) {
	before, after, ok := strings.Cut(f.h.Get(HeaderAnswer), "/")
	if !ok {
		return 1, 1
	}
	index, err := strconv.Atoi(before)
	if err != nil || index < 1 {
		return 1, 1
	}
	if after == "?" {
		return index, -1
	}
	max, err = strconv.Atoi(after)
	if err != nil || max < index {
		return 1, 1
	}
	return index, max
}

// SetAnswer sets the index of a reply out of the total number of replies that its responder sends to the request. The
// total is negative if the responder does not know it yet. Replies are indexed starting at 1. It is meant for the
// framework, which replaces any other value when it sends the reply.
func (f Frame) SetAnswer(index int, max int) {
	if index < 1 || max == 0 || (index == 1 && max == 1) {
		f.h.Del(HeaderAnswer)
	} else if max < 0 {
		f.Set(HeaderAnswer, strconv.Itoa(index)+"/?")
	} else {
		f.Set(HeaderAnswer, strconv.Itoa(index)+"/"+strconv.Itoa(max))
	}
}

// OnBehalfOf is the host of the remote client that a reply is from, if a proxy replied for it, such as the HTTP ingress for
// a WebSocket client. It is empty if the microservice that the reply came from replied for itself.
func (f Frame) OnBehalfOf() string {
	return f.h.Get(HeaderOnBehalfOf)
}

// SetOnBehalfOf sets the host of the remote client that a proxy replies for. The proxy sets it on the frame of its
// [http.ResponseWriter]. An empty host removes it. An error that the handler returns does not carry the host: to reply with
// an error, send it with the AnswerError method of httpx.Answerer.
func (f Frame) SetOnBehalfOf(host string) {
	if host == "" {
		f.h.Del(HeaderOnBehalfOf)
	} else {
		f.Set(HeaderOnBehalfOf, host)
	}
}

// Baggage returns the value of an arbitrary name=value pair that is passed through to downstream microservices, or an
// empty string if it is not set. The name is case-insensitive.
func (f Frame) Baggage(name string) (value string) {
	return f.h.Get(HeaderBaggagePrefix + name)
}

// SetBaggage sets an arbitrary name=value pair that is passed through to downstream microservices. Set it on the frame
// of a context to pass it with the requests that you make on the context from then on. The name is case-insensitive. An
// empty value removes the pair.
func (f Frame) SetBaggage(name string, value string) {
	f.Set(HeaderBaggagePrefix+name, value)
}

// Languages parses the Accept-Language header and returns the listed languages in descending order of their q value,
// which is 1 for a language without one. Languages of the same q value keep the order of the header. A language whose q
// value is 0 is included too, though it is one that the client does not accept. A language that is listed more than
// once is returned as many times, ordered by its last q value.
func (f Frame) Languages() []string {
	qOrder := map[string]float64{}
	var result []string

	// da, en-gb;q=0.8, en;q=0.7
	full := f.h.Get("Accept-Language")
	segments := strings.Split(full, ",")
	for s, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		p := strings.Index(seg, ";")
		if p < 0 {
			// da
			result = append(result, seg)
			qOrder[seg] = 1.0 - float64(s)/1e6
		} else {
			// en-gb;q=0.8
			lang := strings.TrimSpace(seg[:p])
			if lang != "" {
				qStr := strings.TrimLeft(seg[p+1:], " q=")
				q, _ := strconv.ParseFloat(qStr, 64)
				result = append(result, lang)
				qOrder[lang] = q - float64(s)/1e6
			}
		}
	}
	if len(result) > 1 {
		sort.Slice(result, func(i, j int) bool {
			return qOrder[result[i]] > qOrder[result[j]]
		})
	}
	return result
}

// SetLanguages sets the Accept-Language header with the list of languages, in order of preference. Without any
// languages, it removes the header. On the frame of a context, it applies to the requests that you make on the context
// from then on.
func (f Frame) SetLanguages(language ...string) {
	if len(language) == 0 {
		f.h.Del("Accept-Language")
	} else {
		f.Set("Accept-Language", strings.Join(language, ", "))
	}
}

// Locality is the geographic locality of the microservice that handled the request. It is set on responses, and is
// empty if the microservice has no locality.
func (f Frame) Locality() string {
	return f.h.Get(HeaderLocality)
}

// SetLocality sets the geographic locality of the microservice that handled the request. It is meant for the framework,
// which replaces any other value when it sends the response.
func (f Frame) SetLocality(locality string) {
	f.Set(HeaderLocality, locality)
}

/*
SetActor sets the actor of the frame as an unsigned JWT with the given claims. The claims are marshaled to JSON and used
as the JWT payload. Passing nil clears the actor, but a nil map sets an actor without claims. Claims that do not marshal
to a JSON object are an error. On the frame of a context, the actor applies to the requests that you make on the context
from then on.

Unsigned tokens are for tests: they are only accepted in the TESTING deployment, and a request that carries one fails
with a 401 error in any other. Use [Frame.SetToken] with a signed JWT from the access token service in production code.
*/
func (f Frame) SetActor(claims any) error {
	if claims == nil {
		f.h.Del(HeaderActor)
		return nil
	}
	b, err := json.Marshal(claims, jsonv1.FormatDurationAsNano(true))
	if err != nil {
		return errors.Trace(err)
	}
	if !bytes.HasPrefix(b, []byte("{")) || !bytes.HasSuffix(b, []byte("}")) {
		return errors.New("claims must marshal to a JSON object")
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString(b)
	f.Set(HeaderActor, header+"."+payload+".")
	return nil
}

/*
SetToken sets the actor of the frame to that of a signed JWT that the access token service minted. An empty string
clears the actor. On the frame of a context, the actor applies to the requests that you make on the context from then
on.

A string that does not have the form of a JWT is an error. The token is verified by the microservice that receives a
request with it, which refuses one that is not valid with a 401 error. That includes the JWT of another issuer, such as
an external identity provider.
*/
func (f Frame) SetToken(token string) error {
	if token == "" {
		f.h.Del(HeaderActor)
		return nil
	}
	if !utils.LooksLikeJWT(token) {
		return errors.New("actor must be a signed JWT")
	}
	f.Set(HeaderActor, token)
	return nil
}

// actorClaims parses the actor header as a JWT and returns the claims.
// A value that is not a JWT is ignored.
func (f Frame) actorClaims() (jwt.MapClaims, error) {
	value := f.h.Get(HeaderActor)
	if value == "" || !utils.LooksLikeJWT(value) {
		return nil, nil
	}
	token, _, err := jwt.NewParser().ParseUnverified(value, jwt.MapClaims{})
	if err != nil {
		return nil, errors.Trace(err)
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, nil
	}
	return claims, nil
}

/*
ParseActor decodes the claims of the actor associated with the frame into obj, which is a pointer to a value that the
claims can be unmarshaled into from JSON, such as a struct or a map. It reports whether there is an actor. If there is
none, obj is left as it is and the error is nil. Claims that do not fit obj are an error, and ok is then false although
there is an actor.

ParseActor does not verify the token of the actor. A handler can trust the claims of its request nevertheless, since the
connector verifies the token before it calls the handler, even if the endpoint requires no claims.
*/
func (f Frame) ParseActor(obj any) (ok bool, err error) {
	claims, err := f.actorClaims()
	if err != nil {
		return false, errors.Trace(err)
	}
	if claims == nil {
		return false, nil
	}
	b, err := json.Marshal(claims, jsonv1.FormatDurationAsNano(true))
	if err != nil {
		return false, errors.Trace(err)
	}
	err = json.Unmarshal(b, obj, jsonv1.FormatDurationAsNano(true))
	if err != nil {
		return false, errors.Trace(err)
	}
	return true, nil
}
