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
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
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
	"github.com/microbus-io/fabric/pub"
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
	// With WebSockets off, no connection is open, so a call to one is gone
	unknown := "ext-" + strings.Repeat("0", 20) + "." + f.svc.ID() + "." + httpingressapi.Hostname
	result := receiveSocketFixture(t, f.ctx, f.send(f.ctx, unknown, "/anything", nil))
	if !isSocketGone(result.err) {
		t.Fatalf("relay while disabled: %v", result.err)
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
	found, err := f.findWebSockets(httpingressapi.SocketSelector{"user": "victim"})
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
	// The client closes its connection, as it does once it has another
	conn.Close(websocket.StatusNormalClosure, "")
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
	err := f.closeConn(id)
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

// TestHTTPIngress_WebSocketClientLabels checks the labels that the ingress gives a connection: the clientKey that the client
// gives, or one of its own, and the sub of the actor, and that the upgrade endpoint cannot assign them.
func TestHTTPIngress_WebSocketClientLabels(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		// The actor of the upgrade is the subject that the client names, as a token would
		svc.Middleware().Replace(Authorization, func(next connector.HTTPHandler) connector.HTTPHandler {
			return func(w http.ResponseWriter, r *http.Request) error {
				subject := r.Header.Get("X-Test-Sub")
				if subject != "" {
					err := frame.Of(r).SetActor(map[string]any{"sub": subject})
					if err != nil {
						return errors.Trace(err)
					}
				}
				return next(w, r)
			}
		})
	})
	err := f.gateway.Subscribe("ConnectReserved", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"nonceEcho": r.URL.Query().Get("nonce"),
			"labels":    map[string]string{r.URL.Query().Get("reserved"): "mine"},
		})
	}, sub.At("GET", "/connect-reserved"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	// dial connects with the actor's subject, and returns the connection and what the upgrade endpoint got as the clientKey
	dial := func(query, subject string) (*websocket.Conn, string, int) {
		conn, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect?"+query, &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
			HTTPHeader:   http.Header{"X-Test-Sub": {subject}},
		})
		if res == nil {
			t.Fatalf("upgrade with %s: %v", query, err)
		}
		if err != nil {
			return nil, "", res.StatusCode
		}
		t.Cleanup(func() { conn.CloseNow() })
		return conn, res.Header.Get("X-Client-Key"), res.StatusCode
	}
	// labelsOfKey returns the labels of the newest connection of a client
	labelsOfKey := func(key string) map[string][]string {
		found, err := f.findWebSockets(httpingressapi.SocketSelector{"clientKey": key})
		if err != nil || len(found) == 0 {
			t.Fatalf("connection of %s: %+v, %v", key, found, err)
		}
		newest := slices.MaxFunc(found, func(a, b httpingressapi.Socket) int { return a.ConnectedAt.Compare(b.ConnectedAt) })
		return f.labelsOf(newest.ID)
	}

	// The clientKey and the sub label the connection, whatever their script, and the upgrade endpoint gets the clientKey
	const key = "Key0123456789abcdef"
	_, got, status := dial("ClientKey="+key+"&tab=caf%C3%A9", "jos\u00e9")
	if status != http.StatusSwitchingProtocols || got != key {
		t.Fatalf("upgrade with a clientKey: %d, %q", status, got)
	}
	labels := labelsOfKey(key)
	if !slices.Equal(labels["clientKey"], []string{key}) || !slices.Equal(labels["sub"], []string{"jos\u00e9"}) ||
		!slices.Equal(labels["audience"], []string{"fixture"}) || !slices.Equal(labels["tab"], []string{"caf\u00e9"}) {
		t.Fatalf("labels: %v", labels)
	}

	// A client that gives no clientKey is a client of its own, and one without an actor has no sub
	_, got, status = dial("tab=anonymous", "")
	if status != http.StatusSwitchingProtocols || got == "" {
		t.Fatalf("upgrade without a clientKey: %d, %q", status, got)
	}
	found, err := f.findWebSockets(httpingressapi.SocketSelector{"tab": "anonymous"})
	if err != nil || len(found) != 1 {
		t.Fatalf("connection without a clientKey: %+v, %v", found, err)
	}
	labels = f.labelsOf(found[0].ID)
	if !slices.Equal(labels["clientKey"], []string{found[0].ID}) || !slices.Equal(labels["clientKey"], []string{got}) ||
		labels["sub"] != nil {
		t.Fatalf("labels without a clientKey: %v", labels)
	}

	// A clientKey that is not 16 to 64 letters and digits, or that is given twice, is refused
	for _, query := range []string{
		"clientKey=",
		"clientKey=" + strings.Repeat("k", 15),
		"clientKey=" + strings.Repeat("k", 65),
		"clientKey=key-0123456789abcdef",
		"clientKey=key%200123456789abcdef",
		"clientKey=" + key + "&clientkey=" + key,
	} {
		_, _, status = dial(query, "")
		if status != http.StatusBadRequest {
			t.Fatalf("upgrade with %s: %d", query, status)
		}
	}

	// The upgrade endpoint cannot assign the labels that the ingress sets
	for _, name := range []string{"clientKey", "sub"} {
		_, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect-reserved?reserved="+name, &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
		})
		if err == nil || res.StatusCode != http.StatusBadGateway {
			t.Fatalf("upgrade endpoint that assigns %s: %v, %v", name, res, err)
		}
	}

	// A page that gives the clientKey of another user's client is a client of its own, and the user's new connection
	// takes the place of the old one
	aliceOld, _, _ := dial("clientKey=shared0123456789", "alice")
	mallory, _, _ := dial("clientKey=shared0123456789", "mallory")
	aliceNew, _, _ := dial("clientKey=shared0123456789", "alice")
	responses := f.fireOnMessage(httpingressapi.Select("clientKey", "shared0123456789"))
	for _, conn := range []*websocket.Conn{mallory, aliceNew} {
		m := f.read(conn)
		f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("ok"))
	}
	replies := 0
	for r := range responses {
		_, err := r.Get()
		if err != nil {
			t.Fatal(err)
		}
		replies++
	}
	if replies != 2 {
		t.Fatalf("replies: %d", replies)
	}
	// The old connection of Alice got nothing before a request sent to it directly
	found, err = f.findWebSockets(httpingressapi.SocketSelector{"clientKey": "shared0123456789", "sub": "alice"})
	if err != nil || len(found) != 2 {
		t.Fatalf("connections of alice: %+v, %v", found, err)
	}
	oldest := slices.MinFunc(found, func(a, b httpingressapi.Socket) int { return a.ConnectedAt.Compare(b.ConnectedAt) })
	probe := f.send(f.ctx, oldest.Host, "/probe", nil)
	m := f.read(aliceOld)
	if m.path != "/probe" {
		t.Fatalf("the old connection got %s", m.path)
	}
	f.write(aliceOld, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, nil)
	f.requireResult(probe, http.StatusOK, "")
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
	var found []httpingressapi.Socket
	for r := range httpingressapi.NewMulticastClient(svc).FindSockets(ctx, httpingressapi.SocketSelector{"tab": "startup"}) {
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
	relayed, err := httpingressapi.NewClient(svc).ForHost(found[0].Host).RelayToSocket(ctx, "POST", "/during-startup", nil)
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
	err := f.closeConn(id)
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

// TestHTTPIngress_WebSocketOversizedReply checks that a reply in one message over the limit fails its own call with a 502 and no
// fault code, and no other call on the connection, which stays open.
func TestHTTPIngress_WebSocketOversizedReply(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, _ := f.dial()
	big := f.send(f.ctx, host, "/big", nil)
	small := f.send(f.ctx, host, "/small", nil)
	got := map[string]fixtureFrame{}
	for range 2 {
		m := f.read(conn)
		got[m.path] = m
	}
	f.write(conn, "HTTP/1.1 200 OK", got["/big"].h.Get(frame.HeaderMsgId), nil, bytes.Repeat([]byte("x"), socketMessageLimit))
	f.write(conn, "HTTP/1.1 200 OK", got["/small"].h.Get(frame.HeaderMsgId), nil, []byte("small"))
	result := receiveSocketFixture(t, f.ctx, big)
	if errors.StatusCode(result.err) != http.StatusBadGateway || errors.FaultCode(result.err) != "" {
		t.Fatalf("oversized reply: %v", result.err)
	}
	f.requireResult(small, http.StatusOK, "small")

	// A message held open past the limit fails its call at once, before it ends
	open := f.send(f.ctx, host, "/open", nil)
	m := f.read(conn)
	w, err := conn.Writer(f.ctx, websocket.MessageBinary)
	if err != nil {
		t.Fatal(err)
	}
	head := "HTTP/1.1 200 OK\r\n" + frame.HeaderMsgId + ": " + m.h.Get(frame.HeaderMsgId) + "\r\n" +
		frame.HeaderOpCode + ": " + frame.OpCodeResponse + "\r\n\r\n"
	_, err = w.Write([]byte(head))
	if err != nil {
		t.Fatal(err)
	}
	// Well past the limit, since the library holds the tail of a frame that is not the last until its buffer fills
	_, err = w.Write(bytes.Repeat([]byte("x"), 2*socketMessageLimit))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-open:
		if errors.StatusCode(result.err) != http.StatusBadGateway {
			t.Fatalf("reply held open: %v", result.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the call of a reply held open past the limit did not fail before the reply ended")
	}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}

	// The connection takes calls still
	after := f.send(f.ctx, host, "/after", nil)
	m = f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("after"))
	f.requireResult(after, http.StatusOK, "after")
}

// TestHTTPIngress_WebSocketHeartbeatProgress checks that the heartbeat takes a chunk written since the last ping for a sign of
// life, as of a client on a slow link whose pong waits behind the data on its way, and closes a connection that shows neither.
func TestHTTPIngress_WebSocketHeartbeatProgress(t *testing.T) {
	f := newSocketFixture(t, true)
	// The client does not read, so it answers no ping
	_, host, id := f.dial()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	since := time.Now()
	call := f.send(f.ctx, host, "/progress", nil)
	for s.lastWrite.Load() <= since.UnixNano() {
		select {
		case <-time.After(5 * time.Millisecond):
		case <-f.ctx.Done():
			t.Fatal("no chunk was written")
		}
	}
	// It is not pinged at all, since the write of a ping behind a full buffer would have the library close it
	pinged := time.Now()
	if !s.ping(time.Second, since) {
		t.Fatal("closed a connection that took a chunk since the last ping")
	}
	if time.Since(pinged) > 500*time.Millisecond {
		t.Fatal("pinged a connection that took a chunk since the last ping")
	}
	if s.ping(100*time.Millisecond, time.Now()) {
		t.Fatal("kept a connection that took no chunk and answered no ping")
	}
	select {
	case <-s.done:
	case <-f.ctx.Done():
		t.Fatal("the connection outlived the heartbeat")
	}
	result := receiveSocketFixture(t, f.ctx, call)
	if errors.FaultCode(result.err) != "severed" {
		t.Fatalf("call on the connection that the heartbeat closed: %v", result.err)
	}
}

func TestHTTPIngress_WebSocketForcedCloseDuringHandshake(t *testing.T) {
	f := newSocketFixture(t, true)
	// The client never reads, so it never answers a close frame
	_, _, id := f.dial()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}

	// A forced close, as at the drain's deadline, cuts short a deliberate close that waits on the client
	err = f.closeConn(id)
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
	found, err := f.findWebSockets(httpingressapi.SocketSelector{"tab": "panic"})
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
	// During its grace, the draining connection is found by its labels and takes calls, as the catalog stays on the bus
	listed, err := f.findWebSockets(httpingressapi.SocketSelector{"audience": "fixture"})
	if err != nil || len(listed) != 1 || listed[0].Host != host || listed[0].DrainDeadline.IsZero() {
		t.Fatalf("list during drain: %+v, %v", listed, err)
	}
	during := f.fireOnMessage(httpingressapi.Select("audience", "fixture"))
	m := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("taken"))
	replies := repliesOf(t, during)
	if len(replies) != 1 || replies[host] != "taken" {
		t.Fatalf("event during the drain: %v", replies)
	}
	f.write(conn, "HTTP/1.1 200 OK", call.h.Get(frame.HeaderMsgId), nil, []byte("done"))
	f.requireResult(pending, 200, "done")
	// The client closes its connection, as it does once it has another
	conn.Close(websocket.StatusNormalClosure, "")
	err = receiveSocketFixture(t, f.ctx, drained)
	if err != nil {
		t.Fatal(err)
	}
}

// TestHTTPIngress_WebSocketGraceStartsOnceSent checks that the grace of a draining connection starts when its client gets
// go-away, and not before, while the writer is held.
func TestHTTPIngress_WebSocketGraceStartsOnceSent(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, _, id := f.dial()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	writing := f.svc.seams.Waiter(checkpointSocketChunk)
	f.svc.seams.Break(checkpointSocketChunk)
	defer f.svc.seams.Resume(checkpointSocketChunk)
	s.drain()
	receiveSocketFixture(t, f.ctx, writing)
	s.mu.Lock()
	deadline := s.drainDeadline
	s.mu.Unlock()
	if !deadline.IsZero() {
		t.Fatal("the grace started while go-away was held")
	}
	released := time.Now()
	f.svc.seams.Resume(checkpointSocketChunk)
	if goaway := f.read(conn); goaway.path != "/go-away" {
		t.Fatalf("go-away: %+v", goaway)
	}
	for {
		s.mu.Lock()
		deadline = s.drainDeadline
		s.mu.Unlock()
		if !deadline.IsZero() {
			break
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-f.ctx.Done():
			t.Fatal("the grace did not start")
		}
	}
	if deadline.Before(released.Add(socketGoAwayGrace)) {
		t.Fatalf("the grace ends %v after go-away was released", deadline.Sub(released))
	}
}

// TestHTTPIngress_WebSocketDrainingTakesCalls checks that a connection that is draining, on an ingress that is not, takes
// calls and is listed for its grace, then takes no new calls and is not listed, and closes once its calls complete, and
// that it can be closed before.
func TestHTTPIngress_WebSocketDrainingTakesCalls(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	s.drain()
	if goaway := f.read(conn); goaway.path != "/go-away" {
		t.Fatalf("go-away: %+v", goaway)
	}

	// For its grace, it is listed with the end of the grace, its labels change, and it takes calls
	one := httpingressapi.SocketSelector{"clientKey": f.labelsOf(id)["clientKey"]}
	listed, err := f.findWebSockets(one)
	if err != nil || len(listed) != 1 || listed[0].DrainDeadline.Before(start.Add(socketGoAwayGrace)) ||
		listed[0].DrainDeadline.After(time.Now().Add(socketGoAwayGrace)) {
		t.Fatalf("list during the grace: %+v, %v", listed, err)
	}
	err = f.api.AddSocketLabels(f.ctx, one, httpingressapi.SocketLabels{"example": "value"})
	if err != nil || !slices.Equal(f.labelsOf(id)["example"], []string{"value"}) {
		t.Fatalf("labels added to a draining connection: %v, %v", f.labelsOf(id), err)
	}
	taken := f.send(f.ctx, host, "/taken", nil)
	m := f.read(conn)

	// After the grace, it takes no new calls and is not listed, and stays open while a call is pending
	for {
		s.mu.Lock()
		retired := s.retired
		s.mu.Unlock()
		if retired {
			break
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-f.ctx.Done():
			t.Fatal("the grace did not end")
		}
	}
	refused := receiveSocketFixture(t, f.ctx, f.send(f.ctx, host, "/after-grace", nil))
	if !isSocketGone(refused.err) {
		t.Fatalf("call after the grace: %v", refused.err)
	}
	listed, err = f.findWebSockets(one)
	if err != nil || len(listed) != 0 {
		t.Fatalf("list after the grace: %+v, %v", listed, err)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("taken"))
	f.requireResult(taken, 200, "taken")
	_, _, err = conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("client's view of the close once no call is pending: %v", err)
	}

	// A draining connection can be closed during its grace
	conn, _, id = f.dial()
	s, err = f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	s.drain()
	f.read(conn)
	err = f.closeConn(id)
	if err != nil {
		t.Fatal(err)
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
	_, err := f.api.RelayToSocket(f.ctx, "GET", "/anything", nil)
	if errors.StatusCode(err) != http.StatusBadRequest {
		t.Fatalf("relay without a connection: %v", err)
	}
	// A connection that the replica does not hold is gone
	unknown := strings.Repeat("0", len(id))
	result := receiveSocketFixture(t, f.ctx, f.send(f.ctx, strings.Replace(host, id, unknown, 1), "/x", nil))
	if !isSocketGone(result.err) {
		t.Fatalf("relay to an unknown connection: %v", result.err)
	}
	// The relay receives the requests to every host, and refuses one that is not a connection's
	result = receiveSocketFixture(t, f.ctx, f.send(f.ctx, id, "/x", nil))
	if errors.StatusCode(result.err) != http.StatusBadRequest {
		t.Fatalf("relay to an ID rather than a host: %v", result.err)
	}
	listed, err := f.findWebSockets(httpingressapi.SocketSelector{"audience": "fixture"})
	if err != nil || len(listed) != 1 || listed[0].ID != id || listed[0].Host != host {
		t.Fatalf("list connections: %+v, %v", listed, err)
	}
	// A path that starts with // would name another host and port, here the fixture's echo endpoint
	_, err = f.api.ForHost(host).RelayToSocket(f.ctx, "GET", "//socket.fixture/echo", nil)
	if err == nil {
		t.Fatal("a path that names another host was not refused")
	}
}

func testWebSocketsDisabled(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	call := f.send(f.ctx, host, "/pending", nil)
	m := f.read(conn)

	// Turning WebSockets off drains the open connections as a shutdown does: go-away, calls during the grace, then a close
	// once the grace is over and no call is pending
	err := f.svc.SetWebSocketsEnabled(false)
	if err != nil {
		t.Fatal(err)
	}
	if goaway := f.read(conn); goaway.path != "/go-away" {
		t.Fatalf("after WebSockets were turned off: %+v", goaway)
	}
	if !f.isListed(id) {
		t.Fatal("connection not listed during its grace")
	}
	during := f.send(f.ctx, host, "/during", nil)
	n := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", n.h.Get(frame.HeaderMsgId), nil, []byte("taken"))
	f.requireResult(during, 200, "taken")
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
	t.Parallel()
	svc := NewService()
	for _, lifetime := range []time.Duration{0, 999 * time.Millisecond, 25 * time.Hour} {
		err := svc.SetWebSocketMaxLifetime(lifetime)
		if err == nil {
			t.Fatalf("lifetime %v was accepted", lifetime)
		}
	}
	for _, lifetime := range []time.Duration{24 * time.Hour, time.Second} {
		err := svc.SetWebSocketMaxLifetime(lifetime)
		if err != nil {
			t.Fatalf("lifetime %v: %v", lifetime, err)
		}
	}
	// A lifetime under a minute is for trying out reconnects, so it is a minute outside LOCAL and TESTING
	for deployment, lifetime := range map[string]time.Duration{
		connector.TESTING: time.Second,
		connector.LOCAL:   time.Second,
		connector.LAB:     time.Minute,
		connector.PROD:    time.Minute,
	} {
		err := svc.SetDeployment(deployment)
		if err != nil {
			t.Fatal(err)
		}
		if svc.socketLifetime() != lifetime {
			t.Fatalf("lifetime in %s: %v", deployment, svc.socketLifetime())
		}
	}
}

func TestHTTPIngress_WebSocketLifetimeEnds(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		err := svc.SetWebSocketMaxLifetime(time.Second)
		if err != nil {
			t.Fatal(err)
		}
	})
	conn, _, _ := f.dial()

	// At the end of its lifetime, the client is told to reconnect, and the connection closes once its grace is over
	if goaway := f.read(conn); goaway.path != "/go-away" {
		t.Fatalf("at the end of the connection's lifetime: %+v", goaway)
	}
	told := time.Now()
	_, _, err := conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("client's view of the end of the lifetime: %v", err)
	}
	if time.Since(told) < socketGoAwayGrace-time.Second {
		t.Fatalf("closed %v after go-away, within its grace", time.Since(told))
	}
}

func TestHTTPIngress_WebSocketExpiry(t *testing.T) {
	t.Parallel()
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
		found, err := f.findWebSockets(httpingressapi.SocketSelector{"tab": tab})
		if err != nil || len(found) != 1 {
			t.Fatalf("connection to replica %d: %+v, %v", i, found, err)
		}
		conns[i], hosts[i], ids[i] = conn, found[0].Host, found[0].ID
		if !strings.Contains(hosts[i], "."+replicas[i].ID()+".") {
			t.Fatalf("connection to replica %d is addressed at %s", i, hosts[i])
		}
	}

	// The multicast find hears both replicas
	found, err := f.findWebSockets(httpingressapi.SocketSelector{"audience": "two-replicas"})
	if err != nil || len(found) != 2 {
		t.Fatalf("connections across replicas: %+v, %v", found, err)
	}

	// The labels are added on the replica that holds the connection, and the multicast waits for both
	for r := range httpingressapi.NewMulticastClient(gateway).AddSocketLabels(ctx,
		httpingressapi.SocketSelector{"tab": "replica0"}, httpingressapi.SocketLabels{"example": "value"},
	) {
		err = r.Get()
		if err != nil {
			t.Fatal(err)
		}
	}
	found, err = f.findWebSockets(httpingressapi.SocketSelector{"example": "value"})
	if err != nil || len(found) != 1 || found[0].ID != ids[0] {
		t.Fatalf("connections labeled across replicas: %+v, %v", found, err)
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

	// An event reaches the clients of every replica
	responses := gateway.Publish(ctx, pub.POST("https://chatroom.example:435/on-message"),
		httpingressapi.Select("audience", "two-replicas"),
	)
	want := map[string]string{}
	for i := range replicas {
		m := f.read(conns[i])
		f.write(conns[i], "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte(strconv.Itoa(i)))
		want[hosts[i]] = strconv.Itoa(i)
	}
	got := repliesOf(t, responses)
	if !maps.Equal(want, got) {
		t.Fatalf("replies across replicas: %v", got)
	}

	// A client that has a connection to each replica gets an event on both, under the same ID, and drops the second
	tabs := make([]*websocket.Conn, len(replicas))
	for i := range replicas {
		conn, res, err := websocket.Dial(ctx, bases[i]+"/two.replicas.fixture/connect?tab=both&clientKey=reconnecting01234", &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
		})
		if err != nil {
			t.Fatalf("upgrade to replica %d: %v, %v", i, res, err)
		}
		defer conn.CloseNow()
		conn.SetReadLimit(socketChunkBytes + socketHeaderLimit)
		tabs[i] = conn
	}
	seen := map[string]int{}
	for _, size := range []int{0, 1, 3 * socketChunkBytes} {
		responses = gateway.Publish(ctx, pub.POST("https://chatroom.example:435/on-message"), pub.Body(make([]byte, size)),
			httpingressapi.Select("tab", "both"),
		)
		for i, conn := range tabs {
			// The ID is claimed, and a repeat is answered, once the last chunk is in
			m := f.read(conn)
			for index, count := frame.Of(m.h).Fragment(); index < count; index, count = frame.Of(m.h).Fragment() {
				m = f.read(conn)
			}
			id := m.h.Get(frame.HeaderMsgId)
			seen[id]++
			opCode, body := frame.OpCodeResponse, strconv.Itoa(i)
			if seen[id] > 1 {
				opCode, body = frame.OpCodeNop, ""
			}
			f.write(conn, "HTTP/1.1 200 OK", id, http.Header{frame.HeaderOpCode: []string{opCode}}, []byte(body))
		}
		got = repliesOf(t, responses)
		if len(got) != 1 || !slices.Contains(slices.Collect(maps.Values(got)), "0") {
			t.Fatalf("replies of a client with two connections: %v", got)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("IDs of three events: %v", seen)
	}

	// Every replica refuses one that selects no clients
	refused := map[string]bool{}
	for r := range gateway.Publish(ctx, pub.POST("https://chatroom.example:435/on-message")) {
		res, err := r.Get()
		if errors.StatusCode(err) != http.StatusBadRequest {
			t.Fatalf("event without a connection: %v", err)
		}
		refused[frame.Of(res).FromID()] = true
	}
	if len(refused) != 2 || !refused[replicas[0].ID()] || !refused[replicas[1].ID()] {
		t.Fatalf("event refused by %v", refused)
	}
}
