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
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/seamster"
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

// TestDLRU_Outranks checks that a key moves to a joiner exactly when the joiner outranks the key's owner, which is
// what lets a member find the keys that move to a joiner with one hash per key.
func TestDLRU_Outranks(t *testing.T) {
	members := []string{"id-alpha", "id-beta", "id-gamma"}
	joiner := "id-delta"
	for i := range 2000 {
		key := "key" + strings.Repeat("x", i%300) + string(rune('a'+i%26))
		owner := ownerOfIn(key, members)
		moves := ownerOfIn(key, append([]string{joiner}, members...)) == joiner
		if outranks(key, joiner, owner) != moves {
			t.Fatalf("outranks(%q, %s, %s) = %v, want %v", key, joiner, owner, !moves, moves)
		}
	}
	if allocs := testing.AllocsPerRun(100, func() { outranks("key0", "id-alpha", "id-beta") }); allocs != 0 {
		t.Errorf("outranks allocates %v times per call", allocs)
	}
}

// idStub is a stand-in for a microservice that only has an ID.
type idStub struct {
	Service
}

func (idStub) ID() string { return "id-self" }

// TestDLRU_GoodbyeOfDroppedMember checks that a goodbye from a member that was dropped for failing its probes confirms
// that its attempt ended, and that one of an earlier attempt does not.
func TestDLRU_GoodbyeOfDroppedMember(t *testing.T) {
	c := &Cache{
		svc:       idStub{},
		state:     stateActive,
		lifetime:  context.Background(),
		seams:     seamster.New(false),
		members:   map[string]uint64{"id-self": 1, "id-owner": 2},
		memberIDs: []string{"id-owner", "id-self"},
		attempt:   1,
		goodbyes:  map[string]goodbye{},
		dropped:   map[string]uint64{},
	}
	if !c.dropMemberLocked("id-owner", 2) {
		t.Fatal("the member was not dropped")
	}
	for _, attempt := range []int{1, 2} {
		r := httptest.NewRequest(http.MethodPost, "/all?do=goodbye&att="+strconv.Itoa(attempt), nil)
		frame.Of(r).SetFromID("id-owner")
		err := c.handleGoodbye(httptest.NewRecorder(), r)
		if err != nil {
			t.Fatal(err)
		}
		ended := attempt == 2
		if c.saidGoodbyeLocked("id-owner", 2) != ended || (c.dropped["id-owner"] == 0) != ended {
			t.Errorf("after a goodbye of attempt %d, attempt 2 is taken to have ended: %v", attempt, !ended)
		}
	}
}

// TestDLRU_AttemptsIncrease checks that every attempt is higher than the ones before it in the process.
func TestDLRU_AttemptsIncrease(t *testing.T) {
	last := nextAttempt()
	for range 100 {
		next := nextAttempt()
		if next <= last {
			t.Fatalf("attempt %d follows %d", next, last)
		}
		last = next
	}
}
