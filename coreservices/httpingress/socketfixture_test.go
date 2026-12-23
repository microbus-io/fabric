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
	"github.com/microbus-io/fabric/internal/utils"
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
		gateway: connector.New("socket.fixture"),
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
	err := f.gateway.Subscribe("Connect", func(w http.ResponseWriter, r *http.Request) error {
		// Answers as a functional endpoint with a nonce input and nonceEcho and labels outputs would
		for _, name := range []string{"Connection", "Upgrade", "Sec-Websocket-Key", "Sec-Websocket-Version"} {
			if r.Header.Get(name) != "" {
				return errors.New("upgrade header '%s' reached the endpoint", name, http.StatusBadRequest)
			}
		}
		labels := httpingressapi.SocketLabels{"audience": "fixture"}
		tab := r.URL.Query().Get("tab")
		if tab != "" {
			labels["tab"] = []string{tab}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Client-Key", r.URL.Query().Get("clientKey")) // As the endpoint got it
		return json.NewEncoder(w).Encode(map[string]any{
			"nonceEcho": r.URL.Query().Get("nonce"),
			"labels":    labels,
		})
	}, sub.At("GET", "/connect"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = f.gateway.Subscribe("ConnectDeclined", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"labels": map[string]string{"audience": "fixture"},
		})
	}, sub.At("GET", "/connect-declined"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = f.gateway.Subscribe("ConnectWithHeaders", func(w http.ResponseWriter, r *http.Request) error {
		// Sets headers for the client beside those of the handshake and of the body
		w.Header().Set("Set-Cookie", "session=refreshed; Path=/; HttpOnly")
		w.Header().Set("X-Fixture", "kept")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Sec-WebSocket-Extensions", "x-bogus")
		w.Header().Set("Proxy-Authenticate", "Basic")
		w.Header().Set("Repr-Digest", "sha-256=:AAAA:")
		w.Header().Set("Etag", `"answer"`)
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"nonceEcho": r.URL.Query().Get("nonce"),
			"labels":    map[string]string{"audience": "fixture"},
		})
	}, sub.At("GET", "/connect-headers"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = f.gateway.Subscribe("Reflect", func(w http.ResponseWriter, r *http.Request) error {
		// Serves content the client chose, as a file download or a document store does
		w.Header().Set("Content-Type", "text/plain")
		_, err := w.Write([]byte(r.URL.Query().Get("content")))
		return err
	}, sub.At("GET", "/reflect"), sub.Web())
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

// isSocketGone reports whether the error is of a call that did not reach the client.
func isSocketGone(err error) bool {
	return errors.StatusCode(err) == http.StatusGone && errors.FaultCode(err) == "websocket_gone"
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
func (f *socketFixture) waitPending(id string, count int) {
	f.t.Helper()
	for {
		s, err := f.svc.socketPeer(id)
		if err != nil {
			f.t.Fatal(err)
		}
		s.mu.Lock()
		pending := len(s.pending)
		s.mu.Unlock()
		if pending == count {
			return
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-f.ctx.Done():
			f.t.Fatalf("pending calls = %d, want %d", pending, count)
		}
	}
}

// dial opens a connection and returns its host and ID, which it finds by a clientKey of its own, as a client that must be
// reached on one connection does.
func (f *socketFixture) dial() (conn *websocket.Conn, host string, id string) {
	f.t.Helper()
	conn, host, id, _ = f.dialClient(strings.ToLower(utils.RandomIdentifier(16)))
	return conn, host, id
}

// dialClient opens a connection with the client's key, and returns its host and ID, and the response to the upgrade.
func (f *socketFixture) dialClient(clientKey string) (conn *websocket.Conn, host string, id string, res *http.Response) {
	f.t.Helper()
	conn, res, err := websocket.Dial(f.ctx, f.base+"/socket.fixture/connect?clientKey="+clientKey, &websocket.DialOptions{
		Subprotocols: []string{webSocketProtocol},
	})
	if err != nil {
		f.t.Fatalf("upgrade: %v, response %v", err, res)
	}
	f.t.Cleanup(func() { conn.CloseNow() })
	conn.SetReadLimit(socketChunkBytes + socketHeaderLimit)
	if conn.Subprotocol() != webSocketProtocol {
		f.t.Fatalf("upgrade headers: %v", res.Header)
	}
	found, err := f.findWebSockets(httpingressapi.SocketSelector{"clientKey": clientKey})
	if err != nil || len(found) == 0 {
		f.t.Fatalf("connection with clientKey %s: %+v, %v", clientKey, found, err)
	}
	newest := slices.MaxFunc(found, func(a, b httpingressapi.Socket) int { return a.ConnectedAt.Compare(b.ConnectedAt) })
	return conn, newest.Host, newest.ID, res
}

type fixtureFrame struct {
	method string
	host   string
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

// closeConn closes a connection with CloseSockets, by its clientKey, which no other connection of the fixture has.
func (f *socketFixture) closeConn(id string) error {
	f.t.Helper()
	return f.api.CloseSockets(f.ctx, httpingressapi.SocketSelector{"clientKey": f.labelsOf(id)["clientKey"]})
}

// isListed reports whether the catalog lists the connection, which it does not once the connection drains or closes.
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
