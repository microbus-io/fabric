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
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/boolexp"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/keystore"
	"github.com/microbus-io/fabric/internal/transport"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/fabric/trc"

	"go.opentelemetry.io/otel/propagation"
)

// HTTPHandler extends the standard http.Handler to also return an error.
type HTTPHandler = sub.HTTPHandler

// SubscriptionInfo is a read-only snapshot of one subscription, as returned by [Connector.Subscriptions].
type SubscriptionInfo struct {
	Name           string
	Description    string
	Host           string
	Port           string
	Method         string
	Path           string
	Queue          string // Empty if requests are not load-balanced
	Type           string // One of the constants of the sub package, such as sub.TypeFunction
	RequiredClaims string // Empty if no claims are required
	Tags           []string
	Manual         bool
	NoTrace        bool
	Active         bool // Whether it is on the bus
}

/*
Subscribe registers a handler of the requests to an endpoint under the given name, which must start with an upper-case
letter, contain only letters and digits, such as "MyEndpoint2", and be unique within the microservice. Exactly one
feature option ([sub.Function], [sub.Web], [sub.InboundEvent], [sub.Task], [sub.Workflow]) must be supplied.

The subscription is activated when the microservice goes live, normally once OnStartup returns, or at once if it is live
already. One that is marked [sub.Manual] stays inactive until you call [Connector.ActivateSubscription].

Defaults filled in after options are applied:
  - Method defaults to "ANY".
  - Route defaults to ":443/my-subscription" with the port determined by the feature type
    (443 for functions and webs, 417 for inbound events, 428 for tasks and workflows).
  - Queue defaults to the hostname of the microservice.

No request may match two subscriptions of the microservice, whatever their queues and whether they are active, since it
would reach either one at random, or both. For example, "/orders/search" overlaps with "/orders/{id}" for the same
method, and ":0/{path...}" overlaps with the built-in endpoints on port 888.

Subscribe returns an error if the hostname of the microservice is not set, if the handler is nil, if the name is invalid
or already registered, if an option is invalid, if there is not exactly one feature option, if the route is to port 127 of
another host, or if the route overlaps with that of another subscription.
*/
func (c *Connector) Subscribe(name string, handler sub.HTTPHandler, options ...sub.Option) error {
	if c.hostname == "" {
		return c.captureInitErr(errors.New("hostname is not set"))
	}
	newSub, err := sub.NewSubscription(name, c.hostname, handler, options...)
	if err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	err = c.checkPrivatePort(newSub)
	if err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	c.subsLock.Lock()
	_, loaded := c.subs.Load(name)
	if !loaded {
		err = c.checkSubOverlap(newSub)
		if err != nil {
			c.subsLock.Unlock()
			return c.captureInitErr(errors.Trace(err))
		}
		c.subs.Store(name, newSub)
	}
	activate := !loaded && c.subsActivated && !newSub.Manual
	if activate {
		err = c.activateSub(newSub)
		if err != nil {
			c.subs.Delete(name)
		}
	}
	c.subsLock.Unlock()
	if loaded {
		return c.captureInitErr(errors.New("duplicate subscription name '%s'", name))
	}
	if err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	if activate {
		c.waitForSub()
		c.notifyOnNewSubs(newSub)
	}
	return nil
}

// checkPrivatePort returns an error if the subscription is to the private port of a host other than this microservice's.
func (c *Connector) checkPrivatePort(s *sub.Subscription) error {
	if s.Port == utils.PrivatePort && !strings.EqualFold(s.Host, c.hostname) {
		return errors.New("route of subscription '%s' is to port %s of '%s', which is private to that host", s.Name, s.Port, s.Host,
			"route", s.Method+" "+s.Canonical(),
		)
	}
	return nil
}

// checkSubOverlap returns an error if some request matches both the subscription and another that is registered. The
// caller must hold subsLock.
func (c *Connector) checkSubOverlap(s *sub.Subscription) error {
	subject := func(s *sub.Subscription) []string {
		return strings.Split(SubjectOfRequestSub(c.plane, s.Port, s.Host, "", s.Method, s.Path), ".")
	}
	sSubject := subject(s)
	for _, other := range c.subs.Values() {
		if other != s && subjectsOverlap(sSubject, subject(other)) {
			return errors.New("route of subscription '%s' overlaps with that of '%s'", s.Name, other.Name,
				"route", s.Method+" "+s.Canonical(),
				"overlapped", other.Method+" "+other.Canonical(),
			)
		}
	}
	return nil
}

// Subscriptions returns a read-only snapshot of every subscription of the microservice, in no particular order. Once
// the microservice starts up, these include the built-in endpoints on port 888. Filter the result by any combination of
// fields, such as Tags or Type, to find the names of the subscriptions to pass to [Connector.ActivateSubscription] or
// [Connector.DeactivateSubscription].
func (c *Connector) Subscriptions() []SubscriptionInfo {
	c.subsLock.Lock()
	defer c.subsLock.Unlock()
	values := c.subs.Values()
	out := make([]SubscriptionInfo, 0, len(values))
	for _, s := range values {
		var tags []string
		if len(s.Tags) > 0 {
			tags = append([]string(nil), s.Tags...)
		}
		var requiredClaims string
		if s.RequiredClaims != nil {
			requiredClaims = s.RequiredClaims.String()
		}
		queue := s.Queue
		if queue == sub.DefaultQueueName {
			queue = c.hostname // Not activated yet
		}
		out = append(out, SubscriptionInfo{
			Name:           s.Name,
			Description:    s.Description,
			Host:           s.Host,
			Port:           s.Port,
			Method:         s.Method,
			Path:           s.Path,
			Queue:          queue,
			Type:           s.Type,
			RequiredClaims: requiredClaims,
			Tags:           tags,
			Manual:         s.Manual,
			NoTrace:        s.NoTrace,
			Active:         len(s.Subs) > 0,
		})
	}
	return out
}

// ActivateAutomaticSubscriptions puts the microservice live, activating every subscription not marked [sub.Manual]. The
// connector does this when OnStartup returns. Call it from OnStartup to go live earlier, before code that needs the
// microservice to be reachable, such as code that asks other microservices to call it back. Once the microservice is
// live the call does nothing, and a subscription registered with Subscribe after that is activated at once, unless it
// is manual. Once live, a config refresh may also call the OnChanged callbacks, so set up what they use before the
// call. It waits for NATS to confirm the subscriptions; a failed confirmation is logged rather than returned.
func (c *Connector) ActivateAutomaticSubscriptions() (err error) {
	err = c.activateSubs()
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
ActivateSubscription puts the named subscriptions on the bus, typically [sub.Manual] ones once the resource behind them
is ready. A subscription generated from definition.go is named by its declaration's Name, such as myapi.MyFunction.Name.
Active subscriptions are skipped, and no names activate nothing. ActivateSubscription waits for NATS to confirm the
subscriptions, but logs a failed confirmation rather than return it.

You can activate subscriptions from OnStartup until shutdown begins. At any other time, ActivateSubscription returns an
error. It also returns an error, and activates nothing, if a name is not registered.
*/
func (c *Connector) ActivateSubscription(names ...string) error {
	c.subsLock.Lock()
	// The phase is checked under the lock, which shutdown takes to take the subscriptions off
	if !c.isPhase(startingUp, startedUp) {
		c.subsLock.Unlock()
		if c.isPhase(shuttingDown) {
			return errors.New("shutting down")
		}
		return errors.New("not started")
	}
	subs := make([]*sub.Subscription, 0, len(names))
	for _, name := range names {
		s, ok := c.subs.Load(name)
		if !ok {
			c.subsLock.Unlock()
			return errors.New("unknown subscription name '%s'", name)
		}
		subs = append(subs, s)
	}
	var lastErr error
	var activated []*sub.Subscription
	for _, s := range subs {
		if len(s.Subs) > 0 {
			continue
		}
		err := c.activateSub(s)
		if err != nil {
			lastErr = errors.Trace(err)
			break
		}
		activated = append(activated, s)
	}
	live := c.subsActivated
	c.subsLock.Unlock()
	if len(activated) > 0 {
		c.waitForSub()
		if live {
			c.notifyOnNewSubs(activated...)
		}
	}
	return lastErr // No trace
}

/*
DeactivateSubscription takes the named subscriptions off the bus, leaving them registered so that
[Connector.ActivateSubscription] can bring them back. It returns once the requests in flight on them complete, so that
the resource behind them can be released safely, or once ctx ends, in which case it returns an error with the
subscriptions off the bus nonetheless. It also returns an error, with the status 409, if one of them is activated again
before that. While a subscription is off, load balancing routes around the replica, and unicast callers get a 404 marked
undelivered if no other replica takes the request.

In OnShutdown, take the manual subscriptions off this way before releasing what they use. The requests in flight then
have up to half of the time left of the shutdown to complete before their contexts are canceled, as those on the
automatic subscriptions do before OnShutdown. If a request still does not complete, DeactivateSubscription returns an
error.

A request on one of the subscriptions must not deactivate it, since it would wait for itself. DeactivateSubscription
returns an error, and deactivates nothing, if the microservice is not started or if a name is not registered.
*/
func (c *Connector) DeactivateSubscription(ctx context.Context, names ...string) (err error) {
	if !c.isPhase(startingUp, startedUp, shuttingDown) {
		return errors.New("not started")
	}
	c.subsLock.Lock()
	subs := make([]*sub.Subscription, 0, len(names))
	for _, name := range names {
		s, ok := c.subs.Load(name)
		if !ok {
			c.subsLock.Unlock()
			return errors.New("unknown subscription name '%s'", name)
		}
		subs = append(subs, s)
	}
	var lastErr error
	var activations []uint64
	deactivated := false
	for _, s := range subs {
		activations = append(activations, s.Activation.Swap(0)) // Drop what is delivered from here on
		if len(s.Subs) == 0 {
			continue
		}
		err := c.deactivateSub(s)
		if err != nil {
			lastErr = errors.Trace(err)
		}
		deactivated = true
	}
	c.subsLock.Unlock()
	if deactivated {
		c.waitForSubCtx(ctx)
	}
	c.seams.Checkpoint(ctx, checkpointSubsOff)
	c.rejectPartialRequests(activations...)
	reactivated := func() string {
		for _, s := range subs {
			if s.Activation.Load() != 0 {
				return s.Name
			}
		}
		return ""
	}
	inFlight := func() (n int32) {
		if reactivated() != "" {
			return 0 // The requests of the new activation are counted too, so the count may never be zero
		}
		for _, s := range subs {
			n += s.InFlight.Load()
		}
		return n
	}
	var undrained int32
	if c.isPhase(shuttingDown) {
		// Drain as shutdown does for the automatic subscriptions, to leave OnShutdown time to release the resource
		softDrain, hardDrain := c.requestDrainBudgets(ctx)
		undrained = drainOps(ctx, time.Now().Add(softDrain), inFlight)
		for _, s := range subs {
			s.Stop()
		}
		if undrained > 0 {
			undrained = drainOps(ctx, time.Now().Add(hardDrain), inFlight)
		}
	} else {
		undrained = drainOps(ctx, time.Time{}, inFlight)
	}
	if lastErr != nil {
		return lastErr // No trace
	}
	if name := reactivated(); name != "" {
		return errors.New("subscription '%s' was activated again while it was being deactivated", name, http.StatusConflict)
	}
	if undrained > 0 {
		if ctx.Err() != nil {
			return errors.New("requests still in flight: %w", ctx.Err(), "inFlight", int(undrained), http.StatusServiceUnavailable)
		}
		return errors.New("requests still in flight", "inFlight", int(undrained), http.StatusServiceUnavailable)
	}
	return nil
}

// deactivateLeftoverSubs takes off the subscriptions still active after OnShutdown returns, and logs their names. The
// automatic subscriptions are off by then, so these are manual subscriptions that the microservice left active, such
// as those of a distributed cache it did not close. Their requests in flight are not drained.
func (c *Connector) deactivateLeftoverSubs(ctx context.Context) error {
	var lastErr error
	var leftovers []string
	var activations []uint64
	c.subsLock.Lock()
	for _, s := range c.subs.Values() {
		if len(s.Subs) == 0 {
			continue
		}
		activations = append(activations, s.Activation.Swap(0)) // Drop what is delivered from here on
		err := c.deactivateSub(s)
		if err != nil {
			lastErr = errors.Trace(err)
		}
		leftovers = append(leftovers, s.Name)
	}
	c.subsLock.Unlock()
	if len(leftovers) > 0 {
		c.waitForSubCtx(ctx)
		c.rejectPartialRequests(activations...)
		c.LogWarn(ctx, "Subscriptions left active after OnShutdown",
			"subs", strings.Join(leftovers, ","),
		)
	}
	return lastErr // No trace
}

// Unsubscribe removes the subscription registered with [Connector.Subscribe] under the given name. It does not wait for
// the requests in flight on the subscription to complete. To release a resource that the handler uses, call
// [Connector.DeactivateSubscription] first. Unsubscribe returns an error if no subscription with that name exists.
func (c *Connector) Unsubscribe(name string) error {
	var err error
	c.subsLock.Lock()
	s, ok := c.subs.Delete(name)
	if ok {
		err = c.deactivateSub(s)
	}
	c.subsLock.Unlock()
	if !ok {
		return errors.New("unknown subscription name '%s'", name)
	}
	if c.isPhase(startedUp) {
		c.waitForSub()
	}
	c.rejectPartialRequests(s.Activation.Load())
	return errors.Trace(err)
}

// replySlack is the time that a handler takes to return and send its reply once its context is done, beyond the network
// round trip of the request and the reply.
const replySlack = 20 * time.Millisecond

// timeBudgetMargin returns how much earlier than its caller's time budget the context of a handler ends, so that its
// reply, a 504 when the budget runs out, reaches the caller before the caller times out on its own. A request with no
// more than the margin left is refused rather than sent or handled.
func (c *Connector) timeBudgetMargin() time.Duration {
	return c.networkRoundtrip + replySlack
}

// inboundTimeBudget returns the time budget that an incoming request carries, or the default if it carries none, capped
// at the maximum.
func (c *Connector) inboundTimeBudget(r *http.Request) time.Duration {
	budget := frame.Of(r).TimeBudget()
	if budget <= 0 {
		budget = c.defaultTimeBudget
	}
	return min(budget, c.maxTimeBudget)
}

// onRequest handles an incoming request delivered by an activation of the subscription. It acks it, then calls the
// handler to process it and responds to the caller.
func (c *Connector) onRequest(msg *transport.Msg, s *sub.Subscription, activation uint64) {
	if c.seams.Enabled() {
		c.seams.Checkpoint(c.Lifetime(), checkpointBeforeRequestCounted(s.Name))
	}
	dd := int32(-1)
	runtime := !s.Manual
	c.lifetimeOps.Add(1)
	s.InFlight.Add(1)
	if runtime {
		c.runtimeOps.Add(1)
	}
	defer func() {
		c.lifetimeOps.Add(dd)
		s.InFlight.Add(dd)
		if runtime {
			c.runtimeOps.Add(dd)
		}
	}()

	// A delivery the transport dispatched before DeactivateSubscription took the subscription off is dropped, also when
	// the subscription was activated again since. It is counted first, so that the drain either waits for it or it finds
	// the activation over. One that shutdown or Unsubscribe overtook is handled.
	if s.Activation.Load() != activation {
		return
	}

	serialized := msg.Request == nil
	if serialized {
		// Parse the request
		httpReq, err := httpx.ReadRequest(msg.Data)
		if err != nil {
			c.LogError(c.Lifetime(), "Parsing request", "error", errors.Trace(err))
			return
		}
		msg.Request = httpReq
	}
	if msg.Request.Body == nil {
		msg.Request.Body = http.NoBody
	}

	// Overwrite From-Host with the verified source from the subject.
	plane, _, _, src, _, idOrLocality := splitSubject(msg.Subject)
	frame.Of(msg.Request).SetFromHost(src)
	heartbeat := c.heartbeatOf(msg.Request)

	// Refuse a method that is not standard in place of the ack, before a fragment transfer is admitted
	if !httpx.IsStandardMethod(msg.Request.Method) {
		err := c.rejectRequest(msg, s, errors.New("unsupported method", http.StatusNotImplemented))
		if err != nil {
			c.LogError(c.Lifetime(), "Rejecting request", "error", errors.Trace(err))
		}
		return
	}

	// The broker authorized the subject, so the request must be the one that the subject names
	if serialized {
		u := msg.Request.URL
		host, _ := routingHost(u.Hostname())
		expected := SubjectOfRequest(plane, httpx.EffectivePort(u), src, host, idOrLocality, msg.Request.Method, u.Path)
		if expected != msg.Subject {
			c.LogError(c.Lifetime(), "Dropping request that does not match its subject",
				"subject", msg.Subject,
				"expected", expected,
			)
			return
		}
	}

	// Create the reassembly entry synchronously before the ack so fragments 2..N don't race it
	index, fragmentMax := frame.Of(msg.Request).Fragment()
	if fragmentMax > 1 && index == 1 {
		if !c.admitFirstFragment(msg.Request, s, activation) {
			// A duplicate first fragment, which a well-behaved sender never emits.
			// An error would fail the transfer, so tolerate.
			c.LogWarn(c.Lifetime(), "Duplicate first fragment",
				"msg", frame.Of(msg.Request).MessageID(),
				"from", frame.Of(msg.Request).FromHost(),
			)
			return
		}
		c.subsLock.Lock()
		off := len(s.Subs) == 0
		c.subsLock.Unlock()
		if off {
			// The subscription was taken off while this fragment was on its way, so the others cannot arrive
			c.rejectPartialRequests(activation)
			return
		}
	}

	err := c.ackRequest(msg, s, heartbeat)
	if err != nil {
		c.LogError(c.Lifetime(), "Acking request", "error", errors.Trace(err))
		return
	}
	c.seams.Checkpoint(c.Lifetime(), checkpointAfterAck)
	dd = 0 // Take over the pending op
	go func() {
		defer c.lifetimeOps.Add(-1)
		defer s.InFlight.Add(-1)
		if runtime {
			defer c.runtimeOps.Add(-1)
		}
		err := c.handleRequest(msg, s, activation, heartbeat)
		if err != nil {
			err = errors.Trace(err)
			c.LogError(c.Lifetime(), "Handling request", "error", err)
		}
	}()
}

/*
activateSubs subscribes all non-[sub.Manual] subscriptions with the transport, and marks the microservice live. It
does nothing once the microservice is live. Manual subscriptions stay off-bus and are brought online by user code
once their backing resource is ready.

It announces every active subscription, including the manual ones activated earlier in the startup.
*/
func (c *Connector) activateSubs() (err error) {
	var active []*sub.Subscription
	c.subsLock.Lock()
	// The phase is checked under the lock, which shutdown takes to take the subscriptions off
	if !c.isPhase(startingUp, startedUp) {
		c.subsLock.Unlock()
		return errors.New("not starting up or started")
	}
	if c.subsActivated {
		c.subsLock.Unlock()
		return nil
	}
	for _, s := range c.subs.Values() {
		if len(s.Subs) == 0 && !s.Manual {
			err = c.activateSub(s)
			if err != nil {
				c.subsLock.Unlock()
				return errors.Trace(err)
			}
		}
		if len(s.Subs) > 0 {
			active = append(active, s)
		}
	}
	c.subsActivated = true
	c.subsLock.Unlock()
	c.waitForSub()
	if len(active) > 0 {
		c.notifyOnNewSubs(active...)
	}
	return nil
}

// activateSub subscribes a single subscription with the transport. The caller must hold subsLock.
func (c *Connector) activateSub(s *sub.Subscription) (err error) {
	if len(s.Subs) > 0 {
		return nil
	}
	if s.Queue == sub.DefaultQueueName {
		s.Queue = c.hostname
	}
	// Create the subscriptions, whose deliveries carry the number of this activation
	activation := c.activations.Add(1)
	s.Activation.Store(activation)
	handler := func(msg *transport.Msg) {
		c.onRequest(msg, s, activation)
	}
	for _, subject := range c.subjectsOfSub(s) {
		if len(subject) > maxSubjectLength {
			err = errors.New("subject too long", http.StatusRequestURITooLong)
			break
		}
		var transportSub *transport.Subscription
		if s.Queue != "" {
			transportSub, err = c.transportConn.QueueSubscribe(subject, s.Queue, handler)
		} else {
			transportSub, err = c.transportConn.Subscribe(subject, handler)
		}
		if err != nil {
			break
		}
		s.Subs = append(s.Subs, transportSub)
	}
	if err != nil {
		c.LogError(c.Lifetime(), "Activating sub",
			"error", err,
			"url", s.Canonical(),
			"method", s.Method,
		)
		c.deactivateSub(s)
		return errors.Trace(err)
	}
	// c.LogDebug(c.Lifetime(), "Sub activated",
	// 	"url", s.Canonical(),
	// 	"method", req.Method,
	// )
	return nil
}

// subjectsOfSub returns the transport subjects of a subscription: the bare one, the one of this connector's instance
// ID, and one per prefix of its locality.
func (c *Connector) subjectsOfSub(s *sub.Subscription) []string {
	prefixes := []string{
		"", // bare - encoded as the `_` placeholder
		c.id,
	}
	if c.locality != "" {
		loc := strings.Split(c.locality, "-")
		for i := 1; i <= len(loc); i++ {
			prefixes = append(prefixes, escapeLocality(strings.Join(loc[:i], "-")))
		}
	}
	subjects := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		subjects = append(subjects, SubjectOfRequestSub(c.plane, s.Port, s.Host, prefix, s.Method, s.Path))
	}
	return subjects
}

// deactivateAutoSubs unsubscribes all non-[sub.Manual] subscriptions. It is called during
// shutdown before OnShutdown runs, so user code stops receiving routine traffic while any
// manual subscriptions (distributed caches, Python venv handlers, etc.) remain reachable
// to OnShutdown. Manual subscriptions are the microservice's to take off in OnShutdown;
// those it leaves active are taken off by deactivateLeftoverSubs after OnShutdown returns.
func (c *Connector) deactivateAutoSubs(ctx context.Context) error {
	var lastErr error
	var deactivated []uint64
	c.subsLock.Lock()
	c.subsActivated = false
	for _, s := range c.subs.Values() {
		if s.Manual {
			continue
		}
		err := c.deactivateSub(s)
		if err != nil {
			lastErr = errors.Trace(err)
		}
		deactivated = append(deactivated, s.Activation.Load())
	}
	c.subsLock.Unlock()
	if len(deactivated) > 0 {
		c.waitForSubCtx(ctx)
		c.rejectPartialRequests(deactivated...)
	}
	return lastErr // No trace
}

// deactivateSub unsubscribes a single subscription with the transport. The caller must hold subsLock.
func (c *Connector) deactivateSub(s *sub.Subscription) error {
	var lastErr error
	for _, sub := range s.Subs {
		err := sub.Unsubscribe()
		if err != nil {
			lastErr = errors.Trace(err)
		}
	}
	if lastErr != nil {
		c.LogError(c.Lifetime(), "Deactivating sub",
			"error", lastErr,
			"url", s.Canonical(),
			"method", s.Method,
		)
	}
	s.Subs = nil
	// c.LogDebug(c.Lifetime(), "Sub deactivated",
	// 	"url", s.Canonical(),
	// 	"method", s.Method,
	// )
	return lastErr
}

// ackRequest sends an ack response back to the caller.
// Acks are sent as soon as a request is received to let the caller know it is being processed. The ack names the
// interval of the heartbeats that the responder will send, if any.
func (c *Connector) ackRequest(msg *transport.Msg, s *sub.Subscription, heartbeat time.Duration) (err error) {
	// Get return address
	frm := frame.Of(msg.Request)
	fromHost := frm.FromHost()
	if fromHost == "" {
		return errors.New("empty " + frame.HeaderFromHost + " header")
	}
	fromID := frm.FromID()
	if fromID == "" {
		return errors.New("empty " + frame.HeaderFromId + " header")
	}
	msgID := frm.MessageID()
	if msgID == "" {
		return errors.New("empty " + frame.HeaderMsgId + " header")
	}
	queue := s.Queue
	_, fragmentMax := frm.Fragment()

	// Prepare and send the ack
	httpRes := &http.Response{
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{},
		Body:       http.NoBody, // The short-circuit transport hands the ack over as it is, unparsed
	}
	frm = frame.Of(httpRes)
	frm.SetOpCode(frame.OpCodeAck)
	frm.SetFromHost(c.hostname)
	frm.SetFromID(c.id)
	frm.SetMessageID(msgID)
	frm.SetQueue(queue)
	frm.SetLocality(c.locality)
	frm.SetHeartbeat(heartbeat)
	if fragmentMax > 1 {
		httpRes.StatusCode = http.StatusContinue
		httpRes.Status = "100 Continue"
	} else {
		httpRes.StatusCode = http.StatusAccepted
		httpRes.Status = "202 Accepted"
	}
	if c.seams.Enabled() && c.seams.IsFault(faultDropAck(s.Name)) {
		return nil
	}
	err = c.transportConn.Response(subjectOfResponse(c.plane, c.hostname, fromHost, fromID), httpRes)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// heartbeatOf returns the interval of the heartbeats that the responder sends while it handles a request: the one that
// the request asks for, no shorter than the minimum, or 0 if it asks for none.
func (c *Connector) heartbeatOf(r *http.Request) time.Duration {
	requested := frame.Of(r).Heartbeat()
	if requested <= 0 {
		return 0
	}
	return max(requested, c.minHeartbeat)
}

// startHeartbeats acks a request again at the interval until the returned function stops it, with the status
// 102 Processing, which tells the caller that the request is still in flight. It sends nothing for an interval of 0.
func (c *Connector) startHeartbeats(
	interval time.Duration, s *sub.Subscription, toHost string, toID string, msgID string,
) (stop func()) {
	if interval <= 0 {
		return func() {}
	}
	subject := subjectOfResponse(c.plane, c.hostname, toHost, toID)
	var mux sync.Mutex
	stopped := false
	var timer *time.Timer
	mux.Lock()
	defer mux.Unlock()
	timer = time.AfterFunc(interval, func() {
		mux.Lock()
		defer mux.Unlock()
		if stopped {
			return
		}
		if !c.seams.Enabled() || !c.seams.IsFault(faultDropHeartbeats(s.Name)) {
			httpRes := &http.Response{
				StatusCode: http.StatusProcessing,
				Status:     "102 Processing",
				Proto:      "HTTP/1.1",
				ProtoMajor: 1,
				ProtoMinor: 1,
				Header:     http.Header{},
				Body:       http.NoBody,
			}
			frm := frame.Of(httpRes)
			frm.SetOpCode(frame.OpCodeAck)
			frm.SetFromHost(c.hostname)
			frm.SetFromID(c.id)
			frm.SetMessageID(msgID)
			frm.SetQueue(s.Queue)
			err := c.transportConn.Response(subject, httpRes)
			if err != nil && c.logDebug {
				c.LogDebug(c.Lifetime(), "Sending heartbeat", "error", errors.Trace(err), "msg", msgID)
			}
		}
		timer.Reset(interval)
	})
	return func() {
		mux.Lock()
		defer mux.Unlock()
		stopped = true
		timer.Stop()
	}
}

// rejectRequest answers a request with an error in place of an ack, without calling its handler.
func (c *Connector) rejectRequest(msg *transport.Msg, s *sub.Subscription, rejection error) (err error) {
	frm := frame.Of(msg.Request)
	fromHost := frm.FromHost()
	fromID := frm.FromID()
	msgID := frm.MessageID()
	if fromHost == "" || fromID == "" || msgID == "" {
		return errors.New("missing return address")
	}
	tracedErr := errors.Convert(rejection)
	httpRecorder := httpx.NewResponseRecorder()
	body, err := marshalErrorReply(tracedErr, false)
	if err != nil {
		return errors.Trace(err)
	}
	httpRecorder.Header().Set("Content-Type", "application/json")
	httpRecorder.WriteHeader(tracedErr.StatusCode)
	httpRecorder.Write(body)
	httpRes := httpRecorder.Result()
	frm = frame.Of(httpRes)
	frm.SetOpCode(frame.OpCodeError)
	frm.SetMessageID(msgID)
	frm.SetFromHost(c.hostname)
	frm.SetFromID(c.id)
	frm.SetFromVersion(c.version)
	frm.SetQueue(s.Queue)
	frm.SetLocality(c.locality)
	err = c.transportConn.Response(subjectOfResponse(c.plane, c.hostname, fromHost, fromID), httpRes)
	return errors.Trace(err)
}

// handleRequest is called when an incoming HTTP request is received.
// The message is dispatched to the appropriate web handler and the response is serialized and sent back to the response channel of the sender.
func (c *Connector) handleRequest(
	msg *transport.Msg, s *sub.Subscription, activation uint64, heartbeat time.Duration,
) (err error) {
	// Requests on manual subscriptions can arrive during OnShutdown, after the runtime context is cancelled
	root := c.runtime()
	if s.Manual {
		root = c.Lifetime()
	}
	stopping := func() bool {
		return root.Err() != nil || s.Stopped.Err() != nil
	}
	ctx := root
	handlerStartTime := time.Now()

	httpReq := msg.Request
	if httpReq.Header.Get("User-Agent") == "Go-http-client/1.1" {
		// Remove the default user-agent set by the http package
		httpReq.Header.Del("User-Agent")
	}
	httpx.SetPathValues(httpReq, s.Path)
	if br, ok := httpReq.Body.(*httpx.BodyReader); ok {
		br.Reset()
	}

	// Get the sender hostname and message ID
	fromHost := frame.Of(httpReq).FromHost()
	fromId := frame.Of(httpReq).FromID()
	msgID := frame.Of(httpReq).MessageID()
	queue := s.Queue

	if c.logDebug { // Its arguments allocate
		c.LogDebug(c.Lifetime(), "Handling",
			"msg", msgID,
			"url", s.Canonical(),
			"method", s.Method,
		)
	}

	// Handler error captures the first error in the pipeline that is returned to the caller
	var handlerErr error
	// ownUndelivered tells that the connector itself failed the request before its handler ran, so that the error keeps
	// the fault code undelivered
	ownUndelivered := false

	// Integrate fragments together, before the budget is read, which an integrated request carries as what remains
	integrated, err := c.defragRequest(httpReq, activation)
	if err != nil {
		// Inform the caller so it fails fast rather than waiting out its time budget.
		handlerErr = errors.Trace(err)
		ownUndelivered = true
	} else if integrated == nil {
		// Not all fragments arrived yet
		return nil
	} else {
		httpReq = integrated
	}

	// Ack the request again at intervals until the reply is sent, so that the caller can tell that it is still in flight
	if handlerErr == nil {
		defer c.startHeartbeats(heartbeat, s, fromHost, fromId, msgID)()
	}

	// Time budget
	budget := c.inboundTimeBudget(httpReq)
	if s.TimeBudget > 0 {
		budget = min(budget, s.TimeBudget)
	}
	frame.Of(httpReq).SetTimeBudget(budget)

	// Fail fast if the budget is too small
	if handlerErr == nil && budget <= c.timeBudgetMargin() {
		handlerErr = errors.New("timeout", http.StatusGatewayTimeout)
	}

	// OpenTelemetry: create a child span only when all fragments have arrived
	ctx = propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(httpReq.Header))
	var span trc.Span
	if s.NoTrace {
		span = trc.NewSpan(nil)
	} else {
		ctx, span = c.StartSpan(ctx, fmt.Sprintf(":%s%s", s.Port, s.Path),
			trc.Server(),
			trc.Request(httpReq),
			trc.String("http.route", s.Path),
			trc.Timestamp(handlerStartTime), // Backdate
		)
	}

	// Prepare the context with a timeout set to the time budget reduced by the margin
	ctx = frame.ContextWithClonedFrameOf(ctx, httpReq.Header)
	ctx, cancel := context.WithTimeout(ctx, budget-c.timeBudgetMargin())
	if s.Manual {
		defer context.AfterFunc(s.Stopped, cancel)()
	}
	httpReq = httpReq.WithContext(ctx)
	httpReq.Header = frame.Of(ctx).Header()

	// Only the replicas of the microservice may call its private endpoints. The sender is that of the verified subject
	if handlerErr == nil && s.Port == utils.PrivatePort && fromHost != c.hostname {
		handlerErr = errors.New("port %s of '%s' is private to its replicas, and '%s' may not call it",
			s.Port, c.hostname, fromHost,
			http.StatusInternalServerError,
		)
	}

	// Check actor constraints. Whenever an actor token is present it is verified,
	// even if the endpoint declares no requiredClaims, so a handler that reads claims
	// via ParseActor can trust them. A missing token fails only when the
	// endpoint declares requiredClaims.
	if handlerErr == nil {
		actor := httpReq.Header.Get(frame.HeaderActor)
		if actor == "" || !utils.LooksLikeJWT(actor) {
			if s.RequiredClaims != nil {
				handlerErr = errors.New("", http.StatusUnauthorized)
			}
		} else {
			var claims jwt.MapClaims
			claims, handlerErr = c.verifyToken(ctx, actor, s.RequiredClaims)
			if handlerErr == nil {
				ctx = logActorClaims(ctx, claims)
				httpReq = httpReq.WithContext(ctx)
			}
		}
	}

	// A request that reaches its handler after the shutdown drain ended must not run during OnShutdown
	if handlerErr == nil && stopping() {
		handlerErr = errors.New("shutting down", http.StatusServiceUnavailable, "[undelivered]")
		ownUndelivered = true
	}

	handlerRan := handlerErr == nil
	// errorReply logs and traces an error of the handler, or from before it, and records the reply that carries it. It
	// returns the error as the caller gets it
	errorReply := func(replyErr error) (convertedErr *errors.TracedError, rr *httpx.ResponseRecorder, err error) {
		copiedErr := *errors.Convert(replyErr) // Handlers can return one error to many requests at once
		convertedErr = &copiedErr
		if convertedErr.FaultCode == "undelivered" && !ownUndelivered {
			// A request that the handler sent was not handled, which says nothing of the handler's own work
			convertedErr.FaultCode = ""
			if convertedErr.StatusCode == http.StatusNotFound {
				// Not a 404 of the URL that the caller requested
				convertedErr.StatusCode = http.StatusBadGateway
			}
		}
		outOfTime := errors.Is(ctx.Err(), context.DeadlineExceeded) && errors.Is(replyErr, context.DeadlineExceeded)
		if outOfTime && convertedErr.StatusCode == http.StatusInternalServerError {
			// The handler gave up because its time budget ran out
			convertedErr.StatusCode = http.StatusGatewayTimeout
		}
		shutDown := stopping() && errors.Is(replyErr, context.Canceled)
		if shutDown && convertedErr.StatusCode == http.StatusInternalServerError {
			// The microservice is shutting down, before the handler ran or while it did
			convertedErr.StatusCode = http.StatusServiceUnavailable
			if handlerRan {
				convertedErr.FaultCode = cmp.Or(convertedErr.FaultCode, "severed")
			} else {
				convertedErr.FaultCode = cmp.Or(convertedErr.FaultCode, "undelivered")
			}
		}
		if convertedErr.Error() == "http: request body too large" || // https://go.dev/src/net/http/request.go#L1150
			convertedErr.Error() == "http: POST too large" { // https://go.dev/src/net/http/request.go#L1240
			convertedErr.StatusCode = http.StatusRequestEntityTooLarge
		}
		statusCode := cmp.Or(convertedErr.StatusCode, http.StatusInternalServerError)
		logFunc := c.LogInfo
		if statusCode >= 500 {
			logFunc = c.LogError
		}
		logFunc(ctx, "Handling request",
			"error", convertedErr,
			"path", s.Path,
			"depth", frame.Of(httpReq).CallDepth(),
			"code", statusCode,
		)

		// OpenTelemetry: record the error
		span.SetError(convertedErr)
		if statusCode >= 500 && statusCode != http.StatusServiceUnavailable {
			c.ForceTrace(ctx)
		}

		// Enrich error with trace ID
		convertedErr.Trace = span.TraceID()

		rr, err = c.recordError(convertedErr)
		return convertedErr, rr, errors.Trace(err)
	}

	// Call the handler, which can send any number of answers of its own, one at a time
	answers, answersSize := 0, int64(0)
	answerFailed := false
	multiRecorder := httpx.NewMultiResponseRecorder(func(res *http.Response, answerErr error) (refused error) {
		size := headerSize(res.Header)
		if size > maxHeaderSize {
			// The caller gets the error in place of the answer
			refused = errors.New("response headers too large at %d bytes", size)
			if answerErr == nil {
				answerErr = refused
			}
			res.Header = http.Header{}
		}
		opCode := frame.OpCodeResponse
		if answerErr != nil {
			answerFailed = true
			_, rr, err := errorReply(answerErr)
			if err != nil {
				return errors.Trace(err)
			}
			header := res.Header
			res = rr.Result()
			maps.Copy(header, res.Header)
			res.Header = header
			opCode = frame.OpCodeError
		} else if frame.Of(res).OpCode() == frame.OpCodeNop {
			opCode = frame.OpCodeNop
		}
		answers++
		answersSize += res.ContentLength
		c.stampReply(res, opCode, msgID, queue)
		frame.Of(res).SetAnswer(answers, -1)
		if c.seams.Enabled() && c.seams.IsFault(faultDropAnswer(s.Name)) {
			return nil
		}
		err := c.sendReply(res, fromHost, fromId)
		if err != nil {
			return errors.Trace(err)
		}
		return refused // No trace
	})
	if handlerRan {
		handlerErr = errors.CatchPanic(func() error {
			return s.Handler.(HTTPHandler)(multiRecorder, httpReq)
		})
	}
	httpRecorder := multiRecorder.ResponseRecorder
	if multiRecorder.Close() {
		// The answers of the handler end with a nop
		frame.Of(httpRecorder).SetOpCode(frame.OpCodeNop)
	}
	if handlerErr == nil {
		size := headerSize(httpRecorder.Header())
		if size > maxHeaderSize {
			handlerErr = errors.New("response headers too large at %d bytes", size)
		}
	}
	cancel()
	responseCode := httpRecorder.StatusCode()

	if handlerErr != nil {
		// Prepare an error response instead
		convertedErr, rr, err := errorReply(handlerErr)
		if err != nil {
			span.End()
			return errors.Trace(err)
		}
		handlerErr = convertedErr
		httpRecorder = rr
		responseCode = cmp.Or(convertedErr.StatusCode, http.StatusInternalServerError)
	}

	// Meter
	_ = c.RecordHistogram(
		ctx,
		"microbus_server_request_duration_seconds",
		time.Since(handlerStartTime).Seconds(),
		"name", s.Name,
		"port", s.Port,
		"method", httpReq.Method,
		"code", responseCode,
		"type", s.Type,
		"error", func() string {
			if handlerErr != nil {
				return "ERROR"
			}
			return "OK"
		}(),
	)
	_ = c.RecordHistogram(
		ctx,
		"microbus_server_response_body_bytes",
		float64(int64(httpRecorder.ContentLength())+answersSize),
		"name", s.Name,
		"port", s.Port,
		"method", httpReq.Method,
		"code", responseCode,
		"type", s.Type,
		"error", func() string {
			if handlerErr != nil {
				return "ERROR"
			}
			return "OK"
		}(),
	)

	// Set control headers on the response
	httpResponse := httpRecorder.Result()
	opCode := frame.OpCodeResponse
	if handlerErr != nil {
		opCode = frame.OpCodeError
	} else if frame.Of(httpResponse).OpCode() == frame.OpCodeNop {
		opCode = frame.OpCodeNop
	}
	c.stampReply(httpResponse, opCode, msgID, queue)
	frame.Of(httpResponse).SetAnswer(answers+1, answers+1)

	// OpenTelemetry: record the status code, unless the span has the error of the handler or of one of its answers
	if handlerErr == nil && !answerFailed {
		span.SetOK(httpResponse.StatusCode)
	}
	// The span ends before the response is sent, so that it measures the handling
	span.End()

	if c.seams.Enabled() && c.seams.IsFault(faultDropResponse(s.Name)) {
		return nil
	}
	c.seams.Checkpoint(c.Lifetime(), checkpointBeforeResponseSend)

	// Send back the response
	err = c.sendReply(httpResponse, fromHost, fromId)
	return errors.Trace(err)
}

// recordError records the response that carries an error to the caller of a request.
func (c *Connector) recordError(replyErr *errors.TracedError) (rr *httpx.ResponseRecorder, err error) {
	body, err := marshalErrorReply(replyErr, c.Deployment() == LOCAL)
	if err != nil {
		return nil, errors.Trace(err)
	}
	rr = httpx.NewResponseRecorder()
	rr.Header().Set("Content-Type", "application/json")
	rr.WriteHeader(errorReplyStatus(cmp.Or(replyErr.StatusCode, http.StatusInternalServerError)))
	rr.Write(body)
	return rr, nil
}

// marshalErrorReply encodes the body of a reply that carries an error, indented if asked. Invalid UTF-8 is let
// through, so that a bad byte in a message or a property does not replace the error with a failure to encode it.
func marshalErrorReply(replyErr error, indent bool) ([]byte, error) {
	opts := []json.Options{jsontext.AllowInvalidUTF8(true)}
	if indent {
		opts = append(opts, jsontext.WithIndent("  "))
	}
	body, err := json.Marshal(struct {
		Err error `json:"err"`
	}{
		Err: replyErr,
	}, opts...)
	return body, errors.Trace(err)
}

// stampReply sets the control headers of a reply to a request.
func (c *Connector) stampReply(res *http.Response, opCode string, msgID string, queue string) {
	frm := frame.Of(res)
	frm.SetOpCode(opCode)
	frm.SetMessageID(msgID)
	frm.SetFromHost(c.hostname)
	frm.SetFromID(c.id)
	frm.SetFromVersion(c.version)
	frm.SetQueue(queue)
	frm.SetLocality(c.locality)
	frm.SetFragment(1, 1) // A handler can copy the headers of a fragment
}

// sendReply sends a reply to the caller of a request, in fragments if needed.
func (c *Connector) sendReply(res *http.Response, toHost string, toID string) (err error) {
	fragger, err := httpx.NewFragResponse(res, c.maxFragmentSize)
	if err != nil {
		return errors.Trace(err)
	}
	subject := subjectOfResponse(c.plane, c.hostname, toHost, toID)
	for f := 1; f <= fragger.N(); f++ {
		fragment, err := fragger.Fragment(f)
		if err != nil {
			return errors.Trace(err)
		}
		err = c.transportConn.Response(subject, fragment)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

// errorReplyStatus returns the status of the reply that carries an error with the given status: the same one, or 500 if
// a response cannot have it along with a body. The caller reads the error's status from the body.
func errorReplyStatus(statusCode int) int {
	if statusCode < 200 || statusCode > 999 || statusCode == http.StatusNoContent || statusCode == http.StatusNotModified {
		return http.StatusInternalServerError
	}
	return statusCode
}

// waitForSub waits until the transport confirms the subscription changes made so far, logging a failure. The
// subscriptions stay registered either way.
func (c *Connector) waitForSub() {
	c.waitForSubCtx(context.Background())
}

// waitForSubCtx waits for the transport to confirm the subscription changes made so far, for no longer than ctx allows,
// logging a failure.
func (c *Connector) waitForSubCtx(ctx context.Context) {
	err := c.transportConn.WaitForSub(ctx)
	if err != nil && ctx.Err() == nil {
		c.LogWarn(c.Lifetime(), "Confirming subscriptions",
			"error", err,
		)
	}
}

// notifyOnNewSubs notifies all microservices of this microservice's new subscriptions,
// allowing them to invalidate their known responders cache appropriately.
func (c *Connector) notifyOnNewSubs(subs ...*sub.Subscription) error {
	if len(subs) == 0 {
		return nil
	}
	hosts := make([]string, 0, len(subs))
	added := map[string]bool{}
	for _, s := range subs {
		if added[s.Host] {
			continue
		}
		hosts = append(hosts, s.Host)
		added[s.Host] = true
	}
	if len(hosts) == 0 {
		return nil
	}
	c.invalidateKnownRespondersOfSubs(subs)
	payload := struct {
		Hosts []string `json:"hosts"`
	}{
		Hosts: hosts,
	}
	ch := c.Publish(c.Lifetime(),
		pub.POST("https://all:888/on-new-subs"),
		pub.Body(payload),
		pub.Multicast(),
		pub.Timeout(max(4*c.networkRoundtrip, time.Second)),
	)
	for range ch {
	}
	return nil
}

var (
	actorTokenMethods        = []string{"EdDSA"}
	testingActorTokenMethods = []string{"EdDSA", "none"}
)

// verifyToken verifies the signature of an actor JWT and evaluates requiredClaims, unless nil, against
// its payload. On success it returns the verified claims, which the caller may cache for
// downstream non-security uses such as logging.
// The issuer's public key comes from the actor key store, which fetches the issuer's JWKS when it has no valid key.
func (c *Connector) verifyToken(ctx context.Context, token string, requiredClaims *boolexp.Expr) (jwt.MapClaims, error) {
	validMethods := actorTokenMethods
	if c.deployment == TESTING {
		validMethods = testingActorTokenMethods
	}
	var fetchErr error
	parsed, err := jwt.Parse(token, func(t *jwt.Token) (any, error) {
		// Unsigned tokens (e.g. those minted by pub.Actor) are accepted only in TESTING
		if t.Method.Alg() == "none" {
			if c.deployment != TESTING {
				return nil, jwt.ErrTokenUnverifiable
			}
			return jwt.UnsafeAllowNoneSignatureType, nil
		}

		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, jwt.ErrTokenUnverifiable
		}
		claims, _ := t.Claims.(jwt.MapClaims)
		issStr, _ := claims["iss"].(string)
		_, issuerHost, ok := strings.Cut(issStr, "://")
		if !ok {
			issuerHost = issStr
		}
		// Pin issuer to the framework's known token services. The iss claim is a sanity gate,
		// not a routing hint - keys are only ever fetched from the pinned hostnames.
		switch issuerHost {
		case "access.token.core", "bearer.token.core":
		default:
			return nil, jwt.ErrTokenUnverifiable
		}

		key, err := c.actorKeys.Key(ctx, issuerHost, kid)
		if errors.Is(err, keystore.ErrUnknownKey) {
			return nil, jwt.ErrTokenUnverifiable
		}
		if err != nil {
			fetchErr = err
			return nil, err
		}
		return key, nil
	}, jwt.WithValidMethods(validMethods))
	if err != nil {
		if ctx.Err() != nil && errors.Is(fetchErr, ctx.Err()) {
			return nil, errors.Trace(fetchErr) // The request ended while it waited for the key, which says nothing of the token
		}
		if fetchErr != nil {
			return nil, errors.New("unauthorized: %w", fetchErr, http.StatusUnauthorized)
		}
		return nil, errors.New("", http.StatusUnauthorized)
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return nil, errors.New("", http.StatusUnauthorized)
	}

	// Check the required claims against the access token's claims
	if requiredClaims != nil {
		satisfy, err := requiredClaims.Eval(map[string]any(claims))
		if err != nil {
			return nil, errors.Trace(err)
		}
		if !satisfy {
			return nil, errors.New("", http.StatusForbidden)
		}
	}

	return claims, nil
}

// jwksFetchTimeout is the timeout of a fetch of an issuer's JWKS: four network round trips, and at least a second.
func (c *Connector) jwksFetchTimeout() time.Duration {
	return max(4*c.networkRoundtrip, time.Second)
}

// fetchActorKeys fetches the JWKS of an issuer at :888/jwks, naming the key that is needed. The keys of
// access.token.core are ephemeral, and those of bearer.token.core come from its configs.
func (c *Connector) fetchActorKeys(ctx context.Context, host string, kid string) (
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, ephemeral bool, err error,
) {
	defer func() {
		if err != nil {
			c.LogError(ctx, "Fetching actor keys", "error", err, "issuer", host)
			c.ForceTrace(ctx)
		}
	}()
	if c.seams.Enabled() && c.seams.IsFault(faultJWKSFetchErr(host)) {
		return nil, 0, false, errors.New("injected JWKS fetch failure")
	}
	resp, err := c.Request(ctx, pub.GET("https://"+host+":888/jwks"), pub.QueryArg("kid", kid))
	if err != nil {
		return nil, 0, false, errors.Trace(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, false, errors.Trace(err)
	}
	var jwksResp struct {
		Keys []struct {
			KID         string `json:"kid"`
			X           string `json:"x"`
			Compromised bool   `json:"compromised"`
		} `json:"keys"`
		MaxAgeSeconds int `json:"maxAgeSeconds"`
	}
	err = json.Unmarshal(body, &jwksResp)
	if err != nil {
		return nil, 0, false, errors.Trace(err)
	}
	keys = make(map[string]ed25519.PublicKey, len(jwksResp.Keys))
	for _, jwk := range jwksResp.Keys {
		if jwk.Compromised {
			keys[jwk.KID] = nil
			continue
		}
		pubBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
		if err != nil || len(pubBytes) != ed25519.PublicKeySize {
			continue
		}
		keys[jwk.KID] = ed25519.PublicKey(pubBytes)
	}
	return keys, jwksResp.MaxAgeSeconds, host == "access.token.core", nil
}

// invalidateKnownRespondersOfSubs evicts the known responders cached for the subjects that this connector's new
// subscriptions match, and advances the generation of their hosts.
func (c *Connector) invalidateKnownRespondersOfSubs(subs []*sub.Subscription) {
	var patterns [][]string
	var hostKeys []string
	added := map[string]bool{}
	for _, s := range subs {
		for _, subject := range c.subjectsOfSub(s) {
			patterns = append(patterns, strings.Split(subject, "."))
		}
		hostKey := knownRespondersHostKey(s.Host)
		if !added[hostKey] {
			hostKeys = append(hostKeys, hostKey)
			added[hostKey] = true
		}
	}
	if len(hostKeys) == 0 {
		return
	}
	c.evictKnownResponders(hostKeys, func() {
		c.knownResponders.DeletePredicate(func(key string) bool {
			tokens := strings.Split(key, ".")
			for _, pattern := range patterns {
				if subjectMatches(pattern, tokens) {
					return true
				}
			}
			return false
		})
	})
}

// invalidateKnownRespondersCache clears known responder cache for any of the indicated hosts.
// It is called in response to a notification from other microservices on new subscriptions.
func (c *Connector) invalidateKnownRespondersCache(hosts []string) error {
	if len(hosts) == 0 {
		return nil
	}
	hostKeys := make([]string, 0, len(hosts))
	hostSet := make(map[string]bool, len(hosts))
	everyHost := false
	for _, host := range hosts {
		hostKey := knownRespondersHostKey(host)
		hostKeys = append(hostKeys, hostKey)
		hostSet[hostKey] = true
		everyHost = everyHost || host == "*"
	}
	c.evictKnownResponders(hostKeys, func() {
		c.knownResponders.DeletePredicate(func(key string) bool {
			dest := subjectDestSegment(key)
			if !everyHost && !hostSet[dest] {
				return false
			}
			c.LogDebug(c.Lifetime(), "Invalidating known responders cache", "host", unescapeHostname(dest))
			return true
		})
	})
	return nil
}
