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
	"crypto/sha256"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// TestDLRU_OwnerHash checks ownerOfIn against the hash that replicas on earlier releases compute, since replicas
// on different releases must agree on every key's owner.
func TestDLRU_OwnerHash(t *testing.T) {
	reference := func(key string, members []string) string {
		var owner string
		var best []byte
		for _, id := range members {
			h := sha256.New()
			h.Write([]byte(key))
			h.Write([]byte{0})
			h.Write([]byte(id))
			sum := h.Sum(nil)
			if best == nil || bytes.Compare(sum, best) > 0 {
				best = sum
				owner = id
			}
		}
		return owner
	}
	members := []string{"id-alpha", "id-beta", "id-gamma", "id-delta", "id-epsilon"}
	keys := []string{"", "k", "key0", strings.Repeat("x", 250), strings.Repeat("y", 300)}
	for range 1000 {
		b := make([]byte, rand.IntN(64))
		for i := range b {
			b[i] = byte(rand.IntN(256))
		}
		keys = append(keys, string(b))
	}
	for _, key := range keys {
		for n := 0; n <= len(members); n++ {
			got, want := ownerOfIn(key, members[:n]), reference(key, members[:n])
			if got != want {
				t.Fatalf("owner of %q among %v = %q, want %q", key, members[:n], got, want)
			}
		}
	}
	if allocs := testing.AllocsPerRun(100, func() { ownerOfIn("key0", members) }); allocs != 0 {
		t.Errorf("ownerOfIn allocates %v times per call", allocs)
	}
	long := strings.Repeat("z", 512)
	if allocs := testing.AllocsPerRun(100, func() { ownerOfIn(long, members) }); allocs > 1 {
		t.Errorf("ownerOfIn allocates %v times per call for a long key", allocs)
	}
}

// TestDLRU_TransitionWindow checks that the previous generation is offered only within the transition window, and
// that a membership change or a longer offload duration opens the window again once it has closed.
func TestDLRU_TransitionWindow(t *testing.T) {
	t.Parallel()
	c := &Cache{offloadDuration: time.Second}
	prevGen := func() string {
		c.mux.RLock()
		defer c.mux.RUnlock()
		return c.prevGenerationLocked()
	}
	change := func(members ...string) {
		c.mux.Lock()
		c.applyMembersLocked(members)
		c.mux.Unlock()
	}
	age := func(d time.Duration) {
		c.mux.Lock()
		c.genChangedAt = c.genChangedAt.Add(-d)
		c.mux.Unlock()
	}

	change("id-a")
	if got := prevGen(); got != "" {
		t.Errorf("previous generation of the first membership set = %q, want none", got)
	}
	change("id-a", "id-b")
	if got, want := prevGen(), generationOf([]string{"id-a"}); got != want {
		t.Errorf("previous generation within the window = %q, want %q", got, want)
	}
	age(3 * time.Second)
	if got := prevGen(); got != "" {
		t.Errorf("previous generation after the window = %q, want none", got)
	}

	// A longer window takes in the change again
	err := c.SetOffloadDuration(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := prevGen(), generationOf([]string{"id-a"}); got != want {
		t.Errorf("previous generation within the longer window = %q, want %q", got, want)
	}
	age(3 * time.Hour)
	if got := prevGen(); got != "" {
		t.Errorf("previous generation after the longer window = %q, want none", got)
	}

	// A membership change opens a new window
	change("id-a", "id-b", "id-c")
	if got, want := prevGen(), generationOf([]string{"id-a", "id-b"}); got != want {
		t.Errorf("previous generation after a membership change = %q, want %q", got, want)
	}
}

// TestDLRU_Reroute checks that a route taken before the membership lock is kept only while the membership sets it
// was taken from are current.
func TestDLRU_Reroute(t *testing.T) {
	t.Parallel()
	c := &Cache{offloadDuration: time.Hour}
	c.mux.Lock()
	defer c.mux.Unlock()
	c.applyMembersLocked([]string{"id-a"})
	c.applyMembersLocked([]string{"id-a", "id-b"})
	rt := c.routeLocked("key")

	if got := c.rerouteLocked("key", rt); got != rt {
		t.Errorf("route under unchanged membership = %+v, want %+v", got, rt)
	}
	if got := c.rerouteLocked("key", route{}); got != rt {
		t.Errorf("zero route = %+v, want %+v", got, rt)
	}

	// The same set again, after another one, has a different previous set
	c.applyMembersLocked([]string{"id-a", "id-b", "id-c"})
	c.applyMembersLocked([]string{"id-a", "id-b"})
	want := c.routeLocked("key")
	if want.gen != rt.gen || want.prevGen == rt.prevGen {
		t.Fatalf("membership did not return to the same set with a new previous set")
	}
	if got := c.rerouteLocked("key", rt); got != want {
		t.Errorf("route after the set changed and changed back = %+v, want %+v", got, want)
	}

	// The window closes
	c.genChangedAt = c.genChangedAt.Add(-3 * time.Hour)
	want = route{owner: ownerOfIn("key", c.members), gen: c.generation}
	if got := c.rerouteLocked("key", rt); got != want {
		t.Errorf("route after the window closed = %+v, want %+v", got, want)
	}
}
