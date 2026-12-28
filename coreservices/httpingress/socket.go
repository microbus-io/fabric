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
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/microbus-io/fabric/internal/utils"
)

// The phases of a connection, in order. It can skip some, such as when it drops, and never goes back.
const (
	phaseOpen     = iota
	phaseDraining // Its client was told to open another one, and has socketReplaceTimeout to do so. It still takes calls
	phaseReplaced // Its client has another one. It still takes calls, for socketOverlap
	phaseRetired  // It takes no new calls, and closes once none is pending
	phaseClosing  // It is closed, or about to be, and the calls that were pending have ended
)

// The reasons for which a connection closes
const (
	reasonClosed      = "closed"       // The client closed it, or it dropped
	reasonHeartbeat   = "heartbeat"    // The client did not answer a ping
	reasonKilled      = "killed"       // By KillSockets
	reasonNotReplaced = "not_replaced" // The client did not reply to go-away in time
	reasonReplaced    = "replaced"     // The client has another one
	reasonShutdown    = "shutdown"     // It was still open at the end of the drain
	reasonWriteFailed = "write_failed"
	reasonHandshake   = "handshake" // It never opened, so it is not counted
)

// socketCloseReasons are the reasons for which a connection that was open can end, as ClosedSockets counts them.
var socketCloseReasons = []string{
	reasonClosed, reasonHeartbeat, reasonKilled, reasonNotReplaced, reasonReplaced, reasonShutdown, reasonWriteFailed,
}

// socket is an upgraded WebSocket connection held by this ingress replica.
type socket struct {
	svc         *Service
	conn        *websocket.Conn // Set by attach once the handshake completes
	id          string
	address     string // ext-<id>.id-<ingress>.http.ingress.core, which addresses the connection on the bus
	hostname    string // That the client acts as
	sub         string // The subject of the actor to whom it was allocated, for whom alone it is labeled, or empty
	connectedAt time.Time
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	phase       atomic.Int32  // One of the phases. Changes under mu
	closed      chan struct{} // Closed when the phase is phaseClosing, ending the calls pending on the connection
	lastWrite   atomic.Int64  // When a chunk was last written to the client, in Unix nanoseconds
	lastRead    atomic.Int64  // When something was last read from the client, in Unix nanoseconds
	writing     atomic.Bool   // There is more to write to the client
	unpinged    int           // Pings in a row that were left out for a chunk that was written. Only pingLoop uses it

	// Guarded by the catalog's lock
	labels     map[string][]string
	version    int      // Counts the changes of the labels
	successors []string // The addresses of the connections that are taking its place, or that failed to
	labelsFrom string   // The ID of the replica that holds the connection whose labels it has, or is about to have

	mu       sync.Mutex
	reason   string      // Why it is closing
	goAwayID string      // The ID of the go-away request, once the connection drains
	timer    *time.Timer // Ends phaseDraining with giveUp, and phaseReplaced with retire
	wake     chan struct{}
	queue    list.List
	pending  map[string]*socketCall
}

// newSocket returns a connection of a client that acts as the hostname, which is yet to be cataloged and accepted.
func newSocket(svc *Service, hostname string, sub string) *socket {
	s := &socket{
		svc:         svc,
		hostname:    hostname,
		sub:         sub,
		connectedAt: time.Now().UTC(),
		done:        make(chan struct{}),
		closed:      make(chan struct{}),
		labels:      make(map[string][]string),
		wake:        make(chan struct{}, 1),
		pending:     make(map[string]*socketCall),
	}
	s.ctx, s.cancel = context.WithCancel(svc.Lifetime())
	s.assignID()
	return s
}

// assignID gives the connection an ID of its own, by which it is addressed, before anyone knows of it.
func (s *socket) assignID() {
	s.id = strings.ToLower(utils.RandomIdentifier(20))
	s.address = "ext-" + s.id + "." + s.svc.ID() + "." + s.svc.Hostname()
}

// attach gives the socket the connection that the handshake accepted. One that was dropped during the handshake is closed at once.
func (s *socket) attach(conn *websocket.Conn) {
	s.mu.Lock()
	s.conn = conn
	isDropped := s.ctx.Err() != nil
	s.mu.Unlock()
	if isDropped {
		_ = conn.CloseNow()
	}
}

// run serves the connection until it closes, then removes it from the catalog. It reads on the calling goroutine,
// and writes and pings on goroutines of its own.
func (s *socket) run() {
	lifetime := s.svc.socketLifetime()
	lifetime -= rand.N(lifetime/10 + 1) // So that connections opened together do not expire together
	expire := time.AfterFunc(lifetime, s.drain)
	defer expire.Stop()
	s.conn.SetReadLimit(-1) // The read loop holds a message to socketMessageLimit itself, and fails only the call of one over it
	var tasks sync.WaitGroup
	tasks.Go(s.writeLoop)
	tasks.Go(s.pingLoop)
	s.readLoop()
	s.terminate(reasonClosed)
	tasks.Wait()
	s.svc.sockets.remove(s)
	s.mu.Lock()
	reason := s.reason
	s.queue.Init()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()
	_ = s.svc.IncrementClosedSockets(s.svc.Lifetime(), 1, s.hostname, reason)
	close(s.done)
}

// drain posts go-away to the client on its control port, :888, so that it opens another connection. The connection takes calls
// until the client replies, which it does once it has the other one, and is dropped if it does not reply in time.
func (s *socket) drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase.Load() != phaseOpen {
		return
	}
	s.phase.Store(phaseDraining)
	s.goAwayID = utils.RandomIdentifier(22)
	// Written before the next chunk of any other message
	s.queue.PushFront(s.controlCall(s.goAwayID, "/go-away", nil))
	s.signal()
	s.timer = time.AfterFunc(socketReplaceTimeout, s.giveUp)
}

// giveUp drops a draining connection, unless its client replied to go-away.
func (s *socket) giveUp() {
	if s.phase.Load() == phaseDraining {
		s.terminate(reasonNotReplaced)
	}
}

// replaced is called when the client replies to go-away. The connection takes calls for a while longer.
func (s *socket) replaced() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase.Load() != phaseDraining {
		return
	}
	s.phase.Store(phaseReplaced)
	s.timer.Stop()
	s.timer = time.AfterFunc(socketOverlap, s.retire)
}

// retire has the connection take no new calls, and the writer close it once none is pending.
func (s *socket) retire() {
	s.mu.Lock()
	if s.phase.Load() < phaseRetired {
		s.phase.Store(phaseRetired)
	}
	s.mu.Unlock()
	s.signal()
}

// closeDrained closes the connection, which its client has replaced, with a close frame. It cancels the connection's context once the
// client answers with its own, or after the WebSocket library's timeout if it does not.
func (s *socket) closeDrained() {
	s.mu.Lock()
	ok := s.beginClosingLocked(reasonReplaced)
	s.mu.Unlock()
	if !ok {
		return
	}
	go func() {
		// The context is canceled only after the close frame is sent, as a canceled read would close the connection
		_ = s.conn.Close(websocket.StatusGoingAway, "replaced")
		s.cancel()
	}()
}

// terminate closes the connection at once, and records the reason it ended unless one was recorded already. It also
// cuts short the close that closeDrained began, as when the drain's deadline arrives.
func (s *socket) terminate(reason string) {
	s.mu.Lock()
	s.beginClosingLocked(reason)
	s.cancel()
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.CloseNow()
	}
}

// beginClosingLocked marks the connection as closing, which ends its pending calls and takes it out of the catalog's
// answers. It returns false if it was marked before, for the reason given then. The caller holds s.mu.
func (s *socket) beginClosingLocked(reason string) bool {
	if s.phase.Swap(phaseClosing) == phaseClosing {
		return false
	}
	s.reason = reason
	close(s.closed)
	return true
}

// pingLoop pings the client periodically until the connection closes or the client shows no sign of life.
func (s *socket) pingLoop() {
	periodic := time.NewTicker(s.svc.pingInterval)
	defer periodic.Stop()
	since := time.Now()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-periodic.C:
			pinged := time.Now()
			if !s.ping(socketPongTimeout, since) {
				return
			}
			since = pinged
		}
	}
}

// ping closes the connection unless something was read from the client since the given time, or the client answers a ping within the
// timeout. It leaves the ping out if a chunk was written since then, for as long as there is more to write, and otherwise twice in a
// row at most: a pong waits behind the data already on its way, and the library closes the connection when the write of a ping times
// out behind a full buffer. A chunk that was written does not prove that the client is there.
func (s *socket) ping(timeout time.Duration, since time.Time) bool {
	if s.lastRead.Load() > since.UnixNano() {
		s.unpinged = 0
		return true
	}
	if s.lastWrite.Load() > since.UnixNano() {
		if s.writing.Load() {
			return true
		}
		if s.unpinged < socketUnpingedMax {
			s.unpinged++
			return true
		}
	}
	s.unpinged = 0
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	err := s.conn.Ping(ctx)
	if err == nil {
		return true
	}
	s.terminate(reasonHeartbeat)
	return false
}

// socketCall is a request to the client, which is written one chunk at a time, and then awaits its reply. No one awaits that of a
// control request.
type socketCall struct {
	ctx     context.Context
	request *socketRequest

	// Used by the writer only
	written int // Chunks written, or being written
	count   int // Chunks in all, set before the first is written

	// Guarded by the lock of the connection
	sent   bool                  // The last chunk was written, or is being written
	defrag *httpx.DefragResponse // The reply being reassembled, if it comes in chunks
	res    *http.Response        // The reply
	err    error                 // Why there is none, or the error that the client replied with
	done   chan struct{}         // Closed once there is either
}

// newSocketCall returns a call that is yet to be queued.
func newSocketCall(ctx context.Context, id string, start string, header http.Header, body []byte) *socketCall {
	frame.Of(header).SetMessageID(id)
	return &socketCall{
		ctx: ctx,
		request: &socketRequest{
			start:  start,
			header: header,
			body:   body,
		},
		done: make(chan struct{}),
	}
}

// prepareChunk readies the call for its next chunk to be written. It fails if the request cannot be encoded.
func (c *socketCall) prepareChunk() (err error) {
	if c.written == 0 {
		deadline, ok := c.ctx.Deadline()
		if ok {
			frame.Of(c.request.header).SetTimeBudget(max(time.Until(deadline), time.Millisecond))
		}
		c.count, err = c.request.prepare()
		if err != nil {
			return errors.Trace(err)
		}
	}
	c.written++
	return nil
}

// assembleLocked collects the chunks of the reply to the call, and returns the reply once complete, or nil until then. The caller holds
// the lock of the connection.
func (c *socketCall) assembleLocked(reply *socketReply) (*http.Response, error) {
	if reply.count == 1 {
		return reply.response, nil
	}
	if c.defrag == nil {
		c.defrag = httpx.NewDefragResponse()
	}
	isComplete, err := c.defrag.Add(reply.response)
	if err != nil || !isComplete {
		return nil, errors.Trace(err)
	}
	res, err := c.defrag.Integrated()
	c.defrag = nil
	return res, errors.Trace(err)
}

// endLocked ends the call with a reply or an error, unless it has one already. The caller holds the lock of the connection.
func (c *socketCall) endLocked(res *http.Response, err error) {
	if c.res != nil || c.err != nil {
		return
	}
	c.res, c.err = res, err
	close(c.done)
}

// relay sends a request that came over the bus to the client, with the given path and body, and returns the reply as the
// caller is to get it.
func (s *socket) relay(ctx context.Context, r *http.Request, path string, body []byte) (*http.Response, error) {
	// Every replica gives an event the same ID, by which a client with connections to two of them knows the event again
	sender := frame.Of(r)
	hash := sha256.Sum256([]byte(sender.FromHost() + "\n" + sender.FromID() + "\n" + sender.MessageID()))
	id := base64.RawURLEncoding.EncodeToString(hash[:16])
	res, err := s.request(ctx, id, r.Method, path, r.Header, body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if r.Method == http.MethodHead || res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotModified {
		// As the bus's own parser would, so that a caller gets the same reply in any deployment
		res.Body = http.NoBody
	}
	return res, nil
}

// request sends a request to the client and waits for its reply. A call that did not reach the client, because the
// connection is closed or retired, fails with socket_gone, one whose connection closes before the reply with severed,
// one whose context ends with a 504, and one that the client answers with an error with that error. The reply has the op
// code Nop if the client got a request with the same ID on another connection.
func (s *socket) request(
	ctx context.Context, id string, method string, path string, h http.Header, body []byte,
) (*http.Response, error) {
	headers := relayableHeaders(h)
	// The caller may have copied these from the request of its own user, who is not that of the client
	headers.Del("Authorization")
	headers.Del("Cookie")
	headers.Set("Host", s.id)
	call := newSocketCall(ctx, id, method+" "+path+" HTTP/1.1", headers, body)
	s.mu.Lock()
	if s.phase.Load() >= phaseRetired {
		s.mu.Unlock()
		return nil, errSocketGone(s.id)
	}
	s.queue.PushBack(call)
	s.pending[id] = call
	s.mu.Unlock()
	s.signal()

	select {
	case <-call.done:
	case <-s.closed:
	case <-ctx.Done():
	}
	s.mu.Lock()
	delete(s.pending, id)
	res, err, sent := call.res, call.err, call.sent
	s.mu.Unlock()
	s.signal()
	switch {
	case res != nil || err != nil:
		return res, err // No trace
	case ctx.Err() != nil:
		return nil, errors.New("timeout", http.StatusGatewayTimeout, "conn", s.id)
	case sent:
		// The whole request was written, so the client may have run it
		return nil, errors.New("the WebSocket connection closed before the client replied",
			http.StatusGone,
			"[severed]",
			"conn", s.id,
		)
	default:
		return nil, errSocketGone(s.id)
	}
}

// controlCall returns a request to the control port of the client, :888, with a body in JSON, if any.
func (s *socket) controlCall(id string, path string, body []byte) *socketCall {
	h := make(http.Header)
	h.Set("Host", s.id+":888")
	if len(body) > 0 {
		h.Set("Content-Type", "application/json")
	}
	return newSocketCall(s.ctx, id, "POST "+path+" HTTP/1.1", h, body)
}

// signal wakes the writer, without blocking.
func (s *socket) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// writeLoop writes the address of the connection to the client, and then the queued calls a chunk at a time, rotating among
// them so that a large one does not hold up the others. It closes a retired connection once nothing remains to write or await.
func (s *socket) writeLoop() {
	if !s.writeConnected() { // Not queued, since a go-away goes to the front of the queue
		return
	}
	for s.ctx.Err() == nil {
		s.mu.Lock()
		call := s.nextCallLocked()
		s.writing.Store(call != nil)
		isDrained := call == nil && s.phase.Load() == phaseRetired && len(s.pending) == 0
		s.mu.Unlock()
		if isDrained {
			s.closeDrained()
			return
		}
		if call == nil {
			select {
			case <-s.wake:
			case <-s.ctx.Done():
			}
			continue
		}
		if !s.writeChunk(call) {
			return
		}
		if call.written < call.count {
			s.mu.Lock()
			s.queue.PushBack(call)
			s.mu.Unlock()
		}
	}
}

// writeConnected posts the address of the connection to the client, with whether it has the labels of the connection that it replaces,
// and reports whether it succeeded.
func (s *socket) writeConnected() bool {
	body, _ := json.Marshal(map[string]any{
		"address":      s.address,
		"hasTakenOver": s.svc.sockets.hasTakenOver(s),
	})
	call := s.controlCall(utils.RandomIdentifier(22), "/connected", body)
	err := call.prepareChunk()
	if err != nil {
		s.terminate(reasonWriteFailed)
		return false
	}
	return s.writeChunk(call)
}

// nextCallLocked takes the call whose next chunk is to be written off the queue, or returns nil if there is none. It drops those
// that no one awaits any more, and fails those that cannot be encoded. The caller holds s.mu.
func (s *socket) nextCallLocked() *socketCall {
	for s.queue.Len() > 0 {
		call := s.queue.Remove(s.queue.Front()).(*socketCall)
		if call.ctx.Err() != nil {
			continue
		}
		err := call.prepareChunk()
		if err != nil {
			call.endLocked(nil, errors.Trace(err))
			continue
		}
		return call
	}
	return nil
}

// writeChunk encodes and writes a chunk of a call that is ready for it, and reports whether it succeeded, closing the
// connection if not. A call counts as sent from the attempt to write its last chunk on.
func (s *socket) writeChunk(call *socketCall) bool {
	block, err := call.request.encode(call.written)
	if err != nil {
		s.terminate(reasonWriteFailed)
		return false
	}
	defer mem.Free(block)
	s.svc.seams.Checkpoint(s.ctx, checkpointSocketChunk)
	// Under the lock that marks the connection closing, so a call that its close reported as gone is never written
	s.mu.Lock()
	closing := s.phase.Load() == phaseClosing
	if !closing && call.written == call.count {
		call.sent = true // Before the write, since the client may reply before the write returns
	}
	s.mu.Unlock()
	if closing {
		return false
	}
	err = s.conn.Write(s.ctx, websocket.MessageBinary, *block)
	if err != nil {
		s.terminate(reasonWriteFailed)
		return false
	}
	s.lastWrite.Store(time.Now().UnixNano())
	return true
}

// readLoop reads the client's replies until the connection closes. It drops any message that is not a reply to a
// pending call, since a reply can arrive after its call gave up.
func (s *socket) readLoop() {
	for {
		kind, reader, err := s.conn.Reader(s.ctx)
		if err != nil {
			return
		}
		s.lastRead.Store(time.Now().UnixNano())
		data, err := io.ReadAll(io.LimitReader(reader, socketMessageLimit+1))
		if err != nil {
			return
		}
		err = s.receive(kind, data)
		if err != nil {
			s.svc.LogDebug(s.ctx, "Dropped a message of a WebSocket client",
				"conn", s.id,
				"error", err,
			)
		}
		if len(data) > socketMessageLimit {
			// The rest is discarded rather than held, so that the limit bounds the memory of a message
			_, err = io.Copy(io.Discard, reader)
			if err != nil {
				return
			}
		}
	}
}

// receive handles a message of the client, of which it is given the start alone if it is over socketMessageLimit. It returns an error
// if it is not a reply to go-away, or to a pending call that was sent in full.
func (s *socket) receive(kind websocket.MessageType, data []byte) error {
	if kind != websocket.MessageBinary {
		return errors.New("not a binary message")
	}
	reply, err := parseSocketReply(data)
	if err != nil {
		return errors.Trace(err)
	}
	s.mu.Lock()
	isGoAwayReply := reply.id == s.goAwayID && frame.Of(reply.response).OpCode() == frame.OpCodeResponse
	call := s.pending[reply.id]
	isAwaited := call != nil && call.sent && s.phase.Load() != phaseClosing
	s.mu.Unlock()
	switch {
	case len(data) > socketMessageLimit:
		// The call fails at once, whenever the message ends, and no other call on the connection does
		if isAwaited {
			s.endCall(call, nil, errors.New("the WebSocket client replied in a message over %d bytes, rather than in chunks",
				socketMessageLimit, http.StatusBadGateway, "conn", s.id,
			))
		}
		return errors.New("message over %d bytes", socketMessageLimit)
	case isGoAwayReply:
		s.replaced()
		return nil
	case !isAwaited:
		return errors.New("no call awaits the reply")
	}
	s.mu.Lock()
	res, err := call.assembleLocked(reply)
	s.mu.Unlock()
	if err != nil || res == nil {
		return errors.Trace(err)
	}
	res, err = socketResult(res)
	s.endCall(call, res, err)
	return nil
}

// endCall ends a call with a reply or an error, unless it has one already.
func (s *socket) endCall(call *socketCall, res *http.Response, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call.endLocked(res, err)
}
