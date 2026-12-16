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

package connector

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// heartbeatPair starts a responder and a caller whose heartbeats come every 50ms, so that a responder is presumed gone
// after 200ms of silence.
func heartbeatPair(
	t *testing.T, hostname string, handler HTTPHandler, opts ...sub.Option,
) (responder *Connector, caller *Connector) {
	ctx := t.Context()
	responder = New(hostname)
	responder.minHeartbeat = time.Millisecond
	responder.Subscribe("Work", handler, append([]sub.Option{sub.At("GET", "work"), sub.Web()}, opts...)...)
	caller = New("caller." + hostname)
	caller.heartbeat = 50 * time.Millisecond
	err := responder.Startup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { responder.Shutdown(ctx) })
	err = caller.Startup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { caller.Shutdown(ctx) })
	return responder, caller
}

// TestConnector_HeartbeatsKeepRequestAlive checks that a request that takes longer than the silence its caller
// tolerates completes, since its responder sends heartbeats while it works.
func TestConnector_HeartbeatsKeepRequestAlive(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	_, caller := heartbeatPair(t, "heartbeats.keep.request.alive.connector",
		func(w http.ResponseWriter, r *http.Request) error {
			select {
			case <-time.After(600 * time.Millisecond): // Three times the silence tolerated
			case <-r.Context().Done():
			}
			w.Write([]byte("done"))
			return nil
		},
	)
	res, err := caller.Request(t.Context(),
		pub.GET("https://heartbeats.keep.request.alive.connector/work"),
		pub.Timeout(10*time.Second),
	)
	if assert.NoError(err) {
		assert.Equal(http.StatusOK, res.StatusCode)
	}
}

// TestConnector_LostHeartbeat checks that a caller fails a request whose responder stopped sending heartbeats, as if
// its replica went away, long before the time budget ends.
func TestConnector_LostHeartbeat(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	release := make(chan bool)
	defer close(release)
	responder, caller := heartbeatPair(t, "lost.heartbeat.connector",
		func(w http.ResponseWriter, r *http.Request) error {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return nil
		},
	)
	responder.seams.InjectN(faultDropHeartbeats("Work"), 1000)

	t0 := time.Now()
	_, err := caller.Request(t.Context(),
		pub.GET("https://lost.heartbeat.connector/work"),
		pub.Timeout(10*time.Second),
	)
	elapsed := time.Since(t0)
	if assert.Error(err) {
		assert.Equal(http.StatusGone, errors.StatusCode(err))
		assert.Equal("lost_heartbeat", errors.FaultCode(err))
		assert.Zero(errors.Hop(err))
	}
	assert.True(elapsed >= 200*time.Millisecond && elapsed < 5*time.Second, "elapsed %v", elapsed)
	assert.True(responder.seams.Trips(faultDropHeartbeats("Work")) > 0)
}

// TestConnector_LostReply checks that a caller whose reply was lost learns it once the heartbeats stop, rather than at
// the end of its time budget.
func TestConnector_LostReply(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	responder, caller := heartbeatPair(t, "lost.reply.connector",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
	)
	responder.seams.Inject(faultDropResponse("Work"))

	t0 := time.Now()
	_, err := caller.Request(t.Context(),
		pub.GET("https://lost.reply.connector/work"),
		pub.Timeout(10*time.Second),
	)
	elapsed := time.Since(t0)
	if assert.Error(err) {
		assert.Equal("lost_heartbeat", errors.FaultCode(err))
	}
	assert.True(elapsed < 5*time.Second, "elapsed %v", elapsed)
	assert.Equal(1, responder.seams.Trips(faultDropResponse("Work")))
}

// TestConnector_LostHeartbeatMulticast checks that a multicast fails only the responder that went silent, and goes on
// to collect the response of the other.
func TestConnector_LostHeartbeatMulticast(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	release := make(chan bool)
	defer close(release)
	handler := func(w http.ResponseWriter, r *http.Request) error {
		select {
		case <-time.After(600 * time.Millisecond):
		case <-release:
		case <-r.Context().Done():
		}
		w.Write([]byte("done"))
		return nil
	}
	silent, caller := heartbeatPair(t, "lost.heartbeat.multicast.connector", handler, sub.NoQueue())
	silent.seams.InjectN(faultDropHeartbeats("Work"), 1000)
	alive := New("lost.heartbeat.multicast.connector")
	alive.minHeartbeat = time.Millisecond
	alive.Subscribe("Work", handler, sub.At("GET", "work"), sub.Web(), sub.NoQueue())
	err := alive.Startup(ctx)
	assert.NoError(err)
	defer alive.Shutdown(ctx)

	var responses, lost int
	for r := range caller.Publish(ctx,
		pub.GET("https://lost.heartbeat.multicast.connector/work"),
		pub.Timeout(10*time.Second),
	) {
		res, err := r.Get()
		if err != nil {
			assert.Equal("lost_heartbeat", errors.FaultCode(err))
			assert.Equal(silent.ID(), frame.Of(res).FromID()) // The ack names the responder
			lost++
		} else {
			assert.Equal(alive.ID(), frame.Of(res).FromID())
			responses++
		}
	}
	assert.Equal(1, responses)
	assert.Equal(1, lost)
	assert.Zero(caller.knownResponders.Len()) // The set names a responder that went away
}

// TestConnector_HeartbeatAfterLastResponse checks that a multicast completes when a heartbeat is the last message in its
// inbox: here, of a responder presumed lost that sends heartbeats again, which queue behind the response of the other.
func TestConnector_HeartbeatAfterLastResponse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	releaseFirst := make(chan bool)
	releaseSecond := make(chan bool)
	defer close(releaseSecond)
	responder := func(release chan bool) *Connector {
		con := New("heartbeat.after.last.response.connector")
		con.minHeartbeat = time.Millisecond
		con.Subscribe("Work",
			func(w http.ResponseWriter, r *http.Request) error {
				select {
				case <-release:
				case <-r.Context().Done():
				}
				w.Write([]byte("done"))
				return nil
			},
			sub.At("GET", "work"),
			sub.Web(),
			sub.NoQueue(),
		)
		err := con.Startup(ctx)
		assert.NoError(err)
		t.Cleanup(func() { con.Shutdown(ctx) })
		return con
	}
	responder(releaseFirst)
	second := responder(releaseSecond)
	second.seams.InjectN(faultDropHeartbeats("Work"), 6) // Silent for 350ms, then heartbeats every 50ms again
	caller := New("caller.heartbeat.after.last.response.connector")
	caller.heartbeat = 50 * time.Millisecond
	err := caller.Startup(ctx)
	assert.NoError(err)
	defer caller.Shutdown(ctx)
	// Set once started, which measures it: the ack window ends after the second is presumed lost, at 200ms
	caller.ackTimeout = 500 * time.Millisecond

	// Hold the collector at the end of the ack window, while the first responds and the second's heartbeats queue
	caller.seams.Break(checkpointAckTimerFired)
	go func() {
		caller.seams.WaitTimeout(ctx, checkpointAckTimerFired, 5*time.Second)
		close(releaseFirst)
		time.Sleep(150 * time.Millisecond)
		caller.seams.Resume(checkpointAckTimerFired)
	}()

	t0 := time.Now()
	var responses, lost int
	for r := range caller.Publish(ctx,
		pub.GET("https://heartbeat.after.last.response.connector/work"),
		pub.Timeout(10*time.Second),
	) {
		_, err := r.Get()
		if err != nil {
			assert.Equal("lost_heartbeat", errors.FaultCode(err))
			lost++
		} else {
			responses++
		}
	}
	elapsed := time.Since(t0)
	assert.Equal(1, responses)
	assert.Equal(1, lost)
	assert.True(elapsed < 3*time.Second, "elapsed %v", elapsed)
}

// TestConnector_HeartbeatsWithFragments checks that a request in fragments that takes longer than the silence its
// caller tolerates completes: the acks of its fragments, then its heartbeats, keep its responder from going silent, and
// a heartbeat does not send the fragments again.
func TestConnector_HeartbeatsWithFragments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	_, caller := heartbeatPair(t, "heartbeats.with.fragments.connector",
		func(w http.ResponseWriter, r *http.Request) error {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return err
			}
			select {
			case <-time.After(600 * time.Millisecond): // Three times the silence tolerated
			case <-r.Context().Done():
			}
			w.Write(body)
			return nil
		},
		sub.At("POST", "work"),
	)
	caller.maxFragmentSize = 1024
	payload := []byte(strings.Repeat("x", 10*1024))
	res, err := caller.Request(t.Context(),
		pub.POST("https://heartbeats.with.fragments.connector/work"),
		pub.Body(payload),
		pub.Timeout(10*time.Second),
	)
	if assert.NoError(err) {
		body, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Equal(len(payload), len(body))
	}
}

// TestConnector_LateHeartbeatEvictsNothing checks that a heartbeat that arrives after its multicast returned does not
// evict the known responders, although it comes from a responder outside them, as another late message would.
func TestConnector_LateHeartbeatEvictsNothing(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("late.heartbeat.evicts.nothing.connector")
	con.cachedMulticasts.Store("msg", cachedMulticast{subject: "subject", hostKey: "host"})
	con.knownResponders.Store("subject", map[string]bool{"known": true})
	late := func(status int) *http.Response {
		res := &http.Response{StatusCode: status, Header: http.Header{}}
		frame.Of(res).SetOpCode(frame.OpCodeAck)
		frame.Of(res).SetFromID("unknown")
		frame.Of(res).SetQueue("unknown")
		return res
	}
	con.handleLateResponse("msg", late(http.StatusProcessing))
	_, ok := con.knownResponders.Load("subject")
	assert.True(ok)
	con.handleLateResponse("msg", late(http.StatusAccepted)) // A late ack does evict
	_, ok = con.knownResponders.Load("subject")
	assert.False(ok)
}

// TestConnector_HeartbeatRequested checks when a caller asks for heartbeats: only outside LOCAL, and only when its time
// budget is longer than the silence it tolerates.
func TestConnector_HeartbeatRequested(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	var asked time.Duration
	responder := New("heartbeat.requested.connector")
	responder.Subscribe("Ask",
		func(w http.ResponseWriter, r *http.Request) error {
			asked = frame.Of(r).Heartbeat()
			return nil
		},
		sub.At("GET", "ask"),
		sub.Web(),
	)
	caller := New("caller.heartbeat.requested.connector")
	caller.heartbeat = 50 * time.Millisecond
	local := New("local.heartbeat.requested.connector")
	local.heartbeat = 50 * time.Millisecond
	local.SetDeployment(LOCAL)
	for _, con := range []*Connector{responder, caller, local} {
		err := con.Startup(ctx)
		assert.NoError(err)
		defer con.Shutdown(ctx)
	}

	_, err := caller.Request(ctx, pub.GET("https://heartbeat.requested.connector/ask"), pub.Timeout(10*time.Second))
	assert.NoError(err)
	assert.Equal(50*time.Millisecond, asked)

	// No longer than the silence tolerated
	_, err = caller.Request(ctx, pub.GET("https://heartbeat.requested.connector/ask"), pub.Timeout(200*time.Millisecond))
	assert.NoError(err)
	assert.Zero(asked)

	// LOCAL
	_, err = local.Request(ctx, pub.GET("https://heartbeat.requested.connector/ask"), pub.Timeout(10*time.Second))
	assert.NoError(err)
	assert.Zero(asked)
}

// TestConnector_HeartbeatOf checks the interval of the heartbeats that a responder sends for a request.
func TestConnector_HeartbeatOf(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("heartbeat.of.connector")
	con.minHeartbeat = time.Second
	r := httptest.NewRequest("GET", "https://heartbeat.of.connector/work", nil)

	assert.Zero(con.heartbeatOf(r)) // Not asked for
	frame.Of(r).SetHeartbeat(5 * time.Second)
	assert.Equal(5*time.Second, con.heartbeatOf(r))
	frame.Of(r).SetHeartbeat(10 * time.Millisecond)
	assert.Equal(time.Second, con.heartbeatOf(r)) // No shorter than the minimum
}
