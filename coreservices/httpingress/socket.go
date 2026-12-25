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
	"encoding/json"
	"io"
	"net/http"
	"strconv"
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

// passedChange is a change of labels that was passed on to a connection from the one that it replaces.
type passedChange struct {
	labels map[string][]string
	change string
}

// socket is an upgraded WebSocket connection held by this ingress replica.
type socket struct {
	svc         *Service
	conn        *websocket.Conn // Set by attach once the handshake completes
	catalog     *socketCatalog
	id          string
	host        string // ext-<id>.id-<ingress>.http.ingress.core, which addresses the connection on the bus
	connectedAt time.Time
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	closing     atomic.Bool   // A close has begun, so the catalog no longer reports the connection
	closed      chan struct{} // Closed when a close begins, ending the calls pending on the connection
	lastWrite   atomic.Int64  // When a chunk was last written to the client, in Unix nanoseconds
	expiry      time.Duration // How long the connection stays open before it drains

	// Guarded by the catalog's lock
	labels       map[string][]string
	isIntroduced bool           // The client was told of its labels, and is told of each change
	successor    string         // The address of the connection that is taking its place, or that failed to
	isInheriting bool           // It is about to get the labels of the connection that it replaces
	hasInherited bool           // It got them
	passedOn     []passedChange // The changes that came from there before

	closeStatus websocket.StatusCode // The status of a deliberate close, set with reason under mu

	mu          sync.Mutex
	reason      string
	goAwayID    string      // The ID of the go-away request, once the connection drains
	drainTimer  *time.Timer // Drops a draining connection that its client does not replace
	retireTimer *time.Timer // Retires one that its client replaced, or nil until it does
	retired     bool        // The connection takes no new calls, and closes once none is pending
	wake        chan struct{}
	queue       list.List
	pending     map[string]*socketCall
}

// terminate closes the connection at once, and records the reason it ended unless one was recorded already. It also
// cuts short a deliberate close that closeWith began, as when the drain's deadline arrives.
func (s *socket) terminate(reason string) {
	s.mu.Lock()
	if s.reason == "" {
		s.reason = reason
	}
	s.beginClosingLocked()
	s.cancel()
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.CloseNow()
	}
}

// closeWith closes the connection with a close frame of the given status, telling the client that the close is
// deliberate, and records the reason. Only the first reason is kept. A connection not yet attached is closed so once
// it is.
func (s *socket) closeWith(reason string, status websocket.StatusCode) {
	s.mu.Lock()
	if s.reason != "" {
		s.mu.Unlock()
		return
	}
	s.reason = reason
	s.closeStatus = status
	s.beginClosingLocked()
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		s.closeGracefully(conn, status, reason)
	}
}

// beginClosingLocked marks the connection as closing, which ends its pending calls and takes it out of the catalog's
// answers. The caller holds s.mu.
func (s *socket) beginClosingLocked() {
	if !s.closing.Swap(true) {
		close(s.closed)
	}
}

// closeGracefully sends the close frame in the background, and cancels the connection's context once the client
// answers with its own, or after the WebSocket library's timeout if it does not.
func (s *socket) closeGracefully(conn *websocket.Conn, status websocket.StatusCode, reason string) {
	go func() {
		s.svc.seams.Checkpoint(s.ctx, checkpointSocketCloseFrame)
		// The context is canceled only after the close frame is sent, as a canceled read would close the connection
		_ = conn.Close(status, reason)
		s.cancel()
	}()
}

// attach gives the socket the connection that the handshake accepted. A connection closed during the handshake is
// closed as it was asked to be: with its close frame if closeWith asked, or at once if terminate did.
func (s *socket) attach(conn *websocket.Conn) {
	s.mu.Lock()
	s.conn = conn
	reason, status, forced := s.reason, s.closeStatus, s.ctx.Err() != nil
	s.mu.Unlock()
	switch {
	case forced:
		_ = conn.CloseNow()
	case status != 0:
		s.closeGracefully(conn, status, reason)
	}
}

// signal wakes the writer, without blocking.
func (s *socket) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// controlRequest returns a request to the control port of the client, :888, with a body in JSON, if any.
func (s *socket) controlRequest(id string, path string, body []byte) *socketWrite {
	h := make(http.Header)
	h.Set("Host", s.id+":888")
	if len(body) > 0 {
		h.Set("Content-Type", "application/json")
	}
	frame.Of(h).SetMessageID(id)
	return &socketWrite{
		msg: &socketMessage{
			start:  "POST " + path + " HTTP/1.1",
			header: h,
			body:   body,
		},
		ctx: s.ctx,
	}
}

// postLabels posts the labels of the connection that the client is told of, after what is queued already.
func (s *socket) postLabels(labels map[string][]string) {
	body, _ := json.Marshal(map[string]any{"labels": labels})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enqueueLocked(s.controlRequest(utils.RandomIdentifier(22), "/labels", body))
}

// drain posts go-away to the client on its control port, :888, so that it opens another connection. The connection takes calls
// until the client replies, which it does once it has the other one, and is dropped if it does not reply in time.
func (s *socket) drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.goAwayID != "" || s.reason != "" {
		return
	}
	s.goAwayID = utils.RandomIdentifier(22)
	// Written before the next chunk of any other message
	s.queue.PushFront(s.controlRequest(s.goAwayID, "/go-away", nil))
	s.signal()
	s.drainTimer = time.AfterFunc(socketReplaceTimeout, s.giveUp)
}

// giveUp drops a draining connection, unless its client replied to go-away.
func (s *socket) giveUp() {
	if !s.isReplaced() {
		s.terminate("not_replaced")
	}
}

// replaced is called when the client replies to go-away. The connection takes calls for a while longer.
func (s *socket) replaced() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retireTimer != nil {
		return
	}
	s.drainTimer.Stop()
	s.retireTimer = time.AfterFunc(socketOverlap, s.retire)
}

// isReplaced reports whether the client of a draining connection has another one.
func (s *socket) isReplaced() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retireTimer != nil
}

// isRetired reports whether the connection takes no new calls, since its client has another one.
func (s *socket) isRetired() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retired
}

// retire has the connection take no new calls, and the writer close it once none is pending.
func (s *socket) retire() {
	s.mu.Lock()
	s.retired = true
	s.mu.Unlock()
	s.signal()
}

// run serves the connection until it closes, then removes it from the catalog. It reads on the calling goroutine,
// and writes and pings on goroutines of its own.
func (s *socket) run() {
	expire := time.AfterFunc(s.expiry, s.drain)
	defer expire.Stop()
	s.conn.SetReadLimit(-1) // The read loop holds a message to socketMessageLimit itself, and fails only the call of one over it
	var tasks sync.WaitGroup
	tasks.Go(s.writeLoop)
	tasks.Go(s.pingLoop)
	s.readLoop()
	s.terminate("closed")
	tasks.Wait()
	s.catalog.remove(s)
	s.mu.Lock()
	s.queue.Init()
	for _, timer := range []*time.Timer{s.drainTimer, s.retireTimer} {
		if timer != nil {
			timer.Stop()
		}
	}
	s.mu.Unlock()
	close(s.done)
}

// pingLoop pings the client periodically until the connection closes or the client shows no sign of life.
func (s *socket) pingLoop() {
	periodic := time.NewTicker(socketPingInterval)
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

// ping closes the connection unless a chunk was written to it since the given time, or the client answers a ping within the
// timeout. A chunk written is a sign of life, and it is not pinged then: a pong waits behind the data already on its way, and the
// library closes the connection when the write of a ping times out behind a full buffer.
func (s *socket) ping(timeout time.Duration, since time.Time) bool {
	if s.lastWrite.Load() > since.UnixNano() {
		return true
	}
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	err := s.conn.Ping(ctx)
	if err == nil {
		return true
	}
	s.terminate("heartbeat")
	return false
}

// enqueueLocked queues a message for the writer. The caller holds s.mu.
func (s *socket) enqueueLocked(job *socketWrite) {
	s.queue.PushBack(job)
	s.signal()
}

// writeConnected posts the address of the connection to the client, with its labels if it has those of the connection that it
// replaces, and reports whether it succeeded.
func (s *socket) writeConnected() bool {
	in := map[string]any{"address": s.host}
	labels, isSuccessor := s.catalog.introduce(s)
	if isSuccessor {
		in["labels"] = labels
	}
	body, _ := json.Marshal(in)
	job := s.controlRequest(utils.RandomIdentifier(22), "/connected", body)
	count, err := job.msg.prepare()
	if err != nil {
		s.terminate("write_failed")
		return false
	}
	job.count = count
	for job.index < job.count {
		job.index++
		if !s.writeChunk(job) {
			return false
		}
	}
	return true
}

// writeLoop writes the address of the connection to the client, and then the queued messages a chunk at a time, rotating among
// them so that a large message does not hold up the others. A control request does not take turns, so that the client gets the last of
// its labels last. It closes a retired connection once nothing remains to write or await.
func (s *socket) writeLoop() {
	if !s.writeConnected() { // Not queued, since a go-away goes to the front of the queue
		return
	}
	// A closing connection writes nothing more, not even a queued chunk after its close frame
	for s.ctx.Err() == nil && !s.closing.Load() {
		s.mu.Lock()
		head := s.queue.Front()
		if head == nil {
			drained := s.retired && len(s.pending) == 0
			s.mu.Unlock()
			if drained {
				s.closeWith("drain", websocket.StatusGoingAway)
				return
			}
			select {
			case <-s.wake:
			case <-s.ctx.Done():
			}
			continue
		}
		job := s.queue.Remove(head).(*socketWrite)
		if job.ctx.Err() != nil {
			s.mu.Unlock()
			continue
		}
		if job.index == 0 {
			if job.call != nil {
				if deadline, ok := job.ctx.Deadline(); ok {
					frame.Of(job.msg.header).SetTimeBudget(max(time.Until(deadline), time.Millisecond))
				}
			}
			// A message that cannot be encoded fails its own exchange, not the socket
			count, err := job.msg.prepare()
			if err != nil {
				if job.call == nil {
					s.mu.Unlock()
					s.terminate("write_failed") // The client cannot do without a control request
					return
				}
				job.call.err = errors.Trace(err)
				select {
				case job.call.reply <- nil:
				default:
				}
				s.mu.Unlock()
				continue
			}
			job.count = count
		}
		job.index++
		s.mu.Unlock()
		ok := s.writeChunk(job)
		s.mu.Lock()
		if ok && job.index < job.count {
			if job.call == nil {
				s.queue.PushFront(job)
			} else {
				s.queue.PushBack(job)
			}
		}
		s.mu.Unlock()
		if !ok {
			return
		}
	}
}

// writeChunk encodes and writes the next chunk of a queued message, and reports whether it succeeded, closing the
// connection if not. A call counts as sent from the attempt to write its last chunk on.
func (s *socket) writeChunk(job *socketWrite) bool {
	block, err := job.msg.encode(job.index)
	if err != nil {
		s.terminate("write_failed")
		return false
	}
	defer mem.Free(block)
	s.svc.seams.Checkpoint(s.ctx, checkpointSocketChunk)
	last := job.call != nil && job.index == job.count
	// Under the lock that marks the connection closing, so a call that its close reported as gone is never written
	s.mu.Lock()
	closing := s.closing.Load()
	if last && !closing {
		// Before the write, since the client may reply before the write returns
		job.call.sent = true
	}
	s.mu.Unlock()
	if closing {
		return false
	}
	err = s.conn.Write(s.ctx, websocket.MessageBinary, *block)
	if err != nil {
		s.terminate("write_failed")
		return false
	}
	s.lastWrite.Store(time.Now().UnixNano())
	return true
}

// request sends a request to the client and waits for its reply. A call that did not reach the client, because the
// connection is closed or retired, fails with socket_gone, one whose connection closes before the reply with severed,
// one whose context ends with a 504, and one that the client answers with an error with that error. The reply has the op
// code Nop if the client got a request with the same ID on another connection.
func (s *socket) request(
	ctx context.Context, id string, method string, path string, h http.Header, body []byte,
) (*http.Response, error) {
	call := &socketCall{reply: make(chan *http.Response, 1)}
	headers := socketPublicHeaders(h)
	headers.Del("Authorization")
	headers.Del("Cookie")
	headers.Set("Host", s.id)
	frame.Of(headers).SetMessageID(id)
	m := &socketMessage{
		start:  method + " " + path + " HTTP/1.1",
		header: headers,
		body:   body,
	}
	s.mu.Lock()
	if s.reason != "" || s.retired {
		s.mu.Unlock()
		return nil, socketGone(s.id)
	}
	s.enqueueLocked(&socketWrite{
		msg:  m,
		ctx:  ctx,
		call: call,
	})
	s.pending[id] = call
	s.mu.Unlock()

	var res *http.Response
	select {
	case res = <-call.reply:
	case <-s.closed:
	case <-ctx.Done():
	}
	s.mu.Lock()
	if res == nil {
		select {
		case res = <-call.reply:
		default:
		}
	}
	callErr := call.err
	sent := call.sent
	delete(s.pending, id)
	s.mu.Unlock()
	s.signal()
	if res != nil {
		return res, nil
	}
	if callErr != nil {
		return nil, callErr
	}
	if !s.closing.Load() || ctx.Err() != nil {
		return nil, errors.New("timeout", http.StatusGatewayTimeout, "conn", s.id)
	}
	if sent {
		// The whole request was written, so the client may have run it
		return nil, errors.New("the WebSocket connection closed before the client replied",
			http.StatusGone,
			"[severed]",
			"conn", s.id,
		)
	}
	return nil, socketGone(s.id)
}

// relay sends a request that came over the bus to the client, with the given path and body, and returns the reply as the
// caller is to get it.
func (s *socket) relay(ctx context.Context, r *http.Request, path string, body []byte) (*http.Response, error) {
	res, err := s.request(ctx, socketRequestID(r), r.Method, path, r.Header, body)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if r.Method == http.MethodHead || res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotModified {
		// As the bus's own parser would, so that a caller gets the same reply in any deployment
		res.Body = http.NoBody
	}
	return res, nil
}

// assembleReply collects the chunks of a client's reply to a pending call, and returns the reply once complete, or nil
// until then. A chunk that no sent call awaits, or that does not fit its reply, is an error.
func (s *socket) assembleReply(m *socketMessage) (*socketMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := s.pending[m.id]
	if s.reason != "" || call == nil || !call.sent {
		return nil, errors.New("no call awaits the reply")
	}
	if m.index == 1 {
		if call.defrag != nil {
			return nil, errors.New("repeated first chunk")
		}
		if m.count == 1 {
			return m, nil
		}
		call.defrag = httpx.NewDefragResponse()
	} else if call.defrag == nil {
		return nil, errors.New("chunk %d of %d without the first", m.index, m.count)
	}
	final, err := call.defrag.Add(m.response)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if !final {
		return nil, nil
	}
	defrag := call.defrag
	call.defrag = nil
	res, err := defrag.Integrated()
	if err != nil {
		return nil, errors.Trace(err)
	}
	return &socketMessage{
		id:       m.id,
		header:   res.Header,
		response: res,
		index:    1,
		count:    1,
	}, nil
}

// readLoop reads the client's replies until the connection closes. It drops any message that is not a reply to a
// pending call, since a reply can arrive after its call gave up.
func (s *socket) readLoop() {
	for {
		kind, reader, err := s.conn.Reader(s.ctx)
		if err != nil {
			return
		}
		data, err := io.ReadAll(io.LimitReader(reader, socketMessageLimit+1))
		if err != nil {
			return
		}
		if len(data) > socketMessageLimit {
			// The call fails at once, whenever the message ends, and the rest is discarded rather than held, so that the limit
			// bounds the memory of a message
			s.logDropped(s.refuseOversized(kind, data))
			_, err = io.Copy(io.Discard, reader)
			if err != nil {
				return
			}
			continue
		}
		s.logDropped(s.receive(kind, data))
	}
}

// logDropped logs the error of a message of the client that was dropped, if any.
func (s *socket) logDropped(err error) {
	if err != nil {
		s.svc.LogDebug(s.ctx, "Dropped a message of a WebSocket client",
			"conn", s.id,
			"error", err,
		)
	}
}

// receive handles a message from the client, or returns an error if it is not a reply to a pending call or to go-away.
func (s *socket) receive(kind websocket.MessageType, data []byte) error {
	if kind != websocket.MessageBinary {
		return errors.New("not a binary message")
	}
	m, err := parseSocketMessage(data)
	if err != nil {
		return errors.Trace(err)
	}
	s.mu.Lock()
	isGoAwayReply := m.id == s.goAwayID && frame.Of(m.header).OpCode() == frame.OpCodeResponse
	s.mu.Unlock()
	if isGoAwayReply {
		s.replaced()
		return nil
	}
	m, err = s.assembleReply(m)
	if err != nil {
		return errors.Trace(err)
	}
	if m != nil {
		s.receiveReply(m)
	}
	return nil
}

// refuseOversized fails the call that a message over socketMessageLimit replies to, which the client was to send in chunks. It
// is given the start of the message, which holds its header block. Only that call fails, rather than every call on the
// connection, and it is no fault of the caller, so it fails with a 502 and no fault code, which the foreman does not send again.
func (s *socket) refuseOversized(kind websocket.MessageType, start []byte) error {
	if kind != websocket.MessageBinary {
		return errors.New("not a binary message")
	}
	m, err := parseSocketMessage(start)
	if err != nil {
		return errors.Trace(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if call := s.pending[m.id]; call != nil && call.sent && call.err == nil {
		select {
		case call.reply <- nil:
			call.err = errors.New("the WebSocket client replied in a message over %d bytes, rather than in chunks",
				socketMessageLimit, http.StatusBadGateway, "conn", s.id,
			)
		default:
		}
	}
	return errors.New("message over %d bytes", socketMessageLimit)
}

// receiveReply delivers a client's reply to the call that awaits it. A reply that no sent call awaits is dropped.
func (s *socket) receiveReply(m *socketMessage) {
	res := m.response
	var replyErr error
	if frame.Of(res.Header).OpCode() == frame.OpCodeError {
		replyErr = socketReplyError(res)
		res = nil
	} else {
		isNop := frame.Of(res.Header).OpCode() == frame.OpCodeNop
		res.Header = socketPublicHeaders(res.Header)
		res.Header.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
		if isNop {
			// The client got the request on another of its connections, so the caller is to skip this reply
			frame.Of(res.Header).SetOpCode(frame.OpCodeNop)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if call := s.pending[m.id]; call != nil && call.sent && call.err == nil {
		select {
		case call.reply <- res:
			call.err = replyErr
		default:
		}
	}
}
