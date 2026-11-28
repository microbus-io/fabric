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
	"bytes"
	"testing"
	"unsafe"

	"github.com/microbus-io/testarossa"
)

func TestMem_Recycle(t *testing.T) {
	// No parallel
	assert := testarossa.For(t)

	block1 := Alloc(1024)
	assert.Equal(0, len(*block1))
	assert.Equal(1024, cap(*block1))
	*block1 = append(*block1, '1')

	block2 := Alloc(1024)
	assert.Equal(0, len(*block2))
	assert.Equal(1024, cap(*block2))
	*block2 = append(*block2, '2')
	assert.True(unsafe.SliceData(*block1) != unsafe.SliceData(*block2))

	data1 := unsafe.SliceData(*block1)
	Free(block1)

	// The pool hands back the same block, reset to length 0. Under the race detector sync.Pool drops a random share
	// of what it is given, so the block may be a new one.
	block3 := Alloc(1024)
	assert.Equal(0, len(*block3))
	assert.Equal(1024, cap(*block3))
	if !raceEnabled {
		assert.True(block3 == block1)
		assert.True(data1 == unsafe.SliceData(*block3))
		assert.Equal([]byte("1"), (*block3)[:1])
	}
	Free(block2)
	Free(block3)
}

func TestMem_Grow(t *testing.T) {
	// No parallel
	assert := testarossa.For(t)

	block1 := Alloc(2<<10 + 1)
	assert.Len(*block1, 0)
	assert.Equal(4<<10, cap(*block1))

	// A buffer writes into the block until it outgrows it, then moves to an array of its own
	buf := bytes.NewBuffer(*block1)
	buf.Write(bytes.Repeat([]byte{'1'}, 1<<10))
	assert.True(unsafe.SliceData(*block1) == unsafe.SliceData(buf.Bytes()))
	buf.Write(bytes.Repeat([]byte{'2'}, 4<<10))
	assert.True(unsafe.SliceData(*block1) != unsafe.SliceData(buf.Bytes()))
	assert.Len(*block1, 0)
	assert.Equal(4<<10, cap(*block1))

	// The block goes back to its pool untouched by the growth
	data1 := unsafe.SliceData(*block1)
	Free(block1)
	block2 := Alloc(2<<10 + 2)
	assert.Len(*block2, 0)
	assert.Equal(4<<10, cap(*block2))
	if !raceEnabled {
		assert.True(data1 == unsafe.SliceData(*block2))
		assert.Equal(byte('1'), (*block2)[:1][0])
	}
	Free(block2)
}

func TestMem_TooLarge(t *testing.T) {
	// No parallel
	assert := testarossa.For(t)

	// A request larger than the largest pool class falls through to a plain allocation, which comes back
	// zero-length with capacity for the request, like a pooled block, and is not pooled when freed
	const size = 8 << 20 // 8MB, above the 4MB largest class
	block1 := Alloc(size)
	assert.Equal(0, len(*block1))
	assert.Equal(size, cap(*block1))
	*block1 = append(*block1, []byte("X2865374563X")...)
	assert.Equal([]byte("X2865374563X"), *block1)
	Free(block1)

	block2 := Alloc(size)
	assert.True(block2 != block1)
	assert.NotEqual([]byte("X2865374563X"), (*block2)[:12])
	Free(block2)
}

func TestMem_FreeIgnores(t *testing.T) {
	// No parallel
	assert := testarossa.For(t)

	// Neither nil nor a block whose capacity is not a pool size is pooled
	Free(nil)
	odd := make([]byte, 0, 1000)
	Free(&odd)
	block := Alloc(1000)
	assert.Equal(1024, cap(*block))
	Free(block)
}

func TestMem_NoAllocations(t *testing.T) {
	// No parallel
	if raceEnabled {
		t.Skip("sync.Pool drops items at random under the race detector")
	}
	assert := testarossa.For(t)

	Free(Alloc(100))
	allocs := testing.AllocsPerRun(1000, func() {
		block := Alloc(100)
		*block = append(*block, "hello"...)
		Free(block)
	})
	assert.Equal(0.0, allocs)
}
