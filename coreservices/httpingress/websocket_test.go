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
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/sub"
)

type socketFixture struct {
	t        *testing.T
	base     string
	svc      *Service
	api      httpingressapi.Client
	gateway  *connector.Connector
	ctx      context.Context
	upgraded chan string
	shutdown func(context.Context) error
}

func newSocketFixture(t *testing.T, enabled bool) *socketFixture {
	t.Helper()
	return newDeployedSocketFixture(t, enabled, connector.TESTING)
}

func newDeployedSocketFixture(t *testing.T, enabled bool, deployment string) *socketFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	f := &socketFixture{
		t: t, ctx: ctx, base: fmt.Sprintf("http://127.0.0.1:%d", port),
		svc: NewService(), gateway: connector.New("socket.fixture"),
		upgraded: make(chan string, 8),
	}
	f.api = httpingressapi.NewClient(f.gateway)
	for _, err := range []error{
		f.svc.SetPorts(httpingressapi.PortsStr(strconv.Itoa(port))),
		f.svc.SetWebSockets(enabled),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	err = f.gateway.Subscribe("Connect", func(w http.ResponseWriter, r *http.Request) error {
		// Answers as a functional endpoint with acceptWebSocket and labels outputs would
		f.upgraded <- frame.Of(r).ConnID()
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"acceptWebSocket": frame.Of(r).ConnID(),
			"labels":          map[string]string{"audience": "fixture"},
		})
	}, sub.At("GET", "/connect"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = f.gateway.Subscribe("ConnectOther", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"acceptWebSocket": strings.Replace(frame.Of(r).ConnID(), "-", "-0", 1),
		})
	}, sub.At("GET", "/connect-other"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = f.gateway.Subscribe("Switch", func(w http.ResponseWriter, r *http.Request) error {
		w.WriteHeader(http.StatusSwitchingProtocols)
		return nil
	}, sub.At("GET", "/switch"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = f.gateway.Subscribe("Echo", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("X-Fixture-Conn", frame.Of(r).ConnID())
		_, err := io.Copy(w, r.Body)
		return err
	}, sub.At("ANY", "/echo"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = f.gateway.Subscribe("Empty", func(w http.ResponseWriter, r *http.Request) error {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}, sub.At("ANY", "/empty"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	app := application.New()
	app.Add(f.gateway)
	app.Add(f.svc)
	if deployment == connector.TESTING {
		app.RunInTest(t)
		return f
	}
	err = f.gateway.Subscribe("FixtureConfig", func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]map[string]string{"values": {
			"Ports":      strconv.Itoa(port),
			"WebSockets": strconv.FormatBool(enabled),
		}})
	}, sub.At("POST", "//configurator.core:888/values"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	plane := rand.Text()
	for _, err := range []error{
		f.svc.SetDeployment(deployment), f.gateway.SetDeployment(deployment),
		f.svc.SetPlane(plane), f.gateway.SetPlane(plane),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	start, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	err = app.Startup(start)
	if err != nil {
		t.Fatal(err)
	}
	var shutdownOnce sync.Once
	var shutdownErr error
	f.shutdown = func(ctx context.Context) error {
		shutdownOnce.Do(func() { shutdownErr = app.Shutdown(ctx) })
		return shutdownErr
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		err := f.shutdown(ctx)
		if err != nil {
			t.Error(err)
		}
	})
	return f
}

// isSocketAckTimeout recognizes the framework's ack timeout the way the connector does.
func isSocketAckTimeout(err error) bool {
	return errors.StatusCode(err) == http.StatusNotFound && strings.Contains(err.Error(), "ack timeout")
}

func receiveSocketFixture[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func (f *socketFixture) dial() (*websocket.Conn, string) {
	f.t.Helper()
	conn, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect", &websocket.DialOptions{
		Subprotocols: []string{httpingressapi.WebSocketProtocol},
	})
	if err != nil {
		f.t.Fatalf("upgrade: %v, response %v", err, res)
	}
	f.t.Cleanup(func() { conn.CloseNow() })
	conn.SetReadLimit(socketChunkBytes + socketHeaderLimit + 4)
	if conn.Subprotocol() != httpingressapi.WebSocketProtocol {
		f.t.Fatalf("upgrade headers: %v", res.Header)
	}
	return conn, receiveSocketFixture(f.t, f.ctx, f.upgraded)
}

type fixtureFrame struct {
	path   string
	status int
	h      http.Header
	body   []byte
}

func (f *socketFixture) read(conn *websocket.Conn) fixtureFrame {
	f.t.Helper()
	kind, wire, err := conn.Read(f.ctx)
	if err != nil || kind != websocket.MessageBinary {
		f.t.Fatalf("read socket frame: kind %v, error %v", kind, err)
	}
	rd := bufio.NewReader(bytes.NewReader(wire))
	var out fixtureFrame
	var reader io.Reader
	if bytes.HasPrefix(wire, []byte("HTTP/")) {
		res, err := http.ReadResponse(rd, nil)
		if err != nil {
			f.t.Fatal(err)
		}
		out.status, out.h, reader = res.StatusCode, res.Header, res.Body
	} else {
		req, err := http.ReadRequest(rd)
		if err != nil {
			f.t.Fatal(err)
		}
		out.path, out.h, reader = req.URL.RequestURI(), req.Header, req.Body
	}
	out.body, err = io.ReadAll(reader)
	if err != nil || rd.Buffered() != 0 || out.h.Get(frame.HeaderMsgId) == "" {
		f.t.Fatalf("invalid HTTP frame %q: %v", wire[:min(200, len(wire))], err)
	}
	return out
}

func (f *socketFixture) write(conn *websocket.Conn, start, id string, h http.Header, body []byte) {
	f.t.Helper()
	if h == nil {
		h = make(http.Header)
	}
	h.Set(frame.HeaderMsgId, id)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\r\n", start)
	err := h.Write(&b)
	if err != nil {
		f.t.Fatal(err)
	}
	b.WriteString("\r\n")
	b.Write(body)
	err = conn.Write(f.ctx, websocket.MessageBinary, b.Bytes())
	if err != nil {
		f.t.Fatal(err)
	}
}

type socketCallResult struct {
	res *http.Response
	err error
}

func (f *socketFixture) send(ctx context.Context, id, path string, data []byte) <-chan socketCallResult {
	ch := make(chan socketCallResult, 1)
	req, err := http.NewRequest(http.MethodPost, path, bytes.NewReader(data))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set(frame.HeaderBaggagePrefix+"Fixture", "private")
	go func() {
		res, err := f.api.Do(ctx, id, req)
		ch <- socketCallResult{res, err}
	}()
	return ch
}

func (f *socketFixture) requireResult(ch <-chan socketCallResult, status int, body string) {
	f.t.Helper()
	result := receiveSocketFixture(f.t, f.ctx, ch)
	if result.err != nil {
		f.t.Fatal(result.err)
	}
	actual, err := io.ReadAll(result.res.Body)
	if err != nil || result.res.StatusCode != status || string(actual) != body {
		f.t.Fatalf("reply: status %d, body %q, error %v", result.res.StatusCode, actual[:min(100, len(actual))], err)
	}
}

func testWebSocketRoundTrip(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, id := f.dial()

	echoURL := f.base + "/socket.fixture/echo"
	req, err := http.NewRequestWithContext(f.ctx, http.MethodPost, echoURL, strings.NewReader("rest"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(frame.HeaderConnID, "forged")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 || string(body) != "rest" || res.Header.Get("X-Fixture-Conn") != "" {
		t.Fatalf("REST reply: %v, %q, %v", res, body, err)
	}
	f.write(conn, "POST /socket.fixture/echo HTTP/1.1", "inbound",
		http.Header{frame.HeaderConnID: []string{"forged"}}, []byte("socket"))
	inbound := f.read(conn)
	if inbound.status != 200 || inbound.h.Get("X-Fixture-Conn") != id || string(inbound.body) != "socket" {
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
			calls[i] = f.send(f.ctx, id, fmt.Sprintf("/call?i=%d", i), nil)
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
		long := f.send(f.ctx, id, "/large", big)
		first := f.read(conn)
		if first.path != "/large" || !strings.HasPrefix(first.h.Get(frame.HeaderFragment), "1/") {
			t.Fatalf("first chunk: %s %v", first.path, first.h)
		}
		small := f.send(f.ctx, id, "/small", nil)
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
		pending := f.send(ctx, id, "/expire", nil)
		call := f.read(conn)
		result := receiveSocketFixture(t, f.ctx, pending)
		if errors.StatusCode(result.err) != http.StatusRequestTimeout {
			t.Fatalf("expired call: %v", result.err)
		}
		// The late reply is dropped, and the next message to the client is the next request
		f.write(conn, "HTTP/1.1 200 OK", call.h.Get(frame.HeaderMsgId), nil, []byte("late"))
		next := f.send(f.ctx, id, "/next", nil)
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
		pending := f.send(f.ctx, id, "/held", nil)
		if m := f.read(conn); m.path != "/held" {
			t.Fatalf("unexpected path %q", m.path)
		}
		conn.CloseNow()
		result := receiveSocketFixture(t, f.ctx, pending)
		if !isSocketAckTimeout(result.err) {
			t.Fatalf("delivery error: %v", result.err)
		}
		next, newID := f.dial()
		if newID == id {
			t.Fatal("connection ID reused")
		}
		stale := receiveSocketFixture(t, f.ctx, f.send(f.ctx, id, "/gone", nil))
		if !isSocketAckTimeout(stale.err) {
			t.Fatalf("stale connection: %v", stale.err)
		}
		next.CloseNow()
	})
}

func testWebSocketCatalog(t *testing.T, operation string) {
	f := newSocketFixture(t, true)
	_, id := f.dial()
	selector := map[string][]string{"audience": {"fixture"}}
	switch operation {
	case "list", "labels":
		if operation == "labels" {
			selector = map[string][]string{"example": {"value"}}
			err := f.api.ChangeConnectionLabels(f.ctx, id, selector, map[string][]string{"audience": {"fixture"}})
			if err != nil {
				t.Fatal(err)
			}
		}
		seen := 0
		for result := range httpingressapi.NewMulticastClient(f.gateway).ListWebSockets(f.ctx, selector) {
			list, err := result.Get()
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 1 || list[0].ID != id {
				t.Fatalf("catalog: %+v", list)
			}
			seen++
		}
		if seen != 1 {
			t.Fatalf("got %d catalog responses", seen)
		}
	case "get":
		info, err := f.api.GetConnection(f.ctx, id)
		if err != nil || info.ID != id || len(info.Labels["audience"]) != 1 {
			t.Fatalf("connection: %+v, %v", info, err)
		}
	case "close":
		err := f.api.CloseConnection(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.api.GetConnection(f.ctx, id)
		if errors.StatusCode(err) != http.StatusNotFound {
			t.Fatalf("get closed connection: %v", err)
		}
	}
}

func TestHTTPIngress_WebSocketUpgradePolicy(t *testing.T) {
	f := newSocketFixture(t, false)
	options := &websocket.DialOptions{Subprotocols: []string{httpingressapi.WebSocketProtocol}}
	target := f.base + "/socket.fixture/connect"
	_, res, err := websocket.Dial(f.ctx, target, options)
	if err == nil || res.StatusCode != 404 {
		t.Fatalf("disabled upgrade: %v, %v", res, err)
	}
	err = f.svc.SetWebSockets(true)
	if err != nil {
		t.Fatal(err)
	}
	// Only an endpoint that echoes the connection ID upgrades; any other answer reaches the client as is
	for path, status := range map[string]int{
		"/socket.fixture/echo":          http.StatusOK,
		"/socket.fixture/connect-other": http.StatusOK,
		"/socket.fixture/switch":        http.StatusBadGateway,
	} {
		_, res, err = websocket.Dial(f.ctx, f.base+path, options)
		if err == nil || res.StatusCode != status {
			t.Fatalf("upgrade to %s: %v, %v", path, res, err)
		}
	}

	options.HTTPHeader = http.Header{"Origin": []string{"https://untrusted.example"}}
	_, res, err = websocket.Dial(f.ctx, target, options)
	if err == nil || res.StatusCode != 403 {
		t.Fatalf("origin gate: %v, %v", res, err)
	}

	// An uncredentialed CORS origin does not admit an upgrade, because a handshake always carries cookies
	err = f.svc.SetAllowedUncredentialedOrigins("*")
	if err != nil {
		t.Fatal(err)
	}
	_, res, err = websocket.Dial(f.ctx, target, options)
	if err == nil || res.StatusCode != 403 {
		t.Fatalf("uncredentialed origin: %v, %v", res, err)
	}
	err = f.svc.SetAllowedCredentialedOrigins("https://untrusted.example")
	if err != nil {
		t.Fatal(err)
	}
	conn, res, err := websocket.Dial(f.ctx, target, options)
	if err != nil {
		t.Fatalf("credentialed origin: %v, %v", res, err)
	}
	conn.CloseNow()
}

func TestHTTPIngress_WebSocketDrain(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.LOCAL)
	conn, id := f.dial()
	pending := f.send(f.ctx, id, "/finish", nil)
	call := f.read(conn)
	drained := make(chan error, 1)
	go func() {
		drained <- f.shutdown(f.ctx)
	}()
	goaway := f.read(conn)
	if goaway.h.Get(frame.HeaderOpCode) != "goaway" {
		t.Fatalf("goaway: %+v", goaway)
	}
	rejected := receiveSocketFixture(t, f.ctx, f.send(f.ctx, id, "/rejected", nil))
	if !isSocketAckTimeout(rejected.err) {
		t.Fatalf("drain rejection: %v", rejected.err)
	}
	info, err := f.api.GetConnection(f.ctx, id)
	if err != nil || info.ID != id {
		t.Fatalf("catalog during drain: %+v, %v", info, err)
	}
	listed, err := f.api.ListConnections(f.ctx, map[string][]string{"audience": {"fixture"}})
	if err != nil || len(listed) != 1 || listed[0].ID != id {
		t.Fatalf("list during drain: %+v, %v", listed, err)
	}
	f.write(conn, "HTTP/1.1 200 OK", call.h.Get(frame.HeaderMsgId), nil, []byte("done"))
	f.requireResult(pending, 200, "done")
	err = receiveSocketFixture(t, f.ctx, drained)
	if err != nil {
		t.Fatal(err)
	}
}

func TestHTTPIngress_WebSocketHeartbeat(t *testing.T) {
	f := newSocketFixture(t, true)
	_, id := f.dial()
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
		_, err := f.api.GetConnection(f.ctx, id)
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

func TestHTTPIngress_WebSocketPathAndBudgets(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, id := f.dial()
	// The URL is treated as in a call to a microservice
	for _, test := range []struct {
		path, want string
		budget     time.Duration
	}{
		{"/lookup/../task/name/%2Fitem?name=keep&raw=value", "/task/name/%2Fitem?name=keep&raw=value", 2 * time.Minute},
		{"/../other/task", "/other/task", 15 * time.Minute},
		{"/task/%7Bid%7D?id=7", "/task/7", 2 * time.Minute},
	} {
		budget := test.budget
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		call := f.send(ctx, id, test.path, nil)
		message := f.read(conn)
		if message.path != test.want {
			t.Fatalf("worker path %q, want %q", message.path, test.want)
		}
		ms, err := strconv.ParseInt(message.h.Get(frame.HeaderTimeBudget), 10, 64)
		remaining := time.Duration(ms) * time.Millisecond
		if err != nil || remaining > budget || remaining < budget-5*time.Second {
			t.Fatalf("budget %v, want near %v (%v)", remaining, budget, err)
		}
		f.write(conn, "HTTP/1.1 200 OK", message.h.Get(frame.HeaderMsgId), nil, []byte("ok"))
		f.requireResult(call, 200, "ok")
		cancel()
	}
}

func TestHTTPIngress_WebSocketPartialMessagesReleased(t *testing.T) {
	f := newSocketFixture(t, true)
	err := f.svc.SetTimeBudget(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn, id := f.dial()
	waitForBudget := func(present bool) {
		t.Helper()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			s, err := f.svc.socketPeer(id)
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			partial := len(s.assemblies)
			s.mu.Unlock()
			if (partial > 0) == present {
				return
			}
			select {
			case <-ticker.C:
			case <-f.ctx.Done():
				t.Fatalf("partial messages = %d, want active assembly = %v", partial, present)
			}
		}
	}
	first := func() http.Header {
		return http.Header{frame.HeaderFragment: []string{"1/2"}}
	}
	last := func() http.Header {
		return http.Header{frame.HeaderFragment: []string{"2/2"}}
	}

	const echo = "POST /socket.fixture/echo HTTP/1.1"
	f.write(conn, echo, "expired", first(), []byte("partial"))
	waitForBudget(true)
	waitForBudget(false)
	f.write(conn, echo, "expired", last(), []byte("late"))

	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	defer cancel()
	call := f.send(ctx, id, "/wait", nil)
	request := f.read(conn)
	outgoingID := request.h.Get(frame.HeaderMsgId)
	f.write(conn, "HTTP/1.1 200 OK", outgoingID, first(), []byte("partial"))
	waitForBudget(true)
	result := receiveSocketFixture(t, f.ctx, call)
	if errors.StatusCode(result.err) != http.StatusRequestTimeout {
		t.Fatalf("expired call: %v", result.err)
	}
	waitForBudget(false)
	f.write(conn, "HTTP/1.1 200 OK", outgoingID, last(), []byte("late"))
	f.write(conn, echo, "echo", nil, []byte("still live"))
	if message := f.read(conn); message.status != 200 || string(message.body) != "still live" {
		t.Fatalf("reply after expired fragments: %+v", message)
	}
}

func TestHTTPIngress_WebSocketSameOrigin(t *testing.T) {
	f := newSocketFixture(t, true)
	target := f.base + "/socket.fixture/connect"
	dial := func(h http.Header) (int, error) {
		conn, res, err := websocket.Dial(f.ctx, target, &websocket.DialOptions{
			Subprotocols: []string{httpingressapi.WebSocketProtocol},
			HTTPHeader:   h,
		})
		if err != nil {
			if res == nil {
				return 0, err
			}
			return res.StatusCode, nil
		}
		conn.CloseNow()
		return res.StatusCode, nil
	}
	host := strings.TrimPrefix(f.base, "http://")

	// Forwarded headers are client input and never name the origin
	status, err := dial(http.Header{
		"Origin":            {"https://app.example"},
		"X-Forwarded-Host":  {"app.example"},
		"X-Forwarded-Proto": {"https"},
	})
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("forwarded origin: %d, %v", status, err)
	}
	// An https origin naming the host the request addressed
	status, err = dial(http.Header{"Origin": {"https://" + host}})
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("same https origin: %d, %v", status, err)
	}
	// An http origin is same-origin only on a loopback host in LOCAL
	status, err = dial(http.Header{"Origin": {"http://" + host}})
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("http origin outside LOCAL: %d, %v", status, err)
	}
	// The browser's own verdict prevails
	status, err = dial(http.Header{
		"Origin":         {"https://app.example"},
		"Sec-Fetch-Site": {"same-origin"},
	})
	if err != nil || status != http.StatusSwitchingProtocols {
		t.Fatalf("same-origin by Sec-Fetch-Site: %d, %v", status, err)
	}
	status, err = dial(http.Header{
		"Origin":         {"https://" + host},
		"Sec-Fetch-Site": {"cross-site"},
	})
	if err != nil || status != http.StatusForbidden {
		t.Fatalf("cross-site by Sec-Fetch-Site: %d, %v", status, err)
	}
}

func TestHTTPIngress_WebSocketWrongReplica(t *testing.T) {
	f := newSocketFixture(t, true)
	_, id := f.dial()
	foreign := "id-elsewhere-" + strings.Repeat("0", 32)
	_, err := f.api.GetWebSocket(f.ctx, foreign)
	if errors.StatusCode(err) != http.StatusMisdirectedRequest {
		t.Fatalf("get on another replica: %v", err)
	}
	err = f.api.UpdateWebSocketLabels(f.ctx, foreign, map[string][]string{"a": {"b"}}, nil)
	if errors.StatusCode(err) != http.StatusMisdirectedRequest {
		t.Fatalf("labels on another replica: %v", err)
	}
	err = f.api.CloseWebSocket(f.ctx, foreign)
	if errors.StatusCode(err) != http.StatusMisdirectedRequest {
		t.Fatalf("close on another replica: %v", err)
	}
	info, err := f.api.GetWebSocket(f.ctx, id)
	if err != nil || info.ID != id {
		t.Fatalf("get on the holding replica: %+v, %v", info, err)
	}
	listed, err := f.api.ListConnections(f.ctx, map[string][]string{"audience": {"fixture"}})
	if err != nil || len(listed) != 1 || listed[0].ID != id {
		t.Fatalf("list connections: %+v, %v", listed, err)
	}
}
