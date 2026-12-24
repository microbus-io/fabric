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
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/transport"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

func TestConnector_Frag(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	var bodyReceived []byte
	con := New("frag.connector")
	con.Subscribe("Big",
		func(w http.ResponseWriter, r *http.Request) error {
			var err error
			bodyReceived, err = io.ReadAll(r.Body)
			assert.NoError(err)
			w.Write(bodyReceived)
			return nil
		},
		sub.At("POST", "big"),
		sub.Web(),
	)

	// Startup the microservice
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	con.maxFragmentSize = 128

	// Prepare the body to send
	bodySent := []byte(utils.RandomIdentifier(int(con.maxFragmentSize)*2 + 16))

	// Send message and validate that it was received whole
	res, err := con.POST(ctx, "https://frag.connector/big", bodySent)
	if assert.NoError(err) {
		assert.Equal(bodySent, bodyReceived)
		bodyResponded, err := io.ReadAll(res.Body)
		if assert.NoError(err) {
			assert.Equal(bodySent, bodyResponded)
		}
	}
}

func TestConnector_FragMulticast(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	var alphaBodyReceived []byte
	alpha := New("frag.multicast.connector")
	alpha.Subscribe("Big",
		func(w http.ResponseWriter, r *http.Request) error {
			var err error
			alphaBodyReceived, err = io.ReadAll(r.Body)
			assert.NoError(err)
			w.Write(alphaBodyReceived)
			return nil
		},
		sub.At("POST", "big"),
		sub.Web(),
		sub.NoQueue(),
	)

	var betaBodyReceived []byte
	beta := New("frag.multicast.connector")
	beta.Subscribe("Big",
		func(w http.ResponseWriter, r *http.Request) error {
			var err error
			betaBodyReceived, err = io.ReadAll(r.Body)
			assert.NoError(err)
			w.Write(betaBodyReceived)
			return nil
		},
		sub.At("POST", "big"),
		sub.Web(),
		sub.NoQueue(),
	)

	// Startup the microservice
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	alpha.maxFragmentSize = 1024
	beta.maxFragmentSize = 1024

	// Prepare the body to send
	bodySent := utils.RandomIdentifier(int(alpha.maxFragmentSize)*2 + 16)

	// Send message and validate that it was received whole
	ch := alpha.Publish(
		ctx,
		pub.POST("https://frag.multicast.connector/big"),
		pub.Body(bodySent),
	)
	for r := range ch {
		res, err := r.Get()
		assert.NoError(err)
		bodyResponded, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Equal(bodySent, string(bodyResponded))
	}
	assert.Equal(bodySent, string(alphaBodyReceived))
	assert.Equal(bodySent, string(betaBodyReceived))
}

func TestConnector_FragLoadBalanced(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	var alphaBodyReceived []byte
	alpha := New("frag.load.balanced.connector")
	alpha.Subscribe("Big",
		func(w http.ResponseWriter, r *http.Request) error {
			var err error
			alphaBodyReceived, err = io.ReadAll(r.Body)
			assert.NoError(err)
			w.Write(alphaBodyReceived)
			return nil
		},
		sub.At("POST", "big"),
		sub.Web(),
		sub.DefaultQueue(),
	)

	var betaBodyReceived []byte
	beta := New("frag.load.balanced.connector")
	beta.Subscribe("Big",
		func(w http.ResponseWriter, r *http.Request) error {
			var err error
			betaBodyReceived, err = io.ReadAll(r.Body)
			assert.NoError(err)
			w.Write(betaBodyReceived)
			return nil
		},
		sub.At("POST", "big"),
		sub.Web(),
		sub.DefaultQueue(),
	)

	// Startup the microservice
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	alpha.maxFragmentSize = 128
	beta.maxFragmentSize = 128

	// Prepare the body to send
	bodySent := []byte(utils.RandomIdentifier(int(alpha.maxFragmentSize)*2 + 16))

	// Send message and validate that it was received whole
	ch := alpha.Publish(
		ctx,
		pub.POST("https://frag.load.balanced.connector/big"),
		pub.Body(bodySent),
	)
	for r := range ch {
		res, err := r.Get()
		if assert.NoError(err) {
			bodyResponded, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal(bodySent, bodyResponded)
			}
		}
	}
	if alphaBodyReceived != nil {
		assert.Equal(bodySent, alphaBodyReceived)
		assert.Nil(betaBodyReceived)
	} else {
		assert.Equal(bodySent, betaBodyReceived)
		assert.Nil(alphaBodyReceived)
	}
}

func BenchmarkConnector_Frag(b *testing.B) {
	ctx := context.Background()
	assert := testarossa.For(b)

	for _, sc := range []int{1, 0} {
		env.Push("MICROBUS_SHORT_CIRCUIT", strconv.Itoa(sc))
		defer env.Pop("MICROBUS_SHORT_CIRCUIT")
		scDesc := "ShortCircuit"
		if sc == 0 {
			scDesc = "NATS"
		}

		// Create the microservices anew for each transport, since a connector starts up once
		alpha := New("alpha.frag.benchmark.connector")
		alpha.Subscribe("Big",
			func(w http.ResponseWriter, r *http.Request) error {
				body, err := io.ReadAll(r.Body)
				assert.NoError(err)
				w.Write(body)
				return nil
			},
			sub.At("POST", "big"),
			sub.Web(),
		)
		beta := New("beta.frag.benchmark.connector")

		// Startup the microservice
		err := alpha.Startup(ctx)
		assert.NoError(err)
		err = beta.Startup(ctx)
		assert.NoError(err)

		b.Run(scDesc, func(b *testing.B) {
			for i := 16; i <= 256; i *= 2 {
				b.Run(fmt.Sprintf("%dMB", i), func(b *testing.B) {
					payload := []byte(utils.RandomIdentifier(i << 20))
					for b.Loop() {
						// Send message and validate that it was received whole
						res, err := beta.POST(ctx, "https://alpha.frag.benchmark.connector/big", payload)
						assert.NoError(err)
						_, err = io.ReadAll(res.Body)
						assert.NoError(err)
					}
				})
			}
		})

		alpha.Shutdown(ctx)
		beta.Shutdown(ctx)
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_Frag/ShortCircuit/16MB-10    	     104	  10836000 ns/op	239087003 B/op	    1786 allocs/op
	// BenchmarkConnector_Frag/ShortCircuit/32MB-10    	      68	  17150017 ns/op	469799678 B/op	    3242 allocs/op
	// BenchmarkConnector_Frag/ShortCircuit/64MB-10    	      34	  32327444 ns/op	922086133 B/op	    6152 allocs/op
	// BenchmarkConnector_Frag/ShortCircuit/128MB-10   	      20	  61615944 ns/op	1808722773 B/op	   12304 allocs/op
	// BenchmarkConnector_Frag/ShortCircuit/256MB-10   	       9	 139992468 ns/op	3546831160 B/op	   24521 allocs/op
	// BenchmarkConnector_Frag/NATS/16MB-10            	      51	  22125905 ns/op	274420436 B/op	    3664 allocs/op
	// BenchmarkConnector_Frag/NATS/32MB-10            	      30	  38609486 ns/op	539496518 B/op	    6890 allocs/op
	// BenchmarkConnector_Frag/NATS/64MB-10            	      15	  73157689 ns/op	1060707498 B/op	   13339 allocs/op
	// BenchmarkConnector_Frag/NATS/128MB-10           	       7	 144222399 ns/op	2082628163 B/op	   26517 allocs/op
	// BenchmarkConnector_Frag/NATS/256MB-10           	       4	 320048896 ns/op	4094226782 B/op	   52890 allocs/op
}

func TestConnector_DefragRequestWithoutBudget(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("defrag.request.without.budget.connector")
	makeChunk := func(fragIndex int, fragMax int, content string) *http.Request {
		r, err := http.NewRequest("GET", "", strings.NewReader(content))
		assert.NoError(err)
		f := frame.Of(r)
		f.SetFromID("12345678")
		f.SetMessageID("nobudget")
		f.SetFragment(fragIndex, fragMax)
		return r
	}

	// A first fragment without a budget gives the transfer the default one
	first := makeChunk(1, 2, strings.Repeat("1", 1024))
	con.admitFirstFragment(first, nil, 0)
	integrated, err := con.defragRequest(first, 0)
	assert.NoError(err)
	assert.Nil(integrated)
	integrated, err = con.defragRequest(makeChunk(2, 2, strings.Repeat("2", 1024)), 0)
	if assert.NoError(err) && assert.NotNil(integrated) {
		budget := frame.Of(integrated).TimeBudget()
		assert.True(budget <= con.defaultTimeBudget && budget > con.defaultTimeBudget-time.Second, "budget %v", budget)
	}
}

func TestConnector_DefragRequest(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("defrag.request.connector")
	makeChunk := func(msgID string, fragIndex int, fragMax int, content string) *http.Request {
		r, err := http.NewRequest("GET", "", strings.NewReader(content))
		assert.NoError(err)
		f := frame.Of(r)
		f.SetFromID("12345678")
		f.SetMessageID(msgID)
		f.SetFragment(fragIndex, fragMax)
		f.SetTimeBudget(time.Minute)
		return r
	}
	// deliver mirrors onRequest: the first fragment creates the entry synchronously, every fragment is added.
	deliver := func(r *http.Request) (*http.Request, error) {
		index, fragMax := frame.Of(r).Fragment()
		if fragMax > 1 && index == 1 {
			con.admitFirstFragment(r, nil, 0)
		}
		return con.defragRequest(r, 0)
	}

	// One chunk only: should return the exact same object
	r := makeChunk("one", 1, 1, strings.Repeat("1", 1024))
	integrated, err := deliver(r)
	if assert.NoError(err) {
		assert.Equal(r, integrated)
	}

	// Three chunks: should return the integrated chunk after the final chunk
	r = makeChunk("three", 1, 3, strings.Repeat("1", 1024))
	integrated, err = deliver(r)
	assert.NoError(err)
	assert.Nil(integrated)
	r = makeChunk("three", 2, 3, strings.Repeat("2", 1024))
	integrated, err = deliver(r)
	assert.NoError(err)
	assert.Nil(integrated)
	r = makeChunk("three", 3, 3, strings.Repeat("3", 1024))
	integrated, err = deliver(r)
	if assert.NoError(err) && assert.NotNil(integrated) {
		body, err := io.ReadAll(integrated.Body)
		if assert.NoError(err) {
			assert.Equal(strings.Repeat("1", 1024)+strings.Repeat("2", 1024)+strings.Repeat("3", 1024), string(body))
		}
	}

	// Fragments 2..N out of order after the first: still integrates correctly
	r = makeChunk("outoforder", 1, 3, strings.Repeat("1", 1024))
	integrated, err = deliver(r)
	assert.NoError(err)
	assert.Nil(integrated)
	r = makeChunk("outoforder", 3, 3, strings.Repeat("3", 1024))
	integrated, err = deliver(r)
	assert.NoError(err)
	assert.Nil(integrated)
	r = makeChunk("outoforder", 2, 3, strings.Repeat("2", 1024))
	integrated, err = deliver(r)
	if assert.NoError(err) && assert.NotNil(integrated) {
		body, err := io.ReadAll(integrated.Body)
		if assert.NoError(err) {
			assert.Equal(strings.Repeat("1", 1024)+strings.Repeat("2", 1024)+strings.Repeat("3", 1024), string(body))
		}
	}

	// A swept transfer: stragglers find no live entry and are rejected
	r = makeChunk("delayed", 1, 3, strings.Repeat("1", 1024))
	integrated, err = deliver(r)
	assert.NoError(err)
	assert.Nil(integrated)
	// Force expiry: a far-future clock outlives the deadline, and a zero staleness threshold makes any gap since
	// the last fragment count as stalled.
	con.requestDefrags.sweep(time.Now().Add(time.Hour), 0)
	r = makeChunk("delayed", 2, 3, strings.Repeat("2", 1024))
	_, err = deliver(r)
	assert.Error(err)
	r = makeChunk("delayed", 3, 3, strings.Repeat("3", 1024))
	_, err = deliver(r)
	assert.Error(err)
}

// TestConnector_DefragRequestOfAnother checks that a fragment joins only a transfer of its own sender, on the same
// activation of a subscription, and leaves that of another to complete.
func TestConnector_DefragRequestOfAnother(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("defrag.request.of.another.connector")
	makeFragment := func(fromHost string, index int, content string) *http.Request {
		r, err := http.NewRequest("POST", "", strings.NewReader(content))
		assert.NoError(err)
		f := frame.Of(r)
		f.SetFromHost(fromHost)
		f.SetFromID("12345678")
		f.SetMessageID("msg")
		f.SetFragment(index, 2)
		f.SetTimeBudget(time.Minute)
		return r
	}

	first := makeFragment("sender.connector", 1, "first ")
	assert.True(con.admitFirstFragment(first, nil, 1))
	integrated, err := con.defragRequest(first, 1)
	assert.NoError(err)
	assert.Nil(integrated)

	// The same IDs, from another host or on another activation
	_, err = con.defragRequest(makeFragment("another.connector", 2, "injected"), 1)
	assert.Equal("undelivered", errors.FaultCode(err))
	_, err = con.defragRequest(makeFragment("sender.connector", 2, "injected"), 2)
	assert.Equal("undelivered", errors.FaultCode(err))

	integrated, err = con.defragRequest(makeFragment("sender.connector", 2, "second"), 1)
	if assert.NoError(err) && assert.NotNil(integrated) {
		body, err := io.ReadAll(integrated.Body)
		assert.NoError(err)
		assert.Equal("first second", string(body))
	}
}

// TestConnector_DefragResponseOfAnother checks that the fragments of responses from two hosts that name the same
// instance and message IDs assemble apart, and that both leave the cache once complete.
func TestConnector_DefragResponseOfAnother(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("defrag.response.of.another.connector")
	makeFragment := func(fromHost string, index int, content string) *http.Response {
		w := httptest.NewRecorder()
		f := frame.Of(w)
		f.SetFromHost(fromHost)
		f.SetFromID("12345678")
		f.SetMessageID("msg")
		f.SetFragment(index, 2)
		w.Write([]byte(content))
		return w.Result()
	}

	for _, host := range []string{"one.connector", "two.connector"} {
		integrated, err := con.defragResponse(makeFragment(host, 1, host+" first "))
		assert.NoError(err)
		assert.Nil(integrated)
	}
	assert.Equal(2, con.responseDefrags.len())
	for _, host := range []string{"two.connector", "one.connector"} {
		integrated, err := con.defragResponse(makeFragment(host, 2, host+" second"))
		if assert.NoError(err) && assert.NotNil(integrated) {
			body, err := io.ReadAll(integrated.Body)
			assert.NoError(err)
			assert.Equal(host+" first "+host+" second", string(body))
		}
	}
	assert.Zero(con.responseDefrags.len())
}

func TestConnector_DefragResponse(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("defrag.response.connector")
	makeChunk := func(msgID string, fragIndex int, fragMax int, content string) *http.Response {
		w := httptest.NewRecorder()
		f := frame.Of(w)
		f.SetFromID("12345678")
		f.SetMessageID(msgID)
		f.SetFragment(fragIndex, fragMax)
		w.Write([]byte(content))
		return w.Result()
	}

	// One chunk only: should return the exact same object
	r := makeChunk("one", 1, 1, strings.Repeat("1", 1024))
	integrated, err := con.defragResponse(r)
	if assert.NoError(err) {
		assert.Equal(r, integrated)
	}

	// Three chunks: should return the integrated chunk after the final chunk
	r = makeChunk("three", 1, 3, strings.Repeat("1", 1024))
	integrated, err = con.defragResponse(r)
	assert.NoError(err)
	assert.Nil(integrated)
	r = makeChunk("three", 2, 3, strings.Repeat("2", 1024))
	integrated, err = con.defragResponse(r)
	assert.NoError(err)
	assert.Nil(integrated)
	r = makeChunk("three", 3, 3, strings.Repeat("3", 1024))
	integrated, err = con.defragResponse(r)
	if assert.NoError(err) && assert.NotNil(integrated) {
		body, err := io.ReadAll(integrated.Body)
		if assert.NoError(err) {
			assert.Equal(strings.Repeat("1", 1024)+strings.Repeat("2", 1024)+strings.Repeat("3", 1024), string(body))
		}
	}

	// Fragments 2..N out of order after the first: still integrates correctly
	r = makeChunk("outoforder", 1, 3, strings.Repeat("1", 1024))
	integrated, err = con.defragResponse(r)
	assert.NoError(err)
	assert.Nil(integrated)
	r = makeChunk("outoforder", 3, 3, strings.Repeat("3", 1024))
	integrated, err = con.defragResponse(r)
	assert.NoError(err)
	assert.Nil(integrated)
	r = makeChunk("outoforder", 2, 3, strings.Repeat("2", 1024))
	integrated, err = con.defragResponse(r)
	if assert.NoError(err) && assert.NotNil(integrated) {
		body, err := io.ReadAll(integrated.Body)
		if assert.NoError(err) {
			assert.Equal(strings.Repeat("1", 1024)+strings.Repeat("2", 1024)+strings.Repeat("3", 1024), string(body))
		}
	}

	// A swept transfer: stragglers find no live entry and are rejected
	r = makeChunk("delayed", 1, 3, strings.Repeat("1", 1024))
	integrated, err = con.defragResponse(r)
	assert.NoError(err)
	assert.Nil(integrated)
	// Force expiry: a far-future clock outlives the deadline, and a zero staleness threshold makes any gap since
	// the last fragment count as stalled.
	con.responseDefrags.sweep(time.Now().Add(time.Hour), 0)
	r = makeChunk("delayed", 2, 3, strings.Repeat("2", 1024))
	_, err = con.defragResponse(r)
	assert.Error(err)
	r = makeChunk("delayed", 3, 3, strings.Repeat("3", 1024))
	_, err = con.defragResponse(r)
	assert.Error(err)
}

// TestConnector_DefragSweepExpiresStalledTransfer proves the sweeper drops a stalled transfer and that a
// straggling fragment afterward is rejected.
func TestConnector_DefragSweepExpiresStalledTransfer(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("defrag.sweep.expire.connector")

	makeChunk := func(fragIndex, fragMax int, content string) *http.Request {
		r, err := http.NewRequest("GET", "", strings.NewReader(content))
		assert.NoError(err)
		f := frame.Of(r)
		f.SetFromID("12345678")
		f.SetMessageID("sweep")
		f.SetFragment(fragIndex, fragMax)
		f.SetTimeBudget(time.Minute)
		return r
	}

	// Admit the first fragment, as onRequest does.
	r := makeChunk(1, 3, strings.Repeat("1", 1024))
	assert.True(con.admitFirstFragment(r, nil, 0))
	_, err := con.defragRequest(r, 0)
	assert.NoError(err)
	assert.Equal(1, con.requestDefrags.len())

	// The sweeper expires the stalled transfer.
	con.requestDefrags.sweep(time.Now().Add(time.Hour), 0)
	assert.Equal(0, con.requestDefrags.len())

	// A straggling fragment finds no entry and is rejected.
	r2 := makeChunk(2, 3, strings.Repeat("2", 1024))
	_, err = con.defragRequest(r2, 0)
	assert.Error(err)
}

// TestConnector_DefragExpiredTransferReachesCaller expires an admitted transfer while its fragments are held after
// the ack, once by its deadline and once by inactivity, and asserts the dispatcher answers the caller with the
// reassembly error: a 504 for the deadline, and a 503 marked undelivered for a transfer that stalled, since the handler
// never ran.
func TestConnector_DefragExpiredTransferReachesCaller(t *testing.T) {
	// No parallel - drives a breakpoint
	for _, tc := range []struct {
		name    string
		at      time.Duration // When the sweep runs, from now
		status  int
		message string
		fault   string
	}{
		{"deadline", time.Hour, http.StatusGatewayTimeout, "transfer outlived its time budget", ""},
		{"stalled", 0, http.StatusServiceUnavailable, "transfer stalled", "undelivered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			ctx := t.Context()

			server := New(tc.name + ".defrag.expired.server")
			server.Subscribe("Big",
				func(w http.ResponseWriter, r *http.Request) error {
					return nil
				},
				sub.At("POST", "big"),
				sub.Web(),
			)
			client := New(tc.name + ".defrag.expired.client")

			err := server.Startup(ctx)
			assert.NoError(err)
			defer server.Shutdown(ctx)
			err = client.Startup(ctx)
			assert.NoError(err)
			defer client.Shutdown(ctx)

			// Warmup flushes residual control traffic so the breakpoint catches only the measured request.
			_, err = client.POST(ctx, "https://"+tc.name+".defrag.expired.server/big", []byte("warmup"))
			assert.NoError(err)
			client.maxFragmentSize = 128

			server.seams.Break(checkpointAfterAck)
			go func() {
				if server.seams.WaitTimeout(ctx, checkpointAfterAck, time.Second) {
					assert.Equal(1, server.requestDefrags.len())
					time.Sleep(5 * time.Millisecond) // Inactivity is measured in whole milliseconds
					server.requestDefrags.sweep(time.Now().Add(tc.at), 0)
				}
				server.seams.Resume(checkpointAfterAck)
			}()
			body := []byte(utils.RandomIdentifier(int(client.maxFragmentSize)*2 + 16))
			_, err = client.POST(ctx, "https://"+tc.name+".defrag.expired.server/big", body)
			if assert.Error(err) {
				assert.Equal(tc.status, errors.StatusCode(err))
				assert.Contains(err.Error(), tc.message)
				assert.Equal(tc.fault, errors.FaultCode(err))
			}
		})
	}
}

// TestConnector_FragMulticastExpiredTransfer expires the transfer of a fragmented multicast at one of two responders,
// and expects one error from it, and the response of the other.
func TestConnector_FragMulticastExpiredTransfer(t *testing.T) {
	// No parallel - drives a breakpoint
	assert := testarossa.For(t)
	ctx := t.Context()

	const host = "frag.multicast.expired.connector"
	var cons []*Connector
	for range 2 {
		con := New(host)
		con.Subscribe("Big",
			func(w http.ResponseWriter, r *http.Request) error {
				return nil
			},
			sub.At("POST", "big"), sub.Web(), sub.NoQueue(),
		)
		err := con.Startup(ctx)
		assert.NoError(err)
		defer con.Shutdown(ctx)
		cons = append(cons, con)
	}
	client := New("client.frag.multicast.expired.connector")
	err := client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)
	client.maxFragmentSize = 128

	expiring := cons[0]
	expiring.seams.Break(checkpointAfterAck)
	go func() {
		if expiring.seams.WaitTimeout(ctx, checkpointAfterAck, 5*time.Second) {
			expiring.requestDefrags.sweep(time.Now().Add(time.Hour), 0)
		}
		expiring.seams.Resume(checkpointAfterAck)
	}()
	okCount, errCount := 0, 0
	t0 := time.Now()
	for e := range client.Publish(ctx, pub.POST("https://"+host+"/big"), pub.Body(utils.RandomIdentifier(128*3+16)), pub.Multicast(), pub.Timeout(8*time.Second)) {
		_, err := e.Get()
		if err != nil {
			errCount++
			assert.Equal("", errors.FaultCode(err))
		} else {
			okCount++
		}
	}
	assert.Equal(1, okCount)
	assert.Equal(1, errCount)
	assert.True(time.Since(t0) < 4*time.Second)
}

// TestConnector_PartialResponseFails pins that the caller of a request is told at once when the fragments of its
// response cannot be assembled, rather than wait out its time budget.
func TestConnector_PartialResponseFails(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		fragments []int
		sweep     bool
		status    int
		fault     string
	}{
		{"stalled", []int{1, 2}, true, http.StatusServiceUnavailable, "severed"},
		{"duplicate", []int{1, 2, 2}, false, http.StatusBadRequest, ""},
		{"missing", []int{2, 3}, false, http.StatusServiceUnavailable, "severed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			ctx := t.Context()

			serverHost := tc.name + ".partial.response.fails.server"
			server := New(serverHost)
			msgIDs := make(chan string, 1)
			release := make(chan bool)
			server.Subscribe("Big",
				func(w http.ResponseWriter, r *http.Request) error {
					msgIDs <- frame.Of(r).MessageID()
					<-release
					return nil
				},
				sub.At("GET", "big"),
				sub.Web(),
			)
			err := server.Startup(ctx)
			assert.NoError(err)
			defer server.Shutdown(ctx)
			defer close(release)
			client := New(tc.name + ".partial.response.fails.client")
			err = client.Startup(ctx)
			assert.NoError(err)
			defer client.Shutdown(ctx)

			called := make(chan error, 1)
			go func() {
				_, err := client.Request(ctx, pub.GET("https://"+serverHost+"/big"), pub.Timeout(time.Minute))
				called <- err
			}()
			msgID := <-msgIDs

			// Some of the fragments of the response arrive
			rec := httpx.NewResponseRecorder()
			rec.Write(bytes.Repeat([]byte("x"), 3*1024))
			res := rec.Result()
			frame.Of(res).SetMessageID(msgID)
			frame.Of(res).SetFromHost(serverHost)
			frame.Of(res).SetFromID(server.ID())
			frame.Of(res).SetOpCode(frame.OpCodeResponse)
			fragger, err := httpx.NewFragResponse(res, 1024)
			assert.NoError(err)
			for _, index := range tc.fragments {
				fragment, err := fragger.Fragment(index)
				assert.NoError(err)
				client.onResponse(&transport.Msg{
					Subject:  subjectOfResponse(client.plane, serverHost, client.hostname, client.id),
					Response: fragment,
				})
			}
			if tc.sweep {
				assert.Equal(1, client.responseDefrags.len())
				client.responseDefrags.sweep(time.Now(), 0)
			}
			select {
			case err = <-called:
				if assert.Error(err) {
					assert.Expect(
						errors.StatusCode(err), tc.status,
						errors.FaultCode(err), tc.fault,
					)
				}
			case <-time.After(5 * time.Second):
				assert.True(false, "still waiting")
			}
			assert.Zero(client.responseDefrags.len())
		})
	}
}

// TestConnector_LateFragmentedResponse checks that the fragments of a response are not collected once its request is
// over, whether it ended before the first or among them, and that the response counts as one late response.
func TestConnector_LateFragmentedResponse(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		awaited int // Fragments that arrive while the request awaits the response
	}{
		{"before_the_first", 0},
		{"among_them", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			ctx := t.Context()

			con := New("late.fragmented.response.connector")
			err := con.Startup(ctx)
			assert.NoError(err)
			defer con.Shutdown(ctx)
			var buf lockedBuffer
			con.logger.Store(slog.New(&logHandler{c: con, console: slog.NewTextHandler(&buf, nil)}))

			const msgID = "late"
			con.postRequestData.Store("timeout:"+msgID, "subject")
			rec := httpx.NewResponseRecorder()
			rec.Write(bytes.Repeat([]byte("x"), 4*1024))
			res := rec.Result()
			f := frame.Of(res)
			f.SetMessageID(msgID)
			f.SetFromID("responder")
			f.SetOpCode(frame.OpCodeResponse)
			fragger, err := httpx.NewFragResponse(res, 1024)
			assert.NoError(err)

			con.reqs.Store(msgID, newInbox())
			for index := 1; index <= fragger.N(); index++ {
				if index == tc.awaited+1 {
					con.reqs.Delete(msgID)
				}
				fragment, err := fragger.Fragment(index)
				assert.NoError(err)
				err = con.handleResponse(&transport.Msg{
					Subject:  subjectOfResponse(con.plane, "responder.connector", con.hostname, con.id),
					Response: fragment,
				})
				assert.NoError(err)
				expected := 0
				if index <= tc.awaited {
					expected = 1
				}
				assert.Equal(expected, con.responseDefrags.len())
			}
			assert.Equal(1, strings.Count(buf.String(), "Response received after timeout"))
		})
	}
}

// TestConnector_RequestHeadersTooLarge checks that a request whose headers, query included, exceed their limit is refused
// before it is sent, whatever the size of its body, and that the largest that is accepted fits in each message of a
// request in ten fragments.
func TestConnector_RequestHeadersTooLarge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	var handled atomic.Int32
	server := New("request.headers.too.large.server")
	server.Subscribe("Size",
		func(w http.ResponseWriter, r *http.Request) error {
			handled.Add(1)
			n, err := io.Copy(io.Discard, r.Body)
			if err != nil {
				return errors.Trace(err)
			}
			w.Write([]byte(strconv.FormatInt(n, 10)))
			return nil
		},
		sub.At("POST", "size"),
		sub.Web(),
	)
	client := New("request.headers.too.large.client")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}
	send := func(option pub.Option, bodySize int) error {
		res, err := client.Request(ctx,
			pub.POST("https://request.headers.too.large.server/size"),
			pub.Body(bytes.Repeat([]byte("x"), bodySize)),
			option,
		)
		if err != nil {
			return err
		}
		received, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Equal(strconv.Itoa(bodySize), string(received))
		return nil
	}
	for name, padding := range map[string]func(n int) pub.Option{
		"header": func(n int) pub.Option { return pub.Header("X-Large", strings.Repeat("x", n)) },
		"query":  func(n int) pub.Option { return pub.QueryArg("q", strings.Repeat("x", n)) },
	} {
		handled.Store(0)
		for _, bodySize := range []int{2, 2 * int(client.maxFragmentSize)} {
			err := send(padding(headerReserve), bodySize)
			assert.Contains(err, "headers too large", name)
			assert.Equal(http.StatusRequestHeaderFieldsTooLarge, errors.StatusCode(err), name)
		}
		assert.Zero(handled.Load(), name)

		largest := sort.Search(headerReserve, func(n int) bool { return send(padding(n+1), 2) != nil })
		assert.True(largest > maxHeaderSize-1<<10, "%s of %d", name, largest)
		largest -= 8 // For the digits of a larger Content-Length
		assert.NoError(send(padding(largest), 10*int(client.maxFragmentSize)), name)
	}
}

// TestConnector_ResponseHeadersTooLarge checks that the caller gets an error at once when the headers of a response exceed
// their limit, whatever the size of its body, and that the largest that is accepted fits in each message of a response in
// ten fragments.
func TestConnector_ResponseHeadersTooLarge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	server := New("response.headers.too.large.server")
	server.Subscribe("Respond",
		func(w http.ResponseWriter, r *http.Request) error {
			header, _ := strconv.Atoi(r.URL.Query().Get("header"))
			body, _ := strconv.Atoi(r.URL.Query().Get("body"))
			w.Header().Set("X-Large", strings.Repeat("x", header))
			w.Write(bytes.Repeat([]byte("x"), body))
			return nil
		},
		sub.At("GET", "respond"),
		sub.Web(),
		sub.Queue(strings.Repeat("q", 1024)), // Among the headers that are added to the response after the check
	)
	client := New("response.headers.too.large.client")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}
	get := func(headerSize int, bodySize int) error {
		res, err := client.Request(ctx,
			pub.GET("https://response.headers.too.large.server/respond"),
			pub.QueryArg("header", headerSize),
			pub.QueryArg("body", bodySize),
			pub.Timeout(8*time.Second),
		)
		if err != nil {
			return err
		}
		received, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Len(received, bodySize)
		return nil
	}
	for _, bodySize := range []int{2, 2 * int(server.maxFragmentSize)} {
		err := get(headerReserve, bodySize)
		assert.Contains(err, "headers too large")
		assert.Equal(http.StatusInternalServerError, errors.StatusCode(err))
	}
	largest := sort.Search(headerReserve, func(n int) bool { return get(n+1, 2) != nil })
	assert.True(largest > maxHeaderSize-1<<10, "%d", largest)
	assert.NoError(get(largest, 10*int(server.maxFragmentSize)))
}
