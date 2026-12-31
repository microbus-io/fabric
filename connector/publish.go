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

package connector

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/transport"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/lru"
	"github.com/microbus-io/fabric/pub"
	"go.opentelemetry.io/otel/propagation"
)

// GET makes a GET request to the URL, then waits for a single response and returns it. If the endpoint returns an
// error, so does GET. If no microservice takes the request, GET returns a 404 error with the fault code undelivered. If
// the response does not arrive by the deadline of ctx, or within 15 minutes, GET returns a 504 error. If the
// microservice that takes the request shuts down or goes away, GET can return a 503 error sooner.
func (c *Connector) GET(ctx context.Context, url string) (*http.Response, error) {
	return c.Request(ctx, []pub.Option{
		pub.GET(url),
	}...)
}

/*
POST makes a POST request to the URL, then waits for a single response and returns it. If the endpoint returns an error,
so does POST. If no microservice takes the request, POST returns a 404 error with the fault code undelivered. If the
response does not arrive by the deadline of ctx, or within 15 minutes, POST returns a 504 error. If the microservice
that takes the request shuts down or goes away, POST can return a 503 error sooner.

A body of type io.Reader, []byte or string is sent as is. [url.Values] and httpx.QArgs are serialized as form data. All
other types are serialized as JSON. A nil body sends no body.
*/
func (c *Connector) POST(ctx context.Context, url string, body any) (*http.Response, error) {
	return c.Request(ctx, []pub.Option{
		pub.POST(url),
		pub.Body(body),
	}...)
}

/*
Request makes an HTTP request, then waits for a single response and returns it. If the endpoint returns an error, so
does Request.

The time budget of the request is the shorter of its [pub.Timeout] and the time left until the deadline of ctx. It is 15
minutes if there is neither, and never longer than that.

Request also returns an error, whose fault code you can read with [errors.FaultCode], in these cases:
  - No microservice acknowledges the request, or none of those that do has an answer to it: a 404 with the fault code
    undelivered.
  - The microservice that takes the request is shutting down, or the body of the request stops arriving before it is
    complete: a 503 with the fault code undelivered. The handler did not run.
  - The request is rejected because the microservice is reconnecting to NATS: a 503 with the fault code undelivered.
    The request is not sent, also not later.
  - The time budget runs out, also while the body of the request or the response is still arriving: a 504.
  - The work is cut off, because the responder shuts down or goes silent, or because its response stops arriving before
    it is complete: a 503 with the fault code severed. The work may have been done. A silent responder is detected after
    about 20 seconds, but not in the LOCAL deployment, nor if the time budget is 20 seconds or less.
  - The ctx is cancelled: an error that wraps [context.Canceled].

If ctx is cancelled before the call, Request sends nothing and returns at once. If it is cancelled later, Request
returns once a responder acknowledged the request, or with the 404 error if none did, or if all those that did replied
that they have no answer. The responder is not told of a cancellation or a timeout, and may still complete the request.

An error that concerns a particular responder comes with an http.Response whose frame identifies the responder. This
includes the 404 of a request that was acknowledged but had no answer. Otherwise, the http.Response of an error is nil. A
request that is not valid, such as one whose headers are too large, returns an error without being sent.
*/
func (c *Connector) Request(ctx context.Context, options ...pub.Option) (*http.Response, error) {
	options = append(options, pub.Unicast())
	for qi := range c.Publish(ctx, options...) {
		return qi.Get() // No trace
	}
	return nil, errors.New("no response")
}

/*
Publish makes an HTTP request and returns an iterator over its responses. By default, it performs a multicast, to which
there may be multiple responses, or none at all. It returns once the request is sent, and the responses are awaited as
they are iterated. A responder can send several answers, each of which is yielded as it arrives, and is awaited until
its last one.

With [pub.Unicast], Publish performs a unicast instead. It blocks until the single response arrives, also if the
response is not iterated. If no microservice takes the request, the iteration yields a 404 error with the fault code
undelivered.

The request is bound to ctx. The context of a handler ends when the handler returns, so a request that must outlive it,
such as an event that is fired and forgotten, is made in a goroutine launched with [Connector.Go]. The time budget of
the request is the shorter of its [pub.Timeout] and the time left until the deadline of ctx. It is 15 minutes if there
is neither, and never longer than that.

Errors are yielded by the iteration too. If ctx is cancelled before the call, nothing is sent, and the iteration yields
one error that wraps [context.Canceled]. If the request times out, or ctx is cancelled after it is sent, the iteration
ends with an error for each responder that acknowledged the request and did not complete its response yet. The error of a
timeout is a 504, and that of a cancellation wraps [context.Canceled]. A request that times out before it is known who
took it also yields a 504 that is not of any responder. The responders are not told, and may still complete the request.

A responder that fails does not end the iteration: it yields an error, and the others are still awaited. A responder that
is shutting down when it takes the request, or to which the body of the request stops arriving, yields a 503 error with
the fault code undelivered, and its handler did not run. A responder whose work is cut off by its shutdown, whose response
stops arriving, or that goes silent, yields a 503 error with the fault code severed, and the work may have been done.
Silence is detected after about 20 seconds, but not in the LOCAL deployment, nor if the time budget is 20 seconds or
less.

If the request is rejected because the microservice is reconnecting to NATS, it is not sent, also not later, and the
iteration yields a 503 error with the fault code undelivered.

A responder that sends several answers can yield some of them and then fail, time out or be cancelled. The iteration then
yields an error for each of its answers that is missing, or a single one if their number is not known.

An error that concerns a particular responder comes with an http.Response whose frame identifies the responder.
*/
func (c *Connector) Publish(ctx context.Context, options ...pub.Option) iter.Seq[*pub.Response] {
	// A request on a context that is already cancelled is not sent, and its body is not read
	if ctx.Err() == context.Canceled {
		err := errors.New(
			"cancelled",
			context.Canceled,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	// Check if there's enough time budget before reading the body
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= c.timeBudgetMargin() {
		err := errors.New(
			"timeout",
			http.StatusGatewayTimeout,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}

	// Limit number of hops
	inboundFrame := frame.Of(ctx)
	depth := inboundFrame.CallDepth()
	if depth >= c.maxCallDepth {
		err := errors.New(
			"call depth overflow",
			http.StatusLoopDetected,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}

	// Build the request
	req, err := pub.NewRequest()
	if err != nil {
		err = errors.Trace(err, c.Span(ctx).TraceID())
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	outboundFrame := frame.Of(req.Header)

	// Copy baggage, the actor, the client IP, and the Accept-Language header
	for k, vv := range inboundFrame.Header() {
		if strings.HasPrefix(k, frame.HeaderBaggagePrefix) ||
			k == "Accept-Language" ||
			k == frame.HeaderActor ||
			k == frame.HeaderClientIP {
			for _, v := range vv {
				outboundFrame.Header().Add(k, v)
			}
		}
	}

	// Options can override anything above
	err = req.Apply(options...)
	if err != nil {
		err = errors.Trace(err, c.Span(ctx).TraceID())
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}

	// Set depth
	outboundFrame.SetCallDepth(depth + 1)

	// Set return address
	outboundFrame.SetFromHost(c.hostname)
	outboundFrame.SetFromID(c.id)
	outboundFrame.SetFromVersion(c.version)
	outboundFrame.SetOpCode(frame.OpCodeRequest)

	// OpenTelemetry: pass the span in headers
	carrier := make(propagation.HeaderCarrier)
	propagation.TraceContext{}.Inject(ctx, carrier)
	for k, v := range carrier {
		outboundFrame.Set(k, v[0])
	}

	// Locality-aware routing, unless the request is already pinned to an instance or a locality
	optimizeLocality := !req.Multicast && c.locality != ""
	origURL := req.URL
	if optimizeLocality {
		_, slot := routingHost(urlHostname(origURL))
		optimizeLocality = slot == ""
	}
	localityCacheKey := ""
	lastKnownLocality := ""
	if optimizeLocality {
		localityCacheKey, _, _ = strings.Cut(origURL, "?")
		lastKnownLocality, _ = c.localResponder.Load(localityCacheKey, lru.Bump(true))
		if lastKnownLocality != "" {
			// Adjust the hostname to include the best known locality,
			// e.g. example.com -> loc-us-west.example.com
			before, after, _ := strings.Cut(origURL, "://")
			req.URL = before + "://" + escapeLocality(lastKnownLocality) + "." + after
		}
	}

	// makeRequest releases the body once sent, so hold on to it when a retry may need it again
	var retryBody io.Reader
	if optimizeLocality && lastKnownLocality != "" {
		retryBody = req.Body
	}

	// Make the request
	requestDeadline := time.Now().Add(c.requestTimeBudget(ctx, req))
	queue := c.makeRequest(ctx, req)

	// Locality-aware routing
	if optimizeLocality {
		firstResponse := func(q iter.Seq[*pub.Response]) (rr *pub.Response) {
			q(func(r *pub.Response) bool {
				rr = r
				return false
			})
			return rr
		}
		res, err := firstResponse(queue).Get()
		if lastKnownLocality != "" && errors.FaultCode(err) == "undelivered" && frame.Of(res).OpCode() != frame.OpCodeNop {
			// No responder at the localized URL so retry at the original URL. One that sent a nop did respond
			c.localResponder.Delete(localityCacheKey)
			lastKnownLocality = ""
			req.URL = origURL
			req.Body = retryBody
			ctx, cancel := context.WithDeadline(ctx, requestDeadline) // The first attempt spent part of the time budget
			defer cancel()
			queue = c.makeRequest(ctx, req)
			res, _ = firstResponse(queue).Get()
		}
		responseLocality := frame.Of(res).Locality()
		if len(responseLocality) > len(lastKnownLocality) {
			longestCommonPrefix := ""
			parts := strings.Split(responseLocality, "-")
			for i := 1; i <= len(parts); i++ {
				l := strings.Join(parts[:i], "-")
				if c.locality == l || strings.HasPrefix(c.locality, l+"-") {
					longestCommonPrefix = l
				} else {
					break
				}
			}
			if len(longestCommonPrefix) > len(lastKnownLocality) {
				c.localResponder.Store(localityCacheKey, longestCommonPrefix)
			}
		}
	}

	// Return the iterator
	return queue
}

// requestTimeBudget returns the time that a request may take: its timeout or what remains of the context's deadline,
// whichever is shorter, or the default if it has neither, up to the maximum.
func (c *Connector) requestTimeBudget(ctx context.Context, req *pub.Request) time.Duration {
	budget := req.Timeout
	deadline, ok := ctx.Deadline()
	if ok {
		remaining := time.Until(deadline)
		if budget <= 0 || remaining < budget {
			budget = remaining
		}
	} else if budget <= 0 {
		budget = c.defaultTimeBudget
	}
	return min(budget, c.maxTimeBudget)
}

// makeRequest makes an HTTP request over NATS, then awaits and pushes the responses to the output channel.
func (c *Connector) makeRequest(ctx context.Context, req *pub.Request) iter.Seq[*pub.Response] {
	// Prepare the HTTP request (first fragment only)
	body := req.Body
	if br, ok := body.(*httpx.BodyReader); ok {
		// Each attempt reads the body through its own cursor
		body = httpx.NewBodyReader(br.Bytes())
	}
	httpReq, err := http.NewRequest(req.Method, req.URL, body)
	if err != nil {
		err = errors.Trace(err, c.Span(ctx).TraceID())
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	port := httpx.EffectivePort(httpReq.URL)
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber > 65535 {
		err = errors.New(
			"port '%s' is out of range", port,
			http.StatusBadRequest,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	if req.Body == nil {
		req.Body = http.NoBody
	}
	for name, value := range req.Header {
		// Canonical names, so that a name spelled two ways is not written twice, as two Host lines would be
		canonical := http.CanonicalHeaderKey(name)
		if canonical == "Host" {
			// The host comes from the URL, as HTTP writes it, whatever the transport
			continue
		}
		if httpReq.Header[canonical] == nil {
			httpReq.Header[canonical] = value
		} else {
			httpReq.Header[canonical] = append(slices.Clip(httpReq.Header[canonical]), value...)
		}
	}
	httpReq.ContentLength = int64(req.ContentLength)
	// Stop the http package from setting Go-http-client/1.1 as the user-agent
	if len(httpReq.Header.Values("User-Agent")) == 0 {
		httpReq.Header.Set("User-Agent", "")
	}
	timeout := c.requestTimeBudget(ctx, req)
	timeoutAt := time.Now().Add(timeout) // The time that the sending takes counts against the budget too
	// Ask for heartbeats when their silence would tell before the time budget ends
	var heartbeat time.Duration
	if c.deployment != LOCAL && timeout > heartbeatSilence*c.heartbeat {
		heartbeat = c.heartbeat
		frame.Of(httpReq).SetHeartbeat(heartbeat)
	}

	size := len(httpReq.Method) + len(req.URL) + len(httpReq.Host) + headerSize(httpReq.Header)
	if size > maxHeaderSize {
		err = errors.New(
			"request headers too large at %d bytes", size,
			http.StatusRequestHeaderFieldsTooLarge,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}

	// Fragment large requests
	fragger, err := httpx.NewFragRequest(httpReq, c.maxFragmentSize)
	if err != nil {
		err = errors.Trace(err, c.Span(ctx).TraceID())
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	httpReq, err = fragger.Fragment(1)
	if err != nil {
		err = errors.Trace(err, c.Span(ctx).TraceID())
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}

	// Create an inbox to await on
	box := newInbox()
	msgID := ""
	for {
		msgID = utils.RandomIdentifier(8)           // 2.8e+14
		_, exists := c.reqs.LoadOrStore(msgID, box) // Avoid hash clash because it has severe repercussions
		if !exists {
			break
		}
	}
	// Must release the inbox after all responses are accounted for
	releaseInbox := func() {
		c.reqs.Delete(msgID)
		for _, response := range box.Close() {
			c.handleLateResponse(msgID, response)
		}
	}
	c.seams.Checkpoint(ctx, checkpointReqRegistered)

	// Send the message
	host := httpReq.URL.Hostname()
	host, idOrLocality := routingHost(host)
	if host == "*" {
		releaseInbox()
		err := errors.New(
			"host '*' stands for every host, which only a subscription may name",
			http.StatusBadRequest,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	subject := SubjectOfRequest(c.plane, port, c.hostname, host, idOrLocality, httpReq.Method, httpReq.URL.Path)
	if len(subject) > maxSubjectLength {
		releaseInbox()
		err := errors.New(
			"subject too long at %d bytes", len(subject),
			http.StatusRequestURITooLong,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}

	frame.Of(httpReq).SetMessageID(msgID)

	if c.logDebug { // Its arguments allocate
		c.LogDebug(ctx, "Request",
			"msg", msgID,
			"url", req.Canonical(),
			"method", req.Method,
		)
	}

	var respondersHostKey string
	var respondersGen knownRespondersGen
	cacheResponders := false
	if req.Multicast {
		respondersHostKey = knownRespondersHostKey(host)
		respondersGen = c.knownRespondersGeneration(respondersHostKey)
		cacheResponders = c.isPhase(startedUp)
	}
	enumResponders := func(responders map[string]bool) string {
		var b strings.Builder
		for k := range responders {
			if b.Len() != 0 {
				b.WriteString(", ")
			}
			b.WriteString(k)
		}
		return b.String()
	}
	var expectedResponders map[string]bool
	if req.Multicast && cacheResponders {
		// Known responders optimization
		expectedResponders, _ = c.knownResponders.Load(subject, lru.Bump(true))
		if len(expectedResponders) > 0 {
			if c.logDebug {
				c.LogDebug(ctx, "Expecting responders",
					"msg", msgID,
					"subject", subject,
					"responders", enumResponders(expectedResponders),
				)
			}
			c.cachedMulticasts.Store(msgID, cachedMulticast{subject: subject, hostKey: respondersHostKey})
		}
	}

	// The request is sent only while its caller waits and more than the margin remains of its budget, which may have run
	// out while the request was prepared, or before a locality retry. The first fragment carries what remains of it
	if ctx.Err() == context.Canceled {
		releaseInbox()
		err = errors.New(
			"cancelled: %s", req.Canonical(),
			context.Canceled,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	remaining := time.Until(timeoutAt).Truncate(time.Millisecond) // As the receiver reads it, in whole milliseconds
	if remaining <= c.timeBudgetMargin() {
		releaseInbox()
		err = errors.New(
			"timeout",
			http.StatusGatewayTimeout,
			c.Span(ctx).TraceID(),
		)
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	frame.Of(httpReq).SetTimeBudget(remaining)

	publishTime := time.Now()
	if req.Multicast {
		err = c.transportConn.Publish(subject, httpReq)
	} else {
		err = c.transportConn.Request(subject, httpReq)
	}
	if err != nil {
		releaseInbox()
		err = errors.Trace(err, c.Span(ctx).TraceID())
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, err))
	}
	// Release the sender's hold on the body rather than pin it for the duration of the call.
	// Only this connector's own references are dropped: httpReq is left alone because the
	// short-circuit transport hands it to the receiver by pointer.
	nFrags := fragger.N()
	releaseBody := func() {
		if fragger == nil {
			return
		}
		fragger = nil
		req.Body = http.NoBody
	}
	if nFrags == 1 {
		releaseBody()
	}

	// Wait for the responses in a separate goroutine
	var output *pub.ResponseQueue
	var soloResponse *pub.Response
	if req.Multicast {
		output = pub.NewResponseQueue(len(expectedResponders))
	}
	awaitResponses := func() {
		defer func() {
			c.seams.Checkpoint(ctx, checkpointBeforeRelease)
			releaseInbox()
			if output != nil {
				output.Close()
			}
		}()
		countResponses := 0
		seenIDs := map[string]string{} // FromID -> OpCode
		var firstAcks []firstAck       // The first ack of each responder that acked before it responded
		var seenQueues map[string]bool // Only a multicast learns its responders
		doneWaitingForAcks := false
		ackWindowOpen := true
		ackWindowStart := time.Now()
		var beats map[string]*beating    // Responders that must not go silent, by FromID
		var several map[string]*answered // Responders that send several answers, by FromID
		rearm := false                   // A deadline was added that can come before the timer fires
		// nextDeadline returns the next of the deadlines that are pending: the end of the ack window, of the time budget,
		// and of the silence of each responder that must not go silent
		nextDeadline := func() (deadline time.Time, ok bool) {
			if ackWindowOpen {
				deadline, ok = ackWindowStart.Add(c.ackTimeout), true
			}
			if timeout > 0 && (!ok || timeoutAt.Before(deadline)) {
				deadline, ok = timeoutAt, true
			}
			for fromID, b := range beats {
				if seenIDs[fromID] != frame.OpCodeAck {
					continue
				}
				silence := b.silenceDeadline()
				if !ok || silence.Before(deadline) {
					deadline, ok = silence, true
				}
			}
			return deadline, ok
		}
		first, _ := nextDeadline()
		wake := time.NewTimer(time.Until(first))
		defer wake.Stop()
		var fragmentsSent map[string]bool // Only a request in fragments sends any
		var absent map[string]bool        // Responders whose ack came after the body was released
		var lastNop *http.Response        // The last reply that was a nop
		// endReplied ends a request whose responders all replied
		endReplied := func() {
			if !req.Multicast {
				// A unicast returns with its first answer, so none of the replies was one
				soloResponse = pub.NewErrorResponse(lastNop, errors.New(
					"no answer: %s", req.Canonical(),
					http.StatusNotFound,
					"[undelivered]",
					c.Span(ctx).TraceID(),
				))
				return
			}
			// Known responders optimization
			if c.storeKnownResponders(subject, respondersHostKey, seenQueues, respondersGen, cacheResponders) && c.logDebug {
				c.LogDebug(ctx, "Caching responders",
					"msg", msgID,
					"subject", subject,
					"responders", enumResponders(seenQueues),
				)
			}
		}
		// allReplied tells if every responder that is known to have taken the request sent all its replies
		allReplied := func() bool {
			return countResponses > 0 && countResponses == len(seenIDs)
		}
		// completed tells if the request has all its replies, and ends it, unless a message already delivered is from a
		// responder outside the known responders. It is checked after every message, a heartbeat included, which can be
		// the last in the inbox
		completed := func() bool {
			if !doneWaitingForAcks || !allReplied() || box.Len() != 0 {
				return false
			}
			endReplied()
			return true
		}
		// recordAck records that a responder took the request, before any of its replies is the last
		recordAck := func(fromID string, ack *http.Response) {
			seenIDs[fromID] = frame.OpCodeAck
			firstAcks = append(firstAcks, firstAck{fromID: fromID, ack: ack})
			if !req.Multicast {
				doneWaitingForAcks = true
			}
		}
		// recordAnswer records one of the several answers of a responder, before its consumer gets it, and tells if it is a
		// duplicate and if it completes the answers of the responder
		recordAnswer := func(response *http.Response, fromID string, index int, count int) (duplicate bool, last bool) {
			if several == nil {
				several = map[string]*answered{}
			}
			a := several[fromID]
			if a == nil {
				a = &answered{seen: map[int]bool{}}
				several[fromID] = a
			}
			if a.seen[index] || a.count > 0 && index > a.count {
				return true, false
			}
			a.seen[index] = true
			if count > 0 {
				a.count = count
				// No answer comes after the last reply
				maps.DeleteFunc(a.seen, func(i int, _ bool) bool {
					return i > count
				})
			}
			if len(a.seen) == a.count {
				return false, true
			}
			if seenIDs[fromID] == "" {
				recordAck(fromID, ackOf(response)) // An answer that came before the ack tells as much
			}
			if count > 0 {
				// The last reply came before some of the answers, which are on their way or lost
				i := slices.IndexFunc(firstAcks, func(fa firstAck) bool {
					return fa.fromID == fromID
				})
				if beats == nil {
					beats = map[string]*beating{}
				}
				beats[fromID] = &beating{
					silence: 8 * c.ackTimeout, // As the fragments of a reply are awaited
					ack:     firstAcks[i].ack,
					lost:    "lost answer",
				}
				rearm = true
			}
			if b := beats[fromID]; b != nil {
				b.lastSeen = time.Now()
			}
			return false, false
		}
		handleMessage := func(response *http.Response) (done bool) {
			opCode := frame.Of(response).OpCode()
			fromID := frame.Of(response).FromID()
			// A responder that acks after the body was released never gets the rest of it, so it is presumed absent, and
			// so are its later replies, such as the error of its transfer when it expires
			if absent[fromID] {
				return completed()
			}
			if opCode == frame.OpCodeAck && seenIDs[fromID] != "" {
				// A later ack of a responder that acked already, a heartbeat or the ack of a fragment, says it is still there
				if b := beats[fromID]; b != nil {
					b.lastSeen = time.Now()
				}
				if response.StatusCode == http.StatusProcessing {
					return completed()
				}
			} else if opCode == frame.OpCodeAck && response.StatusCode == http.StatusProcessing {
				// A heartbeat of a responder whose ack was not seen
				return completed()
			}
			if opCode == frame.OpCodeAck && nFrags > 1 && fragger == nil && seenIDs[fromID] == "" {
				if absent == nil {
					absent = map[string]bool{}
				}
				absent[fromID] = true
				c.LogWarn(ctx, "Ack past the ack window, fragments not sent",
					"msg", msgID,
					"fromID", fromID,
					"subject", subject,
				)
				return completed()
			}
			queue := responderQueue(response)
			reply := opCode == frame.OpCodeResponse || opCode == frame.OpCodeError || opCode == frame.OpCodeNop
			// Each reply comes once, but a transfer that expired yields an error for each fragment that arrives after it
			duplicate := seenIDs[fromID] != "" && seenIDs[fromID] != frame.OpCodeAck
			last := true // The responder has no more replies to send
			index, count := frame.Of(response).Answer()
			if reply && !duplicate && count != 1 {
				duplicate, last = recordAnswer(response, fromID, index, count)
			}

			// Known responders optimization
			if req.Multicast {
				if seenQueues == nil {
					seenQueues = map[string]bool{}
				}
				seenQueues[queue] = true
				if !doneWaitingForAcks && len(seenQueues) == len(expectedResponders) {
					match := true
					for k := range seenQueues {
						if !expectedResponders[k] {
							match = false
							break
						}
					}
					if match {
						doneWaitingForAcks = true
					}
				}
			}

			// Ack
			if opCode == frame.OpCodeAck {
				if seenIDs[fromID] == "" {
					_ = c.RecordHistogram(
						ctx,
						"microbus_client_ack_roundtrip_latency_seconds",
						time.Since(publishTime).Seconds(),
						"host", host,
						"port", port,
					)
					recordAck(fromID, response)
				}

				// The ack names the interval of the heartbeats that the responder sends, if any. It can come after the first answer
				interval := frame.Of(response).Heartbeat()
				if heartbeat > 0 && interval > 0 && seenIDs[fromID] == frame.OpCodeAck && beats[fromID] == nil {
					if beats == nil {
						beats = map[string]*beating{}
					}
					beats[fromID] = &beating{
						silence:  heartbeatSilence * interval,
						lastSeen: time.Now(),
						ack:      response,
						lost:     "lost heartbeat",
					}
					rearm = true
				}

				// Send additional fragments (if there are any) to all those who ack'ed
				if nFrags > 1 && !fragmentsSent[fromID] {
					if fragmentsSent == nil {
						fragmentsSent = map[string]bool{}
					}
					fragmentsSent[fromID] = true
					// Snapshot the fragmentor so that releasing it does not pull it from
					// under a send that is already in flight
					frg := fragger
					if ctx.Err() == context.Canceled || timeout > 0 && !time.Now().Before(timeoutAt) {
						// The caller stopped waiting, or is about to, so the responder never gets the whole request
						c.seams.Checkpoint(c.Lifetime(), checkpointFragmentsDone)
					} else {
						// Once begun, the rest is sent whole, whatever becomes of the caller
						go func() {
							defer c.seams.Checkpoint(c.Lifetime(), checkpointFragmentsDone)
							for f := 2; f <= nFrags; f++ {
								fragment, err := frg.Fragment(f)
								if err != nil {
									err = errors.Trace(err)
									c.LogError(ctx, "Sending fragments",
										"error", err,
										"url", req.Canonical(),
										"method", req.Method,
									)
									break
								}

								// Direct addressing - pin subsequent fragments to the exact replica that ack'd the first fragment.
								fragmentHost, _ := routingHost(fragment.URL.Hostname())
								subject := SubjectOfRequest(c.plane, port, c.hostname, fragmentHost, fromID, fragment.Method, fragment.URL.Path)

								frame.Of(fragment).SetMessageID(msgID)
								if req.Multicast {
									err = c.transportConn.Publish(subject, fragment)
								} else {
									err = c.transportConn.Request(subject, fragment)
								}
								if err != nil {
									err = errors.Trace(err)
									c.LogError(ctx, "Sending fragments",
										"error", err,
										"url", req.Canonical(),
										"method", req.Method,
									)
									break
								}
							}
						}()
					}
				}
			}

			// Response
			if opCode == frame.OpCodeResponse && !duplicate {
				soloResponse = pub.NewHTTPResponse(response)
				if output != nil {
					output.Push(soloResponse)
				}
			}

			// Error
			if opCode == frame.OpCodeError && !duplicate {
				err = decodeResponseError(response.Body, req.Canonical(), c.Span(ctx).TraceID())
				soloResponse = pub.NewErrorResponse(response, err)
				if output != nil {
					output.Push(soloResponse)
				}
			}

			// Response, error or nop (i.e. not an ack)
			if reply && !duplicate {
				if !req.Multicast && opCode != frame.OpCodeNop {
					// Return the first result found immediately
					return true
				}
				if opCode == frame.OpCodeNop {
					lastNop = response
				}
				if last {
					seenIDs[fromID] = opCode
					countResponses++
					if !req.Multicast && ackWindowOpen && allReplied() {
						// No one that acked has an answer, but another responder may still ack
						doneWaitingForAcks = false
					}
				}
			}

			return completed()
		}
		// handleDelivered handles the messages that are in the inbox when it is called, but not later arrivals
		handleDelivered := func() (done bool) {
			for n := box.Len(); n > 0; n-- {
				if handleMessage(box.Pop()) {
					return true
				}
			}
			return false
		}
		// failResponder reports an error for each reply that a responder did not send: for each answer that is missing, if
		// the responder told their count, or else for one reply. Each gets an error and a response of its own, which its
		// consumer may change. The response is the ack of the responder.
		failResponder := func(fromID string, ack *http.Response, newErr func() error) {
			a := several[fromID]
			if a == nil || a.count == 0 {
				soloResponse = pub.NewErrorResponse(ack, newErr())
				if output != nil {
					output.Push(soloResponse)
				}
				return
			}
			for index := 1; index < a.count; index++ {
				if a.seen[index] {
					continue
				}
				res := *ack
				res.Header = ack.Header.Clone()
				frame.Of(&res).SetAnswer(index, a.count)
				soloResponse = pub.NewErrorResponse(&res, newErr())
				if output == nil {
					return // A unicast has one result
				}
				output.Push(soloResponse)
			}
		}
		// failOutstanding fails each responder that acked and did not send all its replies, and returns their number
		failOutstanding := func(newErr func() error) (count int) {
			for _, fa := range firstAcks {
				if seenIDs[fa.fromID] != frame.OpCodeAck {
					continue
				}
				count++
				failResponder(fa.fromID, fa.ack, newErr)
				if output == nil {
					break // A unicast has one result
				}
			}
			return count
		}
		// endCancelled ends a request whose caller is cancelled, once it is known who acked
		endCancelled := func() {
			c.LogDebug(ctx, "Request cancelled",
				"msg", msgID,
				"subject", subject,
			)
			if allReplied() {
				endReplied() // A message that followed the last reply kept it from ending the request
				return
			}
			failOutstanding(func() error {
				return errors.New(
					"cancelled: %s", req.Canonical(),
					context.Canceled,
					c.Span(ctx).TraceID(),
				)
			})
			// Every ack is in, so a multicast learns its responders as one that completes does
			if req.Multicast && c.storeKnownResponders(subject, respondersHostKey, seenQueues, respondersGen, cacheResponders) && c.logDebug {
				c.LogDebug(ctx, "Caching responders",
					"msg", msgID,
					"subject", subject,
					"responders", enumResponders(seenQueues),
				)
			}
		}
		// endTimedOut ends a request whose time budget ran out
		endTimedOut := func() {
			if doneWaitingForAcks && allReplied() {
				endReplied() // A message that followed the last reply kept it from ending the request
				return
			}
			c.LogDebug(ctx, "Request timeout",
				"msg", msgID,
				"subject", subject,
			)
			newTimeoutErr := func() error {
				return errors.New(
					"timeout: %s", req.Canonical(),
					http.StatusGatewayTimeout,
					c.Span(ctx).TraceID(),
				)
			}
			failed := failOutstanding(newTimeoutErr)
			if failed == 0 || req.Multicast && !doneWaitingForAcks {
				// There may be responders that did not get to ack
				soloResponse = pub.NewErrorResponse(nil, newTimeoutErr())
				if output != nil {
					output.Push(soloResponse)
				}
			}
			c.postRequestData.Store("timeout:"+msgID, subject)
			_ = c.IncrementCounter(
				ctx,
				"microbus_client_timeout_requests",
				1,
				"code", http.StatusGatewayTimeout,
			)
			// Known responders optimization
			if req.Multicast {
				c.knownResponders.Delete(subject)
				c.LogDebug(ctx, "Clearing responders",
					"msg", msgID,
					"subject", subject,
				)
			}
		}
		// failSilent fails each responder that was silent for too long, before the time budget ran out, and tells if that
		// ends the request
		failSilent := func(now time.Time) (done bool) {
			lost := false
			for fromID, b := range beats {
				silence := b.silenceDeadline()
				if seenIDs[fromID] != frame.OpCodeAck || now.Before(silence) || timeout > 0 && !silence.Before(timeoutAt) {
					continue
				}
				c.LogDebug(ctx, "Responder went silent",
					"msg", msgID,
					"subject", subject,
					"fromID", fromID,
					"cause", b.lost,
				)
				failResponder(fromID, b.ack, func() error {
					return errors.New(
						"%s: %s", b.lost, req.Canonical(),
						http.StatusServiceUnavailable,
						"[severed]",
						c.Span(ctx).TraceID(),
					)
				})
				c.postRequestData.Store("timeout:"+msgID, subject) // A reply that comes after all is logged
				_ = c.IncrementCounter(
					ctx,
					"microbus_client_timeout_requests",
					1,
					"code", http.StatusServiceUnavailable,
				)
				if !req.Multicast {
					return true
				}
				seenIDs[fromID] = lostHeartbeat
				countResponses++
				lost = true
			}
			if !lost {
				return false
			}
			// Known responders optimization: a set that names a responder that went away is not cached
			c.knownResponders.Delete(subject)
			cacheResponders = false
			return completed()
		}
		// closeAckWindow ends the ack window, and tells if that ends the request too
		closeAckWindow := func() (done bool) {
			c.seams.Checkpoint(ctx, checkpointAckTimerFired)
			budgetLeft := timeout <= 0 || time.Now().Before(timeoutAt)
			if c.deployment == LOCAL && time.Since(ackWindowStart) >= c.ackTimeout*8 && budgetLeft {
				// Likely resuming from a breakpoint that prevented the ack from arriving in time.
				// Reopen the ack window to allow the ack to arrive, unless the time budget ran out too.
				ackWindowStart = time.Now()
				c.LogDebug(ctx, "Resetting ack timeout",
					"msg", msgID,
					"subject", subject,
				)
				return false
			}
			ackWindowOpen = false
			doneWaitingForAcks = true
			// No further responder can ack, so fragments 2..N will not be requested again
			releaseBody()
			if len(seenIDs) == 0 {
				if req.Multicast {
					// Known responders optimization
					c.knownResponders.Delete(subject)
					c.LogDebug(ctx, "Clearing responders",
						"msg", msgID,
						"subject", subject,
					)
				} else {
					err := errors.New(
						"ack timeout: %s", req.Canonical(),
						http.StatusNotFound,
						"[undelivered]",
						c.Span(ctx).TraceID(),
					)
					soloResponse = pub.NewErrorResponse(nil, err)
					_ = c.IncrementCounter(
						ctx,
						"microbus_client_timeout_requests",
						1,
						"code", http.StatusNotFound,
					)
				}
				return true
			}
			if allReplied() {
				endReplied()
				return true
			}
			return false
		}

		callerDone := ctx.Done()
		c.seams.Checkpoint(c.Lifetime(), checkpointAwaitingResponses)
		for {
			// A cancellation takes effect once it is known who acked: for a unicast, with the first ack that is not
			// followed by a nop
			if box.Len() == 0 && doneWaitingForAcks && ctx.Err() == context.Canceled {
				endCancelled()
				return
			}

			select {
			case <-box.Ready():
				if handleDelivered() {
					return
				}
				if rearm {
					rearm = false
					next, ok := nextDeadline()
					if ok {
						wake.Reset(time.Until(next))
					}
				}

			// The caller is cancelled, which the loop reads from ctx, or its deadline passed, which is left to the time
			// budget
			case <-callerDone:
				callerDone = nil
				c.seams.Checkpoint(c.Lifetime(), checkpointCallerDone)

			// A deadline passed. Those that did are handled in the order that they came, however late the timer is read
			case <-wake.C:
				// Messages delivered before the timer was read arrived in time
				if handleDelivered() {
					return
				}
				now := time.Now()
				budgetDue := timeout > 0 && !now.Before(timeoutAt)
				ackDeadline := ackWindowStart.Add(c.ackTimeout)
				if ackWindowOpen && !now.Before(ackDeadline) && !(budgetDue && timeoutAt.Before(ackDeadline)) {
					if closeAckWindow() {
						return
					}
				}
				// A cancellation that came before takes effect, if it is known who acked
				if doneWaitingForAcks && ctx.Err() == context.Canceled {
					endCancelled()
					return
				}
				if failSilent(now) {
					return
				}
				if budgetDue {
					// A cancellation that came before takes effect, if it is known who acked
					if doneWaitingForAcks && ctx.Err() == context.Canceled {
						endCancelled()
					} else {
						endTimedOut()
					}
					return
				}
				rearm = false
				next, ok := nextDeadline()
				if ok {
					wake.Reset(time.Until(next))
				}
			}
		}
	}

	if output != nil {
		// Return the output queue instantly as a future
		// It will be closed by the goroutine when all responses come in
		go awaitResponses()
		return output.Q()
	} else {
		// Return the single response after it was received
		awaitResponses()
		return pub.NewSoloResponseQueue(soloResponse)
	}
}

// ackOf returns an ack of the responder that sent a response, in place of its own.
func ackOf(response *http.Response) (ack *http.Response) {
	ack = &http.Response{
		StatusCode: http.StatusAccepted,
		Header:     http.Header{},
		Body:       http.NoBody,
	}
	from, to := frame.Of(response), frame.Of(ack)
	to.SetOpCode(frame.OpCodeAck)
	to.SetMessageID(from.MessageID())
	to.SetFromHost(from.FromHost())
	to.SetFromID(from.FromID())
	to.SetQueue(from.Queue())
	to.SetLocality(from.Locality())
	return ack
}

// deliverResponseError delivers an error in place of a response that cannot be assembled from its fragments, to the
// request that awaits it. The header is that of one of the fragments, which names the request and the responder.
func (c *Connector) deliverResponseError(header http.Header, err error) {
	body, err := marshalErrorReply(errors.Convert(err), false)
	if err != nil {
		c.LogError(c.Lifetime(), "Encoding error", "error", errors.Trace(err))
		return
	}
	res := &http.Response{
		StatusCode: http.StatusInternalServerError, // The caller reads the status from the error
		Header:     header,
		Body:       httpx.NewBodyReader(body),
	}
	frame.Of(res).SetOpCode(frame.OpCodeError)
	box, ok := c.reqs.Load(frame.Of(res).MessageID())
	if ok {
		box.Push(res)
	}
}

// decodeResponseError converts a reply envelope into the caller's traced error.
func decodeResponseError(body io.Reader, canonical string, traceID string) error {
	var envelope struct {
		Err *errors.TracedError `json:"err"`
	}
	// Leniently, so that a bad byte or a repeated name does not lose the error
	if body == nil || json.UnmarshalRead(body, &envelope, jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true)) != nil || envelope.Err == nil {
		return errors.New(
			"unparsable error response: %s", canonical,
			http.StatusInternalServerError,
			traceID,
		)
	}
	envelope.Err.Trace = traceID
	if envelope.Err.StatusCode == 0 {
		envelope.Err.StatusCode = http.StatusInternalServerError
	}
	return envelope.Err
}

// firstAck is the first ack of a responder, with its ID, which the collector does not read from the ack again once the
// ack is handed to the caller, who may change it.
type firstAck struct {
	fromID string
	ack    *http.Response
}

// heartbeatSilence is the number of heartbeat intervals that a responder may stay silent before its caller presumes it
// gone.
const heartbeatSilence = 4

// lostHeartbeat marks a responder that its caller presumed gone, in place of the op code of its last message.
const lostHeartbeat = "lost"

// beating is a responder that must not go silent before its last reply, because it sends heartbeats or because some of its
// answers are missing.
type beating struct {
	silence  time.Duration  // How long it may be silent
	lastSeen time.Time      // The time of its last ack, heartbeat or answer
	ack      *http.Response // Its first ack, which names it
	lost     string         // The error if it goes silent
}

// answered keeps track of the answers of a responder that sends several.
type answered struct {
	seen  map[int]bool // The indexes of those that arrived
	count int          // Their number, or 0 until the last one arrives
}

// silenceDeadline is the time by which the responder is presumed gone unless it is heard from.
func (b *beating) silenceDeadline() time.Time {
	return b.lastSeen.Add(b.silence)
}

// knownRespondersGen identifies a generation of the known-responders cache as seen by multicasts to one host.
type knownRespondersGen struct {
	all  uint64
	host uint64
}

// maxKnownRespondersHosts bounds the number of hosts whose generation is tracked individually.
const maxKnownRespondersHosts = 4096

// cachedMulticast identifies the known responders that a multicast expected when it was published.
type cachedMulticast struct {
	subject string
	hostKey string
}

// responderQueue returns the queue that identifies the responder of a message among the responders of a multicast.
func responderQueue(response *http.Response) string {
	frm := frame.Of(response)
	queue := frm.Queue()
	if queue == "" {
		queue = frm.FromID() + "." + frm.FromHost()
	}
	return queue
}

// handleLateResponse handles a message that arrived after its request completed. If the request is a multicast
// published less than an ack timeout earlier, and the message is from a responder outside of the known
// responders that the multicast expected, those known responders are evicted. A response to a request that timed out
// is logged.
func (c *Connector) handleLateResponse(msgID string, response *http.Response) {
	frm := frame.Of(response)
	if frm.OpCode() == frame.OpCodeAck && response.StatusCode == http.StatusProcessing {
		// A heartbeat of a request whose caller is no longer waiting
		return
	}
	switch frm.OpCode() {
	case frame.OpCodeAck:
	case frame.OpCodeResponse, frame.OpCodeError, frame.OpCodeNop:
		subject, ok := c.postRequestData.Load("timeout:"+msgID, lru.NoBump())
		if ok {
			c.LogInfo(c.Lifetime(), "Response received after timeout",
				"msg", msgID,
				"fromID", frm.FromID(),
				"fromHost", frm.FromHost(),
				"queue", frm.Queue(),
				"subject", subject,
			)
		}
	default:
		return
	}
	marker, ok := c.cachedMulticasts.Load(msgID, lru.NoBump())
	if !ok {
		return
	}
	queue := responderQueue(response)
	if c.evictKnownRespondersWithout(marker.subject, marker.hostKey, queue) {
		c.cachedMulticasts.Delete(msgID)
		c.LogDebug(c.Lifetime(), "Clearing responders",
			"msg", msgID,
			"subject", marker.subject,
			"queue", queue,
		)
	}
}

// knownRespondersHostKey returns the hostname as it is encoded in the destination segment of a NATS subject, so that
// spellings that map to the same subject share a generation.
func knownRespondersHostKey(host string) string {
	return escapeHostname(strings.ToLower(host))
}

// everyHostKey is the [knownRespondersHostKey] of the host `*` of a subscription on every host.
var everyHostKey = knownRespondersHostKey("*")

// knownRespondersGeneration returns the current generation of the known-responders cache for multicasts to a host,
// identified by its [knownRespondersHostKey].
func (c *Connector) knownRespondersGeneration(hostKey string) knownRespondersGen {
	c.knownRespondersLock.Lock()
	defer c.knownRespondersLock.Unlock()
	return knownRespondersGen{
		all:  c.knownRespondersEpoch,
		host: c.knownRespondersHostEpochs[hostKey],
	}
}

// storeKnownResponders caches the responders of a multicast to a host, identified by its [knownRespondersHostKey],
// unless the multicast was published before the connector was started up or entries for the host were evicted since
// the generation was read. It returns whether the responders were stored.
func (c *Connector) storeKnownResponders(
	subject string, hostKey string, responders map[string]bool, gen knownRespondersGen, cacheable bool,
) bool {
	if !cacheable {
		return false
	}
	c.knownRespondersLock.Lock()
	defer c.knownRespondersLock.Unlock()
	if c.knownRespondersEpoch != gen.all || c.knownRespondersHostEpochs[hostKey] != gen.host {
		return false
	}
	c.knownResponders.Store(subject, responders)
	return true
}

// evictKnownResponders runs an eviction from the known-responders cache and then advances the generation of the
// hosts, identified by their [knownRespondersHostKey], so that no multicast that may have read the evicted entries can
// store its responders afterwards.
func (c *Connector) evictKnownResponders(hostKeys []string, evict func()) {
	c.knownRespondersLock.Lock()
	defer c.knownRespondersLock.Unlock()
	evict()
	c.advanceKnownRespondersGenerations(hostKeys)
}

// evictKnownRespondersWithout evicts the responders cached for a subject to a host, identified by its
// [knownRespondersHostKey], if they do not include the queue, and then advances the generation of the host.
// It returns whether the responders were evicted.
func (c *Connector) evictKnownRespondersWithout(subject string, hostKey string, queue string) bool {
	c.knownRespondersLock.Lock()
	defer c.knownRespondersLock.Unlock()
	responders, ok := c.knownResponders.Load(subject, lru.NoBump())
	if !ok || responders[queue] {
		return false
	}
	c.knownResponders.Delete(subject)
	c.advanceKnownRespondersGenerations([]string{hostKey})
	return true
}

// advanceKnownRespondersGenerations advances the generation of the hosts, identified by their
// [knownRespondersHostKey]. The caller must hold the known-responders lock.
func (c *Connector) advanceKnownRespondersGenerations(hostKeys []string) {
	if c.knownRespondersHostEpochs == nil {
		c.knownRespondersHostEpochs = map[string]uint64{}
	}
	for _, hostKey := range hostKeys {
		c.knownRespondersHostEpochs[hostKey]++
		if hostKey == everyHostKey {
			// A subscription on every host fences the multicasts to every host
			c.knownRespondersEpoch++
		}
	}
	if len(c.knownRespondersHostEpochs) > maxKnownRespondersHosts {
		// Discard the table and fence all hosts
		c.knownRespondersEpoch++
		c.knownRespondersHostEpochs = nil
	}
}

// onResponse is called when a response to an outgoing request is received.
func (c *Connector) onResponse(msg *transport.Msg) {
	err := c.handleResponse(msg)
	if err != nil {
		err = errors.Trace(err)
		c.LogError(c.Lifetime(), "Handling response", "error", err)
	}
}

// handleResponse is called when a response to an outgoing request is received.
func (c *Connector) handleResponse(msg *transport.Msg) error {
	var err error
	response := msg.Response
	if response == nil {
		// Parse the response
		response, err = httpx.ReadResponse(msg.Data)
		if err != nil {
			return errors.Trace(err)
		}
	}
	if br, ok := response.Body.(*httpx.BodyReader); ok {
		br.Reset()
	}

	// Overwrite From-Host with the verified source from the subject.
	_, _, _, src, _, _ := splitSubject(msg.Subject)
	frame.Of(response).SetFromHost(src)

	// Find the inbox of the request matching the message ID
	msgID := frame.Of(response).MessageID()
	box, ok := c.reqs.Load(msgID)
	if !ok {
		// Do not collect the fragments of a late response, and handle only the first that is found to be late
		index, _ := frame.Of(response).Fragment()
		dropped := c.responseDefrags.remove(responseTransferKey(response)) != nil
		if dropped || index == 1 {
			c.handleLateResponse(msgID, response)
		}
		return nil
	}

	// Integrate fragments together
	integrated, err := c.defragResponse(response)
	if err != nil {
		// The request is told that its response cannot be assembled, rather than wait out its budget. A responder whose
		// error it already has, from the transfer that was dropped, is not counted twice.
		err = errors.Trace(err)
		c.deliverResponseError(response.Header, err)
		return err // No trace
	}
	response = integrated
	if response == nil {
		// Not all fragments arrived yet
		return nil
	}
	if c.seams.Enabled() {
		c.seams.Checkpoint(c.Lifetime(), checkpointBeforeResponseDelivery(frame.Of(response).FromHost()))
	}

	deliver := func(response *http.Response) {
		if !box.Push(response) {
			// The request completed in the meantime
			c.handleLateResponse(msgID, response)
		}
	}
	if c.seams.Enabled() {
		fault := faultDuplicateResponse(frame.Of(response).FromHost())
		if c.seams.IsFault(fault) {
			// Duplicate before handing the original to a consumer that can mutate it.
			var body []byte
			if response.Body != nil && response.Body != http.NoBody {
				body, err = io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil {
					return errors.Trace(err)
				}
				response.Body = httpx.NewBodyReader(body)
			}
			template := *response
			template.Header = response.Header.Clone()
			template.Trailer = response.Trailer.Clone()
			template.TransferEncoding = slices.Clone(response.TransferEncoding)
			deliver(response)
			c.seams.Checkpoint(c.Lifetime(), checkpointAfterResponseDelivery)
			for {
				duplicate := template
				duplicate.Header = template.Header.Clone()
				duplicate.Trailer = template.Trailer.Clone()
				duplicate.TransferEncoding = slices.Clone(template.TransferEncoding)
				if template.Body != nil && template.Body != http.NoBody {
					duplicate.Body = httpx.NewBodyReader(body)
				}
				deliver(&duplicate)
				if !c.seams.IsFault(fault) {
					break
				}
			}
			return nil
		}
	}
	deliver(response)
	c.seams.Checkpoint(c.Lifetime(), checkpointAfterResponseDelivery)
	return nil
}
