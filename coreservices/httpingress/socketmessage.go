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
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/microbus-io/fabric/internal/utils"
)

const socketHeaderLimit = 32 << 10 // Same for all ingress and egress microservices

// Bounds on the error that a client replies with
const (
	maxSocketErrorBody    = 1 << 20
	maxSocketErrorMessage = 16 << 10
)

// socketMessage is an HTTP message carried over a WebSocket, whole or as one chunk: a request that the ingress sends,
// or a reply that the client sends.
type socketMessage struct {
	start  string
	header http.Header
	body   []byte

	id           string
	index, count int
	response     *http.Response // A reply from the client

	fragRequest *httpx.FragRequest // The chunks of a request to the client, prepared by split
}

// parseSocketMessage parses one WebSocket message from the client, which must be a reply, into a response with its
// body.
func parseSocketMessage(data []byte) (*socketMessage, error) {
	end := bytes.Index(data, []byte("\r\n\r\n"))
	first := bytes.Index(data, []byte("\r\n"))
	// The header block, start line and blank line included, is at most socketHeaderLimit
	if end < 0 || end+4 > socketHeaderLimit || first < 0 || bytes.ContainsAny(data[:first], "\r\n") {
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
	if !strings.HasPrefix(m.start, "HTTP/") {
		return nil, errors.New("WebSocket message is not a reply")
	}
	var err error
	m.response, err = http.ReadResponse(reader, nil)
	if err != nil {
		return nil, errors.Trace(err)
	}
	m.header = m.response.Header
	m.response.Body = httpx.NewBodyReader(m.body)
	m.response.ContentLength = int64(len(m.body))
	if m.response.Proto != "HTTP/1.1" || m.response.StatusCode < 200 ||
		m.response.StatusCode > 599 || len(m.response.TransferEncoding) != 0 {
		return nil, errors.New("invalid WebSocket response")
	}
	// The body is the rest of the message, whatever Content-Length the client declared
	m.header.Set("Content-Length", strconv.Itoa(len(m.body)))
	m.id = frame.Of(m.header).MessageID()
	if len(m.header.Values(frame.HeaderMsgId)) != 1 || len(m.id) > 64 || !validSocketToken(m.id) {
		return nil, errors.New("invalid WebSocket message ID")
	}
	opCode := frame.Of(m.header).OpCode()
	if len(m.header.Values(frame.HeaderOpCode)) != 1 ||
		opCode != frame.OpCodeResponse && opCode != frame.OpCodeError && opCode != frame.OpCodeNop {
		return nil, errors.New("invalid WebSocket op code")
	}
	if fragments := len(m.header.Values(frame.HeaderFragment)); fragments != 0 {
		m.index, m.count = frame.Of(m.header).Fragment()
		if fragments != 1 || m.count < 2 || m.index < 1 || m.index > m.count || len(m.body) == 0 {
			return nil, errors.New("invalid WebSocket fragment")
		}
	}
	return m, nil
}

// split prepares the chunks of an outgoing request and counts them.
func (m *socketMessage) split() (count int, err error) {
	if m.fragRequest == nil {
		req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(m.start + "\r\n\r\n")))
		if err != nil {
			return 0, errors.Trace(err)
		}
		req.Header, req.Body = m.header, httpx.NewBodyReader(m.body)
		m.fragRequest, err = httpx.NewFragRequest(req, socketChunkBytes)
		if err != nil {
			return 0, errors.Trace(err)
		}
	}
	return m.fragRequest.N(), nil
}

// prepare splits an outgoing message into chunks, verifies that the header block of each fits the limit, and returns
// how many chunks there are.
func (m *socketMessage) prepare() (count int, err error) {
	count, err = m.split()
	if err != nil {
		return 0, errors.New("invalid WebSocket message", http.StatusBadRequest, err)
	}
	// Chunks differ only in the digits of Content-Length and Microbus-Fragment, so the last two are the largest
	for index := max(count-1, 1); index <= count; index++ {
		header, _, _, err := m.chunk(index)
		if err != nil {
			return 0, errors.Trace(err)
		}
		var output bytes.Buffer
		err = m.writeHead(&output, header)
		if err != nil {
			return 0, errors.Trace(err)
		}
	}
	return count, nil
}

// chunk returns the header, body and body length of a chunk of an outgoing request, prepared by split.
func (m *socketMessage) chunk(index int) (header http.Header, body io.Reader, length int, err error) {
	fragment, err := m.fragRequest.Fragment(index)
	if err != nil {
		return nil, nil, 0, errors.Trace(err)
	}
	return fragment.Header, fragment.Body, int(fragment.ContentLength), nil
}

// writeHead writes the start line and the header block of a chunk, failing if they exceed the limit.
func (m *socketMessage) writeHead(output *bytes.Buffer, header http.Header) error {
	output.WriteString(m.start)
	output.WriteString("\r\n")
	err := header.Write(output)
	if err != nil {
		return errors.Trace(err)
	}
	if output.Len()+2 > socketHeaderLimit {
		return errors.New("WebSocket message headers are too large", http.StatusRequestHeaderFieldsTooLarge)
	}
	output.WriteString("\r\n")
	return nil
}

// encode serializes a chunk of an outgoing message, prepared by prepare, as one WebSocket message. The message is in a
// block from the mem pool, which the caller frees once it is written.
func (m *socketMessage) encode(index int) (*[]byte, error) {
	header, body, length, err := m.chunk(index)
	if err != nil {
		return nil, errors.Trace(err)
	}
	var head bytes.Buffer
	err = m.writeHead(&head, header)
	if err != nil {
		return nil, errors.Trace(err)
	}
	block := mem.Alloc(head.Len() + length)
	*block = append(*block, head.Bytes()...)
	if length > 0 {
		start := len(*block)
		*block = (*block)[:start+length]
		_, err = io.ReadFull(body, (*block)[start:])
		if err != nil {
			mem.Free(block)
			return nil, errors.Trace(err)
		}
	}
	return block, nil
}

// socketPublicHeaders copies the headers that may cross the socket, under canonical names, leaving out the hop-by-hop,
// internal and forwarding headers.
func socketPublicHeaders(source http.Header) http.Header {
	// Canonical names, so that the deletions below and the caller's catch every spelling of a name
	h := make(http.Header, len(source))
	for name, values := range source {
		canonical := http.CanonicalHeaderKey(name)
		h[canonical] = append(h[canonical], values...)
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

// socketReplyError returns the error that a client replied with, in the form in which a microservice replies with one. It
// takes the message, the status if it is a 4xx or a 5xx, or else a 500, and the properties, other than the public ones,
// whose names end with a bang. The rest is not the client's to set.
func socketReplyError(res *http.Response) error {
	var envelope struct {
		Err *errors.TracedError `json:"err"`
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxSocketErrorBody+1))
	if err != nil || len(body) > maxSocketErrorBody || json.Unmarshal(body, &envelope) != nil || envelope.Err == nil {
		return errors.New("unparsable error from the WebSocket client")
	}
	statusCode := envelope.Err.StatusCode
	if statusCode < 400 || statusCode > 599 {
		statusCode = http.StatusInternalServerError
	}
	message := cmp.Or(envelope.Err.Error(), strings.ToLower(http.StatusText(statusCode)), "error of the WebSocket client")
	replyErr := errors.Convert(errors.New("%s", utils.TruncateString(message, maxSocketErrorMessage), statusCode))
	replyErr.Properties = envelope.Err.Properties
	maps.DeleteFunc(replyErr.Properties, func(name string, _ any) bool {
		// encoding/json ignores the case of names, so a property such as FaultCode would be read as the fault code upstream
		return strings.HasSuffix(name, "!") || slices.ContainsFunc(
			[]string{"error", "statusCode", "faultCode", "stack", "trace"},
			func(reserved string) bool { return strings.EqualFold(name, reserved) },
		)
	})
	return replyErr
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
