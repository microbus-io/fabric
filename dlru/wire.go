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

package dlru

import (
	"context"
	"encoding/json/v2"
	"io"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/lru"
	"github.com/microbus-io/fabric/pub"
)

// refusedHeader names the reason a recipient refused a request.
const refusedHeader = "Dlru-Refused"

// revisionHeader has the revision of a key that was not found.
const revisionHeader = "Dlru-Revision"

// The reasons a recipient refuses a request.
const (
	refusedPending = "pending" // The recipient is a pending joiner
	refusedLeaving = "leaving" // The recipient is leaving
	refusedRoute   = "route"   // The recipient does not own the key in its view
	refusedAttempt = "attempt" // The write names an attempt other than the recipient's current one
	refusedUnknown = "unknown" // The sender is not on the recipient's list
	refusedEnded   = "ended"   // The announce names an attempt that has ended, or the recipient dropped its sender
	refusedExpired = "expired" // The write reached the recipient after its sender stopped waiting for it
)

// peerInfo describes a replica in its answers to announces, pings and broadcasts. The replica's ID is the answer's
// sender. Its view's members are included only when the request's digest differs from the view's.
type peerInfo struct {
	Attempt uint64            `json:"attempt"`
	State   string            `json:"state"`
	Digest  string            `json:"digest"`
	Members map[string]uint64 `json:"members,omitzero"`
	Echo    uint64            `json:"echo,omitzero"`
	Version int               `json:"version,omitzero"`
}

// readPeerInfo decodes the peer info in an answer, unless it is of a later protocol version.
func readPeerInfo(res *http.Response) (info peerInfo, ok bool) {
	if res.StatusCode != http.StatusOK || res.Body == nil {
		return info, false
	}
	err := json.UnmarshalRead(res.Body, &info)
	return info, err == nil && info.Version <= protocolVersion
}

// writePeerInfo answers with this replica's peer info, echoing an announce's attempt if not zero. It includes the
// view's members if the sender's digest is given and differs from this replica's.
func (c *Cache) writePeerInfo(w http.ResponseWriter, echo uint64, senderDigest string) error {
	c.mux.RLock()
	info := peerInfo{
		Attempt: c.attempt,
		State:   c.state,
		Digest:  c.digest,
		Echo:    echo,
		Version: protocolVersion,
	}
	if senderDigest != "" && senderDigest != c.digest {
		info.Members = maps.Clone(c.members)
	}
	c.mux.RUnlock()
	body, err := json.Marshal(info)
	if err != nil {
		return errors.Trace(err)
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(body)
	return errors.Trace(err)
}

// queryLocked returns the query arguments of a request for an action, stamped with this replica's attempt, state
// and the digest of its view. Caller holds c.mux.
func (c *Cache) queryLocked(action string) url.Values {
	q := url.Values{}
	q.Set("do", action)
	q.Set("att", strconv.FormatUint(c.attempt, 10))
	q.Set("st", c.state)
	q.Set("dig", c.digest)
	q.Set("ver", strconv.Itoa(protocolVersion))
	return q
}

// senderOf returns the ID, attempt and state of the replica that sent a request.
func senderOf(r *http.Request) (id string, attempt uint64, state string) {
	id = frame.Of(r).FromID()
	attempt, _ = strconv.ParseUint(r.URL.Query().Get("att"), 10, 64)
	state = r.URL.Query().Get("st")
	return id, attempt, state
}

// ownerURL inserts the owner's direct-addressing segment as the first hostname segment of the base
// path. A peer ID already carries the "id-" prefix, so it is used as-is, after the URL scheme.
func (c *Cache) ownerURL(owner string) string {
	return strings.Replace(c.basePath, "https://", "https://"+owner+".", 1)
}

// ownFrame returns a context for a message of the cache to its peers, which carries nothing of the request that the
// cache is used in: not the actor, whose token may have expired, nor the baggage or the call depth.
func ownFrame(ctx context.Context) context.Context {
	return frame.ContextWithFrameOf(ctx, http.Header{})
}

// request sends an addressed membership message, such as an announce, a ping or a reset prompt, on the fallback
// budget.
func (c *Cache) request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, c.delays().fallback)
	defer cancel()
	return c.svc.Request(ownFrame(ctx), opts...)
}

// publish broadcasts a membership message, such as an announce or a ping, on the fallback budget.
func (c *Cache) publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	return func(yield func(*pub.Response) bool) {
		ctx, cancel := context.WithTimeout(ctx, c.delays().fallback)
		defer cancel()
		for r := range c.svc.Publish(ownFrame(ctx), opts...) {
			if !yield(r) {
				return
			}
		}
	}
}

// detached returns a context that keeps the values of ctx but not its cancellation, bounded by what remains of
// ctx's deadline, and by at least the given minimum.
func detached(ctx context.Context, minimum time.Duration) (context.Context, context.CancelFunc) {
	budget := minimum
	deadline, ok := ctx.Deadline()
	if ok {
		budget = max(time.Until(deadline), minimum)
	}
	return context.WithTimeout(context.WithoutCancel(ctx), budget)
}

// broadcast sends a cache action to every replica and collects their answers. A member of this replica's view that
// does not answer is taken to be gone, and this replica rediscovers. It returns an error if a replica answered with
// an error or did not understand the action, or the broadcast could not be sent.
func (c *Cache) broadcast(ctx context.Context, method string, q url.Values) error {
	c.mux.RLock()
	maps.Copy(q, c.queryLocked(q.Get("do")))
	silent := maps.Clone(c.members)
	c.mux.RUnlock()
	q.Del("dig") // No member lists in the answers
	failed := 0
	for r := range c.svc.Publish(ownFrame(ctx), pub.Method(method), pub.URL(c.basePath+"/all?"+q.Encode())) {
		res, err := r.Get()
		if err != nil {
			failed++
			continue
		}
		delete(silent, frame.Of(res).FromID())
		if res.StatusCode != http.StatusOK {
			failed++
		}
	}
	if len(silent) > 0 {
		c.triggerDiscover()
	}
	if failed > 0 {
		return errors.New("cache broadcast '%s' failed at %d replicas", q.Get("do"), failed)
	}
	return nil
}

// handle dispatches a request to the action named by the "do" query argument. Both of the cache's subscriptions
// lead here: the broadcast one reached by every replica, and the addressed one reached through the "id-" prefix.
// An unknown action is logged as a warning and answered with 501, as is a message of a later protocol version.
func (c *Cache) handle(w http.ResponseWriter, r *http.Request) error {
	// Ignore messages from other hosts
	if frame.Of(r).FromHost() != c.svc.Hostname() {
		return errors.New("foreign host '%s'", frame.Of(r).FromHost(), http.StatusForbidden)
	}
	if c.seams.IsFault(faultMute) {
		return errors.New("muted")
	}
	ver, _ := strconv.Atoi(r.URL.Query().Get("ver"))
	if ver > protocolVersion {
		w.WriteHeader(http.StatusNotImplemented)
		return nil
	}
	switch r.URL.Query().Get("do") {
	case "announce":
		return c.handleAnnounce(w, r)
	case "goodbye":
		return c.handleGoodbye(w, r)
	case "ping":
		return c.writePeerInfo(w, 0, r.URL.Query().Get("dig"))
	case "reset":
		return c.handleReset(r)
	case "invalidate":
		return c.handleInvalidate(w, r)
	case "clear":
		c.revisions.raiseAll(c.localCache.Clear)
		return c.writePeerInfo(w, 0, r.URL.Query().Get("dig"))
	case "deletePredicate":
		return c.handleDeletePredicate(w, r)
	case "weight":
		w.Write([]byte(strconv.Itoa(c.localCache.Weight())))
		return nil
	case "len":
		w.Write([]byte(strconv.Itoa(c.localCache.Len())))
		return nil
	case "store", "delete":
		return c.handleWrite(w, r)
	case "load":
		return c.handleLoad(w, r)
	default:
		c.svc.LogWarn(r.Context(), "Unknown cache action", "action", r.URL.Query().Get("do"), "path", r.URL.Path)
		w.WriteHeader(http.StatusNotImplemented)
		return nil
	}
}

// handleAnnounce adds a joiner, drops the keys that move to it, or the whole shard if the announce asks to clear it,
// and answers. A replica that is leaving refuses it, so that a joiner that missed its goodbye does not take it into its
// view. An announce of an attempt earlier than the joiner's latest known one, or of an attempt that has since said
// goodbye, changes nothing and is refused, and so is one of a dropped member that does not clear the cache. A repeated
// announce is only answered, and makes this replica rediscover if its view differs from the joiner's. The first
// joiner of a replica that recently activated alone makes that replica rejoin, since both may have activated alone.
func (c *Cache) handleAnnounce(w http.ResponseWriter, r *http.Request) error {
	from, attempt, _ := senderOf(r)
	if from == "" || attempt == 0 {
		return errors.New("invalid announce", http.StatusBadRequest)
	}
	clear := r.URL.Query().Get("clear") == "true"
	self := c.svc.ID()
	c.seams.Checkpoint(c.lifetime, checkpointAnnounceReceived)
	if from != self {
		c.mux.Lock()
		if c.state == stateLeaving || c.state == stateClosed {
			c.mux.Unlock()
			c.refuse(w, refusedLeaving)
			return nil
		}
		added := attempt >= c.members[from] && !c.saidGoodbyeLocked(from, attempt) &&
			(c.dropped[from] == 0 || clear && attempt > c.dropped[from])
		repeat := added && c.members[from] == attempt
		split := false
		disagree := false
		if repeat {
			// The keys that move to the joiner were dropped when its first announce was handled
			dig := r.URL.Query().Get("dig")
			disagree = dig != "" && dig != c.digest
		} else if added {
			c.setMemberLocked(from, attempt)
			if clear {
				delete(c.dropped, from)
				c.revisions.raiseAll(c.localCache.Clear)
			} else {
				c.revisions.raiseAll(func() { // The keys that move to the joiner may come back
					c.localCache.DeletePredicate(func(key string) bool {
						return outranks(key, from, self)
					})
				})
			}
			split = c.state == stateActive && time.Now().Before(c.soloUntil)
			if split {
				c.soloUntil = time.Time{}
			}
		}
		own := c.attempt
		c.mux.Unlock()
		if !added {
			c.refuse(w, refusedEnded)
			return nil
		}
		if split {
			c.goBackground(func() {
				c.reset(c.lifetime, own, true, "a peer joined soon after this replica activated alone")
			})
		}
		if disagree {
			c.triggerDiscover()
		}
	}
	return c.writePeerInfo(w, attempt, "")
}

// handleGoodbye removes a departing member, if the goodbye names its latest known attempt or a later one. A goodbye
// from a member that is no longer in the view, such as one dropped for failing its probes, is recorded too, as it
// confirms that the member's attempt ended.
func (c *Cache) handleGoodbye(w http.ResponseWriter, r *http.Request) error {
	from, attempt, _ := senderOf(r)
	c.seams.Checkpoint(c.lifetime, checkpointGoodbyeReceived)
	c.mux.Lock()
	if from != "" && from != c.svc.ID() && attempt >= c.members[from] && !c.saidGoodbyeLocked(from, attempt) {
		c.removeMemberLocked(from)
		c.goodbyes[from] = goodbye{attempt: attempt, at: time.Now()}
		if attempt >= c.dropped[from] {
			delete(c.dropped, from)
		}
	}
	c.mux.Unlock()
	return c.writePeerInfo(w, 0, r.URL.Query().Get("dig"))
}

// handleReset resets this replica if the prompt names its current attempt, and rejoins if asked to. A prompt that
// names an earlier attempt finds that attempt already fenced, and is answered as done.
func (c *Cache) handleReset(r *http.Request) error {
	to, err := strconv.ParseUint(r.URL.Query().Get("to"), 10, 64)
	if err != nil {
		return errors.New("invalid attempt", http.StatusBadRequest)
	}
	c.reset(r.Context(), to, r.URL.Query().Get("rejoin") == "true", "prompted")
	return nil
}

// handleInvalidate deletes a key from the local shard.
func (c *Cache) handleInvalidate(w http.ResponseWriter, r *http.Request) error {
	key := r.URL.Query().Get("key")
	if key == "" {
		return errors.New("missing key", http.StatusBadRequest)
	}
	c.deleteLocal(key)
	return c.writePeerInfo(w, 0, r.URL.Query().Get("dig"))
}

// handleDeletePredicate deletes the local keys that match a prefix or a substring. It walks all keys, so it is
// O(N) per replica; reserve it for cache-invalidation events.
func (c *Cache) handleDeletePredicate(w http.ResponseWriter, r *http.Request) error {
	prefix := r.URL.Query().Get("prefix")
	contains := r.URL.Query().Get("contains")
	if prefix == "" && contains == "" {
		return errors.New("missing prefix or contains", http.StatusBadRequest)
	}
	match := func(key string) bool {
		if prefix != "" {
			return strings.HasPrefix(key, prefix)
		}
		return strings.Contains(key, contains)
	}
	c.mux.Lock() // A computed value is stored under the read lock, so either it is deleted below or its run is detached
	c.supersede(match)
	c.mux.Unlock()
	c.localCache.DeletePredicate(match)
	return c.writePeerInfo(w, 0, r.URL.Query().Get("dig"))
}

// refusalLocked returns why this replica refuses a request for the key from the given sender, or "" if it accepts
// it. Caller holds c.mux.
func (c *Cache) refusalLocked(key string, from string, attempt uint64, state string) string {
	switch {
	case c.state == statePending:
		return refusedPending
	case c.state != stateActive:
		return refusedLeaving
	case ownerOfIn(key, c.memberIDs) != c.svc.ID():
		return refusedRoute
	case state != statePending && c.members[from] < attempt:
		return refusedUnknown
	}
	return ""
}

// refuse answers a refused request, and rediscovers if the refusal shows that a view is behind.
func (c *Cache) refuse(w http.ResponseWriter, reason string) {
	if reason == refusedRoute || reason == refusedAttempt || reason == refusedUnknown {
		c.triggerDiscover()
	}
	w.Header().Set(refusedHeader, reason)
	w.WriteHeader(http.StatusConflict)
}

// readBody reads a body of a known length into a buffer of that size, or one of an unknown length, which is not
// positive.
func readBody(body io.Reader, length int64) ([]byte, error) {
	if length <= 0 {
		value, err := io.ReadAll(body)
		if err != nil {
			return nil, errors.Trace(err)
		}
		return slices.Clone(value), nil // Without the spare room of the buffer
	}
	value := make([]byte, length)
	_, err := io.ReadFull(body, value)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return value, nil
}

// handleWrite applies a store or delete addressed to this replica as the key's owner, if it is active, owns the key,
// the write names its current attempt, and its sender is still waiting for it. It refuses it otherwise.
func (c *Cache) handleWrite(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	key := q.Get("key")
	if key == "" {
		return errors.New("missing key", http.StatusBadRequest)
	}
	to, err := strconv.ParseUint(q.Get("to"), 10, 64)
	if err != nil {
		return errors.New("invalid attempt", http.StatusBadRequest)
	}
	store := q.Get("do") == "store"
	var value []byte
	if store {
		value, err = readBody(r.Body, r.ContentLength)
		if err != nil {
			return errors.Trace(err)
		}
	}
	c.seams.Checkpoint(c.lifetime, checkpointWriteReceived)
	from, attempt, state := senderOf(r)
	c.mux.RLock()
	reason := c.refusalLocked(key, from, attempt, state)
	if reason == "" && to != c.attempt {
		reason = refusedAttempt
	}
	if reason == "" && r.Context().Err() != nil {
		reason = refusedExpired
	}
	if reason == "" {
		if store {
			rev, _ := strconv.ParseUint(q.Get("rev"), 10, 64)
			c.storeLocal(strings.Clone(key), value, rev) // The key is a part of the query string
		} else {
			c.deleteLocal(key)
		}
	}
	c.mux.RUnlock()
	if reason != "" {
		c.refuse(w, reason)
	}
	return nil
}

// handleLoad returns an element held by this replica as the key's owner, answering 404 if it is absent. A replica
// that would refuse a write to the key refuses the load too.
func (c *Cache) handleLoad(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	key := q.Get("key")
	if key == "" {
		return errors.New("missing key", http.StatusBadRequest)
	}
	bump := q.Get("bump") != "false"
	ttl := c.MaxAge()
	s := q.Get("ttl")
	if s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return errors.New("invalid ttl", http.StatusBadRequest)
		}
		ttl = d
	}
	from, attempt, state := senderOf(r)
	c.mux.RLock()
	reason := c.refusalLocked(key, from, attempt, state)
	var value []byte
	var ok bool
	var rev uint64
	if reason == "" {
		rev = c.revisions.at(key)
		value, ok = c.localCache.Load(key, lru.Bump(bump), lru.MaxAge(ttl))
	}
	c.mux.RUnlock()
	if reason != "" {
		c.refuse(w, reason)
		return nil
	}
	if !ok {
		w.Header().Set(revisionHeader, strconv.FormatUint(rev, 10))
		w.WriteHeader(http.StatusNotFound)
		return nil
	}
	_, err := w.Write(value)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}
