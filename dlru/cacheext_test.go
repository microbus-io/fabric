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
	"hash/maphash"
	"slices"
	"time"

	"github.com/microbus-io/seamster"
)

// FaultSkipGoodbye is the fault that makes Close skip its goodbye. Test-only.
const FaultSkipGoodbye = faultSkipGoodbye

// FaultMute is the fault that makes the cache's handler fail every request it receives. Test-only.
const FaultMute = faultMute

// CheckpointAnnounceReceived fires when a member receives an announce, before it adds the joiner. Test-only.
const CheckpointAnnounceReceived = checkpointAnnounceReceived

// CheckpointGoodbyeReceived fires when a member receives a goodbye, before it removes the leaver. Test-only.
const CheckpointGoodbyeReceived = checkpointGoodbyeReceived

// CheckpointBeforeTally fires when a joiner has heard the answers to an announce, before it acts on them. Test-only.
const CheckpointBeforeTally = checkpointBeforeTally

// CheckpointWriteReceived fires when an owner receives a store or delete, before it decides to apply it. Test-only.
const CheckpointWriteReceived = checkpointWriteReceived

// CheckpointBeforeSend fires before a store or delete is sent to the key's owner. Test-only.
const CheckpointBeforeSend = checkpointBeforeSend

// CheckpointBeforeDiscover fires when a rediscovery starts, before it prompts or pings any peer. Test-only.
const CheckpointBeforeDiscover = checkpointBeforeDiscover

// States of a replica of the cache. Test-only.
const (
	StatePending = statePending
	StateActive  = stateActive
	StateLeaving = stateLeaving
	StateClosed  = stateClosed
)

// OwnerOfIn returns the HRW owner of a key among the given members. Test-only.
func OwnerOfIn(key string, members []string) string {
	return ownerOfIn(key, members)
}

// Members returns the sorted IDs of the members in this replica's view. Test-only.
func (c *Cache) Members() []string {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return slices.Clone(c.memberIDs)
}

// State returns this replica's state. Test-only.
func (c *Cache) State() string {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return c.state
}

// Attempt returns this replica's current attempt. Test-only.
func (c *Cache) Attempt() uint64 {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return c.attempt
}

// AttemptOf returns the attempt this replica knows for a member, or zero. Test-only.
func (c *Cache) AttemptOf(id string) uint64 {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return c.members[id]
}

// StrayKeys returns the keys in this replica's local shard that it does not own in its view. Test-only.
func (c *Cache) StrayKeys() []string {
	c.mux.RLock()
	defer c.mux.RUnlock()
	self := c.svc.ID()
	var stray []string
	c.localCache.DeletePredicate(func(key string) bool {
		if ownerOfIn(key, c.memberIDs) != self {
			stray = append(stray, key)
		}
		return false
	})
	return stray
}

// OwnerOf returns the owner of a key in this replica's view. Test-only.
func (c *Cache) OwnerOf(key string) string {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return ownerOfIn(key, c.memberIDs)
}

// Seams exposes the cache's fault-injection seams so tests can arm any fault. Test-only.
func (c *Cache) Seams() *seamster.Seamster {
	return c.seams
}

// TriggerDiscover asks the discovery loop to rediscover the peers at once. Test-only.
func (c *Cache) TriggerDiscover() {
	c.triggerDiscover()
}

// SetTiming shortens the delays of the membership protocol. Zero durations keep their current value. Test-only.
func (c *Cache) SetTiming(retry, probe, settle time.Duration) {
	c.mux.Lock()
	defer c.mux.Unlock()
	if retry > 0 {
		c.timing.retry = retry
	}
	if probe > 0 {
		c.timing.probe = probe
	}
	if settle > 0 {
		c.timing.settle = settle
	}
}

// RemoveAsProbed removes a member as rediscovery does when the member fails its probes. Test-only.
func (c *Cache) RemoveAsProbed(id string) bool {
	c.mux.Lock()
	defer c.mux.Unlock()
	return c.dropMemberLocked(id, c.members[id])
}

// Reset clears the local shard and announces this replica again under a new attempt. Test-only.
func (c *Cache) Reset(ctx context.Context, rejoin bool) {
	c.reset(ctx, c.Attempt(), rejoin, "test")
}

// Discover runs a rediscovery synchronously. Test-only.
func (c *Cache) Discover(ctx context.Context) {
	c.discoverPeers(ctx)
}

// Waiters returns the number of callers that joined the computation in progress of a key. Test-only.
func (c *Cache) Waiters(key string) int {
	c.computeMux.Lock()
	defer c.computeMux.Unlock()
	run, ok := c.computing[key]
	if !ok {
		return 0
	}
	return run.waiters
}

// PromptReset prompts a peer to reset its current attempt, as a write that it does not answer does. Test-only.
func (c *Cache) PromptReset(ctx context.Context, peer *Cache) bool {
	return c.promptReset(ctx, peer.svc.ID(), peer.Attempt(), false)
}

// ShareRevision reports whether two keys share a revision, so that a write of one counts as a write of the other.
// Test-only.
func (c *Cache) ShareRevision(a, b string) bool {
	return maphash.String(c.revisions.seed, a)%revisionSlots == maphash.String(c.revisions.seed, b)%revisionSlots
}
