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

// Package lru provides a local in-memory cache that evicts the least recently used elements.
package lru

import (
	"sync"
	"time"
)

// node is a container for a single value, its weight and expiration.
type node[K comparable, V any] struct {
	key      K
	value    V
	weight   int
	inserted time.Time
	newer    *node[K, V]
	older    *node[K, V]
}

// Cache is an LRU cache that limits the total weight and the age of its elements. When the elements together exceed the
// weight limit, the least recently used are evicted first. The age limit counts from when an element was stored. The cache
// is safe for concurrent use. Create one with [New].
type Cache[K comparable, V any] struct {
	lookup     map[K]*node[K, V]
	newest     *node[K, V]
	oldest     *node[K, V]
	weight     int
	maxWeight  int
	maxAge     time.Duration
	hits       int
	misses     int
	lock       sync.Mutex
	timeOffset time.Duration // For testing only
}

// New creates an LRU cache that holds elements of up to maxWeight in total, each for up to maxAge from when it was stored.
// An element weighs 1 unless it is stored with [Weight], so by default maxWeight is the number of elements. If either limit
// is zero or less, the cache stores nothing.
func New[K comparable, V any](maxWeight int, maxAge time.Duration) *Cache[K, V] {
	return &Cache[K, V]{
		lookup:    make(map[K]*node[K, V]),
		maxWeight: maxWeight,
		maxAge:    maxAge,
	}
}

// Clear empties the cache but does not reset the hit/miss statistics.
func (c *Cache[K, V]) Clear() {
	c.lock.Lock()
	c.clear()
	c.lock.Unlock()
}

func (c *Cache[K, V]) clear() {
	c.lookup = make(map[K]*node[K, V])
	c.weight = 0
	c.newest = nil
	c.oldest = nil
}

// Store puts an element in the cache, in place of any other with the same key, and marks it as the most recently used. The
// element weighs 1 unless [Weight] sets another weight. An element that weighs more than the cache's weight limit is not
// stored, but the element that it was to replace is removed nonetheless.
func (c *Cache[K, V]) Store(key K, value V, options ...Option) {
	opts := cacheOptions{
		Weight: 1,
		Bump:   true,
	}
	for _, opt := range options {
		opt(&opts)
	}
	c.lock.Lock()
	now := c.now()
	// Always drop any prior entry under this key first, even when the new value is too heavy to keep:
	// leaving the old value in place would serve a stale entry the caller believes it overwrote.
	c.delete(key, now)
	c.store(key, value, opts, now)
	c.lock.Unlock()
}

func (c *Cache[K, V]) store(key K, value V, opts cacheOptions, now time.Time) {
	if c.maxWeight <= 0 || c.maxAge <= 0 {
		return
	}
	if opts.Weight > c.maxWeight {
		// Too heavy for this cache; do not insert. Storing it and letting diet evict it would shed other,
		// smaller live entries from the tail to make room for a value that cannot be kept anyway.
		return
	}
	c.maybeTrimOldest(2, now)
	// Create and store the node
	nd := &node[K, V]{
		key:      key,
		value:    value,
		weight:   opts.Weight,
		inserted: now,
	}
	c.lookup[key] = nd
	c.pushNewest(nd)
	c.weight += nd.weight

	c.diet()
}

// pushNewest links an unlinked node at the newest end of the list.
func (c *Cache[K, V]) pushNewest(nd *node[K, V]) {
	nd.older = c.newest
	if c.newest != nil {
		c.newest.newer = nd
	} else {
		c.oldest = nd
	}
	c.newest = nd
}

// unlink removes a node from the list without touching the lookup map or the total weight.
func (c *Cache[K, V]) unlink(nd *node[K, V]) {
	if nd.newer != nil {
		nd.newer.older = nd.older
	} else {
		c.newest = nd.older
	}
	if nd.older != nil {
		nd.older.newer = nd.newer
	} else {
		c.oldest = nd.newer
	}
	nd.newer = nil
	nd.older = nil
}

// evictOldest removes the least recently used entry. The cache must not be empty.
func (c *Cache[K, V]) evictOldest() {
	oldest := c.oldest
	c.unlink(oldest)
	delete(c.lookup, oldest.key)
	c.weight -= oldest.weight
}

// diet evicts the least recently used entries until the cache is within its weight limit.
func (c *Cache[K, V]) diet() {
	for c.weight > c.maxWeight && c.oldest != nil {
		c.evictOldest()
	}
}

// now returns the current time adjusted by the test-only offset. It is computed once per public operation and
// threaded through the internal helpers, so a single load or store reads the clock exactly once.
func (c *Cache[K, V]) now() time.Time {
	return time.Now().Add(c.timeOffset)
}

// maybeTrimOldest reaps up to k expired entries from the least recently used (tail) end of the cache. An expired entry
// that was bumped ahead of one that has not expired is reaped once that one expires too, at most a max age later.
// Expiry is measured against the cache-wide max age only - an item read with a shorter per-call max age is treated as
// expired by that read but not physically reclaimed until it exceeds the max age. k bounds the work so a single
// operation never stalls on a large backlog; the rest is reaped by later operations. Must not call delete, which calls
// this.
func (c *Cache[K, V]) maybeTrimOldest(k int, now time.Time) {
	if c.maxAge <= 0 {
		return
	}
	for range k {
		if c.oldest == nil || now.Sub(c.oldest.inserted) <= c.maxAge {
			return
		}
		c.evictOldest()
	}
}

// Exists reports whether the key is in the cache, without marking the element as the most recently used. It counts as a
// hit or a miss.
func (c *Cache[K, V]) Exists(key K) bool {
	_, ok := c.Load(key, NoBump())
	return ok
}

// Load returns an element of the cache, and whether it was found. By default, it marks the element as the most recently
// used, which [NoBump] prevents. An element that is older than the age limit is not found.
func (c *Cache[K, V]) Load(key K, options ...Option) (value V, ok bool) {
	opts := cacheOptions{
		Weight: 1,
		Bump:   true,
	}
	for _, opt := range options {
		opt(&opts)
	}
	c.lock.Lock()
	value, ok = c.load(key, opts, c.now())
	c.lock.Unlock()
	return value, ok
}

func (c *Cache[K, V]) load(key K, opts cacheOptions, now time.Time) (value V, ok bool) {
	c.maybeTrimOldest(2, now)
	nd, ok := c.lookup[key]
	maxAge := c.maxAge
	if opts.hasMaxAge {
		maxAge = min(opts.MaxAge, c.maxAge)
	}
	if ok && now.Sub(nd.inserted) > maxAge {
		c.delete(key, now)
		ok = false
	}
	if !ok {
		c.misses++
		if c.misses < 0 { // Overflow
			c.misses = 1
			c.hits = 0
		}
		return value, false
	}
	c.hits++
	if c.hits < 0 { // Overflow
		c.hits = 1
		c.misses = 0
	}

	if opts.Bump && nd != c.newest {
		// Bumping protects the element from eviction by weight. It does not extend its life
		c.unlink(nd)
		c.pushNewest(nd)
	}
	return nd.value, true
}

// LoadOrStore returns an element of the cache, and whether it was found. If the element is not found, the new value is
// stored and returned. A new value that weighs more than the cache's weight limit is returned without being stored.
func (c *Cache[K, V]) LoadOrStore(key K, newValue V, options ...Option) (value V, found bool) {
	return c.LoadOrStoreFunc(key, func() V { return newValue }, options...)
}

// LoadOrStoreFunc returns an element of the cache, and whether it was found. If the element is not found, newValue is
// called to create the value, which is stored and returned. A new value that weighs more than the cache's weight limit is
// returned without being stored.
//
// The cache is locked while newValue runs, so all other operations on the cache wait for it to return. It must not use the
// cache itself, which would deadlock.
func (c *Cache[K, V]) LoadOrStoreFunc(key K, newValue func() V, options ...Option) (value V, found bool) {
	opts := cacheOptions{
		Weight: 1,
		Bump:   true,
	}
	for _, opt := range options {
		opt(&opts)
	}
	c.lock.Lock()
	now := c.now()
	value, found = c.load(key, opts, now)
	if !found {
		value = newValue()
		c.store(key, value, opts, now)
	}
	c.lock.Unlock()
	return value, found
}

// Delete removes an element from the cache by key. Deleting a key that is not in the cache does nothing.
func (c *Cache[K, V]) Delete(key K) {
	c.lock.Lock()
	c.delete(key, c.now())
	c.lock.Unlock()
}

// DeletePredicate removes the elements whose keys match the predicate function, which is called with every key in the
// cache. The cache is locked while the predicate runs, so it must not use the cache itself, which would deadlock.
func (c *Cache[K, V]) DeletePredicate(predicate func(key K) bool) {
	c.lock.Lock()
	now := c.now()
	toDelete := []K{}
	for k := range c.lookup {
		if predicate(k) {
			toDelete = append(toDelete, k)
		}
	}
	for _, k := range toDelete {
		c.delete(k, now)
	}
	c.lock.Unlock()
}

func (c *Cache[K, V]) delete(key K, now time.Time) {
	nd, ok := c.lookup[key]
	if !ok {
		return
	}
	delete(c.lookup, key)
	c.unlink(nd)
	c.weight -= nd.weight
	c.maybeTrimOldest(2, now)
}

// Weight returns the total weight of all the elements in the cache. It can include elements that are older than the age
// limit and were not removed yet.
func (c *Cache[K, V]) Weight() int {
	c.lock.Lock()
	w := c.weight
	c.lock.Unlock()
	return w
}

// Len returns the number of elements in the cache. It can include elements that are older than the age limit and were not
// removed yet.
func (c *Cache[K, V]) Len() int {
	c.lock.Lock()
	l := len(c.lookup)
	c.lock.Unlock()
	return l
}

// Hits returns the total number of cache hits. This number can technically overflow, in which case the hits and the misses
// are counted anew.
func (c *Cache[K, V]) Hits() int {
	c.lock.Lock()
	hits := c.hits
	c.lock.Unlock()
	return hits
}

// Misses returns the total number of cache misses. This number can technically overflow, in which case the hits and the
// misses are counted anew.
func (c *Cache[K, V]) Misses() int {
	c.lock.Lock()
	misses := c.misses
	c.lock.Unlock()
	return misses
}

// SetMaxWeight sets the limit on the total weight of the elements in the cache. Lowering the limit evicts the least
// recently used elements until the others fit. A limit of zero or less empties the cache and keeps it from storing anything.
// The returned error is always nil.
func (c *Cache[K, V]) SetMaxWeight(weight int) error {
	c.lock.Lock()
	reduced := weight < c.maxWeight
	c.maxWeight = weight
	if weight <= 0 {
		c.clear()
	} else if reduced {
		c.diet()
	}
	c.lock.Unlock()
	return nil
}

// MaxWeight returns the limit on the total weight of the elements in the cache.
func (c *Cache[K, V]) MaxWeight() int {
	c.lock.Lock()
	weight := c.maxWeight
	c.lock.Unlock()
	return weight
}

// SetMaxAge sets the age limit of elements in this cache, counted from when they were stored. Loading an element does not
// extend its life. The limit also applies to the elements that are already in the cache. A ttl of zero or less empties the
// cache and keeps it from storing anything. The returned error is always nil.
func (c *Cache[K, V]) SetMaxAge(ttl time.Duration) error {
	c.lock.Lock()
	c.maxAge = ttl
	if ttl <= 0 {
		c.clear()
	}
	c.lock.Unlock()
	return nil
}

// MaxAge returns the age limit of elements in this cache, counted from when they were stored.
func (c *Cache[K, V]) MaxAge() time.Duration {
	c.lock.Lock()
	ttl := c.maxAge
	c.lock.Unlock()
	return ttl
}

// ToMap returns the elements currently in the cache in a newly allocated map. It can include elements that are older than
// the age limit and were not removed yet.
func (c *Cache[K, V]) ToMap() map[K]V {
	c.lock.Lock()
	m := make(map[K]V, len(c.lookup))
	for k, v := range c.lookup {
		m[k] = v.value
	}
	c.lock.Unlock()
	return m
}
