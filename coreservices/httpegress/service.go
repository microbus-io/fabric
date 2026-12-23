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

package httpegress

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/andybalholm/brotli"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/microbus-io/fabric/trc"
	"golang.org/x/net/http/httpproxy"
)

// maxResponseSizeHeader is the header with which a request sets the largest response body that it expects, in bytes.
const maxResponseSizeHeader = "Max-Response-Size"

/*
Service implements the http.egress.core microservice.

The HTTP egress microservice relays HTTP requests to the internet.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
	client         *egressClient
	respMemoryUsed atomic.Int64
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	// A client shared by every request. PROD and LAB refuse non-public destinations; LOCAL and TESTING allow all of
	// them.
	guarded := svc.Deployment() == connector.PROD || svc.Deployment() == connector.LAB
	proxy := httpproxy.FromEnvironment()
	if guarded {
		err = checkProxyConfig(proxy)
		if err != nil {
			return errors.Trace(err)
		}
		hosts := proxyHosts(proxy)
		if len(hosts) > 0 {
			svc.LogInfo(ctx, "Sending requests through a proxy, which enforces their destinations",
				"proxies", strings.Join(hosts, ", "),
			)
		}
	}
	if defaultHasTLSDialer() {
		svc.LogWarn(ctx, "Ignoring the TLS dialer of http.DefaultTransport")
	}
	svc.client = newEgressClient(newEgressTransport(guarded, proxy))
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	if svc.client != nil {
		svc.client.retire()
	}
	return nil
}

/*
MakeRequest proxies a request to a URL and returns the HTTP response, respecting the timeout set in the context.
The proxied request is expected to be posted in the body of the request in binary form (RFC7231).

In PROD and LAB deployments, a request to a non-public destination is refused with a 403: loopback, private,
link-local (including the cloud metadata endpoint) and other non-public addresses. A request that the environment
routes through an HTTP proxy (HTTP_PROXY, HTTPS_PROXY, NO_PROXY) is refused if its URL names such an address,
localhost or a name under it, or a host that is not a standard hostname or IP address. The proxy resolves and
connects to every other destination, and is responsible for enforcing the policy on them.

The headers that the bus adds to a message are not sent to the destination, nor accepted from it: those that begin with
Microbus-, Traceparent and Tracestate. A destination that cannot be reached is a 502.

A response whose body is larger than MaxResponseSize is refused with a 502. The header Max-Response-Size sets another limit
for one request, in bytes. It is read from the proxied request, or else from the request to this endpoint, and is not sent
to the destination.
*/
func (svc *Service) MakeRequest(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: MakeRequest
	ctx := r.Context()
	// The outbound call is bounded solely by the caller's deadline. Microbus always sets one, so its absence
	// means the request did not arrive through the framework; refuse rather than make an unbounded call.
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("request context has no deadline", http.StatusInternalServerError)
	}
	req, err := svc.readProxiedRequest(r)
	if err != nil {
		return errors.Trace(err)
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return errors.New("unsupported URL scheme '%s'", req.URL.Scheme, http.StatusBadRequest)
	}
	maxSize := int64(svc.MaxResponseSize()) << 20
	limits := req.Header.Values(maxResponseSizeHeader)
	if len(limits) == 0 {
		limits = r.Header.Values(maxResponseSizeHeader)
	}
	req.Header.Del(maxResponseSizeHeader)
	if len(limits) > 0 {
		h := strings.Join(limits, ", ") // More than one does not parse
		maxSize, err = strconv.ParseInt(h, 10, 64)
		if err != nil || maxSize <= 0 {
			return errors.New("invalid %s header '%s'", maxResponseSizeHeader, h, http.StatusBadRequest)
		}
	}
	req.RequestURI = "" // Avoid "http: Request.RequestURI can't be set in client requests"
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header.Set("User-Agent", "") // The caller left it out, and Go would send its own
	}
	for k := range req.Header {
		if isBusHeader(k) {
			req.Header.Del(k)
		}
	}
	// Ask for a compressed response, and decode it, unless the caller asked for a coding or a range of its own
	decode := req.Method != http.MethodHead && req.Header.Get("Accept-Encoding") == "" && req.Header.Get("Range") == ""
	if decode {
		req.Header.Set("Accept-Encoding", "br;q=1.0,gzip;q=0.8,deflate;q=0.6")
	}
	req = req.WithContext(ctx) // Attach the caller's context

	// OpenTelemetry: create a child span
	traced := req
	if svc.hidesURLs() {
		traced = &http.Request{
			Method:        req.Method,
			URL:           &url.URL{Scheme: req.URL.Scheme, Host: req.URL.Host},
			ContentLength: req.ContentLength,
		}
	}
	_, span := svc.StartSpan(ctx, req.URL.Hostname(),
		trc.Client(),
		trc.Request(traced),
	)
	defer span.End()

	svc.client.acquire()
	defer svc.client.release()
	resp, err := svc.client.Do(req)
	if err == nil {
		defer resp.Body.Close()
		err = svc.writeResponse(w, resp, decode, maxSize)
	} else {
		err = svc.remoteError(ctx, err)
	}
	if err != nil {
		// OpenTelemetry: record the error
		span.SetError(err)
	} else {
		span.SetOK(resp.StatusCode)
	}
	return errors.Trace(err)
}

// isBusHeader reports whether the header, given by its canonical name, is one that the bus adds to a message, and must
// not pass between the bus and the remote server.
func isBusHeader(h string) bool {
	return strings.HasPrefix(h, frame.HeaderPrefix) || h == "Traceparent" || h == "Tracestate"
}

// hidesURLs reports whether errors and spans leave out the URLs of requests, which can carry credentials in their path
// and query. They do other than in LOCAL and TESTING.
func (svc *Service) hidesURLs() bool {
	return svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING
}

// remoteError prepares an error of the HTTP client to be returned. It sets a 502 on an error that has no status of
// its own, unless the request's context ended, and leaves only the hostname of the URL in the message if URLs are
// hidden.
func (svc *Service) remoteError(ctx context.Context, err error) error {
	var urlErr *url.Error
	if svc.hidesURLs() && errors.As(err, &urlErr) {
		hostname := ""
		u, parseErr := url.Parse(urlErr.URL)
		if parseErr == nil {
			hostname = u.Hostname()
		}
		urlErr.URL = hostname
		if strings.HasPrefix(urlErr.Err.Error(), "failed to parse Location header") {
			urlErr.Err = errors.New("failed to parse Location header") // The original quotes the header
		}
	}
	ended := ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
	if !ended && errors.StatusCode(err) == http.StatusInternalServerError {
		return errors.Trace(err, http.StatusBadGateway)
	}
	return errors.Trace(err)
}

// readProxiedRequest reads a request from its binary form in the body of r. Its own body can be sent again, such as to
// follow a redirect.
func (svc *Service) readProxiedRequest(r *http.Request) (req *http.Request, err error) {
	var data []byte
	if br, ok := r.Body.(*httpx.BodyReader); ok {
		data = br.Bytes()
	} else {
		size := max(r.ContentLength, 0) + bytes.MinRead // ReadFrom grows a buffer with less than MinRead to spare
		buf := bytes.NewBuffer(make([]byte, 0, size))
		_, err = buf.ReadFrom(r.Body)
		if err != nil {
			return nil, errors.Trace(err)
		}
		data = buf.Bytes()
	}
	parse := func() (*http.Request, error) {
		return http.ReadRequest(bufio.NewReaderSize(bytes.NewReader(data), 64))
	}
	req, err = parse()
	if err != nil {
		if svc.hidesURLs() {
			return nil, errors.New("malformed request", http.StatusBadRequest) // The original can quote the URL
		}
		return nil, errors.Trace(err, http.StatusBadRequest)
	}
	if req.Body != http.NoBody {
		req.GetBody = func() (io.ReadCloser, error) {
			again, err := parse()
			if err != nil {
				return nil, errors.Trace(err)
			}
			return again.Body, nil
		}
	}
	return req, nil
}

// writeResponse writes the response to w, with its body decoded, if decode is set, when it is compressed in a coding
// the egress asked for.
// A response whose body is larger than maxSize is refused with a 502. The bodies of the responses being written share the
// memory that ResponseMemoryLimit sets, and one that does not fit is refused with a 502 too, as is a body that fails to
// read or to decode.
func (svc *Service) writeResponse(w http.ResponseWriter, resp *http.Response, decode bool, maxSize int64) (err error) {
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return errors.New("protocol upgrades are not supported", http.StatusBadGateway)
	}
	limit := mem.BodiesLimit(svc.ResponseMemoryLimit())
	bodiless := resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified ||
		(resp.Request != nil && resp.Request.Method == http.MethodHead)
	var body io.Reader = resp.Body
	if bodiless {
		body = http.NoBody // Go's client can fail to read the body of a response that has none but declares a length
	}
	coding := ""
	if codings := resp.Header.Values("Content-Encoding"); decode && len(codings) == 1 && !bodiless {
		coding = strings.ToLower(strings.TrimSpace(codings[0])) // A list of codings is passed on as it arrived
	}
	decoded := false
	switch coding {
	case "br", "gzip", "x-gzip", "deflate":
		decoded = true
		body = &decodedBody{
			body:   resp.Body,
			coding: coding,
		}
	default:
		// The length of a body to be decoded is not what counts against the limits
		if !bodiless && resp.ContentLength > maxSize {
			return errTooLarge(maxSize)
		}
		if !bodiless && resp.ContentLength > 0 && svc.respMemoryUsed.Load()+resp.ContentLength > limit {
			return errors.New("insufficient memory", http.StatusBadGateway)
		}
	}
	for k, vv := range resp.Header {
		if k == "Connection" || k == "Keep-Alive" {
			continue // They are about the connection to the remote server
		}
		if isBusHeader(k) {
			continue // Only the bus sets them
		}
		if decoded && (k == "Content-Encoding" || k == "Content-Length") {
			continue // The body is written decoded, and its length is set when it is published
		}
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	bounded := &boundedBody{
		body:    body,
		maxSize: maxSize,
		used:    &svc.respMemoryUsed,
		limit:   limit,
	}
	defer func() {
		svc.respMemoryUsed.Add(-bounded.held) // Release the memory once the response is written, or fails
	}()
	w.WriteHeader(resp.StatusCode)
	_, err = io.Copy(w, bounded)
	return errors.Trace(err)
}

// errTooLarge returns the error of a response whose body is larger than maxSize.
func errTooLarge(maxSize int64) error {
	return errors.New("response is larger than %d bytes", maxSize, http.StatusBadGateway)
}

// boundedBody counts the bytes read from a body, and fails the read that takes the body past its own limit, or the
// responses being written past the limit on the memory that they share.
type boundedBody struct {
	body    io.Reader
	maxSize int64
	used    *atomic.Int64
	held    int64
	limit   int64
}

// Read implements the io.Reader interface. An error reading or decoding the body is the remote server's, and is
// returned with a 502, unless it is the end of the body or of the request's context.
func (bb *boundedBody) Read(p []byte) (n int, err error) {
	n, err = bb.body.Read(p)
	if n > 0 {
		bb.held += int64(n)
		used := bb.used.Add(int64(n))
		if bb.held > bb.maxSize {
			return n, errTooLarge(bb.maxSize)
		}
		if used > bb.limit {
			return n, errors.New("insufficient memory", http.StatusBadGateway)
		}
	}
	if err != nil && err != io.EOF && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return n, errors.Trace(err, http.StatusBadGateway)
	}
	return n, err
}

// decodedBody decodes a body as it is read. Its decoder is created on the first read, once a byte of the body is known
// to have arrived, so an empty body, such as that of a response to a HEAD request, reads as empty whatever its coding,
// where some decoders take it for a truncated stream.
type decodedBody struct {
	body    io.Reader
	coding  string
	decoder io.Reader
	err     error
}

// Read implements the io.Reader interface.
func (db *decodedBody) Read(p []byte) (n int, err error) {
	if db.decoder == nil && db.err == nil {
		buffered := bufio.NewReader(db.body)
		_, err := buffered.Peek(1)
		if err != nil {
			db.err = err // io.EOF for an empty body
		} else {
			decoder, err := newDecoder(db.coding, buffered)
			if err != nil {
				db.err = err
			} else {
				db.decoder = decoder
			}
		}
	}
	if db.err != nil {
		return 0, db.err
	}
	return db.decoder.Read(p)
}

// newDecoder returns a reader that decodes the body from the coding.
func newDecoder(coding string, body *bufio.Reader) (io.Reader, error) {
	switch coding {
	case "br":
		return brotli.NewReader(body), nil
	case "gzip", "x-gzip":
		return gzip.NewReader(body)
	case "deflate":
		return newDeflateReader(body)
	}
	return body, nil
}

// newDeflateReader returns a reader that decodes a deflate body: as zlib when it begins with a zlib header, and as raw
// deflate otherwise.
func newDeflateReader(body *bufio.Reader) (io.Reader, error) {
	header, _ := body.Peek(2)
	if len(header) == 2 && header[0]&0x0F == 8 && (uint16(header[0])<<8|uint16(header[1]))%31 == 0 {
		return zlib.NewReader(body)
	}
	return flate.NewReader(body), nil
}
