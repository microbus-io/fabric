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
	"iter"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/lru"
	"github.com/microbus-io/fabric/pub"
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

// retirementService is a stand-in for a microservice whose addressed requests all succeed and whose broadcasts reach
// no one.
type retirementService struct {
	Service
	resetPrompts int
}

func (*retirementService) ID() string { return "id-self" }

func (s *retirementService) Request(context.Context, ...pub.Option) (*http.Response, error) {
	s.resetPrompts++
	return &http.Response{StatusCode: http.StatusOK}, nil
}

func (*retirementService) Publish(context.Context, ...pub.Option) iter.Seq[*pub.Response] {
	return func(func(*pub.Response) bool) {}
}

// newRetirementCache returns an active cache whose view holds only itself, which has just removed "id-owner" at
// attempt 2 for failing its probes, and owes it a reset at that attempt.
func newRetirementCache() (*Cache, *retirementService) {
	svc := &retirementService{}
	members := map[string]uint64{"id-self": 1}
	return &Cache{
		svc:          svc,
		localCache:   lru.New[string, []byte](1024, time.Hour),
		state:        stateActive,
		lifetime:     context.Background(),
		seams:        seamster.New(false),
		pingInterval: time.Minute,
		basePath:     "https://test.cache.dlru:888/dcache/testcache",
		members:      members,
		memberIDs:    []string{"id-self"},
		attempt:      1,
		digest:       digestOf(members),
		departed:     map[string]attemptAt{"id-owner": {attempt: 2, at: time.Now()}},
		owed:         map[string]owedReset{"id-owner": {attempt: 2}},
	}, svc
}

// TestDLRU_OwedResetSurvivesRecentProbeRemoval checks that the grace period of a reset owed to an owner removed for
// failing its probes counts from when the owner left the view, not from when the reset became owed.
func TestDLRU_OwedResetSurvivesRecentProbeRemoval(t *testing.T) {
	c, svc := newRetirementCache()
	c.discoverPeers(t.Context())
	if svc.resetPrompts != 1 {
		t.Errorf("a reset owed to an owner removed just now was dropped, prompts=%d", svc.resetPrompts)
	}

	// Once the owner has been out of the view for longer than the grace period, the reset expires
	c, svc = newRetirementCache()
	c.owed["id-owner"] = owedReset{attempt: 2, absentSince: time.Now().Add(-3 * time.Minute)}
	c.discoverPeers(t.Context())
	if svc.resetPrompts != 0 {
		t.Errorf("a reset owed past its grace period was prompted, prompts=%d", svc.resetPrompts)
	}
}

// TestDLRU_GoodbyeConfirmsEarlierProbeRemoval checks that a goodbye from a member already removed for failing its
// probes confirms that its attempt ended.
func TestDLRU_GoodbyeConfirmsEarlierProbeRemoval(t *testing.T) {
	c, _ := newRetirementCache()
	r := httptest.NewRequest(http.MethodPost, "/all?do=goodbye&att=2", nil)
	frame.Of(r).SetFromID("id-owner")
	err := c.handleGoodbye(httptest.NewRecorder(), r)
	if err != nil {
		t.Fatal(err)
	}
	c.mux.RLock()
	moved := c.movedOnLocked("id-owner", 2)
	c.mux.RUnlock()
	if !moved {
		t.Error("the later goodbye did not confirm that the probe-removed attempt ended")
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
