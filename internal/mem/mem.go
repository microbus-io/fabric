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
	"sync"
)

// numPools is the number of pools, of blocks from 1KB to 4MB, each twice the size of the one before.
const numPools = 13

var (
	pools [numPools]*sync.Pool
)

// init sets up the sized pools.
func init() {
	for i := range numPools {
		sizeBytes := 1 << (i + 10)
		pools[i] = &sync.Pool{
			New: func() any {
				buf := make([]byte, 0, sizeBytes)
				return &buf
			},
		}
	}
}

/*
Alloc returns a pointer to a memory block with a length of 0 and a capacity of at least the indicated byte size. The bytes
in its capacity are not zeroed. Pass the same pointer to [Free] once the block is no longer used. A block that is not
freed is left to the garbage collector.

A buffer that outgrows the block moves to an array of its own and leaves the block as it is, so free the block all the
same.

Example:

	block := mem.Alloc(size)
	defer mem.Free(block)
	buf := bytes.NewBuffer(*block)
*/
func Alloc(byteSize int) *[]byte {
	for i := range numPools {
		if byteSize <= 1<<(i+10) {
			block := pools[i].Get().(*[]byte)
			*block = (*block)[:0]
			return block
		}
	}
	block := make([]byte, 0, byteSize)
	return &block
}

// Free gives a memory block that [Alloc] returned back to its pool. A block whose capacity is not one of the pool's sizes,
// such as one larger than 4MB, is left to the garbage collector. Free a block only once, and do not use it, or a slice of
// it, afterwards, since another caller may get it. A nil block is ignored.
func Free(block *[]byte) {
	if block == nil {
		return
	}
	for i := range numPools {
		if cap(*block) == 1<<(i+10) {
			pools[i].Put(block)
			return
		}
	}
}
