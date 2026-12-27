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
	"maps"
	"net/http"
	"slices"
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
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
)

type socketFixture struct {
	t        *testing.T
	base     string
	svc      *Service
	api      httpingressapi.Client
	gateway  *connector.Connector
	ctx      context.Context
	shutdown func(context.Context) error
	opened   *sync.Map // The addresses that readAddress read, by connection
}

func newSocketFixture(t *testing.T, enabled bool) *socketFixture {
	t.Helper()
	return newDeployedSocketFixture(t, enabled, connector.TESTING)
}

func newDeployedSocketFixture(t *testing.T, enabled bool, deployment string, customize ...func(svc *Service)) *socketFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	const port = 22050 // Shared by the tests of the fixture, which do not run in parallel
	f := &socketFixture{
		t:       t,
		ctx:     ctx,
		base:    fmt.Sprintf("http://127.0.0.1:%d", port),
		svc:     NewService(),
		gateway: newSocketGateway(t),
		opened:  &sync.Map{},
	}
	f.api = httpingressapi.NewClient(f.gateway)
	if deployment == connector.TESTING { // The other deployments get their configs from the fixture's configurator
		for _, err := range []error{
			f.svc.SetPorts(httpingressapi.PortsStr(strconv.Itoa(port))),
			f.svc.SetWebSocketsEnabled(enabled),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range customize {
		c(f.svc)
	}
	err := f.gateway.Subscribe("Echo", func(w http.ResponseWriter, r *http.Request) error {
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
			"Ports":             strconv.Itoa(port),
			"AllowedHosts":      "localhost", // Some deployments require one
			"WebSocketsEnabled": strconv.FormatBool(enabled),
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

// chatroomHost is the host that the clients of the fixture act as.
const chatroomHost = "chatroom.example"

// newSocketGateway returns the microservice of the application, which accepts clients and labels their connections.
func newSocketGateway(t *testing.T) *connector.Connector {
	t.Helper()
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
	return gateway
}

// acceptSocket serves the function that accepts a client.
func acceptSocket(gateway *connector.Connector, w http.ResponseWriter, r *http.Request) error {
	allocation, err := httpingressapi.NewClient(gateway).AllocateSocket(r.Context(), chatroomHost)
	if err != nil {
		return errors.Trace(err)
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(map[string]string{"allocation": allocation})
}

// invalidSocketIDs cannot be the ID of a connection or of a replica, less its prefix, some of which would change the URL that they
// are made part of.
var invalidSocketIDs = []string{
	"", "@victim:666/admin?x=", "@victim/admin?x=", ":p@victim:666/a#", "x/y", "x?y", "x:666/y?", "\\@victim/", "{a}", "\n", "A_b",
}

// allocateSocket has the fixture at the base URL accept a client, and returns the allocation of its connection, or the status of a refusal.
func allocateSocket(ctx context.Context, base string, header http.Header) (allocation string, status int, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/socket.fixture/connect", strings.NewReader("{}"))
	if err != nil {
		return "", 0, errors.Trace(err)
	}
	maps.Copy(req.Header, header)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", 0, errors.Trace(err)
	}
	defer res.Body.Close()
	var out struct {
		Allocation string `json:"allocation"`
	}
	err = json.NewDecoder(res.Body).Decode(&out)
	return out.Allocation, res.StatusCode, errors.Trace(err)
}

// joinSocket serves the function that labels a connection with the tab that its client names.
func joinSocket(gateway *connector.Connector, w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Address string `json:"address"`
		Tab     string `json:"tab"`
	}
	err := json.NewDecoder(r.Body).Decode(&in)
	if err != nil {
		return errors.Trace(err)
	}
	err = httpingressapi.NewClient(gateway).LabelSocket(r.Context(), in.Address, httpingressapi.SocketLabels{"tab": in.Tab})
	return errors.Trace(err)
}

// socketConnectPath is where clients open their connections, though the ingress takes any path.
const socketConnectPath = "/sockets/connect"

// openSocket opens the connection of an allocation, at the ingress at the base URL.
func openSocket(ctx context.Context, base string, allocation string) (*websocket.Conn, *http.Response, error) {
	conn, res, err := websocket.Dial(ctx, base+socketConnectPath+"?alloc="+allocation, &websocket.DialOptions{
		Subprotocols: []string{webSocketProtocol},
	})
	if err == nil {
		conn.SetReadLimit(socketChunkBytes + socketHeaderLimit)
	}
	return conn, res, err
}

// connect opens a connection, and labels it as the application does.
func (f *socketFixture) connect(labels httpingressapi.SocketLabels) *websocket.Conn {
	f.t.Helper()
	allocation, status, err := allocateSocket(f.ctx, f.base, nil)
	if err != nil || allocation == "" {
		f.t.Fatalf("allocate: %d, %v", status, err)
	}
	conn, res, err := openSocket(f.ctx, f.base, allocation)
	if err != nil {
		f.t.Fatalf("upgrade: %v, response %v", err, res)
	}
	f.t.Cleanup(func() { conn.CloseNow() })
	if conn.Subprotocol() != webSocketProtocol {
		f.t.Fatalf("upgrade headers: %v", res.Header)
	}
	f.label(conn, labels)
	return conn
}

// label sets labels of a connection.
func (f *socketFixture) label(conn *websocket.Conn, labels httpingressapi.SocketLabels) {
	f.t.Helper()
	err := f.api.LabelSocket(f.ctx, f.readAddress(conn), labels)
	if err != nil {
		f.t.Fatal(err)
	}
}

// waitUntil waits until a condition holds, or fails the test, saying that it did not.
func (f *socketFixture) waitUntil(condition string, holds func() bool) {
	f.t.Helper()
	for !holds() {
		if f.ctx.Err() != nil {
			f.t.Fatalf("waited in vain until %s", condition)
		}
		time.Sleep(time.Millisecond)
	}
}

// socket returns an open connection to the ingress by its ID.
func (f *socketFixture) socket(id string) *socket {
	f.t.Helper()
	s, err := f.svc.sockets.find(id)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// waitReplaced waits until the client of a draining connection has replied to go-away.
func (f *socketFixture) waitReplaced(s *socket) {
	f.t.Helper()
	f.waitUntil("the connection was replaced", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		phase := s.phase.Load()
		return phase == phaseReplaced || phase == phaseRetired || s.reason == "replaced"
	})
}

// endOverlap waits until a draining connection is replaced, and ends the time that it still takes calls.
func (f *socketFixture) endOverlap(s *socket) {
	f.t.Helper()
	f.waitReplaced(s)
	s.timer.Reset(0)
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

// waitPending waits until the connection has the given number of calls pending.
func (f *socketFixture) waitPending(s *socket, count int) {
	f.t.Helper()
	f.waitUntil(fmt.Sprintf("%d calls were pending", count), func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.pending) == count
	})
}

// holdAt has an ingress wait at a checkpoint, from when it reaches it until it is resumed.
func holdAt(svc *Service, checkpoint string) (reached <-chan struct{}, resume func()) {
	reached = svc.seams.Waiter(checkpoint)
	svc.seams.Break(checkpoint)
	return reached, func() { svc.seams.Resume(checkpoint) }
}

// startShutdown shuts the application down in the background.
func (f *socketFixture) startShutdown() (done <-chan error) {
	result := make(chan error, 1)
	go func() { result <- f.shutdown(f.ctx) }()
	return result
}

// dial opens a connection, and returns its address and ID. It is the only one with its label named client.
func (f *socketFixture) dial() (conn *websocket.Conn, host string, id string) {
	f.t.Helper()
	conn = f.connect(httpingressapi.SocketLabels{"audience": "fixture", "client": rand.Text()})
	host = f.readAddress(conn)
	id, _, _ = strings.Cut(strings.TrimPrefix(host, "ext-"), ".")
	return conn, host, id
}

// dialHeld opens a connection as dial does, whose handshake a test holds before its client gets the address.
func (f *socketFixture) dialHeld() (conn *websocket.Conn, host string, id string) {
	f.t.Helper()
	allocation, _, err := allocateSocket(f.ctx, f.base, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	conn, _, err = openSocket(f.ctx, f.base, allocation)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { conn.CloseNow() })
	s := onlySocket(f.t, f.svc)
	err = f.api.LabelSocket(f.ctx, s.address, httpingressapi.SocketLabels{"audience": "fixture", "client": rand.Text()})
	if err != nil {
		f.t.Fatal(err)
	}
	return conn, s.address, s.id
}

type fixtureFrame struct {
	method string
	host   string
	path   string
	status int
	h      http.Header
	body   []byte
}

// readAddress returns the address of a connection, which is in the first message on it. It reads that once.
func (f *socketFixture) readAddress(conn *websocket.Conn) (address string) {
	f.t.Helper()
	known, ok := f.opened.Load(conn)
	if ok {
		return known.(string)
	}
	m := f.readAny(conn)
	var in struct {
		Address string `json:"address"`
	}
	err := json.Unmarshal(m.body, &in)
	if err != nil || m.method != "POST" || m.path != "/connected" || !strings.HasSuffix(m.host, ":888") {
		f.t.Fatalf("first message: %+v, %v", m, err)
	}
	f.opened.Store(conn, in.Address)
	return in.Address
}

// read reads the next message on a connection, after the one with its address.
func (f *socketFixture) read(conn *websocket.Conn) fixtureFrame {
	f.t.Helper()
	m := f.readAny(conn)
	if m.path == "/connected" {
		m = f.readAny(conn)
	}
	return m
}

func (f *socketFixture) readAny(conn *websocket.Conn) fixtureFrame {
	f.t.Helper()
	kind, wire, err := conn.Read(f.ctx)
	if err != nil || kind != websocket.MessageBinary {
		f.t.Fatalf("read socket frame: kind %v, error %v", kind, err)
	}
	out, err := parseFixtureFrame(wire)
	if err != nil {
		f.t.Fatalf("invalid HTTP frame %q: %v", wire[:min(200, len(wire))], err)
	}
	return out
}

func parseFixtureFrame(wire []byte) (out fixtureFrame, err error) {
	rd := bufio.NewReader(bytes.NewReader(wire))
	var reader io.Reader
	if bytes.HasPrefix(wire, []byte("HTTP/")) {
		res, err := http.ReadResponse(rd, nil)
		if err != nil {
			return out, errors.Trace(err)
		}
		out.status, out.h, reader = res.StatusCode, res.Header, res.Body
	} else {
		req, err := http.ReadRequest(rd)
		if err != nil {
			return out, errors.Trace(err)
		}
		out.method, out.host, out.path, out.h, reader = req.Method, req.Host, req.URL.RequestURI(), req.Header, req.Body
	}
	out.body, err = io.ReadAll(reader)
	if err != nil {
		return out, errors.Trace(err)
	}
	if rd.Buffered() != 0 || out.h.Get(frame.HeaderMsgId) == "" {
		return out, errors.New("stray bytes or no message ID")
	}
	return out, nil
}

func (f *socketFixture) write(conn *websocket.Conn, start, id string, h http.Header, body []byte) {
	f.t.Helper()
	if h == nil {
		h = make(http.Header)
	}
	h.Set(frame.HeaderMsgId, id)
	if _, ok := h[frame.HeaderOpCode]; !ok && strings.HasPrefix(start, "HTTP/") {
		h.Set(frame.HeaderOpCode, frame.OpCodeResponse)
	}
	if h.Get("Content-Length") == "" {
		h.Set("Content-Length", strconv.Itoa(len(body)))
	}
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

// reply replies to a request that a client got, such as to go-away once it has another connection.
func (f *socketFixture) reply(conn *websocket.Conn, request fixtureFrame, body string) {
	f.t.Helper()
	f.write(conn, "HTTP/1.1 200 OK", request.h.Get(frame.HeaderMsgId), nil, []byte(body))
}

type socketCallResult struct {
	res *http.Response
	err error
}

func (f *socketFixture) send(ctx context.Context, host, path string, data []byte) <-chan socketCallResult {
	return f.sendMethod(ctx, host, http.MethodPost, path, data)
}

func (f *socketFixture) sendMethod(ctx context.Context, host, method, path string, data []byte) <-chan socketCallResult {
	ch := make(chan socketCallResult, 1)
	go func() {
		res, err := f.api.ForHost(host).WithOptions(pub.Baggage("Fixture", "private")).RelayToSocket(ctx, method, path, data)
		ch <- socketCallResult{res, err}
	}()
	return ch
}

// findWebSockets finds the connections on every ingress replica whose labels match the selector.
func (f *socketFixture) findWebSockets(selector httpingressapi.SocketSelector) ([]httpingressapi.Socket, error) {
	var connections []httpingressapi.Socket
	for res := range httpingressapi.NewMulticastClient(f.gateway).FindSockets(f.ctx, selector) {
		listed, err := res.Get()
		if err != nil {
			return nil, err
		}
		connections = append(connections, listed...)
	}
	return connections, nil
}

// kill drops a connection of dial with KillSockets.
func (f *socketFixture) kill(id string) error {
	f.t.Helper()
	return f.api.KillSockets(f.ctx, httpingressapi.SocketSelector{"client": f.labelsOf(id)["client"]})
}

// isListed reports whether the catalog lists the connection, which it does until the connection takes no more calls.
func (f *socketFixture) isListed(id string) bool {
	f.t.Helper()
	listed, err := f.findWebSockets(httpingressapi.SocketSelector{"audience": "fixture"})
	if err != nil {
		f.t.Fatal(err)
	}
	return slices.ContainsFunc(listed, func(c httpingressapi.Socket) bool { return c.ID == id })
}

func (f *socketFixture) requireResult(ch <-chan socketCallResult, status int, body string) {
	f.t.Helper()
	result := receiveSocketFixture(f.t, f.ctx, ch)
	if result.err != nil {
		f.t.Fatal(result.err)
	}
	var actual []byte
	var err error
	if result.res.Body != nil {
		actual, err = io.ReadAll(result.res.Body)
	}
	if err != nil || result.res.StatusCode != status || string(actual) != body {
		f.t.Fatalf("reply: status %d, body %q, error %v", result.res.StatusCode, actual[:min(100, len(actual))], err)
	}
}
