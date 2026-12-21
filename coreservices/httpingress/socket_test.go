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

package httpingress

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/microbus-io/fabric/sub"
)

func testWebSocketRoundTrip(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()

	t.Run("out_of_order", func(t *testing.T) {
		f := *f
		f.t = t
		const count = 100
		calls := make([]<-chan socketCallResult, count)
		for i := range count {
			calls[i] = f.send(f.ctx, host, fmt.Sprintf("/call?i=%d", i), nil)
		}
		messages := make([]fixtureFrame, count)
		for i := range messages {
			messages[i] = f.read(conn)
			m := messages[i]
			if m.h.Get(frame.HeaderBaggagePrefix+"Fixture") != "" || m.h.Get(frame.HeaderTimeBudget) == "" {
				t.Fatalf("outbound headers: %v", m.h)
			}
		}
		for i := count - 1; i >= 0; i-- {
			m := messages[i]
			f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte(strings.TrimPrefix(m.path, "/call?i=")))
		}
		for i := range count {
			f.requireResult(calls[i], 200, strconv.Itoa(i))
		}
	})

	t.Run("interleaves_large_body", func(t *testing.T) {
		f := *f
		f.t = t
		big := bytes.Repeat([]byte("request"), 512*1024)
		long := f.send(f.ctx, host, "/large", big)
		first := f.read(conn)
		if first.path != "/large" || !strings.HasPrefix(first.h.Get(frame.HeaderFragment), "1/") {
			t.Fatalf("first chunk: %s %v", first.path, first.h)
		}
		small := f.send(f.ctx, host, "/small", nil)
		largeBytes := len(first.body)
		smallSeen := false
		for largeBytes < len(big) || !smallSeen {
			m := f.read(conn)
			switch m.path {
			case "/small":
				if largeBytes == len(big) {
					t.Fatal("small call followed the entire large body")
				}
				smallSeen = true
				f.write(conn, "HTTP/1.1 404 Not Found", m.h.Get(frame.HeaderMsgId), nil, []byte("client reply"))
			case "/large":
				if !bytes.Equal(m.body, big[largeBytes:largeBytes+len(m.body)]) {
					t.Fatal("large body changed")
				}
				largeBytes += len(m.body)
			default:
				t.Fatalf("unexpected path %q", m.path)
			}
		}
		mid := first.h.Get(frame.HeaderMsgId)
		f.write(conn, "HTTP/1.1 200 OK", mid, http.Header{frame.HeaderFragment: []string{"1/2"}}, []byte("large "))
		f.write(conn, "HTTP/1.1 200 OK", mid, http.Header{frame.HeaderFragment: []string{"2/2"}}, []byte("reply"))
		f.requireResult(small, 404, "client reply")
		f.requireResult(long, 200, "large reply")
	})

	t.Run("budget_expires", func(t *testing.T) {
		f := *f
		f.t = t
		ctx, cancel := context.WithTimeout(f.ctx, time.Second)
		defer cancel()
		pending := f.send(ctx, host, "/expire", nil)
		call := f.read(conn)
		result := receiveSocketFixture(t, f.ctx, pending)
		if errors.StatusCode(result.err) != http.StatusRequestTimeout || errors.FaultCode(result.err) != "time_budget" {
			t.Fatalf("expired call: %v", result.err)
		}
		// The late reply is dropped, and the next message to the client is the next request
		f.write(conn, "HTTP/1.1 200 OK", call.h.Get(frame.HeaderMsgId), nil, []byte("late"))
		next := f.send(f.ctx, host, "/next", nil)
		m := f.read(conn)
		if m.path != "/next" {
			t.Fatalf("after expiry: %+v", m)
		}
		f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("next"))
		f.requireResult(next, 200, "next")
	})

	t.Run("large_headers_both_ways", func(t *testing.T) {
		f := *f
		f.t = t
		large := strings.Repeat("x", 30<<10) // Close to the limit, of which the rest is for the other headers
		req, err := http.NewRequest("POST", "/headers", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Large", large)
		done := make(chan *http.Response, 1)
		go func() {
			res, err := f.api.ForHost(host).Do(f.ctx, req)
			if err != nil {
				t.Error(err)
			}
			done <- res
		}()
		call := f.read(conn)
		if call.h.Get("X-Large") != large {
			t.Error("the header did not reach the client")
		}
		f.write(conn, "HTTP/1.1 200 OK", call.h.Get(frame.HeaderMsgId), http.Header{"X-Large": []string{large}}, nil)
		res := receiveSocketFixture(t, f.ctx, done)
		if res == nil || res.Header.Get("X-Large") != large {
			t.Error("the header of the reply did not reach the caller")
		}
	})

	t.Run("client_cannot_raise_a_fault_code", func(t *testing.T) {
		f := *f
		f.t = t
		pending := f.send(f.ctx, host, "/forged", nil)
		call := f.read(conn)
		f.write(conn, "HTTP/1.1 410 Gone", call.h.Get(frame.HeaderMsgId),
			http.Header{frame.HeaderOpCode: []string{frame.OpCodeError}},
			[]byte(`{"err":{"error":"forged","statusCode":410,"faultCode":"severed"}}`),
		)
		result := receiveSocketFixture(t, f.ctx, pending)
		if errors.FaultCode(result.err) != "" {
			t.Fatalf("fault code of the client: %v", result.err)
		}
	})

	t.Run("socket_drop", func(t *testing.T) {
		f := *f
		f.t = t
		pending := f.send(f.ctx, host, "/held", nil)
		if m := f.read(conn); m.path != "/held" {
			t.Fatalf("unexpected path %q", m.path)
		}
		conn.CloseNow()
		// The whole request was written, so the client may have run it
		result := receiveSocketFixture(t, f.ctx, pending)
		if errors.StatusCode(result.err) != http.StatusGone || errors.FaultCode(result.err) != "severed" {
			t.Fatalf("delivery error: %v", result.err)
		}
		next, newHost, _ := f.dial()
		if newHost == host {
			t.Fatal("connection ID reused")
		}
		stale := receiveSocketFixture(t, f.ctx, f.send(f.ctx, host, "/gone", nil))
		if !isSocketGone(stale.err) {
			t.Fatalf("stale connection: %v", stale.err)
		}
		next.CloseNow()
	})
}

func TestHTTPIngress_WebSocketHeartbeat(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	// A completed call shows that the connection is attached, so it can be pinged
	call := f.send(f.ctx, host, "/attached", nil)
	m := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("ok"))
	f.requireResult(call, 200, "ok")
	// The fixture no longer reads, so it cannot respond to a ping
	if s.ping(100 * time.Millisecond) {
		t.Fatal("unanswered ping succeeded")
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := f.api.ForHost(host).WSInfo(f.ctx, id)
		if errors.StatusCode(err) == http.StatusNotFound {
			return
		}
		select {
		case <-ticker.C:
		case <-f.ctx.Done():
			t.Fatalf("connection outlived its heartbeat: %v", err)
		}
	}
}

func TestHTTPIngress_WebSocketOversizedHeaders(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()

	// A call whose headers do not fit fails alone
	req, err := http.NewRequest(http.MethodPost, "/big", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Big", strings.Repeat("x", socketHeaderLimit))
	_, err = f.api.ForHost(host).Do(f.ctx, req)
	if errors.StatusCode(err) != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("oversized call: %v", err)
	}
	call := f.send(f.ctx, host, "/after", nil)
	m := f.read(conn)
	if m.path != "/after" {
		t.Fatalf("call after the oversized one: %+v", m)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("ok"))
	f.requireResult(call, 200, "ok")
}

func TestHTTPIngress_WebSocketMessageCheck(t *testing.T) {
	t.Parallel()
	// check passes exactly when every chunk encodes, near the limit and with the headers the writer adds
	for _, start := range []string{"POST /path HTTP/1.1", "GET / HTTP/1.1"} {
		for _, body := range [][]byte{nil, make([]byte, 3*socketChunkBytes)} {
			for pad := socketHeaderLimit - 150; pad <= socketHeaderLimit; pad++ {
				h := make(http.Header)
				h.Set("X-Pad", strings.Repeat("x", pad))
				frame.Of(h).SetMessageID("id")
				frame.Of(h).SetTimeBudget(time.Minute)
				m := &socketMessage{
					start:  start,
					header: h,
					body:   body,
				}
				_, err := m.prepare()
				checked := err == nil
				count, err := m.split()
				if err != nil {
					t.Fatal(err)
				}
				encoded := true
				for index := 1; index <= count; index++ {
					block, err := m.encode(index)
					encoded = encoded && err == nil
					if err == nil && len(*block) > socketChunkBytes+socketHeaderLimit {
						t.Fatalf("chunk %d of %d is %d bytes, over the message limit", index, count, len(*block))
					}
				}
				if checked != encoded {
					t.Fatalf("%q with %d body bytes and %d pad bytes: checked %v, encoded %v",
						start, len(body), pad, checked, encoded)
				}
			}
		}
	}
}

func TestHTTPIngress_WebSocketContentLength(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()

	// A client's reply needs no Content-Length, and a wrong one is replaced by the body's length
	representation := http.Header{"Content-Length": []string{"1234"}}
	for _, test := range []struct {
		method string
		status int
		body   string
	}{
		{http.MethodGet, http.StatusNotModified, ""},
		{http.MethodHead, http.StatusOK, ""},
		{http.MethodGet, http.StatusNoContent, ""},
		{http.MethodGet, http.StatusOK, "ok"},
	} {
		call := f.sendMethod(f.ctx, host, test.method, "/content-length", nil)
		m := f.read(conn)
		f.write(conn, fmt.Sprintf("HTTP/1.1 %d %s", test.status, http.StatusText(test.status)),
			m.h.Get(frame.HeaderMsgId), representation.Clone(), []byte(test.body))
		f.requireResult(call, test.status, test.body)
	}

	// A body on a reply that HTTP gives none is dropped, as the bus's parser would drop it between processes
	for _, status := range []int{http.StatusNoContent, http.StatusNotModified} {
		call := f.send(f.ctx, host, "/bodyless", nil)
		m := f.read(conn)
		f.write(conn, fmt.Sprintf("HTTP/1.1 %d %s", status, http.StatusText(status)),
			m.h.Get(frame.HeaderMsgId), nil, []byte("stray"))
		f.requireResult(call, status, "")
	}
}

func TestHTTPIngress_WebSocketDropsUnexpectedMessages(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()

	// Anything that is not a reply to a pending call is dropped, and the connection stays open
	f.write(conn, "POST /socket.fixture/echo HTTP/1.1", "request", nil, []byte("client request"))
	f.write(conn, "HTTP/1.1 200 OK", "unknown", nil, []byte("reply to no call"))
	for _, data := range [][]byte{[]byte("garbage"), []byte("HTTP/1.1 200 OK\r\n\r\n")} {
		err := conn.Write(f.ctx, websocket.MessageBinary, data)
		if err != nil {
			t.Fatal(err)
		}
	}
	err := conn.Write(f.ctx, websocket.MessageText, []byte("text"))
	if err != nil {
		t.Fatal(err)
	}
	call := f.send(f.ctx, host, "/after", nil)
	m := f.read(conn)
	// An application request names the connection as its host, with the default port left out, as HTTP does
	if m.path != "/after" || m.host != id {
		t.Fatalf("call after the dropped messages: %+v", m)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("ok"))
	f.requireResult(call, 200, "ok")
}

func TestHTTPIngress_WebSocketCallerHeaders(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()

	// The ingress sets Host and drops the caller's credentials, however the caller spelled their names
	req := &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Path: "/headers"},
		Header: http.Header{
			"host":          {"elsewhere.example"},
			"authorization": {"Bearer secret"},
			"cookie":        {"session=1"},
			"x-custom":      {"kept"},
		},
	}
	call := make(chan socketCallResult, 1)
	go func() {
		res, err := f.api.ForHost(host).Do(f.ctx, req)
		call <- socketCallResult{res, err}
	}()
	m := f.read(conn)
	if m.host != id || m.h.Get("Authorization") != "" || m.h.Get("Cookie") != "" || m.h.Get("X-Custom") != "kept" {
		t.Fatalf("request to the client: %+v", m)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("ok"))
	f.requireResult(call, 200, "ok")

	// A request without a method is a GET, as in net/http, and a host in capitals reaches the same connection
	req = &http.Request{
		URL:    &url.URL{Path: "/no-method"},
		Header: make(http.Header),
	}
	go func() {
		res, err := f.api.ForHost(strings.ToUpper(host)).Do(f.ctx, req)
		call <- socketCallResult{res, err}
	}()
	m = f.read(conn)
	if m.method != http.MethodGet || m.path != "/no-method" {
		t.Fatalf("request without a method: %+v", m)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("ok"))
	f.requireResult(call, 200, "ok")
}

func TestHTTPIngress_WebSocketRequestReusingPendingID(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()
	var invoked atomic.Int32
	err := f.gateway.Subscribe("Spy", func(w http.ResponseWriter, r *http.Request) error {
		invoked.Add(1)
		return nil
	}, sub.At("ANY", "/spy"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}

	// A request from the client is dropped, even one with the ID of a pending call, which its real reply completes
	call := f.send(f.ctx, host, "/pending", nil)
	m := f.read(conn)
	id := m.h.Get(frame.HeaderMsgId)
	f.write(conn, "POST /socket.fixture/spy HTTP/1.1", id, nil, []byte("unsolicited"))
	f.write(conn, "HTTP/1.1 200 OK", id, nil, []byte("reply"))
	f.requireResult(call, 200, "reply")
	if invoked.Load() != 0 {
		t.Fatal("a request from the client reached the gateway")
	}
}

func TestHTTPIngress_WebSocketPartialRepliesReleased(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	waitForPartial := func(present bool) {
		t.Helper()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			s, err := f.svc.socketPeer(id)
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			partial := 0
			for _, call := range s.pending {
				if call.defrag != nil {
					partial++
				}
			}
			s.mu.Unlock()
			if (partial > 0) == present {
				return
			}
			select {
			case <-ticker.C:
			case <-f.ctx.Done():
				t.Fatalf("partial replies = %d, want some = %v", partial, present)
			}
		}
	}

	// A partial reply is released when its call ends, and its late last chunk is dropped
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	defer cancel()
	call := f.send(ctx, host, "/wait", nil)
	request := f.read(conn)
	outgoingID := request.h.Get(frame.HeaderMsgId)
	f.write(conn, "HTTP/1.1 200 OK", outgoingID, http.Header{frame.HeaderFragment: {"1/2"}}, []byte("partial"))
	waitForPartial(true)
	result := receiveSocketFixture(t, f.ctx, call)
	if errors.StatusCode(result.err) != http.StatusRequestTimeout || errors.FaultCode(result.err) != "time_budget" {
		t.Fatalf("expired call: %v", result.err)
	}
	waitForPartial(false)
	f.write(conn, "HTTP/1.1 200 OK", outgoingID, http.Header{frame.HeaderFragment: {"2/2"}}, []byte("late"))

	next := f.send(f.ctx, host, "/next", nil)
	m := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("live"))
	f.requireResult(next, 200, "live")
}

func TestHTTPIngress_WebSocketEncodePooled(t *testing.T) {
	t.Parallel()
	h := make(http.Header)
	frame.Of(h).SetMessageID("id")
	m := &socketMessage{
		start:  "POST /path HTTP/1.1",
		header: h,
		body:   make([]byte, 3*socketChunkBytes+1),
	}
	count, err := m.prepare()
	if err != nil {
		t.Fatal(err)
	}
	// Every chunk, full ones included, is encoded into a block of one of the pool's power-of-two sizes
	for index := 1; index <= count; index++ {
		block, err := m.encode(index)
		if err != nil {
			t.Fatal(err)
		}
		size := cap(*block)
		if size&(size-1) != 0 {
			t.Fatalf("chunk %d of %d encoded into a block of %d bytes, not a pool size", index, count, size)
		}
		mem.Free(block)
	}
}
