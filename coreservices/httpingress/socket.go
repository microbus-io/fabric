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
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/microbus-io/fabric/internal/utils"
)

// socket is an upgraded WebSocket connection held by this ingress replica.
type socket struct {
	svc     *Service
	conn    *websocket.Conn
	catalog *socketCatalog
	info    httpingressapi.SocketConnection
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}

	mu         sync.Mutex
	reason     string
	draining   bool
	wake       chan struct{}
	queue      list.List
	pending    map[string]*socketCall
	assemblies map[string]*httpx.DefragResponse // Replies being reassembled, by message ID
}

// terminate closes the connection and records the reason it ended. Only the first reason is kept.
func (s *socket) terminate(reason string) {
	s.mu.Lock()
	if s.reason != "" {
		s.mu.Unlock()
		return
	}
	s.reason = reason
	s.assemblies = nil
	s.cancel()
	s.mu.Unlock()
	_ = s.conn.CloseNow()
}

// signal wakes the writer, without blocking.
func (s *socket) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// drain sends the client a goaway message, and has the writer close the connection once no request remains in flight
// in either direction.
func (s *socket) drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining || s.reason != "" {
		return
	}
	s.draining = true
	// Written before the next chunk of any other message
	s.queue.PushFront(&socketWrite{
		msg: socketControl("goaway", "goaway"),
		ctx: s.ctx,
	})
	s.signal()
}

// run serves the connection until it closes, then removes it from the catalog. It reads on the calling goroutine,
// and writes and pings on goroutines of its own.
func (s *socket) run() {
	s.conn.SetReadLimit(int64(socketChunkBytes + socketHeaderLimit + 4))
	var tasks sync.WaitGroup
	tasks.Go(s.writeLoop)
	tasks.Go(s.pingLoop)
	s.readLoop()
	s.terminate("closed")
	tasks.Wait()
	s.catalog.remove(s)
	s.mu.Lock()
	s.queue.Init()
	s.mu.Unlock()
	close(s.done)
}

// pingLoop pings the client periodically until the connection closes or the client stops answering.
func (s *socket) pingLoop() {
	periodic := time.NewTicker(socketPingInterval)
	defer periodic.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-periodic.C:
			if !s.ping(socketPongTimeout) {
				return
			}
		}
	}
}

// ping closes the connection unless the client answers a ping within the timeout.
func (s *socket) ping(timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	err := s.conn.Ping(ctx)
	if err != nil {
		s.terminate("heartbeat")
		return false
	}
	return true
}

// enqueueLocked queues a message for the writer. The caller holds s.mu.
func (s *socket) enqueueLocked(job *socketWrite) {
	s.queue.PushBack(job)
	s.signal()
}

// writeLoop writes the queued messages to the client a chunk at a time, rotating among them so that a large message
// does not hold up the others. It closes a draining connection once nothing remains to write or await.
func (s *socket) writeLoop() {
	for s.ctx.Err() == nil {
		s.mu.Lock()
		head := s.queue.Front()
		if head == nil {
			drained := s.draining && len(s.pending) == 0
			s.mu.Unlock()
			if drained {
				s.terminate("drain")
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
			err := job.msg.check()
			if err != nil {
				if job.call != nil {
					job.call.err = errors.Trace(err)
					select {
					case job.call.reply <- nil:
					default:
					}
				}
				s.mu.Unlock()
				continue
			}
		}
		count, err := job.msg.split()
		if err != nil {
			s.mu.Unlock()
			s.terminate("write_failed")
			return
		}
		job.index++
		if job.call != nil && job.index == count {
			job.call.sent = true
		}
		s.mu.Unlock()
		ok := s.writeChunk(job.msg, job.index)
		s.mu.Lock()
		if ok && job.index < count {
			s.queue.PushBack(job)
		}
		s.mu.Unlock()
		if !ok {
			return
		}
	}
}

// writeChunk writes one chunk of a message and reports whether it succeeded, closing the connection if not.
func (s *socket) writeChunk(m *socketMessage, index int) bool {
	_, err := m.split()
	var block *[]byte
	if err == nil {
		block, err = m.encode(index)
	}
	if err == nil {
		err = s.conn.Write(s.ctx, websocket.MessageBinary, *block)
		mem.Free(block)
	}
	if err != nil {
		s.terminate("write_failed")
	}
	return err == nil
}

// request sends a request to the client and waits for its reply. A connection that is closed or draining, or that
// closes before the reply, fails the call with an ack timeout, and a call whose context ends fails with a 408.
func (s *socket) request(
	ctx context.Context, method string, path string, h http.Header, body []byte,
) (*http.Response, error) {
	call := &socketCall{reply: make(chan *http.Response, 1)}
	id := utils.RandomIdentifier(22)
	headers := socketPublicHeaders(h)
	headers.Del("Authorization")
	headers.Del("Cookie")
	headers.Set("Host", s.info.ID)
	frame.Of(headers).SetMessageID(id)
	m := &socketMessage{
		start:  method + " " + path + " HTTP/1.1",
		header: headers,
		body:   body,
	}
	s.mu.Lock()
	if s.reason != "" || s.draining {
		s.mu.Unlock()
		return nil, socketAckTimeout(s.info.ID)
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
	case <-s.ctx.Done():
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
	delete(s.pending, id)
	delete(s.assemblies, id)
	s.mu.Unlock()
	s.signal()
	if res != nil {
		return res, nil
	}
	if callErr != nil {
		return nil, callErr
	}
	if s.ctx.Err() == nil || ctx.Err() != nil {
		return nil, errors.New("WebSocket request ended", http.StatusRequestTimeout)
	}
	return nil, socketAckTimeout(s.info.ID)
}

// assembleReply collects the chunks of a client's reply to a pending call, and returns the reply once complete. It
// drops a chunk that no sent call awaits or that does not fit its reply.
func (s *socket) assembleReply(m *socketMessage) *socketMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := s.pending[m.id]
	if s.reason != "" || call == nil || !call.sent {
		return nil
	}
	defrag := s.assemblies[m.id]
	if m.index == 1 {
		if defrag != nil {
			return nil
		}
		if m.count == 1 {
			return m
		}
		defrag = httpx.NewDefragResponse()
		if s.assemblies == nil {
			s.assemblies = make(map[string]*httpx.DefragResponse)
		}
		s.assemblies[m.id] = defrag
	} else if defrag == nil {
		return nil
	}
	final, err := defrag.Add(m.response)
	if err != nil || !final {
		return nil
	}
	delete(s.assemblies, m.id)
	res, err := defrag.Integrated()
	if err != nil {
		return nil
	}
	return &socketMessage{
		id:       m.id,
		header:   res.Header,
		response: res,
		index:    1,
		count:    1,
	}
}

// readLoop reads the client's replies until the connection closes. It drops any message that is not a reply to a
// pending call, since a reply can arrive after its call gave up.
func (s *socket) readLoop() {
	for {
		kind, data, err := s.conn.Read(s.ctx)
		if err != nil {
			return
		}
		if kind != websocket.MessageBinary {
			continue
		}
		m, err := parseSocketMessage(data)
		if err != nil || frame.Of(m.header).OpCode() != "" {
			continue
		}
		m = s.assembleReply(m)
		if m != nil {
			s.receiveReply(m)
		}
	}
}

// receiveReply delivers a client's reply to the call that awaits it. A reply that no sent call awaits is dropped.
func (s *socket) receiveReply(m *socketMessage) {
	res := m.response
	res.Header = socketPublicHeaders(res.Header)
	res.Header.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
	s.mu.Lock()
	defer s.mu.Unlock()
	if call := s.pending[m.id]; call != nil && call.sent {
		select {
		case call.reply <- res:
		default:
		}
	}
}
