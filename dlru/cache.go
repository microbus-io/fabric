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
	"hash/maphash"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/lru"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/seamster"
)

// brotliMagicWord prefixes a brotli-compressed value so compressed and uncompressed values coexist.
var brotliMagicWord = []byte{0x91, 0x19, 0x62, 0x66}

// Service is an interface abstraction of a microservice used by the distributed cache.
// The connector implements this interface.
type Service interface {
	service.PublisherSubscriber
	service.Identifier
	service.Logger
	service.Meter
}

// faultSkipGoodbye, when armed, makes Close skip its goodbye, so its peers must find out by rediscovery that it left.
const faultSkipGoodbye = "skipGoodbye"

// faultMute, when armed, makes the cache's handler fail every request it receives, as a replica that stalled would.
const faultMute = "mute"

// checkpointAnnounceReceived fires when a member receives an announce, before it adds the joiner.
const checkpointAnnounceReceived = "announceReceived"

// checkpointGoodbyeReceived fires when a member receives a goodbye, before it removes the leaver.
const checkpointGoodbyeReceived = "goodbyeReceived"

// checkpointBeforeTally fires when a joiner has heard the answers to an announce, before it acts on them.
const checkpointBeforeTally = "beforeTally"

// checkpointWriteReceived fires when an owner receives a store or delete, before it decides to apply it.
const checkpointWriteReceived = "writeReceived"

// checkpointBeforeSend fires before a store or delete is sent to the key's owner.
const checkpointBeforeSend = "beforeSend"

// checkpointBeforeDiscover fires when a rediscovery starts, before it prompts or pings any peer.
const checkpointBeforeDiscover = "beforeDiscover"

/*
Cache is a distributed LRU cache sharded among the replicas of a microservice. Each key is held by a single owning
replica, chosen by rendezvous hashing, and every operation on the key is routed to that owner. A key that is empty or
longer than 16KB is an error. Use a hash in place of a longer key.

A microservice creates its cache with NewDistribCache in OnStartup, and closes it in OnShutdown:

	func (svc *Service) OnStartup(ctx context.Context) (err error) {
		svc.cache, err = svc.NewDistribCache(ctx, "Orders", 64<<20, time.Hour)
		return errors.Trace(err)
	}

	func (svc *Service) OnShutdown(ctx context.Context) (err error) {
		if svc.cache != nil {
			err = svc.cache.Close(ctx)
		}
		return errors.Trace(err)
	}
*/
type Cache struct {
	localCache *lru.Cache[string, []byte]
	name       string
	basePath   string
	svc        Service
	allSubName string
	oneSubName string
	seams      *seamster.Seamster
	hits       atomic.Int64
	misses     atomic.Int64

	mux          sync.RWMutex
	timing       timing
	state        string
	attempt      uint64
	members      map[string]uint64  // Each member's latest known attempt, this replica's included
	memberIDs    []string           // The members' IDs, sorted
	digest       string             // The digest of the members and their attempts
	goodbyes     map[string]goodbye // The members that said goodbye recently
	dropped      map[string]uint64  // The attempts of members that may be alive but are out of the view
	known        map[string]uint64  // The attempts of members known before this replica activates, its earlier views included
	activated    chan struct{}      // Closed when the current attempt activates
	soloUntil    time.Time          // Until when a replica that activated alone takes a joiner as a split
	joinCancel   context.CancelFunc
	pingInterval time.Duration

	discoverNow chan struct{}
	pingReset   chan struct{}
	lifetime    context.Context
	stop        context.CancelFunc
	loopDone    chan struct{}
	background  sync.WaitGroup
	computeMux  sync.Mutex
	computing   map[string]*computation // The run in progress of each key, which later callers join
	revisions   revisions               // The revisions of the keys of this shard
	recordMux   sync.Mutex              // Orders the samples of the gauges, so that a closed cache's zero is the last
}

// nameRule is the form of a cache's name: a letter, then letters or digits.
var nameRule = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)

/*
NewCache starts a new cache for the microservice under the given name. To create the cache of a microservice, call
Connector.NewDistribCache instead, which also sets the limits of the cache. NewCache sets the memory limit of each
replica to 32MB and the max age to 1 hour.

The name must be a letter followed by letters or digits. The cache lives at :127/dcache/<name>, on a port that only
the replicas of the microservice may call, and its subscriptions are named Dcache<Name>All and Dcache<Name>One.
*/
func NewCache(ctx context.Context, svc Service, name string) (*Cache, error) {
	if !nameRule.MatchString(name) {
		return nil, errors.New("invalid cache name '%s', must be a letter followed by letters or digits", name)
	}
	_, underTest := utils.Testing()
	c := &Cache{
		name:         name,
		basePath:     httpx.JoinHostAndPath(svc.Hostname(), ":127/dcache/"+name),
		svc:          svc,
		localCache:   lru.New[string, []byte](32<<20, time.Hour),
		pingInterval: time.Minute,
		discoverNow:  make(chan struct{}, 1),
		pingReset:    make(chan struct{}, 1),
		seams:        seamster.New(underTest),
		timing:       defaultTiming,
		members:      map[string]uint64{},
		goodbyes:     map[string]goodbye{},
		dropped:      map[string]uint64{},
		known:        map[string]uint64{},
		revisions:    revisions{seed: maphash.MakeSeed()},
		computing:    map[string]*computation{},
	}
	err := c.start(ctx)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return c, nil
}

// LocalCache returns the LRU cache that holds this replica's shard of the cache. It is provided mainly for testing.
// Avoid modifying it, since that may result in inconsistencies.
func (c *Cache) LocalCache() *lru.Cache[string, []byte] {
	return c.localCache
}

// SetMaxAge sets the age limit of elements in this replica's shard of the cache, counted from when they were stored.
// Loading an element does not extend its life. By default, the limit also applies to the loads that this replica makes
// from other shards, so set the same limit on every replica. A ttl of zero or less empties the shard and keeps it from
// storing anything.
func (c *Cache) SetMaxAge(ttl time.Duration) error {
	err := c.localCache.SetMaxAge(ttl)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// MaxAge returns the age limit of elements in this replica's shard of the cache, counted from when they were stored.
func (c *Cache) MaxAge() time.Duration {
	return c.localCache.MaxAge()
}

// SetMaxMemory limits the memory used by this replica's shard of the cache, in bytes. An element counts for its key and
// value, and for about 160 bytes more that it takes to keep it. An element larger than the limit is not stored, and
// storing it returns no error. A limit of zero or less empties the shard and keeps it from storing anything.
func (c *Cache) SetMaxMemory(bytes int) error {
	err := c.localCache.SetMaxWeight(bytes)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// SetMaxMemoryMB limits the memory used by this replica's shard of the cache, in megabytes. An element larger than the
// limit is not stored, and storing it returns no error. A limit of zero or less empties the shard and keeps it from
// storing anything.
func (c *Cache) SetMaxMemoryMB(megaBytes int) error {
	err := c.SetMaxMemory(megaBytes << 20)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// MaxMemory returns the memory limit of this replica's shard of the cache, in bytes.
func (c *Cache) MaxMemory() int {
	return c.localCache.MaxWeight()
}

// SetPingInterval sets how often this replica rediscovers its peers, which is every minute by default. The next
// rediscovery is due one new interval after the call. An interval of zero or less is an error.
func (c *Cache) SetPingInterval(interval time.Duration) error {
	if interval <= 0 {
		return errors.New("non-positive interval")
	}
	c.mux.Lock()
	c.pingInterval = interval
	c.mux.Unlock()
	select {
	case c.pingReset <- struct{}{}:
	default:
	}
	return nil
}

// PingInterval returns how often this replica rediscovers its peers.
func (c *Cache) PingInterval() time.Duration {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return c.pingInterval
}

// start registers the cache's two subscriptions, activates them on the bus, and announces this replica. The
// broadcast subscription is a no-queue multicast reached by every peer; the addressed one is reached through the
// "id-" prefix. Both are marked [sub.Manual] so the connector's automatic activation passes skip them, then
// activated here so the cache is reachable from inside OnStartup. It waits for the announce's first round, so a
// replica whose members all answer is active once NewCache returns.
func (c *Cache) start(ctx context.Context) error {
	err := ctx.Err()
	if err != nil {
		return errors.Trace(err) // A join moves keys to this replica, which its peers then drop
	}
	c.allSubName = "Dcache" + strings.ToUpper(c.name[:1]) + c.name[1:] + "All"
	c.oneSubName = "Dcache" + strings.ToUpper(c.name[:1]) + c.name[1:] + "One"
	c.lifetime, c.stop = context.WithCancel(context.Background())
	c.mux.Lock()
	attempt := c.resetLocked()
	activated := c.activated
	c.mux.Unlock()

	err = c.svc.Subscribe(c.allSubName, c.handle,
		sub.At("ANY", c.basePath+"/all"),
		sub.Description("Distributed cache broadcast handler."),
		sub.Web(),
		sub.NoQueue(),
		sub.Manual(),
	)
	if err != nil {
		c.stop()
		return errors.Trace(err)
	}
	err = c.svc.Subscribe(c.oneSubName, c.handle,
		sub.At("ANY", c.basePath+"/one"),
		sub.Description("Distributed cache owner handler."),
		sub.Web(),
		sub.DefaultQueue(),
		sub.Manual(),
	)
	if err != nil {
		_ = c.svc.Unsubscribe(c.allSubName)
		c.stop()
		return errors.Trace(err)
	}
	err = c.svc.ActivateSubscription(c.oneSubName, c.allSubName)
	if err != nil {
		_ = c.svc.Unsubscribe(c.allSubName)
		_ = c.svc.Unsubscribe(c.oneSubName)
		c.stop()
		return errors.Trace(err)
	}

	err = ctx.Err()
	if err != nil {
		_ = c.svc.Unsubscribe(c.allSubName)
		_ = c.svc.Unsubscribe(c.oneSubName)
		c.stop()
		return errors.Trace(err)
	}

	c.loopDone = make(chan struct{})
	go c.pingLoop(c.lifetime)
	c.startJoin(attempt, false)
	t := time.NewTimer(c.delays().retry)
	defer t.Stop()
	select {
	case <-activated:
	case <-t.C:
	case <-ctx.Done():
	}
	c.recordShard(ctx)
	return nil
}

// recordShard records the size of this replica's shard of the cache, labeled with the cache's name, in the gauges
// the connector describes.
func (c *Cache) recordShard(ctx context.Context) {
	c.recordMux.Lock()
	defer c.recordMux.Unlock()
	c.mux.RLock()
	closed := c.state == stateClosed
	c.mux.RUnlock()
	elements, weight := c.localCache.Len(), c.localCache.Weight()
	if closed {
		// A sample taken before the close must not outlast its zero
		elements, weight = 0, 0
	}
	_ = c.svc.RecordGauge(ctx, "microbus_cache_elements", float64(elements), "cache", c.name)
	_ = c.svc.RecordGauge(ctx, "microbus_cache_memory_bytes", float64(weight), "cache", c.name)
}

// Close takes this replica off the cache. It drops the elements in the replica's shard, stops accepting writes,
// announces the departure to the peers, and unsubscribes. The announcement takes at most two seconds, or less if ctx ends
// sooner. If ctx is already done, Close skips the announcement, and the peers find out by rediscovery. Close also waits
// for a rediscovery in flight to end, but no longer than ctx allows. Close returns an error if another call is closing
// the cache, and does nothing once the cache is closed.
func (c *Cache) Close(ctx context.Context) error {
	if c.stop != nil {
		c.stop()
		select {
		case <-c.loopDone:
		case <-ctx.Done():
		}
	}
	c.mux.Lock()
	if c.state == stateClosed {
		c.mux.Unlock()
		return nil
	}
	if c.state == stateLeaving {
		c.mux.Unlock()
		return errors.New("cache '%s' is already closing", c.name)
	}
	if c.joinCancel != nil {
		c.joinCancel()
		c.joinCancel = nil
	}
	c.state = stateLeaving
	c.localCache.Clear()
	q := c.queryLocked("goodbye")
	c.mux.Unlock()

	if ctx.Err() == nil && !c.seams.IsFault(faultSkipGoodbye) {
		for r := range c.publish(ctx, pub.POST(c.basePath+"/all?"+q.Encode())) {
			_, _ = r.Get()
		}
	}

	var lastErr error
	for _, name := range []string{c.allSubName, c.oneSubName} {
		err := c.svc.Unsubscribe(name)
		if err != nil {
			lastErr = errors.Trace(err)
		}
	}
	c.mux.Lock()
	c.state = stateClosed
	c.mux.Unlock()
	done := make(chan struct{})
	go func() {
		c.background.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	c.localCache.Clear()
	c.recordShard(ctx)
	return lastErr
}

// maxKeyLength is the most bytes that a key may have, or the text that a key is matched with.
const maxKeyLength = 16 << 10

// checkKey returns an error if a key is missing or too long.
func checkKey(key string) error {
	if key == "" {
		return errors.New("missing key")
	}
	if len(key) > maxKeyLength {
		return errors.New("key longer than %d bytes", maxKeyLength, http.StatusBadRequest)
	}
	return nil
}

/*
Store puts an element in the cache, at the replica that owns the key.

The owner refuses a store while it is joining or leaving, or if this replica's view of the members is behind. Store then
invalidates the key on every replica instead, as if the element had been evicted.

If the owner does not answer, the outcome of the store is unknown. Store then invalidates the key on every replica, and
asks the owner to reset, which empties the owner's shard and keeps the store from taking effect later. If Store can
confirm neither the reset nor that the owner has left or reset since, it returns an error with the status code 503, and
the store may still take effect.
*/
func (c *Cache) Store(ctx context.Context, key string, value []byte, options ...StoreOption) error {
	err := checkKey(key)
	if err != nil {
		return errors.Trace(err)
	}
	err = c.store(ctx, key, value, nil, options...)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// entryOverhead is about how many bytes of memory an element takes beyond its key and value.
const entryOverhead = 160

// storeLocal puts an element in this replica's shard, which takes over the key and value. If rev is not zero, the value
// was computed, and is ignored if the key is no longer at that revision.
func (c *Cache) storeLocal(key string, value []byte, rev uint64) {
	weight := lru.Weight(len(key) + len(value) + entryOverhead)
	c.revisions.raise(key, rev, func() { c.localCache.Store(key, value, weight) })
}

// deleteLocal deletes an element from this replica's shard.
func (c *Cache) deleteLocal(key string) {
	c.revisions.raise(key, 0, func() { c.localCache.Delete(key) })
}

// store puts an element in the cache. If run is not nil, the value is the result of that computation, and is stored
// only if the key has not been written since the run began.
func (c *Cache) store(ctx context.Context, key string, value []byte, run *computation, options ...StoreOption) error {
	opts := cacheOptions{}
	for _, opt := range options {
		opt(&opts)
	}
	if opts.Compress || bytes.HasPrefix(value, brotliMagicWord) {
		// A value that happens to begin with the magic word would be taken for a compressed one when it is loaded
		compressed, err := compress(value)
		if err != nil {
			return errors.Trace(err)
		}
		value = compressed
	}
	err := c.write(ctx, "store", key, value, run)
	if err != nil {
		return errors.Trace(err)
	}
	c.svc.IncrementCounter(ctx, "microbus_cache_operations", 1, "op", "store")
	return nil
}

/*
Delete removes an element from the cache, at the replica that owns the key. Deleting a key that is not in the cache is
not an error.

The owner refuses a delete while it is joining or leaving, or if this replica's view of the members is behind. Delete
then invalidates the key on every replica instead, which removes the element wherever it is.

If the owner does not answer, the outcome of the delete is unknown. Delete then invalidates the key on every replica, and
asks the owner to reset, which empties the owner's shard. If Delete can confirm neither the reset nor that the owner has
left or reset since, it returns an error with the status code 503, and the element may still be in the cache.
*/
func (c *Cache) Delete(ctx context.Context, key string) error {
	err := checkKey(key)
	if err != nil {
		return errors.Trace(err)
	}
	err = c.write(ctx, "delete", key, nil, nil)
	if err != nil {
		return errors.Trace(err)
	}
	c.svc.IncrementCounter(ctx, "microbus_cache_operations", 1, "op", "delete")
	return nil
}

// write sends a store or delete to the key's owner. Once sent, the write resolves on a budget of its own, so a caller
// with little time left still learns its outcome or fences it. If run is not nil, the write stores the result of that
// computation, and is ignored if the key has been written since the run began.
func (c *Cache) write(ctx context.Context, action string, key string, value []byte, run *computation) error {
	err := ctx.Err()
	if err != nil {
		return errors.Trace(err)
	}
	var rev uint64
	if run != nil {
		rev = run.rev
	}
	self := c.svc.ID()
	c.mux.RLock()
	owner := ownerOfIn(key, c.memberIDs)
	if owner == self {
		applied := c.state == stateActive
		if applied && run != nil && !c.isCurrent(key, run) {
			c.mux.RUnlock()
			return nil
		}
		if applied && action == "store" {
			c.storeLocal(strings.Clone(key), slices.Clone(value), rev)
		} else if applied {
			c.deleteLocal(key)
		}
		c.mux.RUnlock()
		if applied {
			return nil
		}
		return c.invalidate(ctx, key)
	}
	ownerAttempt := c.members[owner]
	q := c.queryLocked(action)
	c.mux.RUnlock()
	q.Set("key", key)
	q.Set("to", strconv.FormatUint(ownerAttempt, 10))
	if rev != 0 {
		q.Set("rev", strconv.FormatUint(rev, 10))
	}

	wctx, cancel := detached(ctx, c.delays().minWrite)
	defer cancel()
	c.seams.Checkpoint(ctx, checkpointBeforeSend)
	if run != nil && !c.isCurrent(key, run) {
		return nil
	}
	method := "PUT"
	if action == "delete" {
		method = "DELETE"
	}
	res, err := c.svc.Request(ownFrame(wctx), pub.Method(method), pub.URL(c.ownerURL(owner)+"/one?"+q.Encode()), pub.Body(value))
	if err != nil {
		c.triggerDiscover()
		return c.unanswered(ctx, key, owner, ownerAttempt, err)
	}
	if res.StatusCode != http.StatusOK {
		// Refused, or not understood, so not applied
		if res.StatusCode == http.StatusConflict {
			switch res.Header.Get(refusedHeader) {
			case refusedRoute, refusedAttempt, refusedUnknown:
				c.triggerDiscover()
			}
		}
		return c.invalidate(ctx, key)
	}
	if run == nil {
		// For callers that miss without hearing from the owner. The other outcomes are broadcast, to this replica too
		c.revisions.raise(key, 0, func() {})
	}
	return nil
}

// invalidate deletes a key on every replica, on a budget of its own.
func (c *Cache) invalidate(ctx context.Context, key string) error {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.delays().fallback)
	defer cancel()
	q := url.Values{}
	q.Set("do", "invalidate")
	q.Set("key", key)
	err := c.broadcast(fctx, "DELETE", q)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// unanswered handles a write that the owner did not answer, whose outcome is therefore unknown. It invalidates the
// key on every replica and prompts the owner to reset the attempt the write named, which fences the write: a write
// already applied is cleared, and one applied later names the old attempt and is refused. If the owner does not
// confirm the reset, but has since left or reset, the write can no longer take effect. Otherwise the write returns an
// error.
func (c *Cache) unanswered(ctx context.Context, key string, owner string, ownerAttempt uint64, cause error) error {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.delays().fallback)
	defer cancel()
	reset := c.promptReset(fctx, owner, ownerAttempt, false)
	err := c.invalidate(fctx, key)
	if !reset {
		c.mux.RLock()
		moved := c.members[owner] > ownerAttempt || c.saidGoodbyeLocked(owner, ownerAttempt)
		c.mux.RUnlock()
		if !moved {
			c.triggerDiscover()
			return errors.New("outcome of cache write unknown: %w", cause, http.StatusServiceUnavailable)
		}
	}
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// Load returns an element of the cache, from the replica that owns the key. By default, it marks the element as the most
// recently used, which [NoBump] prevents. A key whose owner is joining, leaving, or not reachable, or whose owner
// disagrees on the ownership, is a miss rather than an error. Load returns an error if the owner takes the request but
// does not answer it in time.
func (c *Cache) Load(ctx context.Context, key string, options ...LoadOption) (value []byte, ok bool, err error) {
	err = checkKey(key)
	if err != nil {
		return nil, false, errors.Trace(err)
	}
	opts := cacheOptions{
		Bump:   true,
		MaxAge: c.MaxAge(),
	}
	for _, opt := range options {
		opt(&opts)
	}
	value, ok, _, err = c.countedLoad(ctx, key, opts)
	if err != nil {
		return nil, false, errors.Trace(err)
	}
	return value, ok, nil
}

// countedLoad gets an element from the replica that owns the key, and counts the hit or the miss. A miss has the
// revision of the key, as load returns it.
func (c *Cache) countedLoad(ctx context.Context, key string, opts cacheOptions) (value []byte, ok bool, rev uint64, err error) {
	value, hit, rev, err := c.load(ctx, key, opts)
	if err != nil {
		return nil, false, 0, errors.Trace(err)
	}
	if hit == "" {
		c.misses.Add(1)
		c.svc.IncrementCounter(ctx, "microbus_cache_operations", 1, "op", "load", "hit", "miss")
		return nil, false, rev, nil
	}
	c.hits.Add(1)
	c.svc.IncrementCounter(ctx, "microbus_cache_operations", 1, "op", "load", "hit", hit)
	return value, true, 0, nil
}

// load gets an element from the replica that owns the key, without counting it. It returns whether the owner is
// "local" or "remote", or "" if the element is not found, with the revision of the key at the owner, or zero if the
// owner did not serve the load.
func (c *Cache) load(ctx context.Context, key string, opts cacheOptions) (value []byte, hit string, rev uint64, err error) {
	ok := false
	self := c.svc.ID()
	hit = "remote"
	c.mux.RLock()
	owner := ownerOfIn(key, c.memberIDs)
	if owner == self {
		hit = "local"
		if c.state == stateActive {
			rev = c.revisions.at(key)
			value, ok = c.localCache.Load(key, lru.Bump(opts.Bump), lru.MaxAge(opts.MaxAge))
			// Clone so a caller mutating the loaded slice cannot corrupt the cached value, matching the
			// value semantics the remote path gets from serialization.
			value = slices.Clone(value)
		}
		c.mux.RUnlock()
	} else {
		q := c.queryLocked("load")
		c.mux.RUnlock()
		q.Set("key", key)
		q.Set("bump", strconv.FormatBool(opts.Bump))
		q.Set("ttl", opts.MaxAge.String())
		value, ok, rev, err = c.loadFrom(ctx, owner, q)
		if err != nil {
			return nil, "", 0, errors.Trace(err)
		}
	}
	if !ok {
		return nil, "", rev, nil
	}
	value, err = decompress(value)
	if err != nil {
		return nil, "", 0, errors.Trace(err)
	}
	return value, hit, rev, nil
}

// loadFrom loads a key from a remote owner. An owner that does not ack, or refuses the load, is a miss with no
// revision, and this replica rediscovers.
func (c *Cache) loadFrom(ctx context.Context, owner string, q url.Values) (value []byte, ok bool, rev uint64, err error) {
	res, err := c.svc.Request(ownFrame(ctx), pub.GET(c.ownerURL(owner)+"/one?"+q.Encode()))
	if err != nil {
		if errors.FaultCode(err) == "undelivered" {
			c.triggerDiscover()
			return nil, false, 0, nil
		}
		return nil, false, 0, errors.Trace(err)
	}
	if res.StatusCode == http.StatusConflict {
		switch res.Header.Get(refusedHeader) {
		case refusedRoute, refusedUnknown:
			c.triggerDiscover()
		}
		return nil, false, 0, nil
	}
	if res.StatusCode != http.StatusOK {
		rev, _ = strconv.ParseUint(res.Header.Get(revisionHeader), 10, 64)
		return nil, false, rev, nil
	}
	value, err = readBody(res.Body, res.ContentLength)
	if err != nil {
		return nil, false, 0, errors.Trace(err)
	}
	return value, true, 0, nil
}

// Clear empties the cache on every replica. A replica that does not ack is taken to be gone, and is not an error. If ctx
// is already done, Clear removes nothing and returns the error of ctx, as do [Cache.DeletePrefix] and
// [Cache.DeleteContains].
func (c *Cache) Clear(ctx context.Context) error {
	err := ctx.Err()
	if err != nil {
		return errors.Trace(err)
	}
	bctx, cancel := detached(ctx, c.delays().fallback)
	defer cancel()
	q := url.Values{}
	q.Set("do", "clear")
	err = c.broadcast(bctx, "DELETE", q)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// DeletePrefix deletes every key with the given prefix from all replicas. Because matching keys are spread across the
// replicas, each replica has to walk all of its own keys (O(N)), so reserve DeletePrefix for cache-invalidation events
// rather than routine deletes. An empty prefix is an error, and so is one longer than 16KB.
func (c *Cache) DeletePrefix(ctx context.Context, keyPrefix string) error {
	if keyPrefix == "" {
		return errors.New("missing prefix")
	}
	err := c.deletePredicate(ctx, "prefix", keyPrefix)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// DeleteContains deletes every key containing the given substring from all replicas. As with [Cache.DeletePrefix], each
// replica walks all of its own keys (O(N)). An empty substring is an error, and so is one longer than 16KB.
func (c *Cache) DeleteContains(ctx context.Context, keySubstring string) error {
	if keySubstring == "" {
		return errors.New("missing substring")
	}
	err := c.deletePredicate(ctx, "contains", keySubstring)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// deletePredicate broadcasts the deletion of the keys that match a prefix or a substring.
func (c *Cache) deletePredicate(ctx context.Context, kind string, match string) error {
	if len(match) > maxKeyLength {
		return errors.New("text to match longer than %d bytes", maxKeyLength, http.StatusBadRequest)
	}
	err := ctx.Err()
	if err != nil {
		return errors.Trace(err)
	}
	bctx, cancel := detached(ctx, c.delays().fallback)
	defer cancel()
	q := url.Values{}
	q.Set("do", "deletePredicate")
	q.Set(kind, match)
	err = c.broadcast(bctx, "DELETE", q)
	if err != nil {
		return errors.Trace(err)
	}
	c.svc.IncrementCounter(ctx, "microbus_cache_operations", 1, "op", "delete")
	return nil
}

// Weight returns about how many bytes of memory all the shards of the cache use together. It asks every replica for the
// weight of its shard and adds them up.
func (c *Cache) Weight(ctx context.Context) (int, error) {
	total, err := c.sum(ctx, "weight")
	if err != nil {
		return 0, errors.Trace(err)
	}
	return total, nil
}

// Len returns the total number of elements stored in all the shards of the cache. It asks every replica for the number
// of elements in its shard and adds them up, which counts each element once, since a key lives on a single replica.
func (c *Cache) Len(ctx context.Context) (int, error) {
	total, err := c.sum(ctx, "len")
	if err != nil {
		return 0, errors.Trace(err)
	}
	return total, nil
}

// sum broadcasts an action whose answers are numbers, and adds them up.
func (c *Cache) sum(ctx context.Context, action string) (int, error) {
	total := 0
	q := url.Values{}
	q.Set("do", action)
	q.Set("ver", strconv.Itoa(protocolVersion))
	for r := range c.svc.Publish(ownFrame(ctx), pub.GET(c.basePath+"/all?"+q.Encode())) {
		res, err := r.Get()
		if err != nil {
			return 0, errors.Trace(err)
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			return 0, errors.Trace(err)
		}
		n, err := strconv.Atoi(utils.UnsafeBytesToString(body))
		if err != nil {
			return 0, errors.Trace(err)
		}
		total += n
	}
	return total, nil
}

// Hits returns the total number of cache hits among the loads that this replica made, whichever replica holds the
// element. This number can technically overflow.
func (c *Cache) Hits() int {
	return int(c.hits.Load())
}

// Misses returns the total number of cache misses among the loads that this replica made, whichever replica owns the
// key. This number can technically overflow.
func (c *Cache) Misses() int {
	return int(c.misses.Load())
}

// compress prefixes the value with the brotli magic word and brotli-compresses it. The prefix lets
// compressed and uncompressed values coexist in the same cache; decompress reads it back.
func compress(value []byte) ([]byte, error) {
	var buf bytes.Buffer
	buf.Write(brotliMagicWord)
	br := brotli.NewWriterLevel(&buf, brotli.BestSpeed)
	_, err := br.Write(value)
	if err != nil {
		return nil, errors.Trace(err)
	}
	err = br.Close()
	if err != nil {
		return nil, errors.Trace(err)
	}
	return buf.Bytes(), nil
}

// decompress reverses compress when the value carries the brotli magic-word prefix, and returns the
// value unchanged otherwise.
func decompress(value []byte) ([]byte, error) {
	if !bytes.HasPrefix(value, brotliMagicWord) {
		return value, nil
	}
	var buf bytes.Buffer
	br := brotli.NewReader(bytes.NewReader(value[len(brotliMagicWord):]))
	_, err := io.Copy(&buf, br)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return buf.Bytes(), nil
}

// marshalValue converts an untyped value into bytes.
// The value must be either []byte, string, or an object that can be marshaled to JSON.
// The bytes of a string are a read-only view of its memory, so they must not reach a caller.
func marshalValue(value any) ([]byte, error) {
	switch v := value.(type) {
	case string:
		return utils.UnsafeStringToBytes(v), nil
	case []byte:
		return v, nil
	default:
		var data bytes.Buffer
		err := httpx.MarshalPayload(&data, value)
		if err != nil {
			return nil, errors.Trace(err)
		}
		return data.Bytes(), nil
	}
}

// unmarshalValue converts bytes into an untyped value.
// The value must be a pointer to []byte, string, or an object that can be unmarshaled from JSON.
func unmarshalValue(data []byte, value any) error {
	switch v := value.(type) {
	case *string:
		*v = string(data)
	case *[]byte:
		*v = data
	default:
		err := httpx.UnmarshalPayload(bytes.NewReader(data), value)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

// Set puts an element in the cache, marking it as the most recently used.
// The value must be either []byte, string, or an object that can be marshaled to JSON.
func (c *Cache) Set(ctx context.Context, key string, value any, options ...StoreOption) error {
	if key == "" {
		return errors.New("missing key")
	}
	data, err := marshalValue(value)
	if err != nil {
		return errors.Trace(err)
	}
	err = c.Store(ctx, key, data, options...)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// Get retrieves an element from the cache, marking it as the most recently used.
// The value must be a pointer to []byte, string, or an object that can be unmarshaled from JSON.
func (c *Cache) Get(ctx context.Context, key string, value any, options ...LoadOption) (found bool, err error) {
	if key == "" {
		return false, errors.New("missing key")
	}
	data, ok, err := c.Load(ctx, key, options...)
	if err != nil {
		return false, errors.Trace(err)
	}
	if !ok {
		return false, nil
	}
	err = unmarshalValue(data, value)
	if err != nil {
		return false, errors.Trace(err)
	}
	return true, nil
}

// Peek retrieves an element from the cache, without marking it as the most recently used.
// The value must be a pointer to []byte, string, or an object that can be unmarshaled from JSON.
func (c *Cache) Peek(ctx context.Context, key string, value any, options ...LoadOption) (found bool, err error) {
	if key == "" {
		return false, errors.New("missing key")
	}
	options = append(options, NoBump())
	data, ok, err := c.Load(ctx, key, options...)
	if err != nil {
		return false, errors.Trace(err)
	}
	if !ok {
		return false, nil
	}
	err = unmarshalValue(data, value)
	if err != nil {
		return false, errors.Trace(err)
	}
	return true, nil
}

// Has reports whether an element is in the cache, without marking it as the most recently used.
func (c *Cache) Has(ctx context.Context, key string, options ...LoadOption) (found bool, err error) {
	if key == "" {
		return false, errors.New("missing key")
	}
	options = append(options, NoBump())
	_, ok, err := c.Load(ctx, key, options...)
	if err != nil {
		return false, errors.Trace(err)
	}
	return ok, nil
}

/*
LoadOrCompute returns the value for key from the cache. On a miss, maker is called to produce the
value, which is stored in the cache and returned. Concurrent callers in the same process for the
same key share a single maker invocation, preventing cache stampede, and each gets its own copy of the value.
A caller that misses after the key was written does not join a maker that began before the write, except while the
replica that owns the key is not answering.

If maker returns an error, the value is not cached, the error is returned to all waiters, and the
next caller will retry. A value that cannot be stored, such as while its owner is unreachable, is returned
nonetheless, and the next caller computes it again. Stampede protection is per-process: with N replicas, up to
N concurrent maker invocations may occur on a cold key.

The shared maker runs with the context of the caller that first entered it. If that context ends before
the value is ready, one of the waiters takes over with its own maker and context. A waiter whose own context
ends first returns the error of that context.

A value whose key is written while the maker runs, by any replica, is returned to the callers that were waiting
for it but not cached, since the maker may have read what the write replaces. In contrast, a Store that follows a
Load can overwrite a newer value, so prefer LoadOrCompute to the two when the key may be written in between. A value that is
being stored at the moment of a [Cache.DeletePrefix] or [Cache.DeleteContains] may still be cached, for as long as the
max age of the cache.
*/
func (c *Cache) LoadOrCompute(ctx context.Context, key string, maker func(ctx context.Context) ([]byte, error), options ...StoreOption) (value []byte, err error) {
	err = checkKey(key)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if maker == nil {
		return nil, errors.New("missing maker")
	}
	opts := cacheOptions{Bump: true, MaxAge: c.MaxAge()}
	value, ok, rev, err := c.countedLoad(ctx, key, opts)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if ok {
		return value, nil
	}
	if rev == 0 {
		// Go by the writes that this replica made, or heard of since their owner refused or did not answer them
		rev = c.revisions.at(key)
	}
	compute := func(run *computation) (value []byte, cached bool, err error) {
		// Another caller may have stored the value since it was missed, which the miss above already counted
		value, hit, rev, err := c.load(ctx, key, opts)
		if err != nil {
			return nil, false, errors.Trace(err)
		}
		if hit != "" {
			return value, true, nil
		}
		run.rev = rev
		value, err = maker(ctx)
		return value, false, err // No trace
	}
	store := func(run *computation) {
		if run.rev == 0 {
			return // The owner did not serve the load, nor would it take the value
		}
		err := c.store(ctx, key, run.value, run, options...)
		if err != nil && ctx.Err() == nil && errors.FaultCode(err) != "undelivered" {
			// An owner that does not ack has most likely crashed, which the cache recovers from by itself
			c.svc.LogWarn(ctx, "Computed value not cached",
				"cache", c.name,
				"error", err,
			)
		}
	}
	return c.computeOnce(ctx, key, rev, compute, store) // No trace
}

/*
GetOrCompute retrieves the element for key from the cache into value, which must be a pointer to []byte, string, or an
object that can be unmarshaled from JSON. On a miss, maker is called to produce the element, which is stored in the cache
and also unmarshaled into value. The maker returns the typed value to be marshaled and stored.

Concurrent callers in the same process for the same key share a single maker invocation, preventing cache stampede. The
callers that wait for it get the result as soon as it is ready, and only the caller that ran maker also waits for the
result to be stored. A caller that misses after the key was written does not join a maker that began before the write,
except while the replica that owns the key is not answering. Stampede protection is per-process: with N replicas, up to N
concurrent maker invocations may occur on a cold key.

If maker returns an error, the value is not cached, the error is returned to all waiters, and the
next caller will retry. A value that cannot be stored, such as while its owner is unreachable, is returned
nonetheless, and the next caller computes it again.

The shared maker runs with the context of the caller that first entered it. If that context ends before
the value is ready, one of the waiters takes over with its own maker and context. A waiter whose own context
ends first returns the error of that context.

A value whose key is written while the maker runs, by any replica, is returned to the callers that were waiting
for it but not cached, since the maker may have read what the write replaces. In contrast, a Set that follows a Get
can overwrite a newer value, so prefer GetOrCompute to the two when the key may be written in between.
*/
func (c *Cache) GetOrCompute(ctx context.Context, key string, value any, maker func(ctx context.Context) (any, error), options ...StoreOption) error {
	if maker == nil {
		return errors.New("missing maker")
	}
	data, err := c.LoadOrCompute(ctx, key, func(ctx context.Context) ([]byte, error) {
		v, err := maker(ctx)
		if err != nil {
			return nil, err // No trace
		}
		if s, ok := v.(string); ok {
			// Copy, since the bytes can reach a *[]byte value
			return []byte(s), nil
		}
		return marshalValue(v)
	}, options...)
	if err != nil {
		return err // No trace
	}
	err = unmarshalValue(data, value)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}
