/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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

package mem

import (
	"math"
	"runtime/debug"
	"sync"
)

// unknownLimit stands for the memory of the process when it cannot be detected.
const unknownLimit = 16 << 30

// Limit returns the memory that this process may use, in bytes, or 0 when it cannot be detected: the soft memory limit of
// the Go runtime, if set (GOMEMLIMIT or [debug.SetMemoryLimit]), or else, on Linux, the smallest of the physical memory
// and the limits of its cgroup and that cgroup's ancestors. On other systems it is 0 if the soft memory limit is not set.
func Limit() int64 {
	limit := debug.SetMemoryLimit(-1)
	if limit > 0 && limit < math.MaxInt64 {
		return limit
	}
	return systemLimit()
}

// processLimit is the memory limit of the process as of the first use.
var processLimit = sync.OnceValue(Limit)

// BodiesLimit returns how many bytes the bodies of the messages that a proxy relays may take together, given the
// capacity that is set aside for relaying them, in megabytes. A capacity of 0 stands for a quarter of the memory that the
// process may use, or 4096MB if that is not known. The bodies may take a quarter of the capacity, since the process holds
// up to four times the size of a body while it relays it. The memory of the process is read once, on the first call, so a
// limit that is set later with [debug.SetMemoryLimit] has no effect here.
func BodiesLimit(capacityMB int) int64 {
	return bodiesLimit(capacityMB, processLimit())
}

// bodiesLimit is [BodiesLimit] for a given memory of the process.
func bodiesLimit(capacityMB int, processMemory int64) int64 {
	capacity := int64(capacityMB) << 20
	if capacityMB == 0 {
		if processMemory == 0 {
			processMemory = unknownLimit
		}
		capacity = processMemory / 4
	}
	return capacity / 4
}
