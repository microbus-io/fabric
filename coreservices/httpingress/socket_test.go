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
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
)

func testWebSocketRoundTrip(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host := f.dial()
	id := socketIDOf(host)

	echoURL := f.base + "/socket.fixture/echo"
	req, err := http.NewRequestWithContext(f.ctx, http.MethodPost, echoURL, strings.NewReader("rest"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(frame.HeaderWebSocketHost, "forged")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 || string(body) != "rest" || res.Header.Get("X-Fixture-Host") != "" {
		t.Fatalf("REST reply: %v, %q, %v", res, body, err)
	}
	f.write(conn, "POST /socket.fixture/echo HTTP/1.1", "inbound",
		http.Header{frame.HeaderWebSocketHost: []string{"forged"}}, []byte("socket"))
	inbound := f.read(conn)
	if inbound.status != 200 || inbound.h.Get("X-Fixture-Host") != host || string(inbound.body) != "socket" {
		t.Fatalf("inbound: %+v", inbound)
	}
	f.write(conn, "GET /http.ingress.core:444/conns/"+id+" HTTP/1.1", "forbidden", nil, nil)
	if reply := f.read(conn); reply.status != http.StatusNotFound {
		t.Fatalf("firewall returned %d", reply.status)
	}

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
		if errors.StatusCode(result.err) != http.StatusRequestTimeout {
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

	t.Run("socket_drop", func(t *testing.T) {
		f := *f
		f.t = t
		pending := f.send(f.ctx, host, "/held", nil)
		if m := f.read(conn); m.path != "/held" {
			t.Fatalf("unexpected path %q", m.path)
		}
		conn.CloseNow()
		result := receiveSocketFixture(t, f.ctx, pending)
		if !isSocketAckTimeout(result.err) {
			t.Fatalf("delivery error: %v", result.err)
		}
		next, newHost := f.dial()
		if newHost == host {
			t.Fatal("connection ID reused")
		}
		stale := receiveSocketFixture(t, f.ctx, f.send(f.ctx, host, "/gone", nil))
		if !isSocketAckTimeout(stale.err) {
			t.Fatalf("stale connection: %v", stale.err)
		}
		next.CloseNow()
	})
}

func TestHTTPIngress_WebSocketHeartbeat(t *testing.T) {
	f := newSocketFixture(t, true)
	_, host := f.dial()
	id := socketIDOf(host)
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture does not read, so it cannot respond to a ping
	if s.ping(100 * time.Millisecond) {
		t.Fatal("unanswered ping succeeded")
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := f.api.ForHost(host).WebSocket(f.ctx, id)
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

func TestHTTPIngress_WebSocketBodylessReplies(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, _ := f.dial()
	for _, test := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/socket.fixture/empty", 204},
		{"GET", "/socket.fixture/echo", 200},
		{"HEAD", "/socket.fixture/echo", 200},
	} {
		f.write(conn, test.method+" "+test.path+" HTTP/1.1", "empty", nil, nil)
		if res := f.read(conn); res.status != test.status || len(res.body) != 0 {
			t.Fatalf("reply to %s %s: %+v", test.method, test.path, res)
		}
	}
}

func TestHTTPIngress_WebSocketOversizedHeaders(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host := f.dial()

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

	// A reply whose headers do not fit becomes a 502
	f.write(conn, "GET /socket.fixture/big-header HTTP/1.1", "big", nil, nil)
	if reply := f.read(conn); reply.status != http.StatusBadGateway {
		t.Fatalf("oversized reply: %+v", reply)
	}
	f.write(conn, "POST /socket.fixture/echo HTTP/1.1", "after", nil, []byte("still open"))
	if reply := f.read(conn); reply.status != 200 || string(reply.body) != "still open" {
		t.Fatalf("request after the oversized reply: %+v", reply)
	}
}

func TestHTTPIngress_WebSocketMessageCheck(t *testing.T) {
	t.Parallel()
	// check passes exactly when every chunk encodes, near the limit and with the headers the writer adds
	for _, start := range []string{"POST /path HTTP/1.1", "HTTP/1.1 200 OK"} {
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
				checked := m.check() == nil
				count, err := m.split()
				if err != nil {
					t.Fatal(err)
				}
				encoded := true
				for index := 1; index <= count; index++ {
					_, err = m.encode(index)
					encoded = encoded && err == nil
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
	conn, host := f.dial()

	// A client's request needs no Content-Length, and a wrong one is replaced by the body's length
	for _, length := range []string{"", "3", "1234"} {
		raw := "POST /socket.fixture/echo HTTP/1.1\r\n" + frame.HeaderMsgId + ": len" + length + "\r\n"
		if length != "" {
			raw += "Content-Length: " + length + "\r\n"
		}
		raw += "\r\nhello"
		err := conn.Write(f.ctx, websocket.MessageBinary, []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		reply := f.read(conn)
		if reply.status != 200 || string(reply.body) != "hello" {
			t.Fatalf("request with Content-Length %q: %+v", length, reply)
		}
	}

	// So does a client's reply, bodyless or not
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
}
