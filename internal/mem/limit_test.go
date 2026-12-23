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
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/microbus-io/testarossa"
)

// TestMem_GoMemLimitWins checks that a soft memory limit set on the runtime is the limit, whatever the system reports.
func TestMem_GoMemLimitWins(t *testing.T) {
	// No parallel: sets a limit of the process
	assert := testarossa.For(t)

	original := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(original)

	debug.SetMemoryLimit(3 << 30)
	assert.Equal(int64(3<<30), Limit())

	debug.SetMemoryLimit(math.MaxInt64) // None
	assert.Equal(runtime.GOOS == "linux", Limit() > 0)
}

func TestMem_BodiesLimit(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Expect(
		bodiesLimit(4096, 2<<30), int64(1<<30), // As configured, whatever the memory
		bodiesLimit(1, 0), int64(256<<10),
		bodiesLimit(0, 2<<30), int64(128<<20), // A sixteenth of the memory
		bodiesLimit(0, 0), int64(1<<30), // Not known
	)
}
