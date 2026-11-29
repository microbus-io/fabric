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
	"slices"

	"github.com/microbus-io/seamster"
)

// FaultSkipLeave is the fault that makes Close skip the leave announcement. Test-only.
const FaultSkipLeave = faultSkipLeave

// FaultStaleGen is the fault that makes the next outgoing Store or Load carry a stale generation. Test-only.
const FaultStaleGen = faultStaleGen

// FaultSkipOffload is the fault that makes offload return without shedding. Test-only.
const FaultSkipOffload = faultSkipOffload

// FaultLegacyStore is the fault that makes the next stale-generation hard store draw an unmarked 417 without
// being applied, as on an earlier release. Test-only.
const FaultLegacyStore = faultLegacyStore

// CheckpointOffloadBeforeStore fires in offload before a displaced key's soft store. Test-only.
const CheckpointOffloadBeforeStore = checkpointOffloadBeforeStore

// CheckpointBeforeSend fires before sending a hard store, including a forwarded store. Test-only.
const CheckpointBeforeSend = checkpointBeforeSend

// CheckpointAfterRoute fires in Store and Delete after the owner is chosen but before anything is sent. Test-only.
const CheckpointAfterRoute = checkpointAfterRoute

// CheckpointBeforeInvalidateKey fires before a broadcast invalidation performs its local delete. Test-only.
const CheckpointBeforeInvalidateKey = checkpointBeforeInvalidateKey

// CheckpointBeforeSoftFill fires in a soft store after its tombstone check, before it fills the key. Test-only.
const CheckpointBeforeSoftFill = checkpointBeforeSoftFill

// CheckpointAfterSoftFill fires in a soft store after it fills the key, before it releases the read lock. Test-only.
const CheckpointAfterSoftFill = checkpointAfterSoftFill

// CheckpointBeforeWriteLock fires in a hard store between its read lock and its write lock. Test-only.
const CheckpointBeforeWriteLock = checkpointBeforeWriteLock

// OwnerOfIn returns the HRW owner of a key among the given members. Test-only.
func OwnerOfIn(key string, members []string) string {
	return ownerOfIn(key, members)
}

// Members returns a snapshot of the membership set. Test-only.
func (c *Cache) Members() []string {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return slices.Clone(c.members)
}

// Generation returns the current generation hash. Test-only.
func (c *Cache) Generation() string {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return c.generation
}

// InTransition reports whether the previous membership set is still within its transition window. Test-only.
func (c *Cache) InTransition() bool {
	c.mux.RLock()
	defer c.mux.RUnlock()
	return c.prevGenerationLocked() != ""
}

// OwnerOf returns the computed HRW owner of a key. Test-only.
func (c *Cache) OwnerOf(key string) string {
	return c.routeOf(key).owner
}

// Seams exposes the cache's fault-injection seams so tests can arm any fault. Test-only.
func (c *Cache) Seams() *seamster.Seamster {
	return c.seams
}

// TriggerDiscover asks the discovery loop to re-derive the membership set at once. Test-only.
func (c *Cache) TriggerDiscover() {
	c.triggerDiscover()
}
