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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
)

// The states of a replica of the cache.
const (
	statePending = "pending" // Announced and waiting for its members' answers; serves and accepts nothing
	stateActive  = "active"  // Serves and accepts the keys it owns
	stateLeaving = "leaving" // Closing; holds nothing and refuses writes
	stateClosed  = "closed"  // Off the bus
)

// protocolVersion is the version of the peer protocol, carried by every message and every answer with peer info. A
// replica does not act on a message or an answer of a later version.
const protocolVersion = 2

// lastAttempt numbers the announces of every cache in the process, so that a later announce under a replica ID always
// carries a higher attempt, including that of a cache created again under the same name on the same connector.
var lastAttempt atomic.Uint64

// nextAttempt returns a new attempt number, higher than any returned before in this process.
func nextAttempt() uint64 {
	return lastAttempt.Add(1)
}

// timing holds the delays of the membership protocol.
type timing struct {
	retry    time.Duration // Between a joiner's repeated announces while the views disagree
	probe    time.Duration // Between a missed ping and the addressed probe that confirms it
	settle   time.Duration // Between activating and the rediscovery that follows
	fallback time.Duration // Budget of the invalidation and reset prompt that follow a failed write
	minWrite time.Duration // Least budget a write gets once it is sent
}

// defaultTiming holds the default delays of the membership protocol.
var defaultTiming = timing{
	retry:    time.Second,
	probe:    2 * time.Second,
	settle:   3 * time.Second,
	fallback: 2 * time.Second,
	minWrite: time.Second,
}

// delays returns the delays of the membership protocol.
func (c *Cache) delays() timing {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return c.timing
}

// ownerOfIn returns the ID of the member that owns the key under rendezvous (HRW) hashing: the one
// whose hash of (key, memberID) is the largest. Returns "" when the set is empty.
func ownerOfIn(key string, members []string) string {
	switch len(members) {
	case 0:
		return ""
	case 1:
		return members[0]
	}
	longest := 0
	for _, id := range members {
		longest = max(longest, len(id))
	}
	var scratch [256]byte
	buf := scratch[:0]
	if len(key)+1+longest > len(scratch) {
		buf = make([]byte, 0, len(key)+1+longest)
	}
	buf = append(buf, key...)
	buf = append(buf, 0)
	n := len(buf)
	var owner string
	var best [sha256.Size]byte
	for i, id := range members {
		buf = append(buf[:n], id...)
		sum := sha256.Sum256(buf)
		if i == 0 || bytes.Compare(sum[:], best[:]) > 0 {
			best = sum
			owner = id
		}
	}
	return owner
}

// outranks reports whether member a's rendezvous hash of the key beats member b's.
func outranks(key, a, b string) bool {
	var scratch [256]byte
	buf := scratch[:0]
	if len(key)+1+max(len(a), len(b)) > len(scratch) {
		buf = make([]byte, 0, len(key)+1+max(len(a), len(b)))
	}
	buf = append(buf, key...)
	buf = append(buf, 0)
	n := len(buf)
	sumA := sha256.Sum256(append(buf[:n], a...))
	sumB := sha256.Sum256(append(buf[:n], b...))
	return bytes.Compare(sumA[:], sumB[:]) > 0
}

// digestOf returns a digest of a view, so that two replicas can tell whether their views agree without sending them.
func digestOf(members map[string]uint64) string {
	ids := slices.Sorted(maps.Keys(members))
	h := sha256.New()
	for _, id := range ids {
		h.Write([]byte(id))
		h.Write([]byte{':'})
		h.Write([]byte(strconv.FormatUint(members[id], 10)))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// setMemberLocked records a member at an attempt, unless a later attempt of it is already known.
// A newer attempt starts with an empty shard. Caller holds c.mux for writing.
func (c *Cache) setMemberLocked(id string, attempt uint64) {
	known, ok := c.members[id]
	if ok && known >= attempt {
		return
	}
	c.members[id] = attempt
	if !ok {
		c.memberIDs = append(c.memberIDs, id)
		slices.Sort(c.memberIDs)
	}
	c.digest = digestOf(c.members)
}

// goodbye is the attempt that a member said goodbye at, and when.
type goodbye struct {
	attempt uint64
	at      time.Time
}

// removeMemberLocked removes a member from the view, so a later answer or announce of the member still counts. Caller
// holds c.mux for writing.
func (c *Cache) removeMemberLocked(id string) {
	delete(c.members, id)
	c.memberIDs = slices.DeleteFunc(c.memberIDs, func(m string) bool { return m == id })
	c.digest = digestOf(c.members)
}

// dropMemberLocked removes a member that failed its probes, if it is still known at the given attempt. The member may
// be alive, so it is remembered as dropped, and comes back only with a join that clears the cache. Caller holds c.mux
// for writing.
func (c *Cache) dropMemberLocked(id string, attempt uint64) (dropped bool) {
	known, ok := c.members[id]
	if !ok || known != attempt || id == c.svc.ID() {
		return false
	}
	c.removeMemberLocked(id)
	c.dropped[id] = attempt
	return true
}

// saidGoodbyeLocked reports whether a member said goodbye at the given attempt or a later one. Caller holds c.mux.
func (c *Cache) saidGoodbyeLocked(id string, attempt uint64) bool {
	g, ok := c.goodbyes[id]
	return ok && attempt <= g.attempt
}

// resetLocked clears the local shard and starts a new attempt as a pending joiner. Caller holds c.mux for writing.
func (c *Cache) resetLocked() (attempt uint64) {
	if c.joinCancel != nil {
		c.joinCancel()
		c.joinCancel = nil
	}
	c.revisions.raiseAll(c.localCache.Clear)
	self := c.svc.ID()
	maps.Copy(c.known, c.members)
	c.attempt = nextAttempt()
	c.state = statePending
	c.members = map[string]uint64{self: c.attempt}
	c.memberIDs = []string{self}
	c.digest = digestOf(c.members)
	c.activated = make(chan struct{})
	return c.attempt
}

// reset clears the local shard and announces this replica again under a new attempt, unless it is no longer on the
// attempt that the reason for the reset was found on. With rejoin, the announce makes every member clear its shard
// before answering, which clears the whole cache.
func (c *Cache) reset(ctx context.Context, observed uint64, rejoin bool, reason string) {
	c.mux.Lock()
	if c.attempt != observed || c.state == stateLeaving || c.state == stateClosed {
		c.mux.Unlock()
		return
	}
	attempt := c.resetLocked()
	c.mux.Unlock()
	c.svc.LogInfo(ctx, "Cache resetting",
		"reason", reason,
		"rejoin", rejoin,
		"attempt", attempt,
	)
	c.startJoin(attempt, rejoin)
}

// goBackground runs f on a goroutine that Close waits for, unless the cache is already closed.
func (c *Cache) goBackground(f func()) {
	c.mux.Lock()
	if c.state == stateClosed {
		c.mux.Unlock()
		return
	}
	c.background.Add(1)
	c.mux.Unlock()
	go func() {
		defer c.background.Done()
		f()
	}()
}

// startJoin runs the join of an attempt in the background, replacing the join of an earlier attempt.
func (c *Cache) startJoin(attempt uint64, clear bool) {
	ctx, cancel := context.WithCancel(c.lifetime)
	c.mux.Lock()
	if c.attempt != attempt || c.state != statePending {
		c.mux.Unlock()
		cancel()
		return
	}
	if c.joinCancel != nil {
		c.joinCancel()
	}
	c.joinCancel = cancel
	c.mux.Unlock()
	c.goBackground(func() {
		defer cancel()
		c.join(ctx, attempt, clear)
	})
}

// silentRepeats is how many repeats a member of a joiner's view may leave unanswered before the joiner drops it.
const silentRepeats = 2

// deploymentTesting is the name of the deployment of a testing app, as the connector names it.
const deploymentTesting = "TESTING"

// join announces this replica and activates it once its peers agree with it on the view: every member in its view has
// answered this attempt's announce, and every answer carries the digest of the joiner's own view. A member answers
// only once it has dropped the keys that move to this replica, or its whole shard if clear is set. While the views
// disagree, the joiner repeats the announce, by broadcast, a short while later. A repeat carries the joiner's digest,
// and a member whose view differs rediscovers its peers, so that a member that others still list after a crash is
// removed, and a member whose answer went unheard is heard. A member of the joiner's own view that leaves a few
// broadcasts unanswered is taken to be gone and removed from it, as a broadcast takes a silent member to be gone. A
// joiner never activates while an answer reports another view, and keeps repeating instead. Answers from members known
// to have said goodbye are ignored. A join that is refused, or that hears from a member this replica had dropped,
// starts over as one that clears the cache.
//
// A join that heard from no peer, or dropped a silent member, may have left a live replica out, so outside a testing
// app it rediscovers a few seconds after it activates.
func (c *Cache) join(ctx context.Context, attempt uint64, clear bool) {
	self := c.svc.ID()
	round := 0
	heard := map[string]int{}      // The round of each member's latest answer
	found := map[string]int{}      // The round of the tally that first found each member that has not answered
	digests := map[string]string{} // The view digest in each member's latest answer
	q := url.Values{}
	q.Set("do", "announce")
	q.Set("att", strconv.FormatUint(attempt, 10))
	q.Set("st", statePending)
	q.Set("ver", strconv.Itoa(protocolVersion))
	if clear {
		q.Set("clear", "true")
	}
	split := false // This replica and a peer that is alive have been apart
	absorb := func(res *http.Response) {
		if res.StatusCode == http.StatusConflict && res.Header.Get(refusedHeader) == refusedEnded {
			split = true
			return
		}
		from := frame.Of(res).FromID()
		info, ok := readPeerInfo(res)
		if from == "" || !ok || info.Echo != attempt {
			return
		}
		if from == self {
			return
		}
		c.mux.Lock()
		gone := c.saidGoodbyeLocked(from, info.Attempt)
		if !gone && c.attempt == attempt && info.Attempt >= c.members[from] {
			if clear {
				delete(c.dropped, from) // It has cleared its shard
			} else if c.dropped[from] > 0 {
				split = true
			}
			c.setMemberLocked(from, info.Attempt)
		}
		c.mux.Unlock()
		if !gone {
			heard[from] = round
			digests[from] = info.Digest
		}
	}
	// tally takes a member of the view that has left the last few broadcasts unanswered to be gone, and removes it from
	// the view. It then reports whether a member in the view last answered with a view other than the joiner's, and
	// whether a member in the view has not answered yet. It changes nothing, and reports that the join is over, once a
	// reset has started another attempt.
	tally := func() (conflict bool, silent bool, dropped bool, over bool) {
		c.mux.Lock()
		defer c.mux.Unlock()
		if c.attempt != attempt || c.state != statePending {
			return false, false, false, true
		}
		for id := range c.members {
			if id == self {
				continue
			}
			last, ok := heard[id]
			if !ok {
				// A member that announced while this round's broadcast was out had no chance to answer it
				first, seen := found[id]
				if !seen {
					first = round
					found[id] = round
				}
				last = first - 1
			}
			switch {
			case round-last > silentRepeats:
				c.known[id] = c.members[id]
				c.removeMemberLocked(id)
				delete(heard, id)
				delete(found, id)
				delete(digests, id)
				dropped = true
			case !ok:
				silent = true
			}
		}
		for id, d := range digests {
			_, member := c.members[id]
			if member && d != c.digest {
				conflict = true
			}
		}
		return conflict, silent, dropped, false
	}

	alone := false
	droppedAny := false
	for ; ; round++ {
		if round > 0 {
			// The first repeat goes out within a few milliseconds, since replicas that start together disagree at
			// first, and the jitter keeps their repeats from crossing each other
			delay := c.delays().retry
			if round == 1 {
				delay = time.Duration(1+rand.IntN(5)) * time.Millisecond
			}
			err := sleep(ctx, delay)
			if err != nil {
				return
			}
			c.mux.RLock()
			q.Set("dig", c.digest)
			c.mux.RUnlock()
		}
		for r := range c.publish(ctx, pub.POST(c.basePath+"/all?"+q.Encode())) {
			res, err := r.Get()
			if err == nil {
				absorb(res)
			}
		}
		if ctx.Err() != nil {
			return
		}
		c.seams.Checkpoint(c.lifetime, checkpointBeforeTally)
		if split {
			c.reset(ctx, attempt, true, "apart from a live peer")
			return
		}
		if round == 0 {
			alone = len(heard) == 0
		}
		// A joiner never activates beside a member that reports another view, since one of the two would be left out
		// of the other's, and keeps repeating instead
		conflict, silent, dropped, over := tally()
		if over {
			return
		}
		droppedAny = droppedAny || dropped
		if !conflict && !silent {
			c.activate(ctx, attempt, alone || droppedAny)
			return
		}
	}
}

// activate makes a pending replica active, if it is still on the given attempt. A replica whose join may have left
// a live replica out rediscovers a few seconds later. A replica that activates alone, outside a testing app, rejoins
// if a peer joins it within two ping intervals, since the two may both have activated alone.
func (c *Cache) activate(ctx context.Context, attempt uint64, suspect bool) {
	c.mux.Lock()
	if c.attempt != attempt || c.state != statePending {
		c.mux.Unlock()
		return
	}
	c.state = stateActive
	for id, a := range c.known {
		_, member := c.members[id]
		if !member && !c.saidGoodbyeLocked(id, a) {
			c.dropped[id] = a // It may be alive, and accept writes that this replica does not hear of
		}
	}
	clear(c.known)
	activated := c.activated
	c.joinCancel = nil
	members := len(c.members)
	c.soloUntil = time.Time{}
	if members == 1 && c.svc.Deployment() != deploymentTesting {
		c.soloUntil = time.Now().Add(2 * c.pingInterval)
	}
	c.mux.Unlock()
	c.svc.LogDebug(ctx, "Cache activated",
		"attempt", attempt,
		"members", members,
	)
	close(activated)
	// Every replica of a testing app shares one transport, where no replica can be left out this way
	if !suspect || c.svc.Deployment() == deploymentTesting {
		return
	}
	c.goBackground(func() {
		err := sleep(c.lifetime, c.delays().settle)
		if err == nil {
			c.triggerDiscover()
		}
	})
}

// pingLoop rediscovers peers on every ping interval, or promptly when triggered, until the cache is closed.
// A change of the ping interval re-arms the timer.
func (c *Cache) pingLoop(ctx context.Context) {
	defer close(c.loopDone)
	t := time.NewTimer(c.PingInterval())
	defer t.Stop()
	for {
		discover := false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			discover = true
		case <-c.discoverNow:
			discover = true
		case <-c.pingReset:
		}
		// Check again, since select picks at random when the cancellation is ready too
		if ctx.Err() != nil {
			return
		}
		if discover {
			c.discoverPeers(ctx)
		}
		c.recordShard(ctx)
		t.Reset(c.PingInterval())
	}
}

// triggerDiscover asks the discovery loop to rediscover the peers at once instead of waiting for the next interval.
// The signal is coalesced, so a burst of triggers queues at most one rediscovery.
func (c *Cache) triggerDiscover() {
	select {
	case c.discoverNow <- struct{}{}:
	default:
	}
}

// discoverPeers pings every replica and compares their member lists with this replica's. A replica that a peer no
// longer lists rejoins. A peer that this replica does not list is prompted to rejoin. A member that does not answer is
// probed again after a delay, and dropped if it fails that too. Before the ping, it forgets the goodbyes older than two
// ping intervals.
func (c *Cache) discoverPeers(ctx context.Context) {
	c.seams.Checkpoint(ctx, checkpointBeforeDiscover)
	self := c.svc.ID()
	c.mux.Lock()
	if c.state != stateActive {
		c.mux.Unlock()
		return
	}
	horizon := time.Now().Add(-2 * c.pingInterval)
	for id, g := range c.goodbyes {
		if g.at.Before(horizon) {
			delete(c.goodbyes, id)
		}
	}
	c.mux.Unlock()

	c.mux.RLock()
	view := maps.Clone(c.members)
	attempt := c.attempt
	q := c.queryLocked("ping")
	c.mux.RUnlock()

	answers := map[string]peerInfo{}
	for r := range c.publish(ctx, pub.GET(c.basePath+"/all?"+q.Encode())) {
		res, err := r.Get()
		if err != nil {
			continue
		}
		from := frame.Of(res).FromID()
		info, ok := readPeerInfo(res)
		if from != "" && ok {
			answers[from] = info
		}
	}
	if ctx.Err() != nil {
		return
	}
	for id, info := range answers {
		// An answer without members comes from a peer whose view is this replica's
		if id == self || info.State != stateActive || info.Members == nil {
			continue
		}
		// A rejoin clears the whole cache, so check that the disagreement still stands: either replica may have reset
		// and rejoined since the view was taken
		c.mux.RLock()
		resetSince := c.attempt != attempt
		known := c.members[id]
		c.mux.RUnlock()
		if resetSince {
			return
		}
		if info.Members[self] < attempt {
			c.reset(ctx, attempt, true, "a peer does not list this replica")
			return
		}
		if known < info.Attempt {
			c.promptReset(ctx, id, info.Attempt, true)
		}
	}

	var silent []string
	for id := range view {
		if _, ok := answers[id]; !ok && id != self {
			silent = append(silent, id)
		}
	}
	if len(silent) > 0 {
		err := sleep(ctx, c.delays().probe)
		if err != nil {
			return
		}
		for _, id := range silent {
			_, err := c.request(ctx, pub.GET(c.ownerURL(id)+"/one?"+q.Encode()))
			if err == nil {
				continue
			}
			if ctx.Err() != nil {
				return // The cache is closing, which says nothing of the member
			}
			c.mux.Lock()
			dropped := c.dropMemberLocked(id, view[id])
			members := len(c.members)
			c.mux.Unlock()
			if dropped {
				c.svc.LogDebug(ctx, "Cache member dropped",
					"id", id,
					"members", members,
				)
			}
		}
	}
}

// promptReset asks a replica to reset its given attempt, and to rejoin if so asked, and reports whether it confirmed
// that the attempt ended. A replica that does not understand the prompt answers it with another status than 200.
func (c *Cache) promptReset(ctx context.Context, id string, attempt uint64, rejoin bool) bool {
	c.mux.RLock()
	q := c.queryLocked("reset")
	c.mux.RUnlock()
	q.Set("to", strconv.FormatUint(attempt, 10))
	if rejoin {
		q.Set("rejoin", "true")
	}
	res, err := c.request(ctx, pub.POST(c.ownerURL(id)+"/one?"+q.Encode()))
	return err == nil && res.StatusCode == http.StatusOK
}

// sleep waits for the duration, or until ctx is done, in which case it returns ctx's error.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
