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
	"regexp"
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

// messageIDPattern is the form of the ID of a message of a client.
var messageIDPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// socketReply is a message of the client: its reply to a call, or one chunk of it.
type socketReply struct {
	id           string
	index, count int
	response     *http.Response
}

// parseSocketReply parses a message of the client, which must be a reply.
func parseSocketReply(data []byte) (*socketReply, error) {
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
	if !bytes.HasPrefix(data, []byte("HTTP/")) {
		return nil, errors.New("WebSocket message is not a reply")
	}
	res, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(headerBytes)), nil)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if res.Proto != "HTTP/1.1" || res.StatusCode < 200 || res.StatusCode > 599 || len(res.TransferEncoding) != 0 {
		return nil, errors.New("invalid WebSocket response")
	}
	// The body is the rest of the message, whatever Content-Length the client declared
	body := data[end+4:]
	res.Body = httpx.NewBodyReader(body)
	res.ContentLength = int64(len(body))
	res.Header.Set("Content-Length", strconv.Itoa(len(body)))
	reply := &socketReply{
		id:       frame.Of(res).MessageID(),
		index:    1,
		count:    1,
		response: res,
	}
	if len(res.Header.Values(frame.HeaderMsgId)) != 1 || !messageIDPattern.MatchString(reply.id) {
		return nil, errors.New("invalid WebSocket message ID")
	}
	opCode := frame.Of(res).OpCode()
	if len(res.Header.Values(frame.HeaderOpCode)) != 1 ||
		opCode != frame.OpCodeResponse && opCode != frame.OpCodeError && opCode != frame.OpCodeNop {
		return nil, errors.New("invalid WebSocket op code")
	}
	if fragments := len(res.Header.Values(frame.HeaderFragment)); fragments != 0 {
		reply.index, reply.count = frame.Of(res).Fragment()
		if fragments != 1 || reply.count < 2 || reply.index < 1 || reply.index > reply.count || len(body) == 0 {
			return nil, errors.New("invalid WebSocket fragment")
		}
	}
	return reply, nil
}

// socketRequest is an HTTP request to the client, which goes out as one WebSocket message for each of its chunks.
type socketRequest struct {
	start  string // The start line
	header http.Header
	body   []byte
	chunks *httpx.FragRequest // Set by prepare
}

// prepare splits the request into chunks, verifies that the header block of each fits the limit, and returns how many
// chunks there are.
func (r *socketRequest) prepare() (count int, err error) {
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(r.start + "\r\n\r\n")))
	if err != nil {
		return 0, errors.New("invalid WebSocket message", http.StatusBadRequest, err)
	}
	req.Header, req.Body = r.header, httpx.NewBodyReader(r.body)
	r.chunks, err = httpx.NewFragRequest(req, socketChunkBytes)
	if err != nil {
		return 0, errors.New("invalid WebSocket message", http.StatusBadRequest, err)
	}
	count = r.chunks.N()
	// Chunks differ only in the digits of Content-Length and Microbus-Fragment, so the last two are the largest
	for index := max(count-1, 1); index <= count; index++ {
		_, _, err = r.chunk(index)
		if err != nil {
			return 0, errors.Trace(err)
		}
	}
	return count, nil
}

// chunk returns a chunk of the request, and its start line and header block as they are written. It fails if these exceed the limit.
func (r *socketRequest) chunk(index int) (chunk *http.Request, head []byte, err error) {
	chunk, err = r.chunks.Fragment(index)
	if err != nil {
		return nil, nil, errors.Trace(err)
	}
	var output bytes.Buffer
	output.WriteString(r.start)
	output.WriteString("\r\n")
	err = chunk.Header.Write(&output)
	if err != nil {
		return nil, nil, errors.Trace(err)
	}
	output.WriteString("\r\n")
	if output.Len() > socketHeaderLimit {
		return nil, nil, errors.New("WebSocket message headers are too large", http.StatusRequestHeaderFieldsTooLarge)
	}
	return chunk, output.Bytes(), nil
}

// encode serializes a chunk of the request, which is prepared, as one WebSocket message. The message is in a block from the mem
// pool, which the caller frees once it is written.
func (r *socketRequest) encode(index int) (*[]byte, error) {
	chunk, head, err := r.chunk(index)
	if err != nil {
		return nil, errors.Trace(err)
	}
	size := len(head) + int(chunk.ContentLength)
	block := mem.Alloc(size)
	*block = append(*block, head...)
	*block = (*block)[:size]
	_, err = io.ReadFull(chunk.Body, (*block)[len(head):])
	if err != nil {
		mem.Free(block)
		return nil, errors.Trace(err)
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

// socketResult returns the reply of a client as its caller is to get it, which is the error if the client replied with one.
func socketResult(res *http.Response) (*http.Response, error) {
	opCode := frame.Of(res).OpCode()
	if opCode == frame.OpCodeError {
		return nil, socketReplyError(res)
	}
	res.Header = socketPublicHeaders(res.Header)
	res.Header.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
	if opCode == frame.OpCodeNop {
		// The client got the request on another of its connections, so the caller is to skip this reply
		frame.Of(res).SetOpCode(frame.OpCodeNop)
	}
	return res, nil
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
