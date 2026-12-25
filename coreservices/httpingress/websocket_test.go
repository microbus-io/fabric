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
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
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
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/seamster"
)

// TestHTTPIngress_WebSocketKey checks that the key of a reserved connection opens it, once and in time, and that nothing else does.
func TestHTTPIngress_WebSocketKey(t *testing.T) {
	f := newSocketFixture(t, false)
	const clientKey = "keyed0123456789"
	allocate := func(t *testing.T) string {
		t.Helper()
		socketKey, status, err := allocateSocket(f.ctx, f.base, clientKey+"x", nil)
		if err != nil || status != http.StatusOK || socketKey == "" {
			t.Fatalf("allocate: %q, %d, %v", socketKey, status, err)
		}
		return socketKey
	}
	refused := func(t *testing.T, socketKey string, status int) {
		t.Helper()
		_, res, err := openSocket(f.ctx, f.base, socketKey)
		if err == nil || res == nil || res.StatusCode != status {
			t.Fatalf("upgrade with key %q: %v, %v, want %d", socketKey, res, err, status)
		}
	}
	encode := func(key string) string { return base64.RawURLEncoding.EncodeToString([]byte(key)) }
	random := strings.Repeat("k", 32)

	t.Run("disabled", func(t *testing.T) {
		_, status, _ := allocateSocket(f.ctx, f.base, "", nil)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("allocate: %d", status)
		}
		refused(t, encode(random+"."+f.svc.ID()), http.StatusNotFound) // Served as an ordinary request
		// No connection is open, so a call to one is gone
		unknown := "ext-" + strings.Repeat("0", 20) + "." + f.svc.ID() + "." + httpingressapi.Hostname
		result := receiveSocketFixture(t, f.ctx, f.send(f.ctx, unknown, "/anything", nil))
		if !isSocketGone(result.err) {
			t.Fatalf("relay: %v", result.err)
		}
	})
	err := f.svc.SetWebSocketsEnabled(true)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("opens_once", func(t *testing.T) {
		socketKey := allocate(t)
		conn, res, err := openSocket(f.ctx, f.base, socketKey)
		if err != nil {
			t.Fatalf("upgrade: %v, %v", res, err)
		}
		defer conn.CloseNow()
		f.waitLabeled("clientKey", clientKey+"x", 1)
		refused(t, socketKey, http.StatusNotFound)
	})

	t.Run("of_no_reservation", func(t *testing.T) {
		for socketKey, status := range map[string]int{
			"":                                       http.StatusBadRequest,
			"not/one":                                http.StatusBadRequest,
			encode(random):                           http.StatusBadRequest,
			encode(random + "." + f.svc.ID()):        http.StatusNotFound,
			encode(random + ".id-anotherreplica"):    http.StatusNotFound,
			encode(random + ".id-x.evil.example"):    http.StatusBadRequest,
			encode(random + ".evil"):                 http.StatusBadRequest,
			encode(random + ".id-x:888"):             http.StatusBadRequest,
			encode(random + "x." + f.svc.ID()):       http.StatusBadRequest,
			encode(random + "." + f.svc.ID() + "\n"): http.StatusBadRequest,
		} {
			refused(t, socketKey, status)
		}
	})

	t.Run("too_late", func(t *testing.T) {
		socketKey := allocate(t)
		reserved := f.svc.sockets.Load().reserved
		err := reserved.SetMaxAge(time.Nanosecond)
		if err != nil {
			t.Fatal(err)
		}
		refused(t, socketKey, http.StatusNotFound)
		err = reserved.SetMaxAge(socketReserveTimeout)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("one_too_many", func(t *testing.T) {
		reserved := f.svc.sockets.Load().reserved
		if reserved.MaxWeight() != socketReservedMax {
			t.Fatalf("reserves %d", reserved.MaxWeight())
		}
		err := reserved.SetMaxWeight(2)
		if err != nil {
			t.Fatal(err)
		}
		oldest, newer := allocate(t), allocate(t)
		allocate(t)
		refused(t, oldest, http.StatusNotFound)
		conn, res, err := openSocket(f.ctx, f.base, newer)
		if err != nil {
			t.Fatalf("upgrade: %v, %v", res, err)
		}
		conn.CloseNow()
		err = reserved.SetMaxWeight(socketReservedMax)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("on_another_path", func(t *testing.T) {
		// Served as an ordinary request, so that no other endpoint can open a connection, whatever it answers
		_, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/echo?key="+allocate(t), &websocket.DialOptions{
			Subprotocols: []string{webSocketProtocol},
		})
		if err == nil || res.StatusCode != http.StatusOK {
			t.Fatalf("upgrade: %v, %v", res, err)
		}
	})

	t.Run("without_the_subprotocol", func(t *testing.T) {
		_, res, err := websocket.Dial(f.ctx, f.base+socketConnectPath+"?key="+allocate(t), nil)
		if err == nil || res.StatusCode != http.StatusBadRequest {
			t.Fatalf("upgrade: %v, %v", res, err)
		}
	})

	t.Run("refused_by_the_middleware", func(t *testing.T) {
		err := f.svc.SetAllowedCredentialedOrigins("https://app.example")
		if err != nil {
			t.Fatal(err)
		}
		for origin, status := range map[string]int{
			"https://untrusted.example": http.StatusForbidden,
			"https://app.example":       http.StatusSwitchingProtocols,
		} {
			conn, res, err := websocket.Dial(f.ctx, f.base+socketConnectPath+"?key="+allocate(t), &websocket.DialOptions{
				Subprotocols: []string{webSocketProtocol},
				HTTPHeader:   http.Header{"Origin": {origin}},
			})
			if res == nil || res.StatusCode != status {
				t.Fatalf("upgrade from %s: %v, %v", origin, res, err)
			}
			if err == nil {
				conn.CloseNow()
			}
		}
	})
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
	f := newDeployedSocketFixture(t, true, connector.LAB)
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
		draining := s.goAwayID != ""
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

	// Once attached, the client gets the address of the connection, then go-away, and the queued call still completes on the
	// draining connection
	f.svc.seams.Resume(checkpointSocketAccepted)
	f.readAddress(conn)
	if m := f.read(conn); m.path != "/go-away" {
		t.Fatalf("second message: %+v", m)
	}
	m := f.read(conn)
	if m.path != "/queued" {
		t.Fatalf("third message: %+v", m)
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
// gives, or one of its own, and the sub of the actor, and that an application cannot assign them.
func TestHTTPIngress_WebSocketClientLabels(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		// The actor of a request is the subject that the client names, as a token would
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
	// dial connects a client whose actor has the subject
	dial := func(clientKey, subject string) *websocket.Conn {
		t.Helper()
		socketKey, status, err := allocateSocket(f.ctx, f.base, clientKey, http.Header{"X-Test-Sub": {subject}})
		if err != nil || status != http.StatusOK {
			t.Fatalf("allocate for %s: %d, %v", clientKey, status, err)
		}
		conn, res, err := openSocket(f.ctx, f.base, socketKey)
		if err != nil {
			t.Fatalf("upgrade of %s: %v, %v", clientKey, res, err)
		}
		t.Cleanup(func() { conn.CloseNow() })
		return conn
	}

	// The ingress labels a connection with the host that its client acts as, its clientKey, and the sub, whatever its script
	const key = "Key0123456789abcdef"
	dial(key, "jos\u00e9")
	found, err := f.findWebSockets(httpingressapi.SocketSelector{"clientKey": key})
	if err != nil || len(found) != 1 {
		t.Fatalf("connection of %s: %+v, %v", key, found, err)
	}
	labels := f.labelsOf(found[0].ID)
	if len(labels) != 3 || !slices.Equal(labels["clientKey"], []string{key}) || !slices.Equal(labels["sub"], []string{"jos\u00e9"}) ||
		!slices.Equal(labels["hostname"], []string{chatroomHost}) {
		t.Fatalf("labels: %v", labels)
	}
	err = f.closeConn(found[0].ID)
	if err != nil {
		t.Fatal(err)
	}

	// A client that gives no clientKey is a client of its own, and one without an actor has no sub
	dial("", "")
	found, err = f.findWebSockets(httpingressapi.SocketSelector{"hostname": chatroomHost})
	if err != nil || len(found) != 1 {
		t.Fatalf("connection without a clientKey: %+v, %v", found, err)
	}
	labels = f.labelsOf(found[0].ID)
	if !slices.Equal(labels["clientKey"], []string{found[0].ID}) || labels["sub"] != nil {
		t.Fatalf("labels without a clientKey: %v", labels)
	}

	// A page that gives the clientKey of another user's client is a client of its own, and the user's new connection
	// takes the place of the old one
	aliceOld := dial("shared0123456789", "alice")
	mallory := dial("shared0123456789", "mallory")
	aliceNew := dial("shared0123456789", "alice")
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
	const base = "http://127.0.0.1:22050"
	socketKey, status, err := allocateSocket(ctx, base, "startup0123456789", nil)
	if err != nil {
		return errors.New("allocate during startup: %d", status, err)
	}
	conn, res, err := openSocket(ctx, base, socketKey)
	if err != nil {
		return errors.New("upgrade during startup: %v, response %v", err, res)
	}
	defer conn.CloseNow()
	var found []httpingressapi.Socket
	for r := range httpingressapi.NewMulticastClient(svc).FindSockets(ctx, httpingressapi.SocketSelector{"clientKey": "startup0123456789"}) {
		connections, err := r.Get()
		if err != nil {
			return errors.Trace(err)
		}
		found = append(found, connections...)
	}
	if len(found) != 1 {
		return errors.New("connection found %d times during startup", len(found))
	}

	// The client answers one request, which the relay brings it after the address of the connection
	go func() {
		_, _, err := conn.Read(ctx)
		if err != nil {
			return
		}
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

func TestHTTPIngress_WebSocketClosedWhileWriting(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	f.readAddress(conn)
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

// heldClientKey is the client whose upgrade holdUpgrade holds.
const heldClientKey = "held0123456789abc"

// holdUpgrade has a middleware hold the upgrade of one client once its key is claimed.
func holdUpgrade(entered, release chan struct{}) func(svc *Service) {
	return func(svc *Service) {
		svc.Middleware().Append("HoldUpgrade", func(next connector.HTTPHandler) connector.HTTPHandler {
			return func(w http.ResponseWriter, r *http.Request) error {
				err := next(w, r)
				upgrade, ok := r.Context().Value(socketUpgradeKey{}).(*socketUpgrade)
				if ok && slices.Equal(upgrade.labels[labelClientKey], []string{heldClientKey}) {
					close(entered)
					<-release
				}
				return err // No trace
			}
		})
	}
}

// TestHTTPIngress_WebSocketRefusedAfterClaim checks that a middleware can refuse an upgrade after the rest of the chain, when the
// key is claimed already.
func TestHTTPIngress_WebSocketRefusedAfterClaim(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		svc.Middleware().Append("Refuse", func(next connector.HTTPHandler) connector.HTTPHandler {
			return func(w http.ResponseWriter, r *http.Request) error {
				err := next(w, r)
				if r.URL.Path == socketConnectPath {
					w.WriteHeader(http.StatusTeapot)
				}
				return err // No trace
			}
		})
	})
	socketKey, _, err := allocateSocket(f.ctx, f.base, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, res, err := openSocket(f.ctx, f.base, socketKey)
	if err == nil || res == nil || res.StatusCode != http.StatusTeapot {
		t.Fatalf("upgrade: %v, %v", res, err)
	}
}

func TestHTTPIngress_WebSocketDisabledDuringUpgrade(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	f := newDeployedSocketFixture(t, true, connector.TESTING, holdUpgrade(entered, release))
	socketKey, _, err := allocateSocket(f.ctx, f.base, heldClientKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	dialed := make(chan *http.Response, 1)
	go func() {
		_, res, _ := openSocket(f.ctx, f.base, socketKey)
		dialed <- res
	}()
	receiveSocketFixture(t, f.ctx, entered)

	// WebSockets turned off after the key was claimed refuse that upgrade, which their drain could not see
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
	// The client does not read any more, so it answers no ping
	conn, host, id := f.dial()
	f.readAddress(conn)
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
	socketKey, _, err := allocateSocket(f.ctx, f.base, "panic0123456789a", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn, _, err := openSocket(f.ctx, f.base, socketKey)
	if err == nil {
		defer conn.CloseNow()
		_, _, err = conn.Read(f.ctx)
		if err == nil {
			t.Fatal("connection stayed open after the panic")
		}
	}
	found, err := f.findWebSockets(httpingressapi.SocketSelector{"clientKey": "panic0123456789a"})
	if err != nil || len(found) != 0 {
		t.Fatalf("connection after the panic: %+v, %v", found, err)
	}
	if f.svc.seams.Trips(faultPanicAfterAccept) != 1 {
		t.Fatal("the panic was not injected")
	}
}

func TestHTTPIngress_WebSocketDrain(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.LAB)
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
	// The draining connection is found by its labels and takes calls, as the catalog stays on the bus
	listed, err := f.findWebSockets(httpingressapi.SocketSelector{"audience": "fixture"})
	if err != nil || len(listed) != 1 || listed[0].Host != host || !listed[0].Draining {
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

// TestHTTPIngress_WebSocketDrainLocal checks that a page left open does not hold up the shutdown of an ingress in LOCAL.
func TestHTTPIngress_WebSocketDrainLocal(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.LOCAL)
	conn, _, _ := f.dial()
	drained := make(chan error, 1)
	t0 := time.Now()
	go func() {
		drained <- f.shutdown(f.ctx)
	}()
	goaway := f.read(conn)
	if goaway.path != "/go-away" {
		t.Fatalf("go-away: %+v", goaway)
	}
	// The client has nowhere to go, and does not reply
	err := receiveSocketFixture(t, f.ctx, drained)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(t0)
	if elapsed < socketDrainTimeoutLocal || elapsed > socketDrainTimeoutLocal+2*time.Second {
		t.Fatalf("the shutdown took %v", elapsed)
	}
}

// TestHTTPIngress_WebSocketDrainingTakesCalls checks that a draining connection, on an ingress that is not, takes calls and is
// listed until its client says that it has another, then takes no new calls and is not listed, and closes once its calls
// complete, and that it can be closed before.
func TestHTTPIngress_WebSocketDrainingTakesCalls(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	s.drain()
	goaway := f.read(conn)
	if goaway.path != "/go-away" {
		t.Fatalf("go-away: %+v", goaway)
	}
	// An error is no word of another connection, such as from a client that does not know go-away
	f.write(conn, "HTTP/1.1 404 Not Found", goaway.h.Get(frame.HeaderMsgId),
		http.Header{frame.HeaderOpCode: []string{frame.OpCodeError}}, []byte(`{"err":{"error":"not found","statusCode":404}}`))

	// Until the client replies, the connection is listed as draining, its labels change, and it takes calls
	one := httpingressapi.SocketSelector{"clientKey": f.labelsOf(id)["clientKey"]}
	taken := f.send(f.ctx, host, "/taken", nil)
	m := f.read(conn)
	listed, err := f.findWebSockets(one)
	if err != nil || len(listed) != 1 || !listed[0].Draining {
		t.Fatalf("list before the reply: %+v, %v", listed, err)
	}
	err = f.api.AddSocketLabels(f.ctx, one, httpingressapi.SocketLabels{"example": "value"})
	if err != nil || !slices.Equal(f.labelsOf(id)["example"], []string{"value"}) {
		t.Fatalf("labels added to a draining connection: %v, %v", f.labelsOf(id), err)
	}

	// Once its client replies, it still takes calls for a while, such as an event that another replica handled before the client
	// connected to it, and a time limit that ends at the same moment no longer counts
	f.replyGoAway(conn, goaway)
	f.waitReplaced(s)
	s.giveUp()
	overlap := f.send(f.ctx, host, "/overlap", nil)
	n := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", n.h.Get(frame.HeaderMsgId), nil, []byte("overlap"))
	f.requireResult(overlap, 200, "overlap")

	// Then it takes no new calls and is not listed, and stays open while a call is pending
	f.endOverlap(s)
	for {
		listed, err = f.findWebSockets(one)
		if err != nil {
			t.Fatal(err)
		}
		if len(listed) == 0 {
			break
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-f.ctx.Done():
			t.Fatal("still listed long after the reply to go-away")
		}
	}
	refused := receiveSocketFixture(t, f.ctx, f.send(f.ctx, host, "/after-overlap", nil))
	if !isSocketGone(refused.err) {
		t.Fatalf("call after the overlap: %v", refused.err)
	}
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("taken"))
	f.requireResult(taken, 200, "taken")
	_, _, err = conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("client's view of the close once no call is pending: %v", err)
	}

	// A draining connection can be closed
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

// TestHTTPIngress_WebSocketNotReplaced checks that a draining connection whose client does not replace it in time is dropped, with
// its pending calls.
func TestHTTPIngress_WebSocketNotReplaced(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	s.drain()
	f.read(conn)
	pending := f.send(f.ctx, host, "/pending", nil)
	f.read(conn)
	s.drainTimer.Reset(0) // Its time is up
	res := receiveSocketFixture(t, f.ctx, pending)
	if errors.FaultCode(res.err) != "severed" {
		t.Fatalf("pending call: %v", res.err)
	}
	_, _, err = conn.Read(f.ctx)
	if err == nil || websocket.CloseStatus(err) != -1 {
		t.Fatalf("client's view of the drop: %v", err)
	}
}

func TestHTTPIngress_WebSocketUpgradeDuringDrain(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	f := newDeployedSocketFixture(t, true, connector.LAB, holdUpgrade(entered, release))
	// A pending call on another connection holds the drain open
	conn, host, _ := f.dial()
	pending := f.send(f.ctx, host, "/finish", nil)
	call := f.read(conn)

	socketKey, _, err := allocateSocket(f.ctx, f.base, heldClientKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	dialed := make(chan *http.Response, 1)
	go func() {
		_, res, _ := openSocket(f.ctx, f.base, socketKey)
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

	// An upgrade whose key was claimed before the drain started is refused, not accepted and then closed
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

	// Turning WebSockets off drains the open connections as a shutdown does: go-away, and calls until the client replies, or
	// its time to do so is up
	err := f.svc.SetWebSocketsEnabled(false)
	if err != nil {
		t.Fatal(err)
	}
	goaway := f.read(conn)
	if goaway.path != "/go-away" {
		t.Fatalf("after WebSockets were turned off: %+v", goaway)
	}
	if !f.isListed(id) {
		t.Fatal("connection not listed while it drains")
	}
	during := f.send(f.ctx, host, "/during", nil)
	n := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", n.h.Get(frame.HeaderMsgId), nil, []byte("taken"))
	f.requireResult(during, 200, "taken")
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("done"))
	f.requireResult(call, 200, "done")
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	s.drainTimer.Reset(0) // The client cannot open another connection, and its time to do so is up
	_, _, err = conn.Read(f.ctx)
	if err == nil || websocket.CloseStatus(err) != -1 {
		t.Fatalf("client's view of the drop after WebSockets were turned off: %v", err)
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
	conn, _, id := f.dial()

	// At the end of its lifetime, the client is told to reconnect, and the connection closes once it has
	goaway := f.read(conn)
	if goaway.path != "/go-away" {
		t.Fatalf("at the end of the connection's lifetime: %+v", goaway)
	}
	s, err := f.svc.socketPeer(id)
	if err != nil {
		t.Fatal(err)
	}
	f.replyGoAway(conn, goaway)
	f.endOverlap(s)
	_, _, err = conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("client's view of the end of the lifetime: %v", err)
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

// newReplicasFixture starts two replicas of the ingress, at the ports 22051 and 22052, and a gateway that accepts clients.
func newReplicasFixture(t *testing.T) (f *socketFixture, replicas []*Service, bases []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	gateway := connector.New("socket.fixture")
	err := gateway.Subscribe("Connect", func(w http.ResponseWriter, r *http.Request) error {
		return acceptSocket(gateway, w, r)
	}, sub.At("POST", "/connect"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = gateway.Subscribe("Join", func(w http.ResponseWriter, r *http.Request) error {
		return joinSocket(gateway, w, r)
	}, sub.At("POST", "/join"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	app := application.New()
	app.Add(gateway)
	for i := range 2 {
		replica := NewService()
		port := 22051 + i
		for _, err := range []error{
			replica.SetPorts(httpingressapi.PortsStr(strconv.Itoa(port))),
			replica.SetWebSocketsEnabled(true),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		replicas = append(replicas, replica)
		bases = append(bases, fmt.Sprintf("http://127.0.0.1:%d", port))
		app.Add(replica)
	}
	app.RunInTest(t)
	return &socketFixture{
		t:       t,
		ctx:     ctx,
		gateway: gateway,
		api:     httpingressapi.NewClient(gateway),
	}, replicas, bases
}

func TestHTTPIngress_WebSocketTwoReplicas(t *testing.T) {
	f, replicas, bases := newReplicasFixture(t)
	ctx, gateway := f.ctx, f.gateway
	// connect opens a connection of a client to a replica, with a key that another replica holds, and labels it
	connect := func(i int, clientKey string, tab string) *websocket.Conn {
		t.Helper()
		for {
			socketKey, status, err := allocateSocket(ctx, bases[i], clientKey, nil)
			if err != nil {
				t.Fatalf("allocate at replica %d: %d, %v", i, status, err)
			}
			holder, _ := replicaOfSocketKey(socketKey)
			if holder == replicas[i].ID() {
				continue // Either replica makes a reservation
			}
			conn, res, err := openSocket(ctx, bases[i], socketKey)
			if err != nil {
				t.Fatalf("upgrade to replica %d: %v, %v", i, res, err)
			}
			t.Cleanup(func() { conn.CloseNow() })
			f.label(clientKey, httpingressapi.SocketLabels{"tab": tab, "audience": "two-replicas"})
			return conn
		}
	}

	// One connection to each replica
	conns := make([]*websocket.Conn, len(replicas))
	hosts := make([]string, len(replicas))
	ids := make([]string, len(replicas))
	for i := range replicas {
		tab := fmt.Sprintf("replica%d", i)
		conns[i] = connect(i, tab+"0123456789", tab)
		found, err := f.findWebSockets(httpingressapi.SocketSelector{"tab": tab})
		if err != nil || len(found) != 1 {
			t.Fatalf("connection to replica %d: %+v, %v", i, found, err)
		}
		hosts[i], ids[i] = found[0].Host, found[0].ID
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
		tabs[i] = connect(i, "reconnecting01234", "both")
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
