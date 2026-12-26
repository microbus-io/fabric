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
	"io"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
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
	socketConnectPath      = "/sockets/connect" // Where a client opens the connection that its key reserves
	socketReserveTimeout   = 30 * time.Second   // How long a connection is reserved for
	socketReservedMax      = 64 << 10           // Connections that a replica reserves at a time, at most
	socketReplaceTimeout   = time.Minute        // How long a client has to replace a draining connection
	socketOverlap          = 2 * time.Second    // How long a connection takes calls once its client has replaced it
	socketLifetimeMin      = time.Minute        // The least lifetime of a connection outside LOCAL and TESTING
)

// The labels that the ingress gives a connection: the hostname that its client acts as, the key that the client gives, and the
// subject of the actor
const (
	labelHostname  = "hostname"
	labelClientKey = "clientKey"
	labelSub       = "sub"
)

// reservedLabels are the labels that an application cannot give.
var reservedLabels = []string{labelHostname, labelClientKey, labelSub}

// socketSubscriptions are the relay, the catalog and the reservations, which take calls from the start of OnStartup until the connections have
// drained in OnShutdown, since a connection is to be found and reached for as long as it takes calls.
var socketSubscriptions = []string{
	httpingressapi.ClaimSocket.Name,
	httpingressapi.HandOverSocket.Name,
	httpingressapi.InheritSocketLabels.Name,
	httpingressapi.RelabelSockets.Name,
	httpingressapi.CloseSuccessors.Name,
	httpingressapi.LabelSocket.Name,
	httpingressapi.RelayToSocket.Name,
	httpingressapi.FindSockets.Name,
	httpingressapi.AddSocketLabels.Name,
	httpingressapi.SetSocketLabels.Name,
	httpingressapi.RemoveSocketLabels.Name,
	httpingressapi.CloseSockets.Name,
}

// Seams for tests
const (
	checkpointListening        = "listening"        // OnStartup, once the listeners are open
	checkpointSocketTakeOver   = "socketTakeOver"   // takeOver, before it asks for the labels of the connection to replace
	checkpointSocketHandOver   = "socketHandOver"   // HandOverSocket, once the successor has the labels, before it checks that they did not change
	checkpointSocketTookOver   = "socketTookOver"   // takeOver, once the handover succeeded or failed, before the connection is cataloged
	checkpointSocketAccepted   = "socketAccepted"   // serveWebSocket, after Accept sent the 101, before the connection is attached
	checkpointSocketEvent      = "socketEvent"      // relayEvent, before it picks the clients of the event
	checkpointSocketChunk      = "socketChunk"      // writeChunk, before a chunk is marked sent and written
	checkpointSocketCloseFrame = "socketCloseFrame" // closeGracefully, before the close frame is sent
	faultPanicAfterAccept      = "panicAfterAccept"
	faultPanicTookOver         = "panicTookOver"  // takeOver, before the connection is cataloged
	faultHandOverAnswer        = "handOverAnswer" // HandOverSocket fails at the end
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

// faultCodeSocketClosed tells the replica of a successor that the application closed the connection, which is not to be replaced.
const faultCodeSocketClosed = "socket_closed"

// isSocketGone reports whether a call did not reach the client, because its connection is closed or closing.
func isSocketGone(err error) bool {
	return errors.StatusCode(err) == http.StatusGone && errors.FaultCode(err) == "socket_gone"
}

// socketWrite is a message queued for the client, written one chunk at a time.
type socketWrite struct {
	msg   *socketMessage
	ctx   context.Context
	call  *socketCall
	index int // Chunks written
	count int // Chunks in all, set when the message is prepared before its first chunk
}

// socketKeyPattern is what a key that reserves a connection decodes to: a random part, and the ID of the replica that holds the
// reservation.
var socketKeyPattern = regexp.MustCompile(`^[a-z0-9]{32}\.(id-[a-z0-9]+)$`)

// newSocketKey returns a key that reserves a connection on the replica with the ID.
func newSocketKey(replicaID string) (socketKey string) {
	return base64.RawURLEncoding.EncodeToString([]byte(strings.ToLower(utils.RandomIdentifier(32)) + "." + replicaID))
}

// replicaOfSocketKey returns the ID of the replica that made the key.
func replicaOfSocketKey(socketKey string) (replicaID string, ok bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(socketKey)
	if err != nil {
		return "", false
	}
	match := socketKeyPattern.FindSubmatch(decoded)
	if match == nil {
		return "", false
	}
	return string(match[1]), true
}

// socketAddressPattern is what comes before the hostname of the ingress in the address of a connection: the ID of the connection,
// and that of the replica that holds it.
var socketAddressPattern = regexp.MustCompile(`^ext-([a-z0-9]+)\.(id-[a-z0-9]+)$`)

// parseSocketAddress returns the ID of the connection at the address, and that of the replica that holds it.
func (svc *Service) parseSocketAddress(address string) (conn string, replicaID string, ok bool) {
	prefix, ok := strings.CutSuffix(address, "."+svc.Hostname())
	if !ok {
		return "", "", false
	}
	match := socketAddressPattern.FindStringSubmatch(prefix)
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}

// ownSocket returns the ID of the connection at the address, which this replica is to hold, and the catalog to find it in.
func (svc *Service) ownSocket(address string) (conn string, catalog *socketCatalog, err error) {
	conn, replicaID, ok := svc.parseSocketAddress(address)
	if !ok || replicaID != svc.ID() {
		return "", nil, errors.New("not the address of a WebSocket connection to this replica", http.StatusBadRequest)
	}
	catalog = svc.sockets.Load()
	if catalog == nil {
		return "", nil, socketGone(conn)
	}
	return conn, catalog, nil
}

// socketUpgrade is what an upgrade gets at the end of the middleware chain, in place of the answer of a microservice.
type socketUpgrade struct {
	labels map[string][]string // Of the reserved connection, or nil if the upgrade is refused
}

// socketUpgradeKey is the key of the *socketUpgrade in the context of a request.
type socketUpgradeKey struct{}

// isSocketUpgrade reports whether r asks to open a WebSocket connection.
func isSocketUpgrade(r *http.Request) bool {
	return r.URL.Path == socketConnectPath && httpguts.HeaderValuesContainsToken(r.Header.Values("Upgrade"), "websocket")
}

// serveWebSocket runs an upgrade through the middleware chain, at the end of which it claims the connection that the key of the
// client reserves, and upgrades the connection. It returns the status code and the size of the body it wrote.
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
	catalog := svc.sockets.Load()
	if catalog == nil || catalog.isStopping() {
		return refuseUpgrade(w, http.StatusServiceUnavailable, "WebSocket connection unavailable")
	}

	// The middleware strips headers that websocket.Accept reads, so the chain gets a copy of the request, with a frame of its own
	upgrade := &socketUpgrade{}
	chained := r.Clone(context.WithValue(r.Context(), socketUpgradeKey{}, upgrade))
	chained = chained.WithContext(frame.ContextWithFrameOf(chained.Context(), chained))
	answer := httpx.NewResponseRecorder()
	err = svc.handler(answer, chained)
	if err != nil || upgrade.labels == nil || answer.StatusCode() != http.StatusOK { // A middleware can refuse it after the claim
		statusCode, bodyBytes = svc.writeRecorded(w, r, answer)
		return statusCode, bodyBytes, err // No trace
	}
	ctx, cancel := context.WithCancel(svc.Lifetime())
	socket := &socket{
		svc:         svc,
		catalog:     catalog,
		connectedAt: time.Now().UTC(),
		labels:      upgrade.labels,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		closed:      make(chan struct{}),
		wake:        make(chan struct{}, 1),
		pending:     make(map[string]*socketCall),
		expiry:      socketExpiry(svc.socketLifetime()),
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
	socket.name()
	replaced := r.URL.Query().Get("replaces")
	hasTakenOver := replaced != "" && socket.labels[labelClientKey] != nil && svc.takeOver(socket, replaced)
	// Cataloged before the client learns that the connection is open, so it can be found as soon as the client acts
	if !catalog.add(socket, hasTakenOver) {
		// The drain may have started since
		return refuseUpgrade(w, http.StatusServiceUnavailable, "WebSocket connection unavailable")
	}
	// WebSockets may have been turned off since, after the disable drained the catalog
	if !svc.WebSocketsEnabled() {
		return refuseUpgrade(w, http.StatusServiceUnavailable, "WebSocket connection unavailable")
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(socketHandshakeTimeout))
	conn, err = websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{webSocketProtocol},
		InsecureSkipVerify: true, // The key authorizes the client, whatever its origin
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

// claimUpgrade claims the connection that the key reserves, from the replica that holds the reservation.
func (svc *Service) claimUpgrade(ctx context.Context, upgrade *socketUpgrade, socketKey string) error {
	replicaID, ok := replicaOfSocketKey(socketKey)
	if !ok {
		return errors.New("invalid socket key", http.StatusBadRequest)
	}
	labels, err := httpingressapi.NewClient(svc).ForHost(replicaID+"."+svc.Hostname()).ClaimSocket(ctx, socketKey)
	if errors.FaultCode(err) == "undelivered" {
		return errSocketKeyNotFound() // The replica is gone, and the reservation with it
	}
	if err != nil {
		return errors.Trace(err)
	}
	upgrade.labels = socketLabelsOf(labels)
	return nil
}

// errSocketKeyNotFound is the error of a key that reserves no connection, such as one that was used or is too old.
func errSocketKeyNotFound() error {
	return errors.New("socket key not found", http.StatusNotFound)
}

// validClientKey reports whether the key that a client gives is 16 to 64 ASCII letters and digits.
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

// actorSubject returns the sub claim of the actor of the call, or "" if there is none, or it cannot be a label's value.
func actorSubject(ctx context.Context) string {
	var actor struct {
		Sub any `json:"sub"`
	}
	ok, err := frame.Of(ctx).ParseActor(&actor)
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

// checkReservedLabels returns an error if an application gives a label that the ingress sets itself.
func checkReservedLabels(labels httpingressapi.SocketLabels) error {
	for _, name := range reservedLabels {
		if _, ok := labels[name]; ok {
			return errors.New("the WebSocket label '%s' is set by the ingress", name, http.StatusBadRequest)
		}
	}
	return nil
}

// relabelSockets changes labels of the connections of this replica that match the selector. It has the replicas that hold the
// connections which are taking the place of some of its own do so too. They judge by the labels that those have by then.
func (svc *Service) relabelSockets(
	ctx context.Context, selector httpingressapi.SocketSelector, labels httpingressapi.SocketLabels, change string,
) error {
	err := checkReservedLabels(labels)
	if err != nil {
		return errors.Trace(err)
	}
	catalog := svc.sockets.Load()
	if catalog == nil {
		return nil
	}
	err = catalog.relabel(socketLabelsOf(selector), socketLabelsOf(labels), change, svc.ID(), false)
	if err != nil {
		return errors.Trace(err)
	}
	return errors.Trace(svc.atReplicasOf(ctx, catalog.successors(), func(ctx context.Context, replica string) error {
		return httpingressapi.NewClient(svc).ForHost(replica).RelabelSockets(ctx, selector, change, labels)
	}))
}

// atReplicasOf makes a call to the host of each other replica that holds a successor of a connection of this one.
func (svc *Service) atReplicasOf(
	ctx context.Context, successors []string, call func(ctx context.Context, replica string) error,
) error {
	var replicaIDs []string
	for _, successor := range successors {
		_, replicaID, _ := svc.parseSocketAddress(successor)
		if replicaID != svc.ID() && !slices.Contains(replicaIDs, replicaID) {
			replicaIDs = append(replicaIDs, replicaID)
		}
	}
	jobs := make([]func(ctx context.Context) error, len(replicaIDs))
	for i, replicaID := range replicaIDs {
		jobs[i] = func(ctx context.Context) error {
			err := call(ctx, replicaID+"."+svc.Hostname())
			if err != nil {
				return errors.New("a replica did not answer for the connections that take the place of others", http.StatusServiceUnavailable, err)
			}
			return nil
		}
	}
	return errors.Trace(svc.Parallel(ctx, jobs...))
}

// takeOver has a connection that is yet to be cataloged get the labels of the one that its client replaces, and reports whether it did.
// If it cannot have them, such as because that one is gone, it is to open without, and its client starts over.
func (svc *Service) takeOver(s *socket, replaced string) (ok bool) {
	_, replicaID, ok := svc.parseSocketAddress(replaced)
	if !ok {
		return false
	}
	owner := s.catalog.awaitLabels(s, replicaID)
	svc.seams.Checkpoint(s.ctx, checkpointSocketTakeOver)
	ctx, cancel := context.WithTimeout(s.ctx, socketHandshakeTimeout) // Not that of the request, which has headers of the client
	defer cancel()
	err := httpingressapi.NewClient(svc).ForHost(replicaID+"."+svc.Hostname()).HandOverSocket(ctx, replaced, s.host, owner)
	if err != nil {
		svc.LogInfo(s.ctx, "Replacing a WebSocket connection without its labels", "conn", s.id, "error", err)
	}
	if errors.FaultCode(err) == faultCodeSocketClosed {
		s.closeWith("closed_by_gateway", websocket.StatusNormalClosure) // As the client may not know yet
	}
	svc.seams.Checkpoint(s.ctx, checkpointSocketTookOver)
	if svc.seams.IsFault(faultPanicTookOver) {
		panic("injected before the connection is cataloged")
	}
	return err == nil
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

// socketPeer returns a connection of this replica by its ID.
func (svc *Service) socketPeer(conn string) (*socket, error) {
	catalog := svc.sockets.Load()
	if catalog == nil {
		return nil, socketNotFound(conn)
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

// relayEvent relays a request to each connection to this replica, for the host of the request, that its selector matches, and
// answers with the reply of each.
func (svc *Service) relayEvent(w http.ResponseWriter, r *http.Request, path string) error {
	selector, err := httpingressapi.SelectorOf(r)
	if err != nil {
		return errors.Trace(err)
	}
	answerer := w.(httpx.Answerer)
	answerer.AnswerNothing() // Unless a client replies, other than that it got the event on another connection
	svc.seams.Checkpoint(r.Context(), checkpointSocketEvent)
	catalog := svc.sockets.Load()
	if catalog == nil {
		return nil
	}
	selected := socketLabelsOf(selector)
	hostname, _, _ := strings.Cut(r.Host, ":")
	selected[labelHostname] = []string{strings.ToLower(hostname)} // Those that act as the host of the event
	sockets, err := catalog.matching(selected)
	if err != nil {
		return errors.Trace(err)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.Trace(err)
	}
	var answering sync.Mutex // The writer holds one answer at a time
	jobs := make([]func(ctx context.Context) error, len(sockets))
	for i, s := range sockets {
		jobs[i] = func(ctx context.Context) error {
			res, err := s.relay(ctx, r, path, body)
			if isSocketGone(err) {
				return nil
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
	}
	return svc.Parallel(r.Context(), jobs...)
}
