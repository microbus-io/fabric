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
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"golang.org/x/net/http/httpguts"
)

const (
	webSocketProtocol      = "microbus.v1"                        // Versioned subprotocol for HTTP messages over WebSocket
	socketChunkBytes       = 64 * 1024                            // Body bytes per WebSocket message that the ingress sends
	socketMessageLimit     = socketChunkBytes + socketHeaderLimit // Bytes of a WebSocket message that a client sends, at most
	socketPingInterval     = 30 * time.Second
	socketPongTimeout      = 10 * time.Second
	socketHandshakeTimeout = 10 * time.Second
	socketGoAwayGrace      = 4 * time.Second // How long a draining connection takes calls while its client reconnects
	socketLifetimeMin      = time.Minute     // The least lifetime of a connection outside LOCAL and TESTING
)

// The labels that the ingress gives a connection at the upgrade: the key that its client gives, and the subject of the actor
const (
	labelClientKey = "clientKey"
	labelSub       = "sub"
)

// socketSubscriptions are the relay and the catalog, which take calls from the start of OnStartup until the connections have
// drained in OnShutdown, since a connection is to be found and reached for as long as it takes calls.
var socketSubscriptions = []string{
	httpingressapi.RelayToSocket.Name,
	httpingressapi.FindSockets.Name,
	httpingressapi.AddSocketLabels.Name,
	httpingressapi.RemoveSocketLabels.Name,
	httpingressapi.CloseSockets.Name,
}

// Seams for tests
const (
	checkpointListening        = "listening"        // OnStartup, once the listeners are open
	checkpointSocketAccepted   = "socketAccepted"   // serveWebSocket, after Accept sent the 101, before the connection is attached
	checkpointSocketChunk      = "socketChunk"      // writeChunk, before a chunk is marked sent and written
	checkpointSocketCloseFrame = "socketCloseFrame" // closeGracefully, before the close frame is sent
	faultPanicAfterAccept      = "panicAfterAccept"
)

// socketCall is a request sent to the client that awaits its reply.
type socketCall struct {
	reply  chan *http.Response
	sent   bool                  // The last chunk was written to the socket
	err    error                 // The call failed before its first chunk was written, or the client replied with an error
	defrag *httpx.DefragResponse // The reply being reassembled, if it came in chunks
}

// socketGone is the error of a call that did not reach the client, because its connection is closed or closing.
func socketGone(conn string) error {
	return errors.New("the WebSocket connection is gone", http.StatusGone, "[socket_gone]", "conn", conn)
}

// isSocketGone reports whether a call did not reach the client, because its connection is closed or closing.
func isSocketGone(err error) bool {
	return errors.StatusCode(err) == http.StatusGone && errors.FaultCode(err) == "socket_gone"
}

// socketWrite is a message queued for the client, written one chunk at a time.
type socketWrite struct {
	msg    *socketMessage
	ctx    context.Context
	call   *socketCall
	goAway bool // The grace of the drain starts once it is written
	index  int  // Chunks written
	count  int  // Chunks in all, set when the message is prepared before its first chunk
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
			if strings.TrimSpace(token) == webSocketProtocol {
				protocolRequested = true
			}
		}
	}
	if !protocolRequested {
		return refuseUpgrade(w, http.StatusBadRequest, "WebSocket subprotocol required")
	}
	clientKey := ""
	for name, values := range r.URL.Query() {
		if strings.EqualFold(name, "nonce") {
			return refuseUpgrade(w, http.StatusBadRequest, "the nonce argument of a WebSocket upgrade is reserved")
		}
		if strings.EqualFold(name, labelClientKey) {
			if clientKey != "" || len(values) != 1 || !validClientKey(values[0]) {
				return refuseUpgrade(w, http.StatusBadRequest,
					"the clientKey argument of a WebSocket upgrade must be one of 16 to 64 letters and digits",
				)
			}
			clientKey = values[0]
		}
	}
	catalog := svc.sockets.Load()
	if catalog == nil || catalog.isStopping() {
		return refuseUpgrade(w, http.StatusServiceUnavailable, "WebSocket connection unavailable")
	}

	connID := strings.ToLower(utils.RandomIdentifier(20))
	host := "ext-" + connID + "." + svc.ID() + "." + svc.Hostname()
	if clientKey == "" {
		clientKey = connID // A client of its own
	}
	answer := httpx.NewResponseRecorder()
	labels, accepted, err := svc.callUpgradeEndpoint(answer, r, clientKey)
	if err != nil {
		statusCode, bodyBytes, _ = refuseUpgrade(w, errors.StatusCode(err), err.Error())
		return statusCode, bodyBytes, err // No trace
	}
	if !accepted {
		statusCode, bodyBytes = svc.writeRecorded(w, r, answer)
		return statusCode, bodyBytes, nil
	}
	ctx, stop := context.WithCancel(svc.Lifetime())
	socket := &socket{
		svc:         svc,
		catalog:     catalog,
		id:          connID,
		host:        host,
		connectedAt: time.Now().UTC(),
		labels:      labels,
		ctx:         ctx,
		cancel:      stop,
		done:        make(chan struct{}),
		closed:      make(chan struct{}),
		wake:        make(chan struct{}, 1),
		pending:     make(map[string]*socketCall),
		expiry:      socketExpiry(svc.socketLifetime()),
	}
	// Cataloged before the client learns that the connection is open, so it can be found as soon as the client acts
	if !catalog.add(socket) {
		stop()
		// The drain may have started while the upgrade endpoint was answering
		return refuseUpgrade(w, http.StatusServiceUnavailable, "WebSocket connection unavailable")
	}
	// Until run owns the connection, a handshake that fails or panics takes it out of the catalog
	var conn *websocket.Conn
	attached := false
	defer func() {
		if attached {
			return
		}
		socket.terminate("handshake")
		catalog.remove(socket)
		close(socket.done)
		if conn != nil {
			_ = conn.CloseNow()
		}
	}()
	// WebSockets may have been turned off while the upgrade endpoint was answering, after the disable drained the catalog
	if !svc.WebSocketsEnabled() {
		return refuseUpgrade(w, http.StatusServiceUnavailable, "WebSocket connection unavailable")
	}
	copyUpgradeHeaders(w.Header(), answer.Header())
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(socketHandshakeTimeout))
	conn, err = websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{webSocketProtocol},
		InsecureSkipVerify: true, // The WebSocket middleware checked the origin
	})
	if err != nil {
		// Accept has answered the client itself, which usually means the client left mid-handshake
		return http.StatusBadRequest, 0, nil
	}
	if svc.seams.IsFault(faultPanicAfterAccept) {
		panic("injected after the WebSocket upgrade was accepted")
	}
	svc.seams.Checkpoint(r.Context(), checkpointSocketAccepted)
	socket.attach(conn)
	attached = true
	go socket.run()
	return http.StatusSwitchingProtocols, 0, nil
}

// callUpgradeEndpoint calls the upgrade endpoint that the client dialed, through the middleware chain, with a fresh
// nonce argument and the client's key, and writes its answer to w. It reports whether the endpoint accepted the
// connection, by echoing the nonce, and the labels of the connection: those that the endpoint assigned, the client's key,
// and the subject of the actor. The answer of an endpoint that declines is for the client, as is.
func (svc *Service) callUpgradeEndpoint(
	w *httpx.ResponseRecorder, r *http.Request, clientKey string,
) (labels map[string][]string, accepted bool, err error) {
	ctx, cancel := context.WithTimeout(r.Context(), socketHandshakeTimeout)
	defer cancel()
	connect := r.Clone(ctx)
	nonce := utils.RandomIdentifier(32)
	query := connect.URL.Query()
	query.Set("nonce", nonce)
	for name := range query {
		if strings.EqualFold(name, labelClientKey) {
			query.Del(name)
		}
	}
	query.Set(labelClientKey, clientKey) // As the connection is labeled, whether the client gave it or not
	connect.URL.RawQuery = query.Encode()
	connect.RequestURI = connect.URL.RequestURI()
	// The frame must be the clone's, whose headers the middleware sanitizes, not the original's
	connect = connect.WithContext(frame.ContextWithFrameOf(connect.Context(), connect))
	connect.Header.Del("Accept-Encoding")
	err = svc.handler(w, connect)
	if err != nil {
		return nil, false, err // No trace
	}
	// The middleware chain logged what it answered, but not what the edge makes of the answer
	path := utils.TruncateString(r.URL.Path, 512)
	failed := func(err error) (map[string][]string, bool, error) {
		svc.LogError(r.Context(), "Upgrading to a WebSocket", "error", err, "path", path)
		return nil, false, err
	}
	if w.StatusCode() < http.StatusOK {
		return failed(errors.New("upgrade endpoint answered %d", w.StatusCode(), http.StatusBadGateway))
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
		NonceEcho string          `json:"nonceEcho"`
		Labels    json.RawMessage `json:"labels"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.NonceEcho != nonce {
		// Info, since a client sets it off by dialing any page, as with any request that it sends
		svc.LogInfo(r.Context(), "WebSocket upgrade not accepted",
			"path", path,
			"reason", "the answer of the endpoint does not echo the nonce",
		)
		return nil, false, nil
	}
	if ctx.Err() != nil {
		return failed(errors.New("WebSocket upgrade timed out", http.StatusGatewayTimeout))
	}
	var assigned httpingressapi.SocketLabels
	if len(answer.Labels) > 0 {
		err = json.Unmarshal(answer.Labels, &assigned)
		if err != nil {
			return failed(errors.New("invalid WebSocket labels", http.StatusBadGateway, "cause", err.Error()))
		}
	}
	for _, name := range []string{labelClientKey, labelSub} {
		if _, ok := assigned[name]; ok {
			return failed(errors.New("invalid WebSocket labels", http.StatusBadGateway,
				"cause", "the label '"+name+"' is set by the ingress",
			))
		}
	}
	labels = socketLabelsOf(assigned)
	labels[labelClientKey] = []string{clientKey}
	sub := actorSubject(connect)
	if sub != "" {
		labels[labelSub] = []string{sub}
	}
	return labels, true, nil
}

// validClientKey reports whether the key that a client gives at the upgrade is 16 to 64 ASCII letters and digits.
func validClientKey(key string) bool {
	if len(key) < 16 || len(key) > 64 {
		return false
	}
	for _, c := range key {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// actorSubject returns the sub claim of the actor that the middleware set on the request, or "" if there is none, or it
// cannot be a label's value.
func actorSubject(r *http.Request) string {
	var actor struct {
		Sub any `json:"sub"`
	}
	ok, err := frame.Of(r).ParseActor(&actor)
	if !ok || err != nil {
		return ""
	}
	sub, _ := actor.Sub.(string)
	if len(httpingressapi.SocketLabels{labelSub: sub}.Values(labelSub)) == 0 {
		return ""
	}
	return sub
}

// socketLabelsOf returns the values of each label as text, as validated input has them. An invalid value has none, so
// that a selector with one matches nothing.
func socketLabelsOf[M ~map[string]any](labels M) map[string][]string {
	result := make(map[string][]string, len(labels)+2)
	for name := range labels {
		result[name] = httpingressapi.SocketLabels(labels).Values(name)
	}
	return result
}

// relabelSockets adds labels to, or removes them from, the connections whose labels match the selector.
func (svc *Service) relabelSockets(selector httpingressapi.SocketSelector, labels httpingressapi.SocketLabels, add bool) error {
	for _, name := range []string{labelClientKey, labelSub} {
		if _, ok := labels[name]; ok {
			return errors.New("the WebSocket label '%s' is set by the ingress", name, http.StatusBadRequest)
		}
	}
	catalog := svc.sockets.Load()
	if catalog == nil {
		return nil
	}
	return errors.Trace(catalog.relabel(socketLabelsOf(selector), socketLabelsOf(labels), add))
}

// upgradeOmittedHeaders are the headers of the answer of the upgrade endpoint that the 101 leaves out, besides
// Sec-WebSocket-*: those of the handshake, which websocket.Accept sets, the hop-by-hop ones, and those of the body,
// which the edge reads and does not forward. The headers of the body are those that ErrorPrinter replaces.
var upgradeOmittedHeaders = map[string]bool{
	"Connection":          true,
	"Upgrade":             true,
	"Keep-Alive":          true,
	"Proxy-Connection":    true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Transfer-Encoding":   true,
	"Te":                  true,
	"Trailer":             true,
	"Content-Type":        true,
	"Content-Length":      true,
	"Content-Encoding":    true,
	"Content-Range":       true,
	"Content-Disposition": true,
	"Etag":                true,
	"Last-Modified":       true,
	"Content-Digest":      true,
	"Repr-Digest":         true,
	"Digest":              true,
	"Content-Md5":         true,
}

// copyUpgradeHeaders copies the headers of the answer of the upgrade endpoint, such as a cookie that a middleware
// refreshed, to the 101, other than upgradeOmittedHeaders and Sec-WebSocket-*.
func copyUpgradeHeaders(dst http.Header, answer http.Header) {
	for name, values := range answer {
		canonical := http.CanonicalHeaderKey(name)
		if upgradeOmittedHeaders[canonical] || strings.HasPrefix(canonical, "Sec-Websocket-") {
			continue
		}
		dst[canonical] = append(dst[canonical], values...)
	}
}

// socketOfHost returns the WebSocket connection that the ext- segment of a host names. Like routing, it reads only
// the segments with reserved prefixes that precede the hostname.
func socketOfHost(host string) (conn string, ok bool) {
	hostname, _, _ := strings.Cut(strings.ToLower(host), ":")
	for segment := range strings.SplitSeq(hostname, ".") {
		conn, ok := strings.CutPrefix(segment, "ext-")
		if ok {
			return conn, true
		}
		if !strings.HasPrefix(segment, "id-") && !strings.HasPrefix(segment, "loc-") {
			break
		}
	}
	return "", false
}

// socketExpiry returns how long a new connection stays open: the maximum lifetime, shortened by up to a tenth at random
// so that connections opened together do not expire together.
func socketExpiry(maxLifetime time.Duration) time.Duration {
	return maxLifetime - time.Duration(rand.Int64N(int64(maxLifetime)/10+1))
}

// socketLifetime returns the maximum lifetime of a new connection, at least a minute outside LOCAL and TESTING, where a
// shorter one is for trying out reconnects.
func (svc *Service) socketLifetime() time.Duration {
	lifetime := svc.WebSocketMaxLifetime()
	if svc.Deployment() == connector.LOCAL || svc.Deployment() == connector.TESTING {
		return lifetime
	}
	return max(lifetime, socketLifetimeMin)
}

// refuseUpgrade answers an upgrade with an error status and reports what it wrote.
func refuseUpgrade(w http.ResponseWriter, statusCode int, message string) (int, int, error) {
	http.Error(w, message, statusCode)
	return statusCode, len(message) + 1, nil // http.Error appends a newline
}

// socketCatalogFor returns the catalog of this replica.
func (svc *Service) socketCatalogFor(conn string) (*socketCatalog, error) {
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

// relayWebSocket relays a request to the connection that its host names, or to those that its selector matches.
func (svc *Service) relayWebSocket(w http.ResponseWriter, r *http.Request) error {
	path := r.URL.RequestURI()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return errors.New("invalid WebSocket request path", http.StatusBadRequest)
	}
	conn, ok := socketOfHost(r.Host)
	if !ok {
		return errors.Trace(svc.relayEvent(w, r, path))
	}
	s, err := svc.socketPeer(conn)
	if errors.StatusCode(err) == http.StatusNotFound {
		return socketGone(conn)
	}
	if err != nil {
		return errors.Trace(err)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.Trace(err)
	}
	res, err := s.relay(r.Context(), r, path, body)
	if err != nil {
		return errors.Trace(err)
	}
	return httpx.Copy(w, res)
}

// socketRequestID returns the ID of a request to a client, derived from the microservice that sent it and its message ID.
// Every replica gives an event the same ID, by which a client with connections to two of them knows the event again.
func socketRequestID(r *http.Request) string {
	frm := frame.Of(r)
	hash := sha256.Sum256([]byte(frm.FromHost() + "\n" + frm.FromID() + "\n" + frm.MessageID()))
	return base64.RawURLEncoding.EncodeToString(hash[:16])
}

// relayEvent relays a request to each client that has a connection to this replica that its selector matches, and answers
// with the reply of each.
func (svc *Service) relayEvent(w http.ResponseWriter, r *http.Request, path string) error {
	selector, err := httpingressapi.SelectorOf(r)
	if err != nil {
		return errors.Trace(err)
	}
	answerer := w.(httpx.Answerer)
	answerer.AnswerNothing() // Unless a client replies
	catalog := svc.sockets.Load()
	if catalog == nil {
		return nil
	}
	clients, err := catalog.clients(socketLabelsOf(selector))
	if err != nil {
		return errors.Trace(err)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.Trace(err)
	}
	var answering sync.Mutex // The writer holds one answer at a time
	jobs := make([]func(ctx context.Context) error, len(clients))
	for i, sockets := range clients {
		jobs[i] = func(ctx context.Context) error {
			for _, s := range sockets {
				res, err := s.relay(ctx, r, path, body)
				if isSocketGone(err) {
					continue // To an older connection of the client, if it has one
				}
				answering.Lock()
				defer answering.Unlock()
				if err == nil {
					err = httpx.Copy(w, res)
				}
				frame.Of(w).SetOnBehalfOf(s.host)
				// The caller learns of an answer that fails, and the others go on
				if err != nil {
					_ = answerer.AnswerError(err)
				} else {
					_ = answerer.Answer()
				}
				return nil
			}
			return nil
		}
	}
	return svc.Parallel(r.Context(), jobs...)
}
