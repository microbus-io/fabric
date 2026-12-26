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
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/seamster"
	"github.com/microbus-io/testarossa"
)

// TestHTTPIngress_WebSocketAllocation checks that an allocation opens a connection, once and in time, and that nothing else does.
func TestHTTPIngress_WebSocketAllocation(t *testing.T) {
	f := newSocketFixture(t, false)
	const clientKey = "keyed0123456789"
	allocate := func(t *testing.T) string {
		t.Helper()
		allocation, status, err := allocateSocket(f.ctx, f.base, clientKey+"x", nil)
		if err != nil || status != http.StatusOK || allocation == "" {
			t.Fatalf("allocate: %q, %d, %v", allocation, status, err)
		}
		return allocation
	}
	refused := func(t *testing.T, allocation string, status int) {
		t.Helper()
		_, res, err := openSocket(f.ctx, f.base, allocation)
		if err == nil || res == nil || res.StatusCode != status {
			t.Fatalf("upgrade with allocation %q: %v, %v, want %d", allocation, res, err, status)
		}
	}
	encode := func(key string) string { return base64.RawURLEncoding.EncodeToString([]byte(key)) }
	random := strings.Repeat("k", 32)

	t.Run("disabled", func(t *testing.T) {
		_, status, _ := allocateSocket(f.ctx, f.base, "", nil)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("allocate: %d", status)
		}
		refused(t, encode(random+"@"+f.svc.ID()), http.StatusNotFound) // Served as an ordinary request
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
		allocation := allocate(t)
		conn, res, err := openSocket(f.ctx, f.base, allocation)
		if err != nil {
			t.Fatalf("upgrade: %v, %v", res, err)
		}
		defer conn.CloseNow()
		f.waitLabeled("clientKey", clientKey+"x", 1)
		refused(t, allocation, http.StatusNotFound)
	})

	t.Run("not_allocated", func(t *testing.T) {
		for allocation, status := range map[string]int{
			"":                                       http.StatusBadRequest,
			"not/one":                                http.StatusBadRequest,
			encode(random):                           http.StatusBadRequest,
			encode(random + "@" + f.svc.ID()):        http.StatusNotFound,
			encode(random + "@id-anotherreplica"):    http.StatusNotFound,
			encode(random + "@id-x.evil.example"):    http.StatusBadRequest,
			encode(random + "@evil"):                 http.StatusBadRequest,
			encode(random + "@id-x:888"):             http.StatusBadRequest,
			encode(random + "x@" + f.svc.ID()):       http.StatusNotFound,
			encode(random + "@" + f.svc.ID() + "\n"): http.StatusBadRequest,
		} {
			refused(t, allocation, status)
		}
		for _, invalid := range invalidSocketIDs {
			refused(t, encode(random+"@id-"+invalid), http.StatusBadRequest)
		}
	})

	t.Run("too_late", func(t *testing.T) {
		allocation := allocate(t)
		allocated := f.svc.sockets.allocated
		err := allocated.SetMaxAge(time.Nanosecond)
		if err != nil {
			t.Fatal(err)
		}
		refused(t, allocation, http.StatusNotFound)
		err = allocated.SetMaxAge(socketAllocationTimeout)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("one_too_many", func(t *testing.T) {
		allocated := f.svc.sockets.allocated
		if allocated.MaxWeight() != socketAllocationsMax {
			t.Fatalf("holds %d", allocated.MaxWeight())
		}
		err := allocated.SetMaxWeight(2)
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
		err = allocated.SetMaxWeight(socketAllocationsMax)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("on_another_path", func(t *testing.T) {
		// The allocation alone tells whether the client may connect
		for _, path := range []string{"/", "/socket.fixture/echo"} {
			conn, res, err := websocket.Dial(f.ctx, f.base+path+"?alloc="+allocate(t), &websocket.DialOptions{
				Subprotocols: []string{webSocketProtocol},
			})
			if err != nil {
				t.Fatalf("upgrade at %s: %v, %v", path, res, err)
			}
			_ = conn.CloseNow()
			_, res, err = websocket.Dial(f.ctx, f.base+path, &websocket.DialOptions{
				Subprotocols: []string{webSocketProtocol},
			})
			if err == nil || res == nil || res.StatusCode != http.StatusBadRequest {
				t.Fatalf("upgrade without an allocation at %s: %v, %v", path, res, err)
			}
		}
	})

	t.Run("without_the_subprotocol", func(t *testing.T) {
		_, res, err := websocket.Dial(f.ctx, f.base+socketConnectPath+"?alloc="+allocate(t), nil)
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
			conn, res, err := websocket.Dial(f.ctx, f.base+socketConnectPath+"?alloc="+allocate(t), &websocket.DialOptions{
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
	reached, resume := holdAt(f.svc, checkpointSocketAccepted)
	defer resume()

	// With the handshake held after the 101, the connection is already in the catalog, as dial finds it there
	conn, host, id := f.dial()
	receiveSocketFixture(t, f.ctx, reached)
	s := f.socket(id)
	s.mu.Lock()
	attached := s.conn != nil
	s.mu.Unlock()
	if attached {
		t.Fatal("connection attached while the handshake is held")
	}

	// A call made before the connection is attached waits in its queue, and completes once it is
	call := f.send(f.ctx, host, "/early", nil)
	f.waitPending(f.socket(id), 1)
	resume()
	m := f.read(conn)
	f.reply(conn, m, "late")
	f.requireResult(call, 200, "late")
}

func TestHTTPIngress_WebSocketDrainBeforeAttachment(t *testing.T) {
	f := newDeployedSocketFixture(t, true, connector.LAB)
	reached, resume := holdAt(f.svc, checkpointSocketAccepted)
	defer resume()
	conn, host, id := f.dial()
	receiveSocketFixture(t, f.ctx, reached)

	// A call queued before attachment, then a drain, both before the connection is attached
	call := f.send(f.ctx, host, "/queued", nil)
	f.waitPending(f.socket(id), 1)
	drained := f.startShutdown()
	// The connection itself is draining once go-away is in its queue
	s := f.socket(id)
	f.waitUntil("the drain reached the connection", func() bool { return s.phase.Load() == phaseDraining })

	// Once attached, the client gets the address of the connection, then go-away, and the queued call still completes on the
	// draining connection
	resume()
	f.readAddress(conn)
	if m := f.read(conn); m.path != "/go-away" {
		t.Fatalf("second message: %+v", m)
	}
	m := f.read(conn)
	if m.path != "/queued" {
		t.Fatalf("third message: %+v", m)
	}
	f.reply(conn, m, "done")
	f.requireResult(call, 200, "done")
	// The client closes its connection, as it does once it has another
	conn.Close(websocket.StatusNormalClosure, "")
	err := receiveSocketFixture(t, f.ctx, drained)
	if err != nil {
		t.Fatal(err)
	}
}

func TestHTTPIngress_WebSocketClosedBeforeSent(t *testing.T) {
	f := newSocketFixture(t, true)
	reached, resume := holdAt(f.svc, checkpointSocketAccepted)
	defer resume()
	conn, host, id := f.dial()
	receiveSocketFixture(t, f.ctx, reached)

	// A call whose request was never written is reported as gone, safe to send to another, when its connection closes
	call := f.send(f.ctx, host, "/never-written", nil)
	f.waitPending(f.socket(id), 1)
	err := f.kill(id)
	if err != nil {
		t.Fatal(err)
	}
	result := receiveSocketFixture(t, f.ctx, call)
	if !isSocketGone(result.err) {
		t.Fatalf("call closed before it was sent: %v", result.err)
	}

	// The connection is dropped as it is attached
	resume()
	_, _, err = conn.Read(f.ctx)
	if err == nil {
		t.Fatal("open after it was dropped before attachment")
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
		allocation, status, err := allocateSocket(f.ctx, f.base, clientKey, http.Header{"X-Test-Sub": {subject}})
		if err != nil || status != http.StatusOK {
			t.Fatalf("allocate for %s: %d, %v", clientKey, status, err)
		}
		conn, res, err := openSocket(f.ctx, f.base, allocation)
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
	err = f.kill(found[0].ID)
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

	// A page that gives the clientKey of another user's client has a sub of its own, by which a selector tells the two apart
	alice, mallory := dial("shared0123456789", "alice"), dial("shared0123456789", "mallory")
	responses := f.fireOnMessage(httpingressapi.Select("clientKey", "shared0123456789", "sub", "alice"))
	f.reply(alice, f.read(alice), "ok")
	replies := repliesOf(t, responses)
	if len(replies) != 1 {
		t.Fatalf("replies: %v", replies)
	}
	// Mallory got nothing before a request sent to them directly
	found, err = f.findWebSockets(httpingressapi.SocketSelector{"clientKey": "shared0123456789", "sub": "mallory"})
	if err != nil || len(found) != 1 {
		t.Fatalf("connections of mallory: %+v, %v", found, err)
	}
	probe := f.send(f.ctx, found[0].Address, "/probe", nil)
	m := f.read(mallory)
	if m.path != "/probe" {
		t.Fatalf("mallory got %s", m.path)
	}
	f.reply(mallory, m, "")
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
	allocation, status, err := allocateSocket(ctx, base, "startup0123456789", nil)
	if err != nil {
		return errors.New("allocate during startup: %d", status, err)
	}
	conn, res, err := openSocket(ctx, base, allocation)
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
	relayed, err := httpingressapi.NewClient(svc).ForHost(found[0].Address).RelayToSocket(ctx, "POST", "/during-startup", nil)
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
	writing, resume := holdAt(f.svc, checkpointSocketChunk)
	defer resume()

	// The writer holds the last chunk while the connection closes
	call := f.send(f.ctx, host, "/would-run", nil)
	receiveSocketFixture(t, f.ctx, writing)
	err := f.kill(id)
	if err != nil {
		t.Fatal(err)
	}
	result := receiveSocketFixture(t, f.ctx, call)
	if !isSocketGone(result.err) {
		t.Fatalf("call closed before its last chunk: %v", result.err)
	}

	// The call was reported as gone, so its request must not reach the client
	resume()
	time.Sleep(100 * time.Millisecond) // Time for the writer to write, were it to
	_, data, err := conn.Read(f.ctx)
	if err == nil {
		t.Fatalf("client's view of the close: %q, %v", data, err)
	}
}

// heldClientKey is the client whose upgrade holdUpgrade holds.
const heldClientKey = "held0123456789abc"

// holdUpgrade has a middleware hold the upgrade of one client after the rest of the chain.
func holdUpgrade(entered, release chan struct{}) func(svc *Service) {
	return func(svc *Service) {
		svc.Middleware().InsertBefore(WebSocketConnect, "HoldUpgrade", func(next connector.HTTPHandler) connector.HTTPHandler {
			return func(w http.ResponseWriter, r *http.Request) error {
				err := next(w, r)
				labels, ok := svc.sockets.allocated.Load(r.URL.Query().Get("alloc"))
				if ok && labels[labelClientKey] == heldClientKey {
					close(entered)
					<-release
				}
				return err // No trace
			}
		})
	}
}

// TestHTTPIngress_WebSocketRefusedByMiddleware checks that a middleware can refuse an upgrade, also after the rest of the chain, and
// that the allocation can then still open the connection.
func TestHTTPIngress_WebSocketRefusedByMiddleware(t *testing.T) {
	var admit atomic.Bool
	f := newDeployedSocketFixture(t, true, connector.TESTING, func(svc *Service) {
		svc.Middleware().InsertAfter(Enter, "Refuse", func(next connector.HTTPHandler) connector.HTTPHandler {
			return func(w http.ResponseWriter, r *http.Request) error {
				err := next(w, r)
				if r.URL.Path == socketConnectPath && !admit.Load() {
					w.WriteHeader(http.StatusTeapot)
				}
				return err // No trace
			}
		})
	})
	allocation, _, err := allocateSocket(f.ctx, f.base, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, res, err := openSocket(f.ctx, f.base, allocation)
	if err == nil || res == nil || res.StatusCode != http.StatusTeapot {
		t.Fatalf("upgrade: %v, %v", res, err)
	}
	admit.Store(true)
	conn, _, err := openSocket(f.ctx, f.base, allocation)
	if err != nil {
		t.Fatalf("upgrade with the allocation of the refused one: %v", err)
	}
	_ = conn.CloseNow()
}

func TestHTTPIngress_WebSocketDisabledDuringUpgrade(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	f := newDeployedSocketFixture(t, true, connector.TESTING, holdUpgrade(entered, release))
	allocation, _, err := allocateSocket(f.ctx, f.base, heldClientKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	dialed := make(chan *http.Response, 1)
	go func() {
		_, res, _ := openSocket(f.ctx, f.base, allocation)
		dialed <- res
	}()
	receiveSocketFixture(t, f.ctx, entered)

	// WebSockets turned off while the upgrade was in the middleware chain refuse it, since their drain could not see it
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
	f.reply(conn, got["/small"], "small")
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
	f.reply(conn, m, "after")
	f.requireResult(after, http.StatusOK, "after")
}

// TestHTTPIngress_WebSocketHeartbeatProgress checks that a connection is not pinged while there is more to write to it, nor for a
// while after, since a ping behind a full buffer would close it, and that chunks alone do not keep a client that is gone connected.
func TestHTTPIngress_WebSocketHeartbeatProgress(t *testing.T) {
	assert := testarossa.For(t)
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	f.readAddress(conn)
	s := f.socket(id)
	// event sends a request to the client, and returns the time before
	event := func() (since time.Time, call <-chan socketCallResult) {
		since = time.Now()
		call = f.send(f.ctx, host, "/progress", nil)
		f.waitUntil("a chunk was written", func() bool { return s.lastWrite.Load() > since.UnixNano() && !s.writing.Load() })
		return since, call
	}

	// The client does not read, so it would answer no ping
	since, call := event()
	s.writing.Store(true)
	for range 5 {
		assert.True(s.ping(100*time.Millisecond, since))
	}
	s.writing.Store(false)
	for range socketUnpingedMax {
		since, _ = event()
		pinged := time.Now()
		assert.True(s.ping(time.Second, since))
		assert.True(time.Since(pinged) < 500*time.Millisecond) // It was not pinged
	}

	// What comes from the client is a sign of life
	since = time.Now()
	m := f.read(conn)
	f.reply(conn, m, "ok")
	f.requireResult(call, 200, "ok")
	assert.True(s.ping(100*time.Millisecond, since))

	// It is gone, and gets an event in each interval
	last := call
	for range socketUnpingedMax {
		since, last = event()
		assert.True(s.ping(100*time.Millisecond, since))
	}
	since, _ = event()
	assert.False(s.ping(100*time.Millisecond, since))
	receiveSocketFixture(t, f.ctx, s.done)
	result := receiveSocketFixture(t, f.ctx, last)
	assert.Equal("severed", errors.FaultCode(result.err))
}

func TestHTTPIngress_WebSocketForcedCloseDuringHandshake(t *testing.T) {
	f := newSocketFixture(t, true)
	// The client never reads, so it never answers a close frame
	_, _, id := f.dial()
	s := f.socket(id)

	// A forced close, as at the drain's deadline, cuts short a close that waits on the client
	s.retire()
	f.waitUntil("the connection was closing", func() bool { return s.phase.Load() == phaseClosing })
	s.terminate("shutdown")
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
	allocation, _, err := allocateSocket(f.ctx, f.base, "panic0123456789a", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn, _, err := openSocket(f.ctx, f.base, allocation)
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
	drained := f.startShutdown()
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
	if err != nil || len(listed) != 1 || listed[0].Address != host || !listed[0].Draining {
		t.Fatalf("list during drain: %+v, %v", listed, err)
	}
	during := f.fireOnMessage(httpingressapi.Select("audience", "fixture"))
	m := f.read(conn)
	f.reply(conn, m, "taken")
	replies := repliesOf(t, during)
	if len(replies) != 1 || replies[host] != "taken" {
		t.Fatalf("event during the drain: %v", replies)
	}
	f.reply(conn, call, "done")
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
	s := f.socket(id)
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
	f.reply(conn, goaway, "")
	f.waitReplaced(s)
	s.giveUp()
	overlap := f.send(f.ctx, host, "/overlap", nil)
	n := f.read(conn)
	f.reply(conn, n, "overlap")
	f.requireResult(overlap, 200, "overlap")

	// Then it takes no new calls and is not listed, and stays open while a call is pending
	f.endOverlap(s)
	f.waitUntil("the connection was no longer listed", func() bool { return !f.isListed(id) })
	refused := receiveSocketFixture(t, f.ctx, f.send(f.ctx, host, "/after-overlap", nil))
	if !isSocketGone(refused.err) {
		t.Fatalf("call after the overlap: %v", refused.err)
	}
	f.reply(conn, m, "taken")
	f.requireResult(taken, 200, "taken")
	_, _, err = conn.Read(f.ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("client's view of the close once no call is pending: %v", err)
	}

	// A draining connection can be killed
	conn, _, id = f.dial()
	s = f.socket(id)
	s.drain()
	f.read(conn)
	err = f.kill(id)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = conn.Read(f.ctx)
	if err == nil || websocket.CloseStatus(err) != -1 {
		t.Fatalf("client's view of the kill: %v", err)
	}
}

// TestHTTPIngress_WebSocketNotReplaced checks that a draining connection whose client does not replace it in time is dropped, with
// its pending calls.
func TestHTTPIngress_WebSocketNotReplaced(t *testing.T) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	s := f.socket(id)
	s.drain()
	f.read(conn)
	pending := f.send(f.ctx, host, "/pending", nil)
	f.read(conn)
	s.timer.Reset(0) // Its time is up
	res := receiveSocketFixture(t, f.ctx, pending)
	if errors.FaultCode(res.err) != "severed" {
		t.Fatalf("pending call: %v", res.err)
	}
	_, _, err := conn.Read(f.ctx)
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

	allocation, _, err := allocateSocket(f.ctx, f.base, heldClientKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	dialed := make(chan *http.Response, 1)
	go func() {
		_, res, _ := openSocket(f.ctx, f.base, allocation)
		dialed <- res
	}()
	receiveSocketFixture(t, f.ctx, entered)
	drained := f.startShutdown()
	f.waitUntil("the drain started", f.svc.sockets.isStopping)

	// An upgrade that was in the middleware chain when the drain started is refused, not accepted and then closed
	close(release)
	res := receiveSocketFixture(t, f.ctx, dialed)
	if res == nil || res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("upgrade during drain: %v", res)
	}
	f.reply(conn, call, "done")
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
		f.reply(conn, message, "ok")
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
	if err != nil || len(listed) != 1 || listed[0].ID != id || listed[0].Address != host {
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
	f.reply(conn, n, "taken")
	f.requireResult(during, 200, "taken")
	f.reply(conn, m, "done")
	f.requireResult(call, 200, "done")
	s := f.socket(id)
	s.timer.Reset(0) // The client cannot open another connection, and its time to do so is up
	_, _, err = conn.Read(f.ctx)
	if err == nil || websocket.CloseStatus(err) != -1 {
		t.Fatalf("client's view of the drop after WebSockets were turned off: %v", err)
	}
	f.waitUntil("the connection was no longer listed", func() bool { return !f.isListed(id) })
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
	s := f.socket(id)
	f.reply(conn, goaway, "")
	f.endOverlap(s)
	_, _, err := conn.Read(f.ctx)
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
	gateway := newSocketGateway(t)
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
	// connect opens a connection of a client to a replica, with an allocation that another replica holds, and labels it
	connect := func(i int, clientKey string, tab string) *websocket.Conn {
		t.Helper()
		for {
			allocation, status, err := allocateSocket(ctx, bases[i], clientKey, nil)
			if err != nil {
				t.Fatalf("allocate at replica %d: %d, %v", i, status, err)
			}
			holder, _ := replicaOfAllocation(allocation)
			if holder == replicas[i].ID() {
				continue // Either replica makes the allocation
			}
			conn, res, err := openSocket(ctx, bases[i], allocation)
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
		hosts[i], ids[i] = found[0].Address, found[0].ID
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
		f.reply(conns[i], m, strconv.Itoa(i))
		f.requireResult(call, 200, strconv.Itoa(i))
	}

	// An event reaches the clients of every replica
	responses := gateway.Publish(ctx, pub.POST("https://chatroom.example:435/on-message"),
		httpingressapi.Select("audience", "two-replicas"),
	)
	want := map[string]string{}
	for i := range replicas {
		m := f.read(conns[i])
		f.reply(conns[i], m, strconv.Itoa(i))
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

// TestHTTPIngress_WebSocketForReplicasOnly checks that no other microservice can call the functions by which the replicas of the ingress
// work together.
func TestHTTPIngress_WebSocketForReplicasOnly(t *testing.T) {
	assert := testarossa.For(t)
	f := newSocketFixture(t, true)
	allocation, err := f.api.AllocateSocket(f.ctx, chatroomHost, "")
	assert.NoError(err)
	conn, address, id := f.dial()
	f.readAddress(conn)
	lobby := httpingressapi.SocketLabels{"room": "lobby"}

	_, err = f.api.ClaimSocket(f.ctx, allocation)
	assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	err = f.api.HandOverSocketLabels(f.ctx, address, address, httpingressapi.SocketLabels{"hostname": chatroomHost})
	assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	assert.Contains(err.Error(), "only a replica")
	err = f.api.InheritSocketLabels(f.ctx, address, lobby)
	assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	err = f.api.RelabelSockets(f.ctx, httpingressapi.SocketSelector{"hostname": chatroomHost}, "set", lobby)
	assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	assert.Nil(f.labelsOf(id)["room"])

	// The allocation is still good
	conn, _, err = openSocket(f.ctx, f.base, allocation)
	if assert.NoError(err) {
		f.readAddress(conn)
		conn.CloseNow()
	}
}
