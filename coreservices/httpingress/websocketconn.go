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
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
)

type socket struct {
	svc                 *Service
	conn                *websocket.Conn
	catalog             *socketCatalog
	info                httpingressapi.SocketConnection
	upgrade             *http.Request
	authorization       string
	authorizationCookie *http.Cookie
	ctx                 context.Context
	cancel              context.CancelFunc
	done                chan struct{}

	mu         sync.Mutex
	reason     string
	draining   bool
	wake       chan struct{}
	queue      list.List
	control    list.List
	pending    map[string]*socketCall
	inbound    map[string]bool
	assemblies map[socketMessageKey]*socketAssembly
}

type socketWrite struct {
	msg   *socketMessage
	ctx   context.Context
	call  *socketCall
	index int
}

type socketCall struct {
	reply chan *http.Response
	sent  bool // The last chunk was written to the socket
}

// socketAckTimeout is the error of a call to a client that did not complete, shaped as a bus ack timeout.
func socketAckTimeout(conn string) error {
	return errors.New("ack timeout: WebSocket %s", conn, http.StatusNotFound)
}

// socketNotFound is the error of a catalog operation on a connection this replica does not hold.
func socketNotFound(conn string) error {
	return errors.New("WebSocket connection '%s' not found", conn, http.StatusNotFound)
}

func (s *socket) terminate(reason string) {
	s.mu.Lock()
	if s.reason != "" {
		s.mu.Unlock()
		return
	}
	s.reason = reason
	for key := range s.assemblies {
		s.discardAssemblyLocked(key)
	}
	s.cancel()
	s.mu.Unlock()
	_ = s.conn.CloseNow()
}

func (s *socket) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// socketControl creates a control message about the message with the given ID.
func socketControl(op string, id string) *socketMessage {
	h := make(http.Header)
	frame.Of(h).SetOpCode(op)
	frame.Of(h).SetMessageID(id)
	return &socketMessage{start: "POST / HTTP/1.1", header: h}
}

func (s *socket) drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining || s.reason != "" {
		return
	}
	s.draining = true
	s.control.PushFront(socketControl("goaway", "goaway"))
	s.signal()
}

func (s *socket) run() {
	s.conn.SetReadLimit(int64(socketChunkBytes + socketHeaderLimit + 4))
	var tasks sync.WaitGroup
	tasks.Go(s.writeLoop)
	tasks.Go(s.pingLoop)
	s.terminate(s.readLoop())
	tasks.Wait()
	s.catalog.remove(s)
	s.mu.Lock()
	s.queue.Init()
	s.control.Init()
	s.mu.Unlock()
	close(s.done)
}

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

// socketHeaderBytes estimates the size of the start line and header block of a message.
func socketHeaderBytes(m *socketMessage) int {
	size := len(m.start) + 4
	for name, values := range m.header {
		for _, value := range values {
			size += len(name) + len(value) + 4
		}
	}
	return size
}

func (s *socket) enqueueLocked(job *socketWrite) {
	s.queue.PushBack(job)
	s.signal()
}

func (s *socket) writeLoop() {
	for s.ctx.Err() == nil {
		s.mu.Lock()
		if head := s.control.Front(); head != nil {
			m := s.control.Remove(head).(*socketMessage)
			s.mu.Unlock()
			if !s.writeChunk(m, 1) {
				return
			}
			continue
		}
		head := s.queue.Front()
		if head == nil {
			drained := s.draining && len(s.pending) == 0 && len(s.inbound) == 0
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
		if job.call != nil && job.index == 0 {
			if deadline, ok := job.ctx.Deadline(); ok {
				frame.Of(job.msg.header).SetTimeBudget(max(time.Until(deadline), time.Millisecond))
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

func (s *socket) writeChunk(m *socketMessage, index int) bool {
	_, err := m.split()
	var data []byte
	if err == nil {
		data, err = m.encode(index)
	}
	if err == nil {
		err = s.conn.Write(s.ctx, websocket.MessageBinary, data)
	}
	if err != nil {
		s.terminate("write_failed")
	}
	return err == nil
}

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
	m := &socketMessage{start: method + " " + path + " HTTP/1.1", header: headers, body: body}
	if socketHeaderBytes(m) > socketHeaderLimit {
		return nil, socketAckTimeout(s.info.ID)
	}
	s.mu.Lock()
	if s.reason != "" || s.draining {
		s.mu.Unlock()
		return nil, socketAckTimeout(s.info.ID)
	}
	s.enqueueLocked(&socketWrite{msg: m, ctx: ctx, call: call})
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
	delete(s.pending, id)
	s.discardAssemblyLocked(socketMessageKey{id: id, response: true})
	s.mu.Unlock()
	s.signal()
	if res != nil {
		return res, nil
	}
	if s.ctx.Err() == nil || ctx.Err() != nil {
		return nil, errors.New("WebSocket request ended", http.StatusRequestTimeout)
	}
	return nil, socketAckTimeout(s.info.ID)
}

type socketMessageKey struct {
	id       string
	response bool
}

type socketAssembly struct {
	request  *httpx.DefragRequest
	response *httpx.DefragResponse
	timer    *time.Timer
}

// add passes a chunk to its reassembler and returns the whole message once its last chunk arrived.
func (a *socketAssembly) add(m *socketMessage) (*socketMessage, error) {
	if a.response != nil {
		final, err := a.response.Add(m.response)
		if err != nil || !final {
			return nil, errors.Trace(err)
		}
		res, err := a.response.Integrated()
		if err != nil {
			return nil, errors.Trace(err)
		}
		return &socketMessage{id: m.id, header: res.Header, response: res, index: 1, count: 1}, nil
	}
	final, err := a.request.Add(m.request)
	if err != nil || !final {
		return nil, errors.Trace(err)
	}
	req, err := a.request.Integrated()
	if err != nil {
		return nil, errors.Trace(err)
	}
	return &socketMessage{id: m.id, header: req.Header, request: req, index: 1, count: 1}, nil
}

func (s *socket) discardAssemblyLocked(key socketMessageKey) {
	assembly := s.assemblies[key]
	if assembly == nil {
		return
	}
	if assembly.timer != nil {
		assembly.timer.Stop()
	}
	delete(s.assemblies, key)
}

// assembleMessage collects the chunks of a message and returns it once complete.
func (s *socket) assembleMessage(m *socketMessage) (complete *socketMessage, reason string) {
	key := socketMessageKey{id: m.id, response: m.response != nil}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reason != "" {
		return nil, "closed"
	}
	if key.response {
		call := s.pending[m.id]
		if call == nil || !call.sent {
			return nil, ""
		}
	}

	active := s.assemblies[key]
	if m.index == 1 {
		if active != nil {
			return nil, "protocol"
		}
		if m.count == 1 {
			return m, ""
		}
		active = &socketAssembly{}
		if key.response {
			active.response = httpx.NewDefragResponse()
		} else {
			active.request = httpx.NewDefragRequest()
			assembly := active
			active.timer = time.AfterFunc(s.svc.TimeBudget(), func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.assemblies[key] == assembly {
					s.discardAssemblyLocked(key)
				}
			})
		}
		if s.assemblies == nil {
			s.assemblies = make(map[socketMessageKey]*socketAssembly)
		}
		s.assemblies[key] = active
	} else if active == nil {
		return nil, ""
	}
	complete, err := active.add(m)
	if err != nil {
		return nil, "protocol"
	}
	if complete != nil {
		s.discardAssemblyLocked(key)
	}
	return complete, ""
}

func (s *socket) readLoop() string {
	for {
		kind, data, err := s.conn.Read(s.ctx)
		if err != nil {
			return "closed"
		}
		if kind != websocket.MessageBinary {
			return "protocol"
		}
		m, err := parseSocketMessage(data)
		if err != nil {
			return "protocol"
		}
		if frame.Of(m.header).OpCode() != "" {
			return "protocol"
		}
		m, reason := s.assembleMessage(m)
		if reason != "" {
			return reason
		}
		if m == nil {
			continue
		}
		if m.response != nil {
			s.receiveReply(m)
			continue
		}
		reason = s.receiveRequest(m)
		if reason != "" {
			return reason
		}
	}
}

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

// receiveRequest forwards a complete client request to the bus and queues the reply.
func (s *socket) receiveRequest(m *socketMessage) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inbound[m.id] {
		return "protocol"
	}
	if s.draining {
		s.enqueueLocked(&socketWrite{ctx: s.ctx, msg: socketReply(m.id, http.StatusServiceUnavailable, nil, nil)})
		return ""
	}
	s.inbound[m.id] = true
	go func() {
		res := s.forwardRequest(s.ctx, m)
		s.mu.Lock()
		delete(s.inbound, m.id)
		if s.ctx.Err() == nil {
			s.enqueueLocked(&socketWrite{ctx: s.ctx, msg: res})
		}
		s.mu.Unlock()
		s.signal()
	}()
	return ""
}

func socketReply(id string, status int, headers http.Header, body []byte) *socketMessage {
	h := socketPublicHeaders(headers)
	frame.Of(h).SetMessageID(id)
	start := fmt.Sprintf("HTTP/1.1 %d %s", status, http.StatusText(status))
	return &socketMessage{start: start, header: h, body: body}
}

func (s *socket) forwardRequest(ctx context.Context, m *socketMessage) *socketMessage {
	r := m.request
	r.Header = socketPublicHeaders(r.Header)
	for name, values := range s.upgrade.Header {
		if strings.HasPrefix(name, "X-Forwarded-") {
			r.Header[name] = slices.Clone(values)
		}
	}
	_, cookieErr := r.Cookie("Authorization")
	if r.Header.Get("Authorization") == "" && cookieErr != nil {
		if s.authorization != "" {
			r.Header.Set("Authorization", s.authorization)
		}
		if s.authorizationCookie != nil {
			r.AddCookie(s.authorizationCookie)
		}
	}
	r.Header.Set("Content-Length", strconv.FormatInt(r.ContentLength, 10))
	r.Host = s.upgrade.Host
	r.RemoteAddr = s.upgrade.RemoteAddr
	r.TLS = s.upgrade.TLS
	ctx = context.WithValue(ctx, socketMetadataKey{}, &socketMetadata{id: s.info.ID})
	recorder := httpx.NewResponseRecorder()
	s.svc.serveIncoming(recorder, r.WithContext(ctx))
	res := recorder.Result()
	if res.StatusCode < 200 {
		return socketReply(m.id, http.StatusBadGateway, nil, nil)
	}
	if res.Body == nil || r.Method == http.MethodHead ||
		res.StatusCode == http.StatusNotModified || res.StatusCode == http.StatusNoContent {
		return socketReply(m.id, res.StatusCode, res.Header, nil)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return socketReply(m.id, http.StatusBadGateway, nil, nil)
	}
	return socketReply(m.id, res.StatusCode, res.Header, body)
}
