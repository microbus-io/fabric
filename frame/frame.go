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
	"github.com/microbus-io/boolexp"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/internal/utils"
)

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

// Frame is a utility class that helps with manipulating the control headers.
type Frame struct {
	h http.Header
}

// Of creates a new frame wrapping the headers of the HTTP request, response, response writer, header, or context.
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

// IsNil indicates if the frame's internal header representation is nil.
func (f Frame) IsNil() bool {
	return f.h == nil
}

// CloneContext returns a new context with a copy of the frame of the parent context, or a new frame if it does not have one.
// In either case, the returned context is guaranteed to have a frame.
// Manipulating the frame of the cloned context does not impact the parent's.
func CloneContext(parent context.Context) (cloned context.Context) {
	return ContextWithClonedFrameOf(parent, ContextWithFrame(parent))
}

// ContextWithClonedFrameOf returns a copy of the parent context, setting on it a clone of the frame obtained from x.
// Manipulating the frame of the returned context does not impact the parent's.
func ContextWithClonedFrameOf(parent context.Context, x any) (ctx context.Context) {
	return context.WithValue(parent, contextKey, Of(x).h.Clone())
}

// ContextWithFrameOf returns a copy of the parent context, setting on it the frame obtained from x.
// Use with caution. Manipulating the frame of the returned context also impacts the parent's.
func ContextWithFrameOf(parent context.Context, x any) (ctx context.Context) {
	return context.WithValue(parent, contextKey, Of(x).h)
}

// ContextWithFrame returns either the parent, or a copy of the parent with a new frame.
// In either case, the returned context is guaranteed to have a frame.
func ContextWithFrame(parent context.Context) (ctx context.Context) {
	f := Of(parent)
	if f.h == nil {
		return ContextWithClonedFrameOf(parent, make(http.Header))
	}
	return parent
}

// Get returns an arbitrary header.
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

// Header returns the underlying HTTP header backing the frame.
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

// OpCode indicates the type of the control message.
func (f Frame) OpCode() string {
	return f.h.Get(HeaderOpCode)
}

// SetOpCode sets the type of the control message.
func (f Frame) SetOpCode(op string) {
	f.Set(HeaderOpCode, op)
}

// FromHost is the hostname of the microservice that made the request or response.
func (f Frame) FromHost() string {
	return f.h.Get(HeaderFromHost)
}

// SetFromHost sets the hostname of the microservice that is making the request or response.
func (f Frame) SetFromHost(host string) {
	f.Set(HeaderFromHost, host)
}

// FromID is the unique ID of the instance of the microservice that made the request or response.
func (f Frame) FromID() string {
	return f.h.Get(HeaderFromId)
}

// SetFromID sets the unique ID of the instance of the microservice that is making the request or response.
func (f Frame) SetFromID(id string) {
	f.Set(HeaderFromId, id)
}

// FromVersion is the version number of the microservice that made the request or response.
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

// SetFromVersion sets the version number of the microservice that is making the request or response.
func (f Frame) SetFromVersion(version int) {
	if version == 0 {
		f.h.Del(HeaderFromVersion)
	} else {
		f.Set(HeaderFromVersion, strconv.Itoa(version))
	}
}

// MessageID is the unique ID given to each HTTP message and its response.
func (f Frame) MessageID() string {
	return f.h.Get(HeaderMsgId)
}

// SetMessageID sets the unique ID given to each HTTP message or response.
func (f Frame) SetMessageID(id string) {
	f.Set(HeaderMsgId, id)
}

// CallDepth is the depth of the call stack beginning at the original request.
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

// SetCallDepth sets the depth of the call stack beginning at the original request.
func (f Frame) SetCallDepth(depth int) {
	if depth == 0 {
		f.h.Del(HeaderCallDepth)
	} else {
		f.Set(HeaderCallDepth, strconv.Itoa(depth))
	}
}

// TimeBudget is the duration budgeted for the request to complete.
// A value of 0 indicates no time budget.
//
// The wire format is a whole number of milliseconds. A Go duration string (e.g. "5ms", "1h30m") is accepted too, as
// frames serialized by earlier versions of the framework carry one.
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

// SetTimeBudget budgets a duration for the request to complete.
// A value of 0 indicates no time budget.
//
// The duration is serialized as a whole number of milliseconds, rounded down, and a budget under a millisecond as 1. A
// budget of zero or negative removes the header.
func (f Frame) SetTimeBudget(budget time.Duration) {
	if budget <= 0 {
		f.h.Del(HeaderTimeBudget)
		return
	}
	ms := max(budget.Milliseconds(), 1) // Rounded down to 0, a budget would read as none
	f.Set(HeaderTimeBudget, strconv.FormatInt(ms, 10))
}

// Heartbeat is the interval at which the caller of a request asks its responder to ack it again while it works on it,
// or, on the first ack, the interval at which the responder will. A value of 0 indicates no heartbeats.
// The wire format is a whole number of milliseconds.
func (f Frame) Heartbeat() time.Duration {
	ms, err := strconv.ParseInt(f.h.Get(HeaderHeartbeat), 10, 64)
	if err != nil || ms <= 0 || ms > math.MaxInt64/int64(time.Millisecond) {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

// SetHeartbeat sets the interval of the heartbeats of a request. An interval of 0 or less removes it.
func (f Frame) SetHeartbeat(interval time.Duration) {
	if interval <= 0 {
		f.h.Del(HeaderHeartbeat)
		return
	}
	f.Set(HeaderHeartbeat, strconv.FormatInt(max(interval.Milliseconds(), 1), 10))
}

// Queue indicates the queue of the subscription that handled the request.
// It is used by the client to optimize multicast requests.
func (f Frame) Queue() string {
	return f.h.Get(HeaderQueue)
}

// SetQueue sets the queue of the subscription that handled the request.
// It is used by the client to optimize multicast requests.
func (f Frame) SetQueue(queue string) {
	f.Set(HeaderQueue, queue)
}

// Fragment returns the index of the fragment of large messages out of the total number of fragments.
// Fragments are indexed starting at 1.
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

// Fragment sets the index of the fragment of large messages out of the total number of fragments.
// Fragments are indexed starting at 1.
func (f Frame) SetFragment(index int, max int) {
	if index < 1 || max < 1 || (index == 1 && max == 1) {
		f.h.Del(HeaderFragment)
	} else {
		f.Set(HeaderFragment, strconv.Itoa(index)+"/"+strconv.Itoa(max))
	}
}

// Answer returns the index of a reply out of the total number of replies that its responder sends to the request, or a
// total of -1 if the responder does not know it yet.
// Replies are indexed starting at 1. The one whose index is the total ends the replies of the responder.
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
// total is negative if the responder does not know it yet.
// Replies are indexed starting at 1.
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

// SetOnBehalfOf sets the host of the remote client that a proxy replies for. An empty host removes the header.
func (f Frame) SetOnBehalfOf(host string) {
	if host == "" {
		f.h.Del(HeaderOnBehalfOf)
	} else {
		f.Set(HeaderOnBehalfOf, host)
	}
}

// Baggage is an arbitrary name=value pair that is passed through to downstream microservices.
func (f Frame) Baggage(name string) (value string) {
	return f.h.Get(HeaderBaggagePrefix + name)
}

// SetBaggage sets an arbitrary name=value pair that is passed through to downstream microservices.
func (f Frame) SetBaggage(name string, value string) {
	f.Set(HeaderBaggagePrefix+name, value)
}

// Languages parses the Accept-Language header and returns the listed languages in order of their q value.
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

// SetLanguages sets the Accept-Language header with the list of languages.
func (f Frame) SetLanguages(language ...string) {
	if len(language) == 0 {
		f.h.Del("Accept-Language")
	} else {
		f.Set("Accept-Language", strings.Join(language, ", "))
	}
}

// Locality indicates the geographic locality of the microservice that handled the request.
// It is used by the client to optimize routing of unicast requests.
func (f Frame) Locality() string {
	return f.h.Get(HeaderLocality)
}

// SetLocality sets the geographic locality of the microservice that handled the request.
// It is used by the client to optimize routing of unicast requests.
func (f Frame) SetLocality(locality string) {
	f.Set(HeaderLocality, locality)
}

// SetActor sets the actor of the frame as an unsigned JWT with the given claims.
// The claims object is marshaled to JSON and used as the JWT payload.
// A nil claims object clears the actor.
// Unsigned tokens are only accepted in the TESTING deployment.
// Use [Frame.SetToken] with a signed JWT from the access token service in production code.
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

// SetToken sets the actor JWT associated with the frame.
// The token must be a signed JWT. An empty string clears the actor.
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
// The header must contain a signed JWT; non-JWT values are ignored.
func (f Frame) actorClaims() (jwt.MapClaims, error) {
	value := f.h.Get(HeaderActor)
	if value == "" || !utils.LooksLikeJWT(value) {
		return nil, nil
	}
	token, _, err := jwt.NewParser(jwt.WithJSONNumber()).ParseUnverified(value, jwt.MapClaims{})
	if err != nil {
		return nil, errors.Trace(err)
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, nil
	}
	utils.ResolveClaimNumbers(claims)
	return claims, nil
}

// ParseActor parses the actor associated with the frame into the provided object.
// The OK flag indicates whether or not an actor is associated with the frame.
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

// IfActor evaluates the boolean expression against the claims of the actor associated with the frame.
// The =~ and !~ operators evaluate the left operand against a regexp.
// String constants, including regexp patterns, must be quoted using single quotes, double quotes or backticks.
//
// For example, "iss=='my_issuer' && (roles->'admin' || roles->'manager') && foo!='baz' && level>=5 && region=~'US'" evaluates to true
// for the actor {"iss":"my_issuer","sub":"harry@hogwarts.edu","roles":["admin"],"foo":"bar","level":5,"region":"AMER US"}.
func (f Frame) IfActor(boolExp string) (ok bool, err error) {
	claims, err := f.actorClaims()
	if err != nil {
		return false, errors.Trace(err)
	}
	satisfy, err := boolexp.Eval(boolExp, map[string]any(claims))
	if err != nil {
		return false, errors.Trace(err)
	}
	return satisfy, nil
}
