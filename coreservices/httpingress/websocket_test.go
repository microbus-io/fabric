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
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/coreservices/httpingress/middleware"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/seamster"
)

func TestHTTPIngress_WebSocketUpgradePolicy(t *testing.T) {
	f := newSocketFixture(t, false)
	options := &websocket.DialOptions{Subprotocols: []string{webSocketProtocol}}
	target := f.base + "/socket.fixture/connect"
	// With WebSockets off, an upgrade is served as an ordinary request, and the handshake fails on its answer
	_, res, err := websocket.Dial(f.ctx, target, options)
	if err == nil || res.StatusCode != http.StatusOK {
		t.Fatalf("disabled upgrade: %v, %v", res, err)
	}
	// With WebSockets off, the relay refuses calls to clients
	_, err = f.api.WSRelay(f.ctx, "GET", "/anything", nil)
	if !isSocketGone(err) {
		t.Fatalf("relay while disabled: %v", err)
	}
	err = f.svc.SetWebSocketsEnabled(true)
	if err != nil {
		t.Fatal(err)
	}
	// Only an endpoint that accepts the upgrade upgrades; any other answer reaches the client as is
	for path, status := range map[string]int{
		"/socket.fixture/echo":             http.StatusOK,
		"/socket.fixture/connect-declined": http.StatusOK,
		"/socket.fixture/switch":           http.StatusBadGateway,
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

func TestHTTPIngress_WebSocketNonce(t *testing.T) {
	f := newSocketFixture(t, true)
	options := &websocket.DialOptions{Subprotocols: []string{webSocketProtocol}}

	// A client cannot supply the nonce, in any case
	for _, name := range []string{"nonce", "Nonce"} {
		_, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect?"+name+"=chosen", options)
		if err == nil || res.StatusCode != http.StatusBadRequest {
			t.Fatalf("client-supplied %s: %v, %v", name, res, err)
		}
	}

	// An endpoint that serves content the client chose cannot accept an upgrade, since the client cannot know the nonce
	for _, content := range []string{
		`{"nonceEcho":"guess","labels":{"user":"victim"}}`,
		`{"acceptWebSocketUpgrade":true,"labels":{"user":"victim"}}`,
	} {
		_, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/reflect?content="+url.QueryEscape(content), options)
		if err == nil || res.StatusCode != http.StatusOK {
			t.Fatalf("reflected acceptance %s: %v, %v", content, res, err)
		}
	}
	found, err := f.findWebSockets(map[string][]string{"user": {"victim"}})
	if err != nil || len(found) != 0 {
		t.Fatalf("connections labeled by reflected content: %+v, %v", found, err)
	}

	// An endpoint that echoes the nonce it was given accepts
	conn, _, _ := f.dial()
	conn.CloseNow()
}

func TestHTTPIngress_WebSocketOriginWithCustomCORS(t *testing.T) {
	// A CORS policy for REST that allows any origin does not admit a cross-origin upgrade
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		svc.Middleware().Replace(CORS, middleware.Cors(func(r *http.Request, origin string) (string, bool, bool) {
			return "*", false, false
		}))
	})
	options := &websocket.DialOptions{
		Subprotocols: []string{webSocketProtocol},
		HTTPHeader:   http.Header{"Origin": []string{"https://untrusted.example"}},
	}
	_, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect", options)
	if err == nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin upgrade: %v, %v", res, err)
	}
	conn, _, _ := f.dial()
	conn.CloseNow()
}

func TestHTTPIngress_WebSocketCustomOriginPolicy(t *testing.T) {
	// A replaced WebSocket middleware decides which origins may upgrade, and still strips the upgrade's headers
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		svc.Middleware().Replace(WebSocket, middleware.WebSocket(func(r *http.Request, origin string) bool {
			return origin == "https://webview.example"
		}))
	})
	dial := func(origin string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(f.ctx, f.base+"/socket.fixture/connect", &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
			HTTPHeader:   http.Header{"Origin": []string{origin}},
		})
	}
	// The fixture's upgrade endpoint refuses a request that still carries upgrade headers
	conn, res, err := dial("https://webview.example")
	if err != nil {
		t.Fatalf("origin the policy admits: %v, %v", res, err)
	}
	conn.CloseNow()
	_, res, err = dial("https://untrusted.example")
	if err == nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("origin the policy refuses: %v, %v", res, err)
	}
}

func TestHTTPIngress_WebSocketFindableAtUpgrade(t *testing.T) {
	f := newSocketFixture(t, true)
	reached := f.svc.seams.Waiter(checkpointSocketAccepted)
	f.svc.seams.Break(checkpointSocketAccepted)
	defer f.svc.seams.Resume(checkpointSocketAccepted)

	// With the handshake held after the 101, the connection is already in the catalog, as dial finds it there
	conn, host, id := f.dial()
	receiveSocketFixture(t, f.ctx, reached)
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	attached := s.conn != nil
	s.mu.Unlock()
	if attached {
		t.Fatal("connection attached while the handshake is held")
	}

	// A call made before the connection is attached waits in its queue, and completes once it is
	call := f.send(f.ctx, host, "/early", nil)
	f.waitPending(id, 1)
	f.svc.seams.Resume(checkpointSocketAccepted)
	m := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("late"))
	f.requireResult(call, 200, "late")
}

func TestHTTPIngress_WebSocketDrainBeforeAttachment(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.LOCAL)
	reached := f.svc.seams.Waiter(checkpointSocketAccepted)
	f.svc.seams.Break(checkpointSocketAccepted)
	defer f.svc.seams.Resume(checkpointSocketAccepted)
	conn, host, id := f.dial()
	receiveSocketFixture(t, f.ctx, reached)

	// A call queued before attachment, then a drain, both before the connection is attached
	call := f.send(f.ctx, host, "/queued", nil)
	f.waitPending(id, 1)
	drained := make(chan error, 1)
	go func() {
		drained <- f.shutdown(f.ctx)
	}()
	// The connection itself is draining once go-away is in its queue
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	for {
		s.mu.Lock()
		draining := s.draining
		s.mu.Unlock()
		if draining {
			break
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-f.ctx.Done():
			t.Fatal("drain did not reach the connection")
		}
	}

	// Once attached, go-away goes first, and the queued call still completes on the draining connection
	f.svc.seams.Resume(checkpointSocketAccepted)
	if m := f.read(conn); m.path != "/go-away" {
		t.Fatalf("first message: %+v", m)
	}
	m := f.read(conn)
	if m.path != "/queued" {
		t.Fatalf("second message: %+v", m)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("done"))
	f.requireResult(call, 200, "done")
	err = receiveSocketFixture(t, f.ctx, drained)
	if err != nil {
		t.Fatal(err)
	}
}

func TestHTTPIngress_WebSocketClosedBeforeSent(t *testing.T) {
	f := newSocketFixture(t, true)
	reached := f.svc.seams.Waiter(checkpointSocketAccepted)
	f.svc.seams.Break(checkpointSocketAccepted)
	defer f.svc.seams.Resume(checkpointSocketAccepted)
	conn, host, id := f.dial()
	receiveSocketFixture(t, f.ctx, reached)

	// A call whose request was never written is reported as gone, safe to send to another, when its connection closes
	call := f.send(f.ctx, host, "/never-written", nil)
	f.waitPending(id, 1)
	err := f.api.ForHost(host).WSClose(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	result := receiveSocketFixture(t, f.ctx, call)
	if !isSocketGone(result.err) {
		t.Fatalf("call closed before it was sent: %v", result.err)
	}

	// The close asked for before the connection was attached is made with its status once it is
	f.svc.seams.Resume(checkpointSocketAccepted)
	_, _, err = conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("client's view of a close before attachment: %v", err)
	}
}

func TestHTTPIngress_WebSocketFindableOnceListening(t *testing.T) {
	// With the startup held as soon as the listeners are open, a client connects, and its connection can be found and called
	found := make(chan error, 1)
	newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		svc.seams = seamster.New(true)
		listening := svc.seams.Waiter(checkpointListening)
		svc.seams.Break(checkpointListening)
		go func() {
			defer svc.seams.Resume(checkpointListening)
			select {
			case <-listening:
			case <-t.Context().Done():
				return
			}
			found <- findDuringStartup(t.Context(), svc)
		}()
	})
	err := receiveSocketFixture(t, t.Context(), found)
	if err != nil {
		t.Fatal(err)
	}
}

// findDuringStartup connects to the ingress, finds the connection in the catalog, and calls it through the relay.
func findDuringStartup(ctx context.Context, svc *Service) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, res, err := websocket.Dial(ctx, "http://127.0.0.1:22050/socket.fixture/connect?tab=startup", &websocket.DialOptions{
		Subprotocols: []string{webSocketProtocol},
	})
	if err != nil {
		return errors.New("upgrade during startup: %v, response %v", err, res)
	}
	defer conn.CloseNow()
	var found []httpingressapi.WSConn
	for r := range httpingressapi.NewMulticastClient(svc).WSFind(ctx, map[string][]string{"tab": {"startup"}}) {
		connections, err := r.Get()
		if err != nil {
			return errors.Trace(err)
		}
		found = append(found, connections...)
	}
	if len(found) != 1 {
		return errors.New("connection found %d times during startup", len(found))
	}

	// The client answers one request, which the relay brings it
	go func() {
		_, wire, err := conn.Read(ctx)
		if err != nil {
			return
		}
		m, err := parseFixtureFrame(wire)
		if err != nil {
			return
		}
		reply := "HTTP/1.1 200 OK\r\n" + frame.HeaderMsgId + ": " + m.h.Get(frame.HeaderMsgId) + "\r\n" +
			frame.HeaderOpCode + ": " + frame.OpCodeResponse + "\r\nContent-Length: 2\r\n\r\nok"
		_ = conn.Write(ctx, websocket.MessageBinary, []byte(reply))
	}()
	relayed, err := httpingressapi.NewClient(svc).ForHost(found[0].Host).WSRelay(ctx, "POST", "/during-startup", nil)
	if err != nil {
		return errors.Trace(err)
	}
	body, err := io.ReadAll(relayed.Body)
	if err != nil || string(body) != "ok" {
		return errors.New("reply during startup: %q, %v", body, err)
	}
	return nil
}

func TestHTTPIngress_WebSocketUpgradeHeaders(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect-headers", &websocket.DialOptions{
		Subprotocols: []string{webSocketProtocol},
	})
	if err != nil {
		t.Fatalf("upgrade: %v, response %v", err, res)
	}
	defer conn.CloseNow()
	// The headers of the endpoint's answer reach the client with the 101, other than those of the handshake and the body
	for name, want := range map[string]string{
		"Set-Cookie":               "session=refreshed; Path=/; HttpOnly",
		"X-Fixture":                "kept",
		"Content-Security-Policy":  "default-src 'none'",
		"Content-Type":             "",
		"Repr-Digest":              "",
		"Etag":                     "",
		"Proxy-Authenticate":       "",
		"Sec-WebSocket-Extensions": "",
		"Sec-WebSocket-Protocol":   webSocketProtocol,
	} {
		got := res.Header.Get(name)
		if got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestHTTPIngress_WebSocketClosedWhileWriting(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	writing := f.svc.seams.Waiter(checkpointSocketChunk)
	f.svc.seams.Break(checkpointSocketChunk)
	defer f.svc.seams.Resume(checkpointSocketChunk)
	closing := f.svc.seams.Waiter(checkpointSocketCloseFrame)
	f.svc.seams.Break(checkpointSocketCloseFrame)
	defer f.svc.seams.Resume(checkpointSocketCloseFrame)

	// The writer holds the last chunk while the connection closes, and its close frame is not sent yet
	call := f.send(f.ctx, host, "/would-run", nil)
	receiveSocketFixture(t, f.ctx, writing)
	err := f.api.ForHost(host).WSClose(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	receiveSocketFixture(t, f.ctx, closing)
	result := receiveSocketFixture(t, f.ctx, call)
	if !isSocketGone(result.err) {
		t.Fatalf("call closed before its last chunk: %v", result.err)
	}

	// The call was reported as gone, so its request must not reach the client
	f.svc.seams.Resume(checkpointSocketChunk)
	time.Sleep(100 * time.Millisecond) // Time for the writer to write, were it to
	f.svc.seams.Resume(checkpointSocketCloseFrame)
	_, data, err := conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("client's view of the close: %q, %v", data, err)
	}
}

func TestHTTPIngress_WebSocketDisabledDuringUpgrade(t *testing.T) {
	f := newSocketFixture(t, true)
	entered := make(chan struct{})
	release := make(chan struct{})
	err := f.gateway.Subscribe("ConnectSlow", func(w http.ResponseWriter, r *http.Request) error {
		close(entered)
		<-release
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"nonceEcho": r.URL.Query().Get("nonce"),
		})
	}, sub.At("GET", "/connect-slow"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	dialed := make(chan *http.Response, 1)
	go func() {
		_, res, _ := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect-slow", &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
		})
		dialed <- res
	}()
	receiveSocketFixture(t, f.ctx, entered)

	// WebSockets turned off while the upgrade endpoint answers refuse that upgrade, which their drain could not see
	err = f.svc.SetWebSocketsEnabled(false)
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	res := receiveSocketFixture(t, f.ctx, dialed)
	if res == nil || res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("upgrade answered after WebSockets were turned off: %v", res)
	}
}

func TestHTTPIngress_WebSocketForcedCloseDuringHandshake(t *testing.T) {
	f := newSocketFixture(t, true)
	// The client never reads, so it never answers a close frame
	_, host, id := f.dial()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}

	// A forced close, as at the drain's deadline, cuts short a deliberate close that waits on the client
	err = f.api.ForHost(host).WSClose(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	s.terminate("drain")
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
		t.Fatal("connection outlived a forced close")
	}
}

func TestHTTPIngress_WebSocketHandshakePanic(t *testing.T) {
	f := newSocketFixture(t, true)
	f.svc.seams.InjectN(faultPanicAfterAccept, 1)

	// A panic after the 101 takes the connection out of the catalog and closes it
	conn, _, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect?tab=panic", &websocket.DialOptions{
		Subprotocols: []string{webSocketProtocol},
	})
	if err == nil {
		defer conn.CloseNow()
		_, _, err = conn.Read(f.ctx)
		if err == nil {
			t.Fatal("connection stayed open after the panic")
		}
	}
	found, err := f.findWebSockets(map[string][]string{"tab": {"panic"}})
	if err != nil || len(found) != 0 {
		t.Fatalf("connection after the panic: %+v, %v", found, err)
	}
	if f.svc.seams.Trips(faultPanicAfterAccept) != 1 {
		t.Fatal("the panic was not injected")
	}
}

func TestHTTPIngress_WebSocketDrain(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.LOCAL)
	conn, host, id := f.dial()
	pending := f.send(f.ctx, host, "/finish", nil)
	call := f.read(conn)
	drained := make(chan error, 1)
	go func() {
		drained <- f.shutdown(f.ctx)
	}()
	goaway := f.read(conn)
	if goaway.path != "/go-away" || goaway.host != id+":888" {
		t.Fatalf("go-away: %+v", goaway)
	}
	// The listeners close while the connection still drains
	listenerDeadline := time.After(3 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", strings.TrimPrefix(f.base, "http://"), time.Second)
		if err != nil {
			break
		}
		c.Close()
		select {
		case <-time.After(5 * time.Millisecond):
		case <-listenerDeadline:
			t.Fatal("the listener stayed open during the drain")
		}
	}
	rejected := receiveSocketFixture(t, f.ctx, f.send(f.ctx, host, "/rejected", nil))
	if !isSocketGone(rejected.err) {
		t.Fatalf("drain rejection: %v", rejected.err)
	}
	listed, err := f.findWebSockets(map[string][]string{"audience": {"fixture"}})
	if err != nil || len(listed) != 0 {
		t.Fatalf("list during drain: %+v, %v", listed, err)
	}
	f.write(conn, "HTTP/1.1 200 OK", call.h.Get(frame.HeaderMsgId), nil, []byte("done"))
	f.requireResult(pending, 200, "done")
	err = receiveSocketFixture(t, f.ctx, drained)
	if err != nil {
		t.Fatal(err)
	}
}

// TestHTTPIngress_WebSocketDrainingIsGone checks that a connection that is draining, on an ingress that is not, is gone to
// the catalog as it is to a call, and that it can still be closed.
func TestHTTPIngress_WebSocketDrainingIsGone(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	pending := f.send(f.ctx, host, "/pending", nil)
	f.read(conn)
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	s.drain()
	if m := f.read(conn); m.path != "/go-away" {
		t.Fatalf("go-away: %+v", m)
	}

	listed, err := f.findWebSockets(map[string][]string{"audience": {"fixture"}})
	if err != nil || len(listed) != 0 {
		t.Fatalf("list: %+v, %v", listed, err)
	}
	err = f.api.ForHost(host).WSUpdateLabels(f.ctx, id, map[string][]string{"example": {"value"}}, nil)
	if errors.StatusCode(err) != http.StatusNotFound {
		t.Fatalf("update of the labels: %v", err)
	}

	err = f.api.ForHost(host).WSClose(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	result := receiveSocketFixture(t, f.ctx, pending)
	if errors.FaultCode(result.err) != "severed" {
		t.Fatalf("pending call: %v", result.err)
	}
	_, _, err = conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("client's view of the close: %v", err)
	}
}

func TestHTTPIngress_WebSocketUpgradeDuringDrain(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.LOCAL)
	entered := make(chan struct{})
	release := make(chan struct{})
	err := f.gateway.Subscribe("ConnectSlow", func(w http.ResponseWriter, r *http.Request) error {
		close(entered)
		<-release
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"nonceEcho": r.URL.Query().Get("nonce"),
		})
	}, sub.At("GET", "/connect-slow"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	// A pending call on another connection holds the drain open
	conn, host, _ := f.dial()
	pending := f.send(f.ctx, host, "/finish", nil)
	call := f.read(conn)

	dialed := make(chan *http.Response, 1)
	go func() {
		_, res, _ := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect-slow", &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
		})
		dialed <- res
	}()
	receiveSocketFixture(t, f.ctx, entered)
	drained := make(chan error, 1)
	go func() {
		drained <- f.shutdown(f.ctx)
	}()
	for !f.svc.sockets.Load().isStopping() {
		select {
		case <-time.After(5 * time.Millisecond):
		case <-f.ctx.Done():
			t.Fatal("drain did not start")
		}
	}

	// An upgrade whose endpoint answers after the drain started is refused, not accepted and then closed
	close(release)
	res := receiveSocketFixture(t, f.ctx, dialed)
	if res == nil || res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("upgrade during drain: %v", res)
	}
	f.write(conn, "HTTP/1.1 200 OK", call.h.Get(frame.HeaderMsgId), nil, []byte("done"))
	f.requireResult(pending, 200, "done")
	err = receiveSocketFixture(t, f.ctx, drained)
	if err != nil {
		t.Fatal(err)
	}
}

func TestHTTPIngress_WebSocketPathAndBudgets(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()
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
		call := f.send(ctx, host, test.path, nil)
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

func TestHTTPIngress_WebSocketSameOrigin(t *testing.T) {
	f := newSocketFixture(t, true)
	target := f.base + "/socket.fixture/connect"
	dial := func(h http.Header) (int, error) {
		conn, res, err := websocket.Dial(f.ctx, target, &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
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

func TestHTTPIngress_WebSocketAddressing(t *testing.T) {
	f := newSocketFixture(t, true)
	_, host, id := f.dial()
	// The relay needs an ext- segment that names the connection
	_, err := f.api.WSRelay(f.ctx, "GET", "/anything", nil)
	if errors.StatusCode(err) != http.StatusBadRequest {
		t.Fatalf("relay without a connection: %v", err)
	}
	// A connection that the replica does not hold is not found
	unknown := strings.Repeat("0", len(id))
	err = f.api.WSUpdateLabels(f.ctx, unknown, map[string][]string{"example": {"value"}}, nil)
	if errors.StatusCode(err) != http.StatusNotFound {
		t.Fatalf("labels of an unknown connection: %v", err)
	}
	result := receiveSocketFixture(t, f.ctx, f.send(f.ctx, strings.Replace(host, id, unknown, 1), "/x", nil))
	if !isSocketGone(result.err) {
		t.Fatalf("relay to an unknown connection: %v", result.err)
	}
	// A host that is not a connection's reaches nothing
	result = receiveSocketFixture(t, f.ctx, f.send(f.ctx, id, "/x", nil))
	if errors.FaultCode(result.err) != "ack_timeout" {
		t.Fatalf("relay to an ID rather than a host: %v", result.err)
	}
	listed, err := f.findWebSockets(map[string][]string{"audience": {"fixture"}})
	if err != nil || len(listed) != 1 || listed[0].ID != id || listed[0].Host != host {
		t.Fatalf("list connections: %+v, %v", listed, err)
	}
	// A path that starts with // would name another host and port, here the fixture's echo endpoint
	_, err = f.api.ForHost(host).WSRelay(f.ctx, "GET", "//socket.fixture/echo", nil)
	if err == nil {
		t.Fatal("a path that names another host was not refused")
	}
}

func testWebSocketsDisabled(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	call := f.send(f.ctx, host, "/pending", nil)
	m := f.read(conn)

	// Turning WebSockets off drains the open connections: go-away, then a close once no call is pending
	err := f.svc.SetWebSocketsEnabled(false)
	if err != nil {
		t.Fatal(err)
	}
	if goaway := f.read(conn); goaway.path != "/go-away" {
		t.Fatalf("after WebSockets were turned off: %+v", goaway)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("done"))
	f.requireResult(call, 200, "done")
	_, _, err = conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("client's view of the close after WebSockets were turned off: %v", err)
	}
	for {
		if !f.isListed(id) {
			break
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-f.ctx.Done():
			t.Fatal("connection outlived the drain")
		}
	}
}

func TestHTTPIngress_WebSocketMaxLifetime(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		err := svc.SetWebSocketMaxLifetime(500 * time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
	})
	conn, host, _ := f.dial()
	call := f.send(f.ctx, host, "/pending", nil)
	m := f.read(conn)

	// Once its lifetime ends, the connection drains: go-away, the pending call still completes, then a close
	if goaway := f.read(conn); goaway.path != "/go-away" {
		t.Fatalf("at the end of the connection's lifetime: %+v", goaway)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("done"))
	f.requireResult(call, 200, "done")
	_, _, err := conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("client's view of the expiry: %v", err)
	}
}

func TestHTTPIngress_WebSocketExpiry(t *testing.T) {
	t.Parallel()
	if socketExpiry(0) != 0 {
		t.Fatal("no limit expired")
	}
	// Shortened by up to a tenth, so connections opened together do not expire together
	seen := map[time.Duration]bool{}
	for range 100 {
		expiry := socketExpiry(time.Hour)
		if expiry < 54*time.Minute || expiry > time.Hour {
			t.Fatalf("expiry %v outside the jitter", expiry)
		}
		seen[expiry] = true
	}
	if len(seen) < 2 {
		t.Fatal("no jitter")
	}
}

func TestHTTPIngress_WebSocketTwoReplicas(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	gateway := connector.New("two.replicas.fixture")
	err := gateway.Subscribe("Connect", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"nonceEcho": r.URL.Query().Get("nonce"),
			"labels": map[string]string{
				"audience": "two-replicas",
				"tab":      r.URL.Query().Get("tab"),
			},
		})
	}, sub.At("GET", "/connect"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	replicas := []*Service{NewService(), NewService()}
	bases := make([]string, len(replicas))
	for i, replica := range replicas {
		port := 22051 + i
		bases[i] = fmt.Sprintf("http://127.0.0.1:%d", port)
		for _, err := range []error{
			replica.SetPorts(httpingressapi.PortsStr(strconv.Itoa(port))),
			replica.SetWebSocketsEnabled(true),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	app := application.New()
	app.Add(gateway, replicas[0], replicas[1])
	app.RunInTest(t)

	// One connection to each replica, found by the fixture's helpers aimed at that replica
	conns := make([]*websocket.Conn, len(replicas))
	hosts := make([]string, len(replicas))
	ids := make([]string, len(replicas))
	f := &socketFixture{
		t:       t,
		ctx:     ctx,
		gateway: gateway,
		api:     httpingressapi.NewClient(gateway),
	}
	for i := range replicas {
		tab := fmt.Sprintf("replica%d", i)
		conn, res, err := websocket.Dial(ctx, bases[i]+"/two.replicas.fixture/connect?tab="+tab, &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
		})
		if err != nil {
			t.Fatalf("upgrade to replica %d: %v, %v", i, res, err)
		}
		defer conn.CloseNow()
		conn.SetReadLimit(socketChunkBytes + socketHeaderLimit)
		found, err := f.findWebSockets(map[string][]string{"tab": {tab}})
		if err != nil || len(found) != 1 {
			t.Fatalf("connection to replica %d: %+v, %v", i, found, err)
		}
		conns[i], hosts[i], ids[i] = conn, found[0].Host, found[0].ID
		if !strings.Contains(hosts[i], "."+replicas[i].ID()+".") {
			t.Fatalf("connection to replica %d is addressed at %s", i, hosts[i])
		}
	}

	// The multicast find hears both replicas
	found, err := f.findWebSockets(map[string][]string{"audience": {"two-replicas"}})
	if err != nil || len(found) != 2 {
		t.Fatalf("connections across replicas: %+v, %v", found, err)
	}

	// A catalog call pinned to the replica that does not hold the connection does not find it
	err = f.api.ForHost(replicas[1].ID()+"."+httpingressapi.Hostname).WSUpdateLabels(ctx, ids[0], map[string][]string{"example": {"value"}}, nil)
	if errors.StatusCode(err) != http.StatusNotFound {
		t.Fatalf("connection of replica 0 looked up on replica 1: %v", err)
	}

	// A call to each connection is routed to the replica that holds it
	for i := range replicas {
		call := f.send(ctx, hosts[i], fmt.Sprintf("/to-replica%d", i), nil)
		m := f.read(conns[i])
		if m.path != fmt.Sprintf("/to-replica%d", i) {
			t.Fatalf("call to the connection of replica %d: %+v", i, m)
		}
		f.write(conns[i], "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte(strconv.Itoa(i)))
		f.requireResult(call, 200, strconv.Itoa(i))
	}
}
