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
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"golang.org/x/net/http/httpguts"
)

const (
	socketChunkBytes       = 64 * 1024 // Body bytes per WebSocket message
	socketPingInterval     = 30 * time.Second
	socketPongTimeout      = 10 * time.Second
	socketHandshakeTimeout = 10 * time.Second
	socketDrainTimeout     = 15 * time.Minute
	socketShutdownReserve  = 4 * time.Second // Part of the shutdown budget that the drain leaves to the rest
)

// socketSubscriptions are the manual subscriptions that stay on the bus until the drain completes.
var socketSubscriptions = []string{
	"WebSocketRequest", "ListWebSockets", "GetWebSocket", "UpdateWebSocketLabels", "CloseWebSocket",
}

// socketMetadataKey is the context key of socketMetadata.
type socketMetadataKey struct{}

// socketMetadata identifies the WebSocket connection that a request belongs to.
type socketMetadata struct {
	id string
}

// socketCall is a request sent to the client that awaits its reply.
type socketCall struct {
	reply chan *http.Response
	sent  bool // The last chunk was written to the socket
}

// socketAckTimeout is the error of a call to a client that did not complete, shaped as a bus ack timeout.
func socketAckTimeout(conn string) error {
	return errors.New("ack timeout: WebSocket %s", conn, http.StatusNotFound)
}

// socketWrite is a message queued for the client, written one chunk at a time.
type socketWrite struct {
	msg   *socketMessage
	ctx   context.Context
	call  *socketCall
	index int
}

// isSocketUpgrade reports whether r asks to upgrade to a WebSocket.
func isSocketUpgrade(r *http.Request) bool {
	return httpguts.HeaderValuesContainsToken(r.Header.Values("Upgrade"), "websocket")
}

// serveWebSocket runs an upgrade through the middleware chain to the upgrade endpoint and, if it accepts, upgrades the
// connection. It returns the status code and the size of the body it wrote.
func (svc *Service) serveWebSocket(w http.ResponseWriter, r *http.Request) (statusCode int, bodyBytes int, err error) {
	key, keyErr := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
	if r.Method != http.MethodGet || r.ProtoMajor != 1 || r.ProtoMinor != 1 ||
		!httpguts.HeaderValuesContainsToken(r.Header.Values("Connection"), "upgrade") ||
		r.Header.Get("Sec-WebSocket-Version") != "13" ||
		keyErr != nil || len(key) != 16 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return refuseUpgrade(w, http.StatusBadRequest, "invalid WebSocket upgrade")
	}
	protocolRequested := false
	for _, value := range r.Header.Values("Sec-WebSocket-Protocol") {
		for token := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(token) == httpingressapi.WebSocketProtocol {
				protocolRequested = true
			}
		}
	}
	if !protocolRequested {
		return refuseUpgrade(w, http.StatusBadRequest, "WebSocket subprotocol required")
	}
	catalog := svc.sockets.Load()
	if catalog == nil || catalog.isStopping() {
		return refuseUpgrade(w, http.StatusServiceUnavailable, "WebSocket connection unavailable")
	}

	connID := svc.ID() + "-" + randomSocketSuffix()
	answer := httpx.NewResponseRecorder()
	labels, accepted, err := svc.callUpgradeEndpoint(answer, r, connID)
	if err != nil {
		statusCode, bodyBytes, _ = refuseUpgrade(w, errors.StatusCode(err), err.Error())
		return statusCode, bodyBytes, err // No trace
	}
	if !accepted {
		_ = httpx.Copy(w, answer.Result())
		return answer.StatusCode(), answer.ContentLength(), nil
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(socketHandshakeTimeout))
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{httpingressapi.WebSocketProtocol},
		InsecureSkipVerify: true, // Origin was checked against ingress's credentialed CORS allowlist
	})
	if err != nil {
		// Accept has answered the client itself
		return http.StatusInternalServerError, 0, errors.Trace(err)
	}
	ctx, stop := context.WithCancel(svc.Lifetime())
	xForwardedHdr := make(http.Header)
	for name, values := range r.Header {
		if strings.HasPrefix(name, "X-Forwarded-") {
			xForwardedHdr[name] = slices.Clone(values)
		}
	}
	socket := &socket{
		svc:     svc,
		conn:    conn,
		catalog: catalog,
		info: httpingressapi.SocketConnection{
			ID:            connID,
			ConnectedAt:   time.Now().UTC(),
			RemoteAddress: r.RemoteAddr,
			Labels:        labels,
		},
		upgrade: &http.Request{
			Host:       r.Host,
			RemoteAddr: r.RemoteAddr,
			TLS:        r.TLS,
			Header:     xForwardedHdr,
		},
		ctx:     ctx,
		cancel:  stop,
		done:    make(chan struct{}),
		wake:    make(chan struct{}, 1),
		pending: make(map[string]*socketCall),
		inbound: make(map[string]bool),
	}
	if !catalog.add(socket) {
		socket.terminate("drain")
		return http.StatusSwitchingProtocols, 0, nil
	}
	go socket.run()
	return http.StatusSwitchingProtocols, 0, nil
}

// callUpgradeEndpoint calls the upgrade endpoint that the client dialed, through the middleware chain, and writes its
// answer to w. It reports whether the endpoint accepted the connection, and the labels it assigned. The answer of an
// endpoint that declines is for the client, as is.
func (svc *Service) callUpgradeEndpoint(w *httpx.ResponseRecorder, r *http.Request, connID string) (labels map[string][]string, accepted bool, err error) {
	ctx, cancel := context.WithTimeout(r.Context(), socketHandshakeTimeout)
	defer cancel()
	connect := r.Clone(context.WithValue(ctx, socketMetadataKey{}, &socketMetadata{id: connID}))
	// The frame must be the clone's, whose headers the middleware sanitizes, not the original's
	connect = connect.WithContext(frame.ContextWithFrameOf(connect.Context(), connect))
	connect.Header.Del("Accept-Encoding")
	err = svc.handler(w, connect)
	if err != nil {
		return nil, false, err // No trace
	}
	if w.StatusCode() < http.StatusOK {
		return nil, false, errors.New("upgrade endpoint answered %d", w.StatusCode(), http.StatusBadGateway)
	}
	res := w.Result()
	if res.StatusCode != http.StatusOK || res.Body == nil {
		return nil, false, nil
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, false, nil
	}
	var answer struct {
		AcceptWebSocket string            `json:"acceptWebSocket"`
		Labels          map[string]string `json:"labels"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.AcceptWebSocket != connID {
		return nil, false, nil
	}
	if ctx.Err() != nil {
		return nil, false, errors.New("WebSocket upgrade timed out", http.StatusGatewayTimeout)
	}
	labels = make(map[string][]string, len(answer.Labels))
	for name, value := range answer.Labels {
		labels[name] = []string{value}
	}
	if validateSocketLabels(labels) != nil {
		return nil, false, errors.New("invalid WebSocket labels", http.StatusBadGateway)
	}
	return labels, true, nil
}

// refuseUpgrade answers an upgrade with an error status and reports what it wrote.
func refuseUpgrade(w http.ResponseWriter, statusCode int, message string) (int, int, error) {
	http.Error(w, message, statusCode)
	return statusCode, len(message) + 1, nil // http.Error appends a newline
}

func randomSocketSuffix() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// socketCatalogFor returns the catalog of this replica, provided that this replica holds the connection.
func (svc *Service) socketCatalogFor(conn string) (*socketCatalog, error) {
	if !strings.HasPrefix(conn, svc.ID()+"-") {
		return nil, errors.New("WebSocket connection is held by another ingress replica",
			http.StatusMisdirectedRequest,
			"conn", conn,
		)
	}
	catalog := svc.sockets.Load()
	if catalog == nil {
		return nil, socketNotFound(conn)
	}
	return catalog, nil
}

func (svc *Service) socketPeer(conn string) (*socket, error) {
	catalog, err := svc.socketCatalogFor(conn)
	if err != nil {
		return nil, errors.Trace(err)
	}
	s, err := catalog.find(conn)
	return s, errors.Trace(err)
}

// socketDrainGrace is the drain's grace period, shortened to leave the rest of the shutdown its reserve.
func (svc *Service) socketDrainGrace(ctx context.Context) time.Duration {
	grace := socketDrainTimeout
	if deadline, ok := ctx.Deadline(); ok {
		grace = min(grace, time.Until(deadline)-socketShutdownReserve)
	}
	return max(grace, 0)
}

func (svc *Service) relayWebSocket(w http.ResponseWriter, r *http.Request) error {
	conn := r.PathValue("conn")
	s, err := svc.socketPeer(conn)
	if errors.StatusCode(err) == http.StatusNotFound {
		return socketAckTimeout(conn)
	}
	if err != nil {
		return errors.Trace(err)
	}
	_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	path = "/" + path
	u, err := url.ParseRequestURI(path)
	if err != nil || u.IsAbs() || strings.HasPrefix(path, "//") {
		return errors.New("invalid WebSocket request path", http.StatusBadRequest)
	}
	u.RawQuery = r.URL.RawQuery
	u.ForceQuery = r.URL.ForceQuery
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.Trace(err)
	}
	res, err := s.request(r.Context(), r.Method, u.RequestURI(), r.Header, body)
	if err != nil {
		return errors.Trace(err)
	}
	if r.Method == http.MethodHead {
		res.Body = http.NoBody
	}
	return httpx.Copy(w, res)
}
