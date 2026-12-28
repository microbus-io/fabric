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
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

func testWebSocketRoundTrip(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	if address := f.socket(id).address; address != host {
		t.Fatalf("address %s of %s", address, host)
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
			f.reply(conn, m, strings.TrimPrefix(m.path, "/call?i="))
		}
		for i := range count {
			f.requireResult(calls[i], 200, strconv.Itoa(i))
		}
	})

	t.Run("interleaves_large_body", func(t *testing.T) {
		f := *f
		f.t = t
		big := bytes.Repeat([]byte("request"), 512*1024)
		// The writer is held at the first chunk until the small call is queued, or it could write the whole body first
		writing, resume := holdAt(f.svc, checkpointSocketChunk)
		defer resume()
		long := f.send(f.ctx, host, "/large", big)
		receiveSocketFixture(t, f.ctx, writing)
		small := f.send(f.ctx, host, "/small", nil)
		f.waitPending(f.socket(id), 2)
		resume()
		first := f.read(conn)
		if first.path != "/large" || !strings.HasPrefix(first.h.Get(frame.HeaderFragment), "1/") {
			t.Fatalf("first chunk: %s %v", first.path, first.h)
		}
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
		if errors.StatusCode(result.err) != http.StatusGatewayTimeout || errors.FaultCode(result.err) != "" {
			t.Fatalf("expired call: %v", result.err)
		}
		// The late reply is dropped, and the next message to the client is the next request
		f.reply(conn, call, "late")
		next := f.send(f.ctx, host, "/next", nil)
		m := f.read(conn)
		if m.path != "/next" {
			t.Fatalf("after expiry: %+v", m)
		}
		f.reply(conn, m, "next")
		f.requireResult(next, 200, "next")
	})

	t.Run("large_headers_both_ways", func(t *testing.T) {
		f := *f
		f.t = t
		large := strings.Repeat("x", 30<<10) // Close to the limit, of which the rest is for the other headers
		done := make(chan socketCallResult, 1)
		go func() {
			res, err := f.api.ForHost(host).WithOptions(pub.Header("X-Large", large)).RelayToSocket(f.ctx, "POST", "/headers", nil)
			done <- socketCallResult{res, err}
		}()
		call := f.read(conn)
		if call.h.Get("X-Large") != large {
			t.Error("the header did not reach the client")
		}
		f.write(conn, "HTTP/1.1 200 OK", call.h.Get(frame.HeaderMsgId), http.Header{"X-Large": []string{large}}, nil)
		result := receiveSocketFixture(t, f.ctx, done)
		if result.err != nil || result.res.Header.Get("X-Large") != large {
			t.Errorf("the header of the reply did not reach the caller: %v", result.err)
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
	s := f.socket(id)
	// A completed call shows that the connection is attached, so it can be pinged
	call := f.send(f.ctx, host, "/attached", nil)
	m := f.read(conn)
	f.reply(conn, m, "ok")
	f.requireResult(call, 200, "ok")
	// The fixture no longer reads, so it cannot respond to a ping, and no chunk was written since
	if s.ping(100*time.Millisecond, time.Now()) {
		t.Fatal("unanswered ping succeeded")
	}
	f.waitUntil("the connection was no longer listed", func() bool { return !f.isListed(id) })
}

func TestHTTPIngress_WebSocketOversizedHeaders(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()

	// A call whose headers do not fit fails alone
	big := pub.Header("X-Big", strings.Repeat("x", socketHeaderLimit))
	_, err := f.api.ForHost(host).WithOptions(big).RelayToSocket(f.ctx, "POST", "/big", nil)
	if errors.StatusCode(err) != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("oversized call: %v", err)
	}
	call := f.send(f.ctx, host, "/after", nil)
	m := f.read(conn)
	if m.path != "/after" {
		t.Fatalf("call after the oversized one: %+v", m)
	}
	f.reply(conn, m, "ok")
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
				m := &socketRequest{
					start:  start,
					header: h,
					body:   body,
				}
				_, err := m.prepare()
				checked := err == nil
				count := m.chunks.N()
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

// TestHTTPIngress_WebSocketErrorReply checks that an error that a client replies with reaches the caller as an error, less
// what a client may not set.
func TestHTTPIngress_WebSocketErrorReply(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()
	large := strings.Repeat("x", maxSocketErrorMessage+1)

	for name, tc := range map[string]struct {
		body       string
		statusCode int
		message    string
	}{
		"status":          {`{"err":{"error":"no such model","statusCode":404}}`, 404, "no such model"},
		"default_status":  {`{"err":{"error":"job failed"}}`, 500, "job failed"},
		"not_an_error":    {`{"err":{"error":"odd","statusCode":200}}`, 500, "odd"},
		"no_message":      {`{"err":{"statusCode":404}}`, 404, "not found"},
		"unparsable":      {`job failed`, 500, "unparsable error from the WebSocket client"},
		"no_err":          {`{"error":"job failed"}`, 500, "unparsable error from the WebSocket client"},
		"too_large":       {`{"err":{"error":"e","p":"` + strings.Repeat("x", maxSocketErrorBody) + `"}}`, 500, "unparsable error from the WebSocket client"},
		"long_message":    {`{"err":{"error":"` + large + `"}}`, 500, large[:maxSocketErrorMessage-3] + "..."},
		"fault_code":      {`{"err":{"error":"forged","statusCode":410,"faultCode":"severed"}}`, 410, "forged"},
		"fault_code_case": {`{"err":{"error":"forged","statusCode":410,"FaultCode":"severed","FAULTCODE":"severed"}}`, 410, "forged"},
		"fault_code_text": {`{"err":{"error":"[severed]","statusCode":410}}`, 410, "[severed]"},
		"other_case":      {`{"err":{"error":"mine","statusCode":404,"STATUSCODE":503}}`, 0, "mine"},
		"bad_byte":        {"{\"err\":{\"error\":\"bad \xff byte\",\"statusCode\":409}}", 409, "bad \uFFFD byte"},
		"half_pair":       {`{"err":{"error":"half \ud83d pair","statusCode":409}}`, 409, "half \uFFFD pair"},
		"name_twice":      {`{"err":{"error":"first","error":"second","statusCode":409}}`, 409, "second"},
	} {
		t.Run(name, func(t *testing.T) {
			f := *f
			f.t = t
			pending := f.send(f.ctx, host, "/fail", nil)
			id := f.read(conn).h.Get(frame.HeaderMsgId)
			// In two chunks, or in as many as the limit of a message takes
			size := max(len(tc.body)/2+1, 1)
			size = min(size, socketChunkBytes)
			count := (len(tc.body) + size - 1) / size
			for i := range count {
				chunk := tc.body[i*size : min((i+1)*size, len(tc.body))]
				f.write(conn, "HTTP/1.1 500 Internal Server Error", id, http.Header{
					frame.HeaderOpCode:   []string{frame.OpCodeError},
					frame.HeaderFragment: []string{fmt.Sprintf("%d/%d", i+1, count)},
				}, []byte(chunk))
			}
			result := receiveSocketFixture(t, f.ctx, pending)
			if result.err == nil || result.err.Error() != tc.message || errors.FaultCode(result.err) != "" {
				t.Fatalf("error %.100v, fault code %q", result.err, errors.FaultCode(result.err))
			}
			if tc.statusCode != 0 && errors.StatusCode(result.err) != tc.statusCode {
				t.Fatalf("status %d", errors.StatusCode(result.err))
			}
		})
	}

	// Properties reach the caller, also those that an external client of the caller is shown
	pending := f.send(f.ctx, host, "/fail", nil)
	f.write(conn, "HTTP/1.1 500 Internal Server Error", f.read(conn).h.Get(frame.HeaderMsgId),
		http.Header{frame.HeaderOpCode: []string{frame.OpCodeError}},
		[]byte(`{"err":{"error":"busy","statusCode":429,"retryAfter":"5s","shown!":"x","trace":"0123","stack":[{"func":"f"}]}}`),
	)
	result := receiveSocketFixture(t, f.ctx, pending)
	properties := errors.Convert(result.err).Properties
	if properties["retryAfter"] != "5s" || properties["shown!"] != "x" || len(properties) != 2 {
		t.Fatalf("properties: %v", properties)
	}

	// An error status without the op code of an error is an ordinary response
	pending = f.send(f.ctx, host, "/response", nil)
	f.write(conn, "HTTP/1.1 500 Internal Server Error", f.read(conn).h.Get(frame.HeaderMsgId), nil, []byte("as is"))
	f.requireResult(pending, 500, "as is")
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
	// So is a reply to the call that is not valid
	reply := func(start string, headers string) string {
		return start + "\r\n" + frame.HeaderMsgId + ": " + m.h.Get(frame.HeaderMsgId) + "\r\n" +
			frame.HeaderOpCode + ": " + frame.OpCodeResponse + "\r\n" + headers + "\r\ndropped"
	}
	const ok = "HTTP/1.1 200 OK"
	for _, wire := range []string{
		reply(ok, "X-Large: "+strings.Repeat("x", socketHeaderLimit)+"\r\n"),
		reply(ok, "X-Folded: a\r\n b\r\n"),
		reply(ok, "Transfer-Encoding: chunked\r\n"),
		reply(ok, "Transfer-Encoding: identity\r\n"),
		reply(ok, "transfer-encoding: gzip, chunked\r\n"),
		reply("HTTP/1.0 200 OK", ""),
		reply("HTTP/1.1 102 Processing", ""),
		reply("HTTP/1.1 600 Odd", ""),
		reply("POST / HTTP/1.1", ""),
		reply(ok, frame.HeaderMsgId+": another\r\n"),
	} {
		err := conn.Write(f.ctx, websocket.MessageBinary, []byte(wire))
		if err != nil {
			t.Fatal(err)
		}
	}
	// A reply has to say whether it is a response or an error
	for _, opCodes := range [][]string{nil, {frame.OpCodeAck}, {"X"}, {frame.OpCodeResponse, frame.OpCodeError}} {
		f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), http.Header{frame.HeaderOpCode: opCodes}, []byte("dropped"))
	}
	f.reply(conn, m, "ok")
	f.requireResult(call, 200, "ok")
}

func TestHTTPIngress_WebSocketCallerHeaders(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()

	// The ingress sets Host and drops the caller's credentials, however the caller spelled their names
	headers := pub.CopyHeaders(http.Header{
		"host":          {"elsewhere.example"},
		"authorization": {"Bearer secret"},
		"cookie":        {"session=1"},
		"x-custom":      {"kept"},

		"proxy-authorization": {"Basic secret"},
		"x-forwarded-for":     {"6.6.6.6"},
	})
	call := make(chan socketCallResult, 1)
	go func() {
		res, err := f.api.ForHost(host).WithOptions(headers).RelayToSocket(f.ctx, "GET", "/headers", nil)
		call <- socketCallResult{res, err}
	}()
	m := f.read(conn)
	if m.host != id || m.h.Get("X-Custom") != "kept" {
		t.Fatalf("request to the client: %+v", m)
	}
	for _, name := range []string{"Authorization", "Cookie", "Proxy-Authorization", "X-Forwarded-For", "Traceparent", frame.HeaderFromHost} {
		if m.h.Get(name) != "" {
			t.Errorf("the client got %s: %s", name, m.h.Get(name))
		}
	}
	f.reply(conn, m, "ok")
	f.requireResult(call, 200, "ok")

	// A host in capitals reaches the same connection
	go func() {
		res, err := f.api.ForHost(strings.ToUpper(host)).RelayToSocket(f.ctx, "GET", "/capitals", nil)
		call <- socketCallResult{res, err}
	}()
	m = f.read(conn)
	if m.method != http.MethodGet || m.path != "/capitals" {
		t.Fatalf("request to a host in capitals: %+v", m)
	}
	f.reply(conn, m, "ok")
	f.requireResult(call, 200, "ok")
}

// TestHTTPIngress_WebSocketReplyHeaders checks that the headers that a client is not to set do not get to the caller with its reply.
func TestHTTPIngress_WebSocketReplyHeaders(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()
	call := f.send(f.ctx, host, "/forge", nil)
	forged := http.Header{}
	for _, name := range []string{
		"Microbus-On-Behalf-Of", "Microbus-Baggage-Role", "Microbus-Actor", "Microbus-Client-Ip", "X-Forwarded-For", "Traceparent", "Upgrade",
	} {
		forged.Set(name, "forged")
	}
	sent := forged.Clone()
	sent.Set("X-Custom", "kept")
	f.write(conn, "HTTP/1.1 200 OK", f.read(conn).h.Get(frame.HeaderMsgId), sent, nil)
	result := receiveSocketFixture(t, f.ctx, call)
	if result.err != nil || result.res.Header.Get("X-Custom") != "kept" {
		t.Fatalf("reply: %+v", result)
	}
	for name := range forged {
		if slices.Contains(result.res.Header.Values(name), "forged") {
			t.Errorf("the caller got %s of the client", name)
		}
	}
}

// TestHTTPIngress_WebSocketPings checks that a connection is pinged for as long as nothing else tells that its client is there.
func TestHTTPIngress_WebSocketPings(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		svc.pingInterval = 50 * time.Millisecond
	})
	allocation, _, err := allocateSocket(f.ctx, f.base, nil)
	if err != nil {
		t.Fatal(err)
	}
	pings := make(chan bool, 99)
	conn, _, err := websocket.Dial(f.ctx, f.base+socketConnectPath+"?alloc="+allocation, &websocket.DialOptions{
		Subprotocols: []string{webSocketProtocol},
		OnPingReceived: func(ctx context.Context, payload []byte) bool {
			pings <- true
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	go func() {
		for err := error(nil); err == nil; {
			_, _, err = conn.Read(f.ctx) // The library gets the pings while the client reads
		}
	}()
	receiveSocketFixture(t, f.ctx, pings)
	receiveSocketFixture(t, f.ctx, pings)
}

// TestHTTPIngress_WebSocketNopReply checks that a client that got a request already has no answer to it.
func TestHTTPIngress_WebSocketNopReply(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()
	call := f.send(f.ctx, host, "/again", nil)
	m := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), http.Header{frame.HeaderOpCode: []string{frame.OpCodeNop}}, nil)
	result := receiveSocketFixture(t, f.ctx, call)
	if errors.FaultCode(result.err) != "undelivered" || !strings.Contains(result.err.Error(), "no answer") {
		t.Fatalf("call that the client answered with a nop: %v", result.err)
	}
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
	s := f.socket(id)
	waitForPartial := func(present bool) {
		t.Helper()
		f.waitUntil(fmt.Sprintf("a reply was held in part: %v", present), func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			isPartial := func(call *socketCall) bool { return call.defrag != nil }
			return slices.ContainsFunc(slices.Collect(maps.Values(s.pending)), isPartial) == present
		})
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
	if errors.StatusCode(result.err) != http.StatusGatewayTimeout || errors.FaultCode(result.err) != "" {
		t.Fatalf("expired call: %v", result.err)
	}
	waitForPartial(false)
	f.write(conn, "HTTP/1.1 200 OK", outgoingID, http.Header{frame.HeaderFragment: {"2/2"}}, []byte("late"))

	next := f.send(f.ctx, host, "/next", nil)
	m := f.read(conn)
	f.reply(conn, m, "live")
	f.requireResult(next, 200, "live")
}

// TestHTTPIngress_WebSocketInvalidChunks checks that chunks that are not valid, or come twice, are dropped, and that the reply is made of
// the others.
func TestHTTPIngress_WebSocketInvalidChunks(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()
	call := f.send(f.ctx, host, "/chunks", nil)
	id := f.read(conn).h.Get(frame.HeaderMsgId)
	for _, invalid := range [][]string{{"odd"}, {""}, {"1/1"}, {"2/1"}, {"0/3"}, {"4/3"}, {"-1/3"}, {"1/3", "2/3"}} {
		f.write(conn, "HTTP/1.1 200 OK", id, http.Header{frame.HeaderFragment: invalid}, []byte("invalid"))
	}
	for _, chunk := range [][2]string{{"1/3", "a"}, {"1/3", "x"}, {"2/3", "b"}, {"2/3", "y"}, {"3/4", "z"}, {"3/3", "c"}} {
		f.write(conn, "HTTP/1.1 200 OK", id, http.Header{frame.HeaderFragment: {chunk[0]}}, []byte(chunk[1]))
	}
	f.requireResult(call, 200, "abc")
}

// TestHTTPIngress_WebSocketReplyBeforeSent checks that a reply to a request that is yet to be written is dropped. The client cannot have
// seen the request, whatever ID it guessed.
func TestHTTPIngress_WebSocketReplyBeforeSent(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	s := f.socket(id)
	writing, resume := holdAt(f.svc, checkpointSocketChunk)
	defer resume()
	call := f.send(f.ctx, host, "/early", nil)
	receiveSocketFixture(t, f.ctx, writing)
	s.mu.Lock()
	ids := slices.Collect(maps.Keys(s.pending))
	s.mu.Unlock()
	if len(ids) != 1 {
		t.Fatalf("pending: %v", ids)
	}
	before := s.lastRead.Load()
	f.write(conn, "HTTP/1.1 200 OK", ids[0], nil, []byte("early"))
	f.write(conn, "HTTP/1.1 200 OK", "unknown", nil, nil) // Read once the one before it was handled
	f.waitUntil("the replies were read", func() bool { return s.lastRead.Load() > before })
	time.Sleep(20 * time.Millisecond)
	resume()
	f.reply(conn, f.read(conn), "late")
	f.requireResult(call, 200, "late")
}

// TestHTTPIngress_WebSocketCallGivenUp checks that a request whose caller gave up before it was written is not sent.
func TestHTTPIngress_WebSocketCallGivenUp(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	writing, resume := holdAt(f.svc, checkpointSocketChunk)
	defer resume()
	first := f.send(f.ctx, host, "/first", nil)
	receiveSocketFixture(t, f.ctx, writing) // The writer holds it, so the next ones wait
	ctx, cancel := context.WithTimeout(f.ctx, 100*time.Millisecond)
	defer cancel()
	result := receiveSocketFixture(t, f.ctx, f.send(ctx, host, "/given-up", nil))
	if errors.StatusCode(result.err) != http.StatusGatewayTimeout {
		t.Fatalf("call that waited in vain: %v", result.err)
	}
	f.waitPending(f.socket(id), 1)
	last := f.send(f.ctx, host, "/last", nil)
	f.waitPending(f.socket(id), 2)
	resume()
	m := f.read(conn)
	f.reply(conn, m, m.path)
	f.requireResult(first, 200, "/first")
	m = f.read(conn)
	f.reply(conn, m, m.path)
	f.requireResult(last, 200, "/last")
}

// TestHTTPIngress_WebSocketRequestIDs checks that the ID under which a client gets a request tells the senders apart, whose own message
// IDs are short and can be the same, and that it is the same for the copies of one request.
func TestHTTPIngress_WebSocketRequestIDs(t *testing.T) {
	assert := testarossa.For(t)
	f := newSocketFixture(t, true)
	conn, _, id := f.dial()
	idOf := func(host string, replica string, messageID string) string {
		r := httptest.NewRequest("POST", "/x", nil)
		frame.Of(r).SetFromHost(host)
		frame.Of(r).SetFromID(replica)
		frame.Of(r).SetMessageID(messageID)
		done := make(chan error, 1)
		go func() {
			_, err := f.socket(id).relay(f.ctx, r, "/x", nil)
			done <- err
		}()
		m := f.read(conn)
		f.reply(conn, m, "")
		assert.NoError(receiveSocketFixture(t, f.ctx, done))
		return m.h.Get(frame.HeaderMsgId)
	}
	one := idOf("one.example", "id-1", "same")
	assert.Equal(one, idOf("one.example", "id-1", "same"))
	seen := map[string]bool{one: true}
	for _, sender := range [][3]string{{"two.example", "id-1", "same"}, {"one.example", "id-2", "same"}, {"one.example", "id-1", "other"}} {
		seen[idOf(sender[0], sender[1], sender[2])] = true
	}
	assert.Len(seen, 4)
}

func TestHTTPIngress_WebSocketEncodePooled(t *testing.T) {
	t.Parallel()
	h := make(http.Header)
	frame.Of(h).SetMessageID("id")
	m := &socketRequest{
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
