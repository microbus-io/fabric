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
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/mem"
)

// socketControl creates a control message about the message with the given ID.
func socketControl(op string, id string) *socketMessage {
	h := make(http.Header)
	frame.Of(h).SetOpCode(op)
	frame.Of(h).SetMessageID(id)
	return &socketMessage{
		start:  "POST / HTTP/1.1",
		header: h,
	}
}

func socketReply(id string, status int, headers http.Header, body []byte) *socketMessage {
	h := socketPublicHeaders(headers)
	frame.Of(h).SetMessageID(id)
	start := fmt.Sprintf("HTTP/1.1 %d %s", status, http.StatusText(status))
	return &socketMessage{
		start:  start,
		header: h,
		body:   body,
	}
}

const socketHeaderLimit = 16 * 1024

// socketMessage is an HTTP request or response carried over a WebSocket, whole or as one chunk.
type socketMessage struct {
	start  string
	header http.Header
	body   []byte

	id           string
	index, count int
	request      *http.Request
	response     *http.Response

	fragRequest  *httpx.FragRequest
	fragResponse *httpx.FragResponse
}

// parseSocketMessage parses one WebSocket message from the client into a request or a response with its body.
func parseSocketMessage(data []byte) (*socketMessage, error) {
	end := bytes.Index(data, []byte("\r\n\r\n"))
	first := bytes.Index(data, []byte("\r\n"))
	if end < 0 || end > socketHeaderLimit || first < 0 || bytes.ContainsAny(data[:first], "\r\n") {
		return nil, errors.New("invalid WebSocket message headers")
	}
	headerBytes := data[:end+4]
	for line := range bytes.SplitSeq(headerBytes[first+2:], []byte("\r\n")) {
		if bytes.ContainsAny(line, "\r\n") || len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			return nil, errors.New("invalid WebSocket header line")
		}
		name, _, _ := bytes.Cut(line, []byte(":"))
		if bytes.EqualFold(name, []byte("Transfer-Encoding")) {
			return nil, errors.New("transfer encoding is unsupported over WebSocket")
		}
	}
	reader := bufio.NewReader(bytes.NewReader(headerBytes))
	m := &socketMessage{
		start: string(data[:first]),
		body:  data[end+4:],
		index: 1,
		count: 1,
	}
	var err error
	if strings.HasPrefix(m.start, "HTTP/") {
		m.response, err = http.ReadResponse(reader, nil)
		if err == nil {
			m.header = m.response.Header
			m.response.Body = httpx.NewBodyReader(m.body)
			m.response.ContentLength = int64(len(m.body))
			if m.response.Proto != "HTTP/1.1" || m.response.StatusCode < 200 ||
				m.response.StatusCode > 599 || len(m.response.TransferEncoding) != 0 {
				return nil, errors.New("invalid WebSocket response")
			}
		}
	} else {
		m.request, err = http.ReadRequest(reader)
		if err == nil {
			m.header = m.request.Header
			m.request.Body = httpx.NewBodyReader(m.body)
			m.request.ContentLength = int64(len(m.body))
			if m.request.Proto != "HTTP/1.1" || !strings.HasPrefix(m.request.RequestURI, "/") ||
				strings.HasPrefix(m.request.RequestURI, "//") || m.request.URL.IsAbs() ||
				len(m.request.TransferEncoding) != 0 {
				return nil, errors.New("invalid WebSocket request")
			}
		}
	}
	if err != nil {
		return nil, errors.Trace(err)
	}
	// The body is the rest of the message, whatever Content-Length the client declared
	m.header.Set("Content-Length", strconv.Itoa(len(m.body)))
	m.id = frame.Of(m.header).MessageID()
	if len(m.header.Values(frame.HeaderMsgId)) != 1 || len(m.id) > 64 || !validSocketToken(m.id) {
		return nil, errors.New("invalid WebSocket message ID")
	}
	if fragments := len(m.header.Values(frame.HeaderFragment)); fragments != 0 {
		m.index, m.count = frame.Of(m.header).Fragment()
		if fragments != 1 || m.count < 2 || m.index < 1 || m.index > m.count || len(m.body) == 0 {
			return nil, errors.New("invalid WebSocket fragment")
		}
	}
	return m, nil
}

// split prepares the chunks of an outgoing message and counts them.
func (m *socketMessage) split() (count int, err error) {
	if m.fragRequest == nil && m.fragResponse == nil {
		startLine := bufio.NewReader(strings.NewReader(m.start + "\r\n\r\n"))
		body := httpx.NewBodyReader(m.body)
		if strings.HasPrefix(m.start, "HTTP/") {
			res, err := http.ReadResponse(startLine, nil)
			if err != nil {
				return 0, errors.Trace(err)
			}
			res.Header, res.Body = m.header, body
			m.fragResponse, err = httpx.NewFragResponse(res, socketChunkBytes)
			if err != nil {
				return 0, errors.Trace(err)
			}
		} else {
			req, err := http.ReadRequest(startLine)
			if err != nil {
				return 0, errors.Trace(err)
			}
			req.Header, req.Body = m.header, body
			m.fragRequest, err = httpx.NewFragRequest(req, socketChunkBytes)
			if err != nil {
				return 0, errors.Trace(err)
			}
		}
	}
	if m.fragResponse != nil {
		return m.fragResponse.N(), nil
	}
	return m.fragRequest.N(), nil
}

// check prepares the chunks of an outgoing message and verifies that the header block of each fits the limit.
func (m *socketMessage) check() error {
	count, err := m.split()
	if err != nil {
		return errors.New("invalid WebSocket message", http.StatusBadRequest, err)
	}
	// Chunks differ only in the digits of Content-Length and Microbus-Fragment, so the last two are the largest
	for index := max(count-1, 1); index <= count; index++ {
		header, _, err := m.chunk(index)
		if err != nil {
			return errors.Trace(err)
		}
		var output bytes.Buffer
		err = m.writeHead(&output, header)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

// chunk returns the header and body of a chunk of an outgoing message, prepared by split.
func (m *socketMessage) chunk(index int) (http.Header, io.Reader, error) {
	if m.fragResponse != nil {
		fragment, err := m.fragResponse.Fragment(index)
		if err != nil {
			return nil, nil, errors.Trace(err)
		}
		return fragment.Header, fragment.Body, nil
	}
	fragment, err := m.fragRequest.Fragment(index)
	if err != nil {
		return nil, nil, errors.Trace(err)
	}
	return fragment.Header, fragment.Body, nil
}

// writeHead writes the start line and the header block of a chunk, failing if they exceed the limit.
func (m *socketMessage) writeHead(output *bytes.Buffer, header http.Header) error {
	output.WriteString(m.start)
	output.WriteString("\r\n")
	err := header.Write(output)
	if err != nil {
		return errors.Trace(err)
	}
	if output.Len() > socketHeaderLimit {
		return errors.New("WebSocket message headers are too large", http.StatusRequestHeaderFieldsTooLarge)
	}
	output.WriteString("\r\n")
	return nil
}

// encode serializes a chunk of an outgoing message, prepared by split, as one WebSocket message. The message is in a
// block from the mem pool, which the caller frees once it is written.
func (m *socketMessage) encode(index int) (*[]byte, error) {
	header, body, err := m.chunk(index)
	if err != nil {
		return nil, errors.Trace(err)
	}
	var head bytes.Buffer
	err = m.writeHead(&head, header)
	if err != nil {
		return nil, errors.Trace(err)
	}
	bodyLen := 0
	sized, ok := body.(interface{ Len() int })
	if ok {
		bodyLen = sized.Len()
	}
	block := mem.Alloc(head.Len() + bodyLen)
	*block = append(*block, head.Bytes()...)
	if ok {
		start := len(*block)
		*block = (*block)[:start+bodyLen]
		_, err = io.ReadFull(body, (*block)[start:])
	} else if body != nil {
		// A body that does not report its length is appended as read, outgrowing the block if need be
		var rest []byte
		rest, err = io.ReadAll(body)
		*block = append(*block, rest...)
	}
	if err != nil {
		mem.Free(block)
		return nil, errors.Trace(err)
	}
	return block, nil
}

func socketPublicHeaders(source http.Header) http.Header {
	h := source.Clone()
	if h == nil {
		h = make(http.Header)
	}
	for _, value := range h.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			h.Del(strings.TrimSpace(name))
		}
	}
	for name := range h {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "microbus-") || strings.HasPrefix(lower, "sec-websocket-") ||
			strings.HasPrefix(lower, "x-forwarded-") {
			delete(h, name)
		}
	}
	for _, name := range []string{"Connection", "Upgrade", "Keep-Alive", "Transfer-Encoding", "Te",
		"Trailer", "Proxy-Authorization", "Proxy-Authenticate", "Traceparent", "Tracestate", "Baggage", "Forwarded",
		"Content-Length"} {
		h.Del(name)
	}
	return h
}

func validSocketToken(value string) bool {
	if len(value) == 0 {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}
