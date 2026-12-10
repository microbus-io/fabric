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

package dlru_test

import (
	"context"
	"fmt"
	"iter"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
)

const stressCacheName = "stress"

// stressFaults sets the faults a stress transport injects into the cache's own traffic. A connected subscriber never
// drops a message, since the transport sets no pending limits, so a request is only ever late, never lost.
type stressFaults struct {
	sendDelay   time.Duration // A request waits up to this long before it is sent
	handleDelay time.Duration // A request waits up to this long before it is handled
	late        float64       // The chance that an addressed request is delivered after its sender gave up on it
}

// errAckTimeout and errAnswerTimeout are the errors a sender sees when a request is not acked in time, and when it is
// acked but not answered in time.
var (
	errAckTimeout    = errors.New("ack timeout", http.StatusNotFound, "[ack_timeout]")
	errAnswerTimeout = errors.New("timeout", http.StatusRequestTimeout, "[time_budget]")
)

// stressTransport is the dlru.Service of a stress replica. It injects faults into the cache's traffic and can cut
// the replica off, as a disconnected NATS client is: its requests are not acked and its broadcasts get no answers.
// It reports a LOCAL deployment so the cache takes its production paths.
type stressTransport struct {
	*connector.Connector
	faults    atomic.Pointer[stressFaults]
	cutOff    atomic.Bool
	late      *sync.WaitGroup
	published chan struct{} // Closed on the first broadcast, which is the cache's announce, if not nil
	once      sync.Once
	unheard   atomic.Bool // The replica's answers to broadcast announces go unheard
}

func (s *stressTransport) Deployment() string {
	return connector.LOCAL
}

func (s *stressTransport) delay(d time.Duration) {
	if d > 0 {
		time.Sleep(time.Duration(rand.Int64N(int64(d))))
	}
}

func (s *stressTransport) Publish(ctx context.Context, opts ...pub.Option) iter.Seq[*pub.Response] {
	if s.cutOff.Load() {
		return func(func(*pub.Response) bool) {}
	}
	if f := s.faults.Load(); f != nil {
		s.delay(f.sendDelay)
	}
	if s.published != nil {
		s.once.Do(func() { close(s.published) })
	}
	return s.Connector.Publish(ctx, opts...)
}

func (s *stressTransport) Request(ctx context.Context, opts ...pub.Option) (*http.Response, error) {
	if s.cutOff.Load() {
		return nil, errAckTimeout
	}
	f := s.faults.Load()
	if f == nil {
		return s.Connector.Request(ctx, opts...)
	}
	s.delay(f.sendDelay)
	if rand.Float64() < f.late {
		s.late.Go(func() {
			time.Sleep(time.Duration(rand.Int64N(int64(300 * time.Millisecond))))
			lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_, _ = s.Connector.Request(lctx, opts...)
		})
		if rand.IntN(2) == 0 {
			return nil, errAckTimeout
		}
		return nil, errAnswerTimeout
	}
	return s.Connector.Request(ctx, opts...)
}

func (s *stressTransport) Subscribe(name string, handler sub.HTTPHandler, opts ...sub.Option) error {
	return s.Connector.Subscribe(name, func(w http.ResponseWriter, r *http.Request) error {
		if f := s.faults.Load(); f != nil {
			s.delay(f.handleDelay)
		}
		if s.unheard.Load() && strings.HasSuffix(r.URL.Path, "/all") && r.URL.Query().Get("do") == "announce" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return nil
		}
		return handler(w, r)
	}, opts...)
}

// stressReplica is one replica of the cache under stress. Operations hold ops for reading, and closing the replica
// holds it for writing, so a replica is never used after it closes.
type stressReplica struct {
	con       *connector.Connector
	transport *stressTransport
	cache     *dlru.Cache
	ops       sync.RWMutex
	closed    bool
	disturbed atomic.Bool // A fault is toggling the replica's subscriptions, which must not overlap
}

// stressOp is one operation of the history, or a membership event when key is empty.
type stressOp struct {
	kind    string // store, delete, load, clear, deletePrefix, or an event such as join, crash or cutoff
	key     string
	value   string // The value stored, or the value a load returned
	hit     bool
	err     error
	start   time.Time
	end     time.Time
	replica string
}

// stressConfig describes one stress scenario.
type stressConfig struct {
	initial, min, max int
	duration          time.Duration
	workers           int
	keys              int
	churnEvery        time.Duration
	crash             float64 // The chance that a leave is a crash, with no goodbye
	cutOff            float64 // The chance that a churn event cuts a replica off for a while instead
	mute              float64 // The chance that a churn event mutes a replica for a while instead
	deaf              float64 // The chance that a join goes unheard by a member, when it broadcasts its announce
	joinCrash         float64 // The chance that a join crashes partway
	faults            *stressFaults
	strict            bool // The scenario must keep the contract throughout, not only heal
}

// stressRun holds the state of a running scenario.
type stressRun struct {
	t          *testing.T
	ctx        context.Context
	cfg        stressConfig
	host       string
	plane      string
	deployment string
	late       sync.WaitGroup
	mux        sync.Mutex
	replicas   []*stressReplica
	history    []stressOp
	writeSeq   atomic.Int64
}

func (s *stressRun) record(op stressOp) {
	s.mux.Lock()
	s.history = append(s.history, op)
	s.mux.Unlock()
}

func (s *stressRun) live() []*stressReplica {
	s.mux.Lock()
	defer s.mux.Unlock()
	return slices.Clone(s.replicas)
}

// startConnector starts the connector of a new replica.
func (s *stressRun) startConnector() (*connector.Connector, error) {
	con := connector.New(s.host)
	// A connector started off the test's goroutine does not detect the test, so every replica takes the plane and
	// deployment of the first
	s.mux.Lock()
	plane, deployment := s.plane, s.deployment
	s.mux.Unlock()
	if plane != "" {
		_ = con.SetPlane(plane)
		_ = con.SetDeployment(deployment)
	}
	err := con.Startup(s.ctx)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return con, nil
}

// joinAndCrash starts a new replica that crashes while it joins: soon after it announces, its connector shuts down,
// which takes its subscriptions off the bus without a goodbye. The crash waits for the announce, since by then the
// cache has activated its subscriptions, and a process that crashes runs no shutdown alongside them.
func (s *stressRun) joinAndCrash() {
	start := time.Now()
	con, err := s.startConnector()
	if err != nil {
		s.t.Errorf("startup: %v", err)
		return
	}
	transport := &stressTransport{Connector: con, late: &s.late, published: make(chan struct{})}
	transport.faults.Store(s.cfg.faults)
	crashed := make(chan struct{})
	go func() {
		defer close(crashed)
		select {
		case <-transport.published:
		case <-time.After(5 * time.Second):
		}
		time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
		con.Shutdown(context.Background())
	}()
	cache, err := dlru.NewCache(s.ctx, transport, stressCacheName)
	<-crashed
	if err == nil {
		cache.Seams().Inject(dlru.FaultSkipGoodbye)
		_ = cache.Close(context.Background())
	}
	s.record(stressOp{kind: "joincrash", start: start, end: time.Now(), replica: con.ID()})
}

// bulkDelete clears the cache, or deletes the keys with a random prefix, from a random live replica.
func (s *stressRun) bulkDelete() {
	live := s.live()
	if len(live) == 0 {
		return
	}
	r := live[rand.IntN(len(live))]
	r.ops.RLock()
	defer r.ops.RUnlock()
	if r.closed {
		return
	}
	op := stressOp{kind: "clear", key: "*", replica: r.con.ID(), start: time.Now()}
	if rand.IntN(2) == 0 {
		op.kind = "deletePrefix"
		op.key = fmt.Sprintf("k%d", 1+rand.IntN(9))
		op.err = r.cache.DeletePrefix(s.ctx, op.key)
	} else {
		op.err = r.cache.Clear(s.ctx)
	}
	op.end = time.Now()
	s.record(op)
}

// join starts a new replica and adds it to the live set.
func (s *stressRun) join() {
	start := time.Now()
	con, err := s.startConnector()
	if err != nil {
		s.t.Errorf("startup: %v", err)
		return
	}
	transport := &stressTransport{Connector: con, late: &s.late}
	transport.faults.Store(s.cfg.faults)
	cache, err := dlru.NewCache(s.ctx, transport, stressCacheName)
	if err != nil {
		s.t.Errorf("new cache: %v", err)
		con.Shutdown(context.Background())
		return
	}
	cache.SetTiming(100*time.Millisecond, 100*time.Millisecond, 200*time.Millisecond)
	err = cache.SetPingInterval(200 * time.Millisecond)
	if err != nil {
		s.t.Errorf("ping interval: %v", err)
	}
	r := &stressReplica{con: con, transport: transport, cache: cache}
	s.mux.Lock()
	s.replicas = append(s.replicas, r)
	if s.plane == "" {
		s.plane, s.deployment = con.Plane(), con.Deployment()
	}
	s.mux.Unlock()
	s.record(stressOp{kind: "join", start: start, end: time.Now(), replica: con.ID()})
}

// leave closes a replica, with or without a goodbye, and removes it from the live set.
func (s *stressRun) leave(crash bool) {
	s.mux.Lock()
	if len(s.replicas) <= s.cfg.min {
		s.mux.Unlock()
		return
	}
	i := rand.IntN(len(s.replicas))
	r := s.replicas[i]
	s.replicas = slices.Delete(s.replicas, i, i+1)
	s.mux.Unlock()
	start := time.Now()
	r.ops.Lock()
	r.closed = true
	r.ops.Unlock()
	kind := "leave"
	if crash {
		kind = "crash"
		r.cache.Seams().Inject(dlru.FaultSkipGoodbye)
	}
	_ = r.cache.Close(s.ctx)
	s.record(stressOp{kind: kind, start: start, end: time.Now(), replica: r.con.ID()})
	s.late.Go(func() {
		r.con.Shutdown(context.Background())
	})
}

// joinWithDeafMember starts a new replica while a random member's answer to its broadcast announce goes unheard.
func (s *stressRun) joinWithDeafMember() {
	live := s.live()
	if len(live) == 0 {
		s.join()
		return
	}
	r := live[rand.IntN(len(live))]
	r.ops.RLock()
	defer r.ops.RUnlock()
	if r.closed || !r.disturbed.CompareAndSwap(false, true) {
		s.join()
		return
	}
	defer r.disturbed.Store(false)
	// The member still receives every other broadcast, and answers the joiner's repeated announces
	start := time.Now()
	r.transport.unheard.Store(true)
	s.join()
	time.Sleep(time.Duration(rand.IntN(300)) * time.Millisecond)
	r.transport.unheard.Store(false)
	s.record(stressOp{kind: "deaf", start: start, end: time.Now(), replica: r.con.ID()})
}

// disturb cuts a replica off from its peers, or mutes it, for a while.
func (s *stressRun) disturb(cutOff bool) {
	live := s.live()
	if len(live) == 0 {
		return
	}
	r := live[rand.IntN(len(live))]
	d := time.Duration(200+rand.IntN(400)) * time.Millisecond
	start := time.Now()
	r.ops.RLock()
	defer r.ops.RUnlock()
	if r.closed || !r.disturbed.CompareAndSwap(false, true) {
		return
	}
	defer r.disturbed.Store(false)
	if cutOff {
		r.transport.cutOff.Store(true)
		for _, name := range []string{"DcacheStressAll", "DcacheStressOne"} {
			err := r.con.DeactivateSubscription(s.ctx, name)
			if err != nil {
				s.t.Errorf("deactivate %s: %v", name, err)
			}
		}
		time.Sleep(d)
		for _, name := range []string{"DcacheStressOne", "DcacheStressAll"} {
			err := r.con.ActivateSubscription(name)
			if err != nil {
				s.t.Errorf("activate %s: %v", name, err)
			}
		}
		r.transport.cutOff.Store(false)
		s.record(stressOp{kind: "cutoff", start: start, end: time.Now(), replica: r.con.ID()})
		return
	}
	r.cache.Seams().InjectN(dlru.FaultMute, math.MaxInt)
	time.Sleep(d)
	r.cache.Seams().Withdraw(dlru.FaultMute)
	s.record(stressOp{kind: "mute", start: start, end: time.Now(), replica: r.con.ID()})
}

// work runs random operations on random live replicas until ctx is done.
func (s *stressRun) work(ctx context.Context) {
	for ctx.Err() == nil {
		live := s.live()
		if len(live) == 0 {
			time.Sleep(time.Millisecond)
			continue
		}
		r := live[rand.IntN(len(live))]
		key := fmt.Sprintf("k%d", rand.IntN(s.cfg.keys))
		r.ops.RLock()
		if r.closed {
			r.ops.RUnlock()
			continue
		}
		op := stressOp{key: key, replica: r.con.ID()}
		octx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
		op.start = time.Now()
		switch roll := rand.IntN(100); {
		case roll < 45:
			op.kind = "load"
			var value []byte
			value, op.hit, op.err = r.cache.Load(octx, key)
			op.value = string(value)
		case roll < 85:
			op.kind = "store"
			op.value = fmt.Sprintf("w%d", s.writeSeq.Add(1))
			op.err = r.cache.Store(octx, key, []byte(op.value))
		default:
			op.kind = "delete"
			op.err = r.cache.Delete(octx, key)
		}
		op.end = time.Now()
		cancel()
		r.ops.RUnlock()
		s.record(op)
	}
}

// converged reports whether every live replica is active with the live set as its view.
func (s *stressRun) converged() bool {
	live := s.live()
	var ids []string
	for _, r := range live {
		ids = append(ids, r.con.ID())
	}
	slices.Sort(ids)
	for _, r := range live {
		if r.cache.State() != dlru.StateActive || !slices.Equal(r.cache.Members(), ids) {
			return false
		}
	}
	return true
}

// checkHistory returns the loads of the history that break the contract. Each store writes a unique value, so a
// loaded value names its write. Writes that returned an error have an unknown outcome and are left out. A load
// breaks the contract if it returns the value of write W while a successful write of the same key started after W
// returned and returned before the load began, or if it returns a value older than one a load that ended before it
// began returned. Only the loads that began at or after since are checked.
func checkHistory(history []stressOp, since time.Time) []string {
	stores := map[string]stressOp{}
	writes := map[string][]stressOp{}
	loads := map[string][]stressOp{}
	for _, op := range history {
		switch op.kind {
		case "store":
			stores[op.value] = op
			if op.err == nil {
				writes[op.key] = append(writes[op.key], op)
			}
		case "delete":
			if op.err == nil {
				writes[op.key] = append(writes[op.key], op)
			}
		case "load":
			if op.err == nil && op.hit {
				loads[op.key] = append(loads[op.key], op)
			}
		}
	}
	// A clear deletes every key, and a predicate delete each key with its prefix
	for _, op := range history {
		if (op.kind != "clear" && op.kind != "deletePrefix") || op.err != nil {
			continue
		}
		for key := range loads {
			if op.kind == "clear" || strings.HasPrefix(key, op.key) {
				writes[key] = append(writes[key], op)
			}
		}
	}
	var violations []string
	for key, keyLoads := range loads {
		// The writes, and the loads that returned the value of a successful store, each indexed by when they ended
		var ws, ls []stressSpan
		for _, op := range writes[key] {
			ws = append(ws, stressSpan{start: op.start, end: op.end, op: op})
		}
		for _, op := range keyLoads {
			w, ok := stores[op.value]
			if ok && w.err == nil {
				ls = append(ls, stressSpan{start: w.start, end: op.end, op: op})
			}
		}
		writeSpans, loadSpans := newStressSpans(ws), newStressSpans(ls)
		for _, load := range keyLoads {
			if load.start.Before(since) {
				continue
			}
			w, ok := stores[load.value]
			if !ok || w.key != key {
				violations = append(violations, fmt.Sprintf("load of %s at %s returned %q, which was never written to it",
					key, load.replica, load.value))
				continue
			}
			if w.err != nil {
				continue
			}
			later, ok := writeSpans.latestStartBefore(load.start)
			if ok && later.start.After(w.end) {
				violations = append(violations, fmt.Sprintf(
					"load of %s at %s returned %s (stored at %s, ended %s), superseded by %s %q at %s, which ended %s before "+
						"the load began",
					key, load.replica, load.value, w.replica, w.end.Format("15:04:05.000"), later.op.kind, later.op.value,
					later.op.replica, load.start.Sub(later.end)))
				continue
			}
			earlier, ok := loadSpans.latestStartBefore(load.start)
			if ok && earlier.start.After(w.end) {
				violations = append(violations, fmt.Sprintf(
					"load of %s at %s returned %s after a load at %s had returned the later %s",
					key, load.replica, load.value, earlier.op.replica, earlier.op.value))
			}
		}
	}
	return violations
}

// stressSpan is an operation's interval, or a load's end paired with the start of the store whose value it returned.
type stressSpan struct {
	start, end time.Time
	op         stressOp
}

// stressSpans indexes spans by when they ended, to find the latest-starting span that ended before a time.
type stressSpans struct {
	byEnd  []stressSpan
	latest []int // The index of the latest-starting span among byEnd[:i+1]
}

func newStressSpans(spans []stressSpan) stressSpans {
	sort.Slice(spans, func(i, j int) bool { return spans[i].end.Before(spans[j].end) })
	latest := make([]int, len(spans))
	for i := range spans {
		latest[i] = i
		if i > 0 && !spans[i].start.After(spans[latest[i-1]].start) {
			latest[i] = latest[i-1]
		}
	}
	return stressSpans{byEnd: spans, latest: latest}
}

// latestStartBefore returns the latest-starting span that ended before t.
func (s stressSpans) latestStartBefore(t time.Time) (stressSpan, bool) {
	i := sort.Search(len(s.byEnd), func(i int) bool { return !s.byEnd[i].end.Before(t) })
	if i == 0 {
		return stressSpan{}, false
	}
	return s.byEnd[s.latest[i-1]], true
}

// runStress runs a stress scenario: random operations across churning replicas under the configured faults. It
// then stops the churn and the faults, waits for the replicas to converge, and checks that every replica serves the
// last value stored, or misses. A strict scenario must also keep the contract throughout.
func runStress(t *testing.T, cfg stressConfig) {
	ctx := t.Context()
	s := &stressRun{t: t, ctx: ctx, cfg: cfg, host: strings.ToLower(strings.ReplaceAll(t.Name(), "_", "")) + ".dlru"}
	defer func() {
		for _, r := range s.live() {
			r.ops.Lock()
			r.closed = true
			r.ops.Unlock()
			_ = r.cache.Close(context.Background())
			r.con.Shutdown(context.Background())
		}
		s.late.Wait()
	}()
	for range cfg.initial {
		s.join()
	}
	if !eventually(5*time.Second, s.converged) {
		t.Fatal("the initial replicas did not converge")
	}

	wctx, stop := context.WithTimeout(ctx, cfg.duration)
	defer stop()
	var workers sync.WaitGroup
	for range cfg.workers {
		workers.Go(func() { s.work(wctx) })
	}
	var churn sync.WaitGroup
	churn.Go(func() {
		for {
			select {
			case <-wctx.Done():
				return
			case <-time.After(time.Duration(rand.Int64N(int64(cfg.churnEvery)))):
			}
			n := len(s.live())
			if rand.IntN(6) == 0 {
				// Clear and the predicate deletes run during joins and leaves
				churn.Go(s.bulkDelete)
			}
			switch roll := rand.Float64(); {
			case roll < cfg.cutOff:
				churn.Go(func() { s.disturb(true) })
			case roll < cfg.cutOff+cfg.mute:
				churn.Go(func() { s.disturb(false) })
			case n < cfg.max && (n <= cfg.min || rand.IntN(2) == 0):
				switch roll := rand.Float64(); {
				case roll < cfg.deaf:
					s.joinWithDeafMember()
				case roll < cfg.deaf+cfg.joinCrash:
					churn.Go(s.joinAndCrash)
				default:
					s.join()
				}
			default:
				s.leave(rand.Float64() < cfg.crash)
			}
		}
	})
	workers.Wait()
	churn.Wait()

	// Stop the faults and let the replicas converge
	for _, r := range s.live() {
		r.transport.faults.Store(nil)
	}
	s.late.Wait()
	if !eventually(15*time.Second, s.converged) {
		for _, r := range s.live() {
			t.Logf("%s: state=%s members=%v", r.con.ID(), r.cache.State(), r.cache.Members())
		}
		t.Fatal("the replicas did not converge once the faults stopped")
	}

	// Once healed, the cache keeps the contract whatever the faults were, so every replica reads every key before
	// anything is written again, which would hide a superseded value that survived
	healed := time.Now()
	for k := range cfg.keys {
		key := fmt.Sprintf("k%d", k)
		for _, r := range s.live() {
			op := stressOp{kind: "load", key: key, replica: r.con.ID(), start: time.Now()}
			var value []byte
			value, op.hit, op.err = r.cache.Load(ctx, key, dlru.NoBump())
			op.value = string(value)
			op.end = time.Now()
			s.record(op)
		}
	}
	for _, v := range checkHistory(s.history, healed) {
		t.Errorf("after healing, %s", v)
	}

	// Every replica serves the last value stored, or misses
	unhealed := 0
	for k := range cfg.keys {
		key := fmt.Sprintf("k%d", k)
		live := s.live()
		final := fmt.Sprintf("final%d", k)
		err := live[rand.IntN(len(live))].cache.Store(ctx, key, []byte(final))
		if err != nil {
			t.Errorf("final store of %s: %v", key, err)
			continue
		}
		for _, r := range live {
			value, ok, err := r.cache.Load(ctx, key)
			if err != nil || (ok && string(value) != final) {
				unhealed++
				t.Errorf("after healing, %s at %s: value=%q hit=%v err=%v", key, r.con.ID(), value, ok, err)
			}
		}
	}

	// No active replica holds a key that it does not own, though every key was just stored
	held := 0
	for _, r := range s.live() {
		if r.cache.State() != dlru.StateActive {
			continue
		}
		held += r.cache.LocalCache().Len()
		if stray := r.cache.StrayKeys(); len(stray) > 0 {
			t.Errorf("after healing, %s holds keys it does not own: %v", r.con.ID(), stray)
		}
	}
	if held == 0 {
		t.Error("no replica holds a key, so the ownership check checked nothing")
	}

	violations := checkHistory(s.history, time.Time{})
	stats := map[string]int{}
	for _, op := range s.history {
		stats[op.kind]++
		if op.err != nil {
			stats[op.kind+" errors"]++
		}
		if op.kind == "load" && op.hit {
			stats["load hits"]++
		}
	}
	t.Logf("ops and events: %v; violations: %d", stats, len(violations))
	if os.Getenv("DLRU_STRESS_EVENTS") != "" {
		for _, op := range s.history {
			if op.key == "" {
				t.Logf("%s %s-%s %s", op.kind, op.start.Format("15:04:05.000"), op.end.Format("15:04:05.000"), op.replica)
			}
		}
	}
	for i, v := range violations {
		if i == 20 {
			t.Logf("... and %d more", len(violations)-20)
			break
		}
		if cfg.strict {
			t.Error(v)
		} else {
			t.Log(v)
		}
	}
	if stats["load hits"] == 0 {
		t.Error("no load ever hit, so the run checked nothing")
	}
}

// TestDLRU_StressChecker checks that the history checker flags rollbacks and only rollbacks.
func TestDLRU_StressChecker(t *testing.T) {
	t0 := time.Now()
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	store := func(value string, from, to int, err error) stressOp {
		return stressOp{kind: "store", key: "k", value: value, start: at(from), end: at(to), err: err}
	}
	load := func(value string, from, to int) stressOp {
		return stressOp{kind: "load", key: "k", value: value, hit: true, start: at(from), end: at(to)}
	}
	failed := errors.New("unknown outcome")
	cases := []struct {
		name    string
		history []stressOp
		want    int
	}{
		{"in order", []stressOp{store("w1", 0, 1, nil), store("w2", 2, 3, nil), load("w2", 4, 5)}, 0},
		{"overlapping writes", []stressOp{store("w1", 0, 3, nil), store("w2", 1, 2, nil), load("w1", 4, 5)}, 0},
		{"load overlaps the later write", []stressOp{store("w1", 0, 1, nil), store("w2", 2, 5, nil), load("w1", 4, 6)}, 0},
		{"rollback", []stressOp{store("w1", 0, 1, nil), store("w2", 2, 3, nil), load("w1", 4, 5)}, 1},
		{"rollback past a delete", []stressOp{
			store("w1", 0, 1, nil), {kind: "delete", key: "k", start: at(2), end: at(3)}, load("w1", 4, 5)}, 1},
		{"failed later write", []stressOp{store("w1", 0, 1, nil), store("w2", 2, 3, failed), load("w1", 4, 5)}, 0},
		{"failed write's value", []stressOp{store("w1", 0, 1, failed), store("w2", 2, 3, nil), load("w1", 4, 5)}, 0},
		{"load goes backwards", []stressOp{
			store("w1", 0, 1, nil), store("w2", 2, 8, nil), load("w2", 3, 4), load("w1", 5, 6)}, 1},
		{"concurrent loads", []stressOp{
			store("w1", 0, 1, nil), store("w2", 2, 8, nil), load("w2", 3, 6), load("w1", 5, 7)}, 0},
		{"never written", []stressOp{load("w9", 0, 1)}, 1},
		{"rollback past a clear", []stressOp{
			store("w1", 0, 1, nil), {kind: "clear", key: "*", start: at(2), end: at(3)}, load("w1", 4, 5)}, 1},
		{"rollback past a prefix delete", []stressOp{
			store("w1", 0, 1, nil), {kind: "deletePrefix", key: "k", start: at(2), end: at(3)}, load("w1", 4, 5)}, 1},
		{"other prefix", []stressOp{
			store("w1", 0, 1, nil), {kind: "deletePrefix", key: "x", start: at(2), end: at(3)}, load("w1", 4, 5)}, 0},
		{"failed clear", []stressOp{
			store("w1", 0, 1, nil), {kind: "clear", key: "*", start: at(2), end: at(3), err: failed}, load("w1", 4, 5)}, 0},
	}
	for _, tc := range cases {
		got := checkHistory(tc.history, time.Time{})
		if len(got) != tc.want {
			t.Errorf("%s: %d violations, want %d: %v", tc.name, len(got), tc.want, got)
		}
	}

	// A rollback before the checked period is not reported, but one within it is
	rollback := []stressOp{store("w1", 0, 1, nil), store("w2", 2, 3, nil), load("w1", 4, 5), load("w1", 6, 7)}
	if got := checkHistory(rollback, at(6)); len(got) != 1 {
		t.Errorf("rollbacks since the sixth millisecond: %d violations, want 1: %v", len(got), got)
	}
}

// stressDuration returns how long each stress scenario runs, from DLRU_STRESS_DURATION if set.
func stressDuration(t *testing.T) time.Duration {
	if testing.Short() {
		t.Skip("stress tests are skipped in short mode")
	}
	s := os.Getenv("DLRU_STRESS_DURATION")
	if s == "" {
		return 2 * time.Second
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		t.Fatalf("DLRU_STRESS_DURATION: %v", err)
	}
	return d
}

// TestDLRU_StressRolling churns replicas with clean joins and leaves only. The contract must hold throughout.
func TestDLRU_StressRolling(t *testing.T) {
	runStress(t, stressConfig{
		initial: 3, min: 2, max: 6, duration: stressDuration(t), workers: 8, keys: 12,
		churnEvery: 150 * time.Millisecond, strict: true,
	})
}

// TestDLRU_StressCrashes churns replicas with joins, clean leaves, crashes, and joiners that crash partway. A crashed
// replica serves nothing, so the contract must hold throughout.
func TestDLRU_StressCrashes(t *testing.T) {
	runStress(t, stressConfig{
		initial: 4, min: 2, max: 6, duration: stressDuration(t), workers: 8, keys: 12,
		churnEvery: 150 * time.Millisecond, crash: 0.5, joinCrash: 0.3, strict: true,
	})
}

// TestDLRU_StressReordering adds random delays before requests are sent and handled, which reorders them, to
// churn with crashes. The contract must hold throughout.
func TestDLRU_StressReordering(t *testing.T) {
	runStress(t, stressConfig{
		initial: 4, min: 2, max: 6, duration: stressDuration(t), workers: 8, keys: 12,
		churnEvery: 150 * time.Millisecond, crash: 0.3, strict: true,
		faults: &stressFaults{sendDelay: 20 * time.Millisecond, handleDelay: 20 * time.Millisecond},
	})
}

// TestDLRU_StressLateDelivery adds requests delivered after their sender gave up on them, unacked or unanswered, to
// reordering and churn. A write whose outcome is unknown may still apply, so it is left out of the check, but
// writes that succeeded must never be rolled back.
func TestDLRU_StressLateDelivery(t *testing.T) {
	runStress(t, stressConfig{
		initial: 4, min: 2, max: 6, duration: stressDuration(t), workers: 8, keys: 12,
		churnEvery: 150 * time.Millisecond, crash: 0.3, joinCrash: 0.1, strict: true,
		faults: &stressFaults{sendDelay: 10 * time.Millisecond, handleDelay: 10 * time.Millisecond, late: 0.04},
	})
}

// TestDLRU_StressDeafMembers joins replicas while a member's answer to the broadcast announce goes unheard, which
// the joiner's repeated announces cover. The contract must hold throughout.
func TestDLRU_StressDeafMembers(t *testing.T) {
	runStress(t, stressConfig{
		initial: 4, min: 2, max: 6, duration: stressDuration(t), workers: 8, keys: 12,
		churnEvery: 150 * time.Millisecond, crash: 0.3, deaf: 0.7, strict: true,
	})
}

// TestDLRU_StressCutOffs cuts replicas off from their peers and mutes them for a while. Those are the failures the
// contract does not cover, so violations are reported but allowed; once the faults stop, the cache must heal.
func TestDLRU_StressCutOffs(t *testing.T) {
	runStress(t, stressConfig{
		initial: 4, min: 2, max: 6, duration: stressDuration(t), workers: 8, keys: 12,
		churnEvery: 200 * time.Millisecond, crash: 0.3, cutOff: 0.15, mute: 0.15,
		faults: &stressFaults{sendDelay: 5 * time.Millisecond, handleDelay: 5 * time.Millisecond},
	})
}
