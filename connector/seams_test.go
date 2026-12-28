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
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/keystore"
	"github.com/microbus-io/fabric/internal/transport"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// TestConnector_DroppedAckUnicast arms the dropAck fault so a served request is never acknowledged.
// The unicast caller must fast-fail at the ack timeout with a 404 - well before the still-running
// handler completes - and leave no entry lingering in the reqs map.
func TestConnector_DroppedAckUnicast(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()

	// Handler outlives the ack timeout, so a 404 within the ack window can only come from the dropped ack,
	// not from a response racing in ahead of it.
	con := New("dropped.ack.unicast.connector")
	con.Subscribe("Ack",
		func(w http.ResponseWriter, r *http.Request) error {
			time.Sleep(con.ackTimeout * 4)
			return nil
		},
		sub.At("GET", "ack"),
		sub.Web(),
	)

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	con.seams.Inject(faultDropAck("Ack"))

	t0 := time.Now()
	_, err = con.Request(ctx, pub.GET("https://dropped.ack.unicast.connector/ack"))
	dur := time.Since(t0)

	assert.Error(err)
	assert.Equal(http.StatusNotFound, errors.Convert(err).StatusCode)
	assert.True(dur >= con.ackTimeout && dur < con.ackTimeout+time.Second, dur)
	// The 404 is the dropped ack, not a request that reached no handler
	assert.Equal(1, con.seams.Trips(faultDropAck("Ack")))
	// The registration is released when the caller gives up.
	assert.Zero(con.reqs.Len())
}

// TestConnector_DroppedResponse arms the dropResponse fault so a served request is acknowledged
// but its response is never sent. The caller does not fast-fail at the ack timeout (an ack arrived);
// it waits out the full time budget and returns a 504, releasing its registration.
func TestConnector_DroppedResponse(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("dropped.response.connector")
	con.Subscribe("Resp",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "resp"),
		sub.Web(),
	)

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	con.seams.Inject(faultDropResponse("Resp"))

	budget := 500 * time.Millisecond
	t0 := time.Now()
	_, err = con.Request(ctx,
		pub.GET("https://dropped.response.connector/resp"),
		pub.Timeout(budget),
	)
	dur := time.Since(t0)

	assert.Error(err)
	assert.Equal(http.StatusGatewayTimeout, errors.Convert(err).StatusCode)
	// The caller waited the budget, not the shorter ack timeout.
	assert.True(dur >= budget && dur < budget+time.Second, dur)
	assert.Zero(con.reqs.Len())
}

// TestConnector_DroppedAckMulticast arms the dropAck fault so a served request is never acknowledged.
// A multicast caller, seeing neither an ack nor a response within the ack window, must return cleanly
// with zero responses and drop the subject from its known-responders cache.
func TestConnector_DroppedAckMulticast(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()

	// A distinct client and server exercise the real bus path (a single self-looping connector would
	// short-circuit locally and bypass the ack/known-responders logic under test).
	// The handler sleeps only once armed, so in the faulted round no response can race in ahead of the
	// ack timer and register the responder.
	var slow atomic.Bool
	server := New("dropped.ack.multicast.server")
	server.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			if slow.Load() {
				time.Sleep(server.ackTimeout * 4)
			}
			w.Write([]byte("ok"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
	)
	client := New("dropped.ack.multicast.client")

	err := server.Startup(ctx)
	assert.NoError(err)
	defer server.Shutdown(ctx)
	err = client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)

	// A normal multicast populates the client's known-responders cache for the subject.
	count := 0
	for e := range client.Publish(ctx, pub.GET("https://dropped.ack.multicast.server/cast"), pub.Multicast()) {
		_, err := e.Get()
		assert.NoError(err)
		count++
	}
	assert.Equal(1, count)
	assert.True(client.knownResponders.Len() >= 1)

	// Drop the ack on the server and slow its handler so the faulted round sees zero acks, zero responses.
	slow.Store(true)
	server.seams.Inject(faultDropAck("Cast"))

	// Baseline includes the subject's entry plus incidental control-plane entries (e.g. on-new-subs).
	krBefore := client.knownResponders.Len()
	t0 := time.Now()
	count = 0
	for e := range client.Publish(ctx, pub.GET("https://dropped.ack.multicast.server/cast"), pub.Multicast()) {
		_, err := e.Get()
		assert.NoError(err)
		count++
	}
	dur := time.Since(t0)

	// Zero responders, and the subject's known-responders entry was cleared so the next multicast re-discovers.
	assert.Equal(0, count)
	assert.True(dur >= client.ackTimeout && dur < client.ackTimeout+time.Second, dur)
	assert.True(client.knownResponders.Len() < krBefore, client.knownResponders.Len())
	assert.Zero(client.reqs.Len())
}

// TestConnector_AckBufferedAtAckTimeout holds requests after their ack timer starts until it expires, with only their
// ack delivered, and holds the response until the request has acted on the timer. The ack must count as in time, so a
// unicast gets its response and a multicast its responder.
func TestConnector_AckBufferedAtAckTimeout(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	server := New("ack.buffered.server")
	server.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("ok"))
			return nil
		},
		sub.At("GET", "echo"),
		sub.Web(),
	)
	client := New("ack.buffered.client")

	err := server.Startup(ctx)
	assert.NoError(err)
	defer server.Shutdown(ctx)
	err = client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)
	defer client.seams.Resume(checkpointAwaitingResponses)
	defer server.seams.Resume(checkpointBeforeResponseSend)

	// hold keeps a request from waiting for its messages until its ack timer expires, and keeps the response from
	// being sent until the request has acted on the timer
	hold := func() {
		assert.True(client.seams.WaitTimeout(ctx, checkpointAwaitingResponses, time.Second))
		time.Sleep(client.ackTimeout * 2)
		fired := client.seams.Waiter(checkpointAckTimerFired)
		client.seams.Resume(checkpointAwaitingResponses)
		select {
		case <-fired:
		case <-time.After(time.Second):
			t.Error("the ack timer did not fire")
		}
		server.seams.Resume(checkpointBeforeResponseSend)
	}

	// A select with both the timer and the ack ready picks either, so repeat to catch the timer winning
	for range 16 {
		client.seams.Break(checkpointAwaitingResponses)
		server.seams.Break(checkpointBeforeResponseSend)
		done := make(chan error)
		go func() {
			_, err := client.Request(ctx, pub.GET("https://ack.buffered.server/echo"))
			done <- err
		}()
		hold()
		assert.NoError(<-done)
	}
	for range 16 {
		client.seams.Break(checkpointAwaitingResponses)
		server.seams.Break(checkpointBeforeResponseSend)
		ch := client.Publish(ctx, pub.GET("https://ack.buffered.server/echo"), pub.Multicast())
		hold()
		count := 0
		for e := range ch {
			_, err := e.Get()
			assert.NoError(err)
			count++
		}
		assert.Equal(1, count)
	}
}

// TestConnector_DuplicateResponse arms the duplicateResponse fault so each received response is
// re-injected many times over. The caller must still get exactly one result, and the request machinery
// must remain usable for a follow-up call.
func TestConnector_DuplicateResponse(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("duplicate.response.connector")
	con.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("ok"))
			return nil
		},
		sub.At("GET", "echo"),
		sub.Web(),
	)

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	const duplicates = 64
	con.seams.InjectN(faultDuplicateResponse(con.hostname), duplicates)

	res, err := con.Request(ctx, pub.GET("https://duplicate.response.connector/echo"))
	assert.NoError(err)
	if assert.NotNil(res) {
		assert.Equal(http.StatusOK, res.StatusCode)
	}
	// Every armed duplicate was delivered, so the single result is not for want of duplicates
	assert.Equal(duplicates, con.seams.Trips(faultDuplicateResponse(con.hostname)))

	// The registration is released once the caller has its single result
	drained := false
	for range 100 {
		if con.reqs.Len() == 0 {
			drained = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.True(drained)

	// The connector is not wedged: a follow-up request still round-trips.
	con.seams.Withdraw(faultDuplicateResponse(con.hostname))
	_, err = con.Request(ctx, pub.GET("https://duplicate.response.connector/echo"))
	assert.NoError(err)
}

// TestConnector_MulticastHeldPastAckTimeout holds a multicast past its ack timeout while many responders reply, and
// expects all of their replies, which arrived in time.
func TestConnector_MulticastHeldPastAckTimeout(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("held.past.ack.timeout.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	defer con.seams.Resume(checkpointAwaitingResponses)

	const responders = 40
	for range 8 {
		con.seams.Break(checkpointAwaitingResponses)
		ch := con.Publish(ctx, pub.GET("https://no.such.host/cast"), pub.Multicast())
		if !assert.True(con.seams.WaitTimeout(ctx, checkpointAwaitingResponses, 5*time.Second)) {
			return
		}
		ids := con.reqs.Keys()
		if !assert.Len(ids, 1) {
			return
		}
		for i := range responders {
			for _, opCode := range []string{frame.OpCodeAck, frame.OpCodeResponse} {
				res := &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       http.NoBody,
				}
				frm := frame.Of(res)
				frm.SetOpCode(opCode)
				frm.SetMessageID(ids[0])
				frm.SetFromID("responder" + strconv.Itoa(i))
				err := con.handleResponse(&transport.Msg{
					Subject:  subjectOfResponse(con.plane, "no.such.host", con.hostname, con.id),
					Response: res,
				})
				assert.NoError(err)
			}
		}
		time.Sleep(con.ackTimeout * 2)
		con.seams.Resume(checkpointAwaitingResponses)
		count := 0
		for e := range ch {
			_, err := e.Get()
			assert.NoError(err)
			count++
		}
		assert.Equal(responders, count)
	}
}

// TestConnector_ResponseBufferedPastTimeBudget holds a request past its time budget after its response was delivered,
// and expects the response rather than a 504.
func TestConnector_ResponseBufferedPastTimeBudget(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	server := New("time.budget.buffered.server")
	server.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("ok"))
			return nil
		},
		sub.At("GET", "echo"),
		sub.Web(),
	)
	client := New("time.budget.buffered.client")
	err := server.Startup(ctx)
	assert.NoError(err)
	defer server.Shutdown(ctx)
	err = client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)
	defer client.seams.Resume(checkpointAwaitingResponses)

	// A select with both the timer and the response ready picks either, so repeat to catch the timer winning
	budget := client.ackTimeout + 200*time.Millisecond
	for i := range 20 {
		client.seams.Break(checkpointAwaitingResponses)
		type result struct {
			count int
			err   error
		}
		done := make(chan result, 1)
		go func() {
			mode := pub.Unicast()
			if i%2 == 0 {
				mode = pub.Multicast()
			}
			var r result
			for e := range client.Publish(ctx, pub.GET("https://time.budget.buffered.server/echo"), pub.Timeout(budget), mode) {
				_, err := e.Get()
				if err != nil {
					r.err = err
				}
				r.count++
			}
			done <- r
		}()
		assert.True(client.seams.WaitTimeout(ctx, checkpointAwaitingResponses, 5*time.Second))
		time.Sleep(budget + 20*time.Millisecond)
		client.seams.Resume(checkpointAwaitingResponses)
		r := <-done
		assert.NoError(r.err)
		assert.Equal(1, r.count)
	}
}

// TestConnector_LateResponseLogged pins that a response to a request that already timed out is logged.
func TestConnector_LateResponseLogged(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("late.response.logged.connector")
	con.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
	)
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	defer con.seams.Resume(checkpointBeforeResponseSend)
	var buf lockedBuffer
	con.logger.Store(slog.New(&logHandler{c: con, console: slog.NewTextHandler(&buf, nil)}))

	con.seams.Break(checkpointBeforeResponseSend)
	_, err = con.Request(ctx, pub.GET("https://late.response.logged.connector/slow"), pub.Timeout(con.ackTimeout+200*time.Millisecond))
	assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
	assert.NotContains(buf.String(), "Response received after timeout")
	con.seams.Resume(checkpointBeforeResponseSend)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(buf.String(), "Response received after timeout") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	assert.Contains(buf.String(), "Response received after timeout")
}

func TestConnector_DuplicateResponseOwnership(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	con := New("duplicate.ownership.connector")
	const msgID = "response"
	box := newInbox()
	con.reqs.LoadOrStore(msgID, box)
	con.seams.InjectN(faultDuplicateResponse(con.hostname), 2)

	res := &http.Response{
		Header:           http.Header{"X-Test": {"header"}},
		Trailer:          http.Header{"X-Test": {"trailer"}},
		Body:             io.NopCloser(strings.NewReader("response body")),
		TransferEncoding: []string{"chunked"},
	}
	frm := frame.Of(res)
	frm.SetMessageID(msgID)
	frm.SetOpCode(frame.OpCodeResponse)
	err := con.handleResponse(&transport.Msg{
		Subject:  subjectOfResponse(con.plane, con.hostname, con.hostname, con.id),
		Response: res,
	})
	if !assert.NoError(err) || !assert.Equal(3, box.Len()) {
		return
	}
	for range 3 {
		got := box.Pop()
		assert.Equal("header", got.Header.Get("X-Test"))
		assert.Equal("trailer", got.Trailer.Get("X-Test"))
		assert.Equal([]string{"chunked"}, got.TransferEncoding)
		body, err := io.ReadAll(got.Body)
		assert.NoError(err)
		assert.Equal("response body", string(body))
		got.Header.Set("X-Test", "changed")
		got.Trailer.Set("X-Test", "changed")
		got.TransferEncoding[0] = "changed"
	}
}

// TestConnector_CheckpointAfterResponseDelivery holds handleResponse just after it hands a response to the awaiting
// request, and lets the consumer mutate that response while it is held. Pins that the duplicate seam's responder key
// and the duplicates' contents are both taken before the handoff, so the connector never reads a delivered response.
func TestConnector_CheckpointAfterResponseDelivery(t *testing.T) {
	// No parallel - drives a breakpoint
	ctx := t.Context()
	con := New("checkpoint.afterdelivery.connector")
	const otherHost = "other.responder"

	// handOff delivers a response, applies consume to it while handleResponse is held, and returns the responses
	// delivered after the release.
	handOff := func(t *testing.T, consume func(res *http.Response)) (later []*http.Response) {
		assert := testarossa.For(t)
		const msgID = "response"
		box := newInbox()
		con.reqs.Store(msgID, box)
		defer con.reqs.Delete(msgID)
		res := &http.Response{
			Header:           http.Header{"X-Test": {"header"}},
			Trailer:          http.Header{"X-Test": {"trailer"}},
			Body:             io.NopCloser(strings.NewReader("response body")),
			TransferEncoding: []string{"chunked"},
		}
		frm := frame.Of(res)
		frm.SetMessageID(msgID)
		frm.SetOpCode(frame.OpCodeResponse)

		con.seams.Break(checkpointAfterResponseDelivery)
		done := make(chan error, 1)
		go func() {
			done <- con.handleResponse(&transport.Msg{
				Subject:  subjectOfResponse(con.plane, con.hostname, con.hostname, con.id),
				Response: res,
			})
		}()
		if assert.True(con.seams.WaitTimeout(ctx, checkpointAfterResponseDelivery, time.Second)) {
			consume(box.Pop())
		}
		con.seams.Resume(checkpointAfterResponseDelivery)
		assert.NoError(<-done)
		for box.Len() > 0 {
			later = append(later, box.Pop())
		}
		return later
	}

	t.Run("without_duplicates", func(t *testing.T) {
		assert := testarossa.For(t)
		con.seams.Inject(faultDuplicateResponse(otherHost))
		defer con.seams.Withdraw(faultDuplicateResponse(otherHost))

		// Repointing the delivered response at an armed responder must not trigger a duplicate
		later := handOff(t, func(res *http.Response) {
			frame.Of(res).SetFromHost(otherHost)
		})
		assert.Len(later, 0)
	})

	t.Run("with_duplicates", func(t *testing.T) {
		assert := testarossa.For(t)
		con.seams.InjectN(faultDuplicateResponse(con.hostname), 2)
		defer con.seams.Withdraw(faultDuplicateResponse(con.hostname))

		// Mutating and draining the original must neither stop the duplicates nor leak into them
		later := handOff(t, func(res *http.Response) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.Equal("response body", string(body))
			res.Header.Set("X-Test", "changed")
			res.Trailer.Set("X-Test", "changed")
			res.TransferEncoding[0] = "changed"
			frame.Of(res).SetFromHost(otherHost)
		})
		if assert.Len(later, 2) {
			for _, got := range later {
				assert.Equal(con.hostname, frame.Of(got).FromHost())
				assert.Equal("header", got.Header.Get("X-Test"))
				assert.Equal("trailer", got.Trailer.Get("X-Test"))
				assert.Equal([]string{"chunked"}, got.TransferEncoding)
				body, err := io.ReadAll(got.Body)
				assert.NoError(err)
				assert.Equal("response body", string(body))
			}
		}
	})
}

// TestConnector_JWKSFetchErrRotation arms one JWKS fetch failure (the key-rotation-boundary case)
// and presents a valid token whose kid is not yet cached. The first verification fails 401. A failed
// fetch counts toward the one-fetch-per-second limit, so a retry within that second fails without
// fetching, and a retry once it ends fetches, caches the key, and succeeds.
func TestConnector_JWKSFetchErrRotation(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()

	type JWK struct {
		KTY string `json:"kty"`
		CRV string `json:"crv"`
		X   string `json:"x"`
		KID string `json:"kid"`
	}

	pub25519, priv25519, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	hash := sha256.Sum256(pub25519)
	kid := base64.RawURLEncoding.EncodeToString(hash[:8])
	signToken := func(claims jwt.MapClaims) (string, error) {
		claims["iss"] = "https://access.token.core"
		token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
		token.Header["kid"] = kid
		return token.SignedString(priv25519)
	}

	issuer := New("access.token.core")
	issuer.Subscribe("JWKS",
		func(w http.ResponseWriter, r *http.Request) error {
			jwks := struct {
				Keys []JWK `json:"keys"`
			}{}
			jwks.Keys = append(jwks.Keys, JWK{
				KTY: "OKP",
				CRV: "Ed25519",
				X:   base64.RawURLEncoding.EncodeToString(pub25519),
				KID: kid,
			})
			w.Header().Set("Content-Type", "application/json")
			return json.NewEncoder(w).Encode(jwks)
		},
		sub.At("GET", ":888/jwks"),
		sub.Web(),
	)

	var mux sync.Mutex
	now := time.Now()
	clock := func() time.Time {
		mux.Lock()
		defer mux.Unlock()
		return now
	}
	con := New("jwks.fetch.err.connector")
	con.actorKeys = keystore.New(con.fetchActorKeys, con.Go, keystore.Clock(clock))
	con.Subscribe("Gated",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "gated"),
		sub.Web(),
		sub.RequiredClaims(`roles->'student'`),
	)

	err = issuer.Startup(ctx)
	assert.NoError(err)
	defer issuer.Shutdown(ctx)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	token, err := signToken(jwt.MapClaims{
		"sub":   "harry@hogwarts.edu",
		"roles": []string{"student"},
	})
	assert.NoError(err)

	// Fail exactly the first JWKS fetch, simulating the token service being briefly unreachable at
	// the rotation boundary when the kid is not yet cached.
	con.seams.Inject(faultJWKSFetchErr("access.token.core"))

	// First attempt: the fetch fails, so the key is never found and the token is rejected 401.
	_, err = con.Request(ctx, pub.GET("https://jwks.fetch.err.connector/gated"), pub.Token(token))
	assert.Error(err)
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))

	// An immediate retry, within the second of the failed fetch, fails without fetching
	_, err = con.Request(ctx, pub.GET("https://jwks.fetch.err.connector/gated"), pub.Token(token))
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))

	// Once the second ends, the retry fetches, caches the key, and is accepted
	mux.Lock()
	now = now.Add(keystore.MinFetchInterval)
	mux.Unlock()
	_, err = con.Request(ctx, pub.GET("https://jwks.fetch.err.connector/gated"), pub.Token(token))
	assert.NoError(err)
}

// returnedEarly reports whether a request goroutine has already returned - used to assert that a
// request is still in flight while frozen at a checkpoint.
func returnedEarly(done <-chan error) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// TestConnector_CheckpointReqRegistered breaks at reqRegistered on the caller and asserts the await
// channel is registered but the request has not yet been published - the caller is frozen between
// registration and send. Resuming lets it complete and drains the reqs map. Exercises the Break /
// Wait / Resume half of the seam on the client path.
func TestConnector_CheckpointReqRegistered(t *testing.T) {
	// No parallel - drives a breakpoint
	assert := testarossa.For(t)

	ctx := t.Context()

	server := New("checkpoint.reqreg.server")
	server.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("ok"))
			return nil
		},
		sub.At("GET", "echo"),
		sub.Web(),
	)
	client := New("checkpoint.reqreg.client")

	err := server.Startup(ctx)
	assert.NoError(err)
	defer server.Shutdown(ctx)
	err = client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)

	// A warmup request flushes any residual startup control traffic so the breakpoint below catches
	// only the measured request.
	_, err = client.Request(ctx, pub.GET("https://checkpoint.reqreg.server/echo"))
	assert.NoError(err)

	client.seams.Break(checkpointReqRegistered)
	done := make(chan error, 1)
	go func() {
		_, e := client.Request(ctx, pub.GET("https://checkpoint.reqreg.server/echo"))
		done <- e
	}()
	assert.True(client.seams.WaitTimeout(ctx, checkpointReqRegistered, time.Second))

	// Registered, but nothing sent yet, so the request is still in flight.
	assert.Equal(1, client.reqs.Len())
	assert.False(returnedEarly(done))

	client.seams.Resume(checkpointReqRegistered)
	err = <-done
	assert.NoError(err)
	assert.Zero(client.reqs.Len())
}

// TestConnector_CheckpointAfterAck breaks at afterAck on the server and asserts the ack has been sent
// while the handler has not yet run - the request is frozen between acknowledgement and dispatch.
// Resuming runs the handler and completes the call. Pins the ack-before-handler ordering.
func TestConnector_CheckpointAfterAck(t *testing.T) {
	// No parallel - drives a breakpoint
	assert := testarossa.For(t)

	ctx := t.Context()

	var handlerEntered atomic.Bool
	server := New("checkpoint.afterack.server")
	server.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			handlerEntered.Store(true)
			w.Write([]byte("ok"))
			return nil
		},
		sub.At("GET", "echo"),
		sub.Web(),
	)
	client := New("checkpoint.afterack.client")

	err := server.Startup(ctx)
	assert.NoError(err)
	defer server.Shutdown(ctx)
	err = client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)

	// Warmup flushes residual control traffic so the breakpoint catches only the measured request.
	_, err = client.Request(ctx, pub.GET("https://checkpoint.afterack.server/echo"))
	assert.NoError(err)
	handlerEntered.Store(false)

	server.seams.Break(checkpointAfterAck)
	done := make(chan error, 1)
	go func() {
		_, e := client.Request(ctx, pub.GET("https://checkpoint.afterack.server/echo"))
		done <- e
	}()
	assert.True(server.seams.WaitTimeout(ctx, checkpointAfterAck, time.Second))

	// The ack has gone out, but the handler goroutine has not been spawned yet.
	assert.False(handlerEntered.Load())
	assert.False(returnedEarly(done))

	server.seams.Resume(checkpointAfterAck)
	err = <-done
	assert.NoError(err)
	assert.True(handlerEntered.Load())
}

// TestConnector_CheckpointBeforeResponseSend breaks at beforeResponseSend on the server and asserts
// the handler ran to completion while its response has not yet been published - the caller is still
// pending. Resuming delivers the response and completes the call. Pins the handler-then-send ordering.
func TestConnector_CheckpointBeforeResponseSend(t *testing.T) {
	// No parallel - drives a breakpoint
	assert := testarossa.For(t)

	ctx := t.Context()

	var handlerReturned atomic.Bool
	server := New("checkpoint.beforeresp.server")
	server.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("ok"))
			handlerReturned.Store(true)
			return nil
		},
		sub.At("GET", "echo"),
		sub.Web(),
	)
	client := New("checkpoint.beforeresp.client")

	err := server.Startup(ctx)
	assert.NoError(err)
	defer server.Shutdown(ctx)
	err = client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)

	// Warmup flushes residual control traffic so the breakpoint catches only the measured request.
	_, err = client.Request(ctx, pub.GET("https://checkpoint.beforeresp.server/echo"))
	assert.NoError(err)
	handlerReturned.Store(false)

	server.seams.Break(checkpointBeforeResponseSend)
	done := make(chan error, 1)
	go func() {
		_, e := client.Request(ctx, pub.GET("https://checkpoint.beforeresp.server/echo"))
		done <- e
	}()
	assert.True(server.seams.WaitTimeout(ctx, checkpointBeforeResponseSend, time.Second))

	// The handler finished, but its response has not been published, so the caller is still pending.
	assert.True(handlerReturned.Load())
	assert.Equal(1, client.reqs.Len())
	assert.False(returnedEarly(done))

	server.seams.Resume(checkpointBeforeResponseSend)
	err = <-done
	assert.NoError(err)
	assert.Zero(client.reqs.Len())
}
