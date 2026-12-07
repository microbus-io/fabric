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
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/andybalholm/brotli"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/trc"
	"golang.org/x/net/http/httpproxy"
)

/*
Service implements the http.egress.core microservice.

The HTTP egress microservice relays HTTP requests to the internet.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
	client atomic.Pointer[egressClient]
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	// A client shared by all requests of this lifetime, backed by its own transport (cloned from the default
	// so connection pooling and timeouts are sane, and so the transport is ours to extend). Per-request time
	// bounds come from the caller's context deadline attached in MakeRequest, not a static Client.Timeout.
	// Internet-reachable deployments refuse non-public destinations; LOCAL and TESTING allow all of them.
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
	svc.client.Store(newEgressClient(newEgressTransport(guarded, proxy)))
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	client := svc.client.Load()
	if client != nil {
		client.retire()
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
*/
func (svc *Service) MakeRequest(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: MakeRequest
	ctx := r.Context()
	// The outbound call is bounded solely by the caller's deadline. Microbus always sets one, so its absence
	// means the request did not arrive through the framework; refuse rather than make an unbounded call.
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("request context has no deadline", http.StatusInternalServerError)
	}
	req, err := http.ReadRequest(bufio.NewReaderSize(r.Body, 64))
	if err != nil {
		return errors.Trace(err)
	}
	req.RequestURI = "" // Avoid "http: Request.RequestURI can't be set in client requests"
	req.Header.Set("Accept-Encoding", "br;q=1.0,gzip;q=0.8,deflate;q=0.6")
	req = req.WithContext(ctx) // Attach the caller's context

	// OpenTelemetry: create a child span
	_, span := svc.StartSpan(ctx, req.URL.Hostname(),
		trc.Client(),
		trc.Request(req),
	)
	spanEnded := false
	defer func() {
		if !spanEnded {
			span.End()
		}
	}()

	client := svc.client.Load()
	client.acquire()
	defer client.release()
	resp, err := client.Do(req)
	if err == nil {
		defer resp.Body.Close()

		// Decompress as required
		var decompressed bytes.Buffer
		isCompressed := true
		switch strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))) {
		case "br":
			rdr := brotli.NewReader(resp.Body)
			_, err = io.Copy(&decompressed, rdr)
			if err != nil {
				err = errors.Trace(err)
			}
		case "deflate":
			var rdr io.ReadCloser
			rdr, err = newDeflateReader(resp.Body)
			if err != nil {
				err = errors.Trace(err)
			} else {
				_, err = io.Copy(&decompressed, rdr)
				if err != nil {
					err = errors.Trace(err)
				}
				rdr.Close()
			}
		case "gzip", "x-gzip":
			var rdr *gzip.Reader
			rdr, err = gzip.NewReader(resp.Body)
			if err != nil {
				err = errors.Trace(err)
			} else {
				_, err = io.Copy(&decompressed, rdr)
				if err != nil {
					err = errors.Trace(err)
				}
				rdr.Close()
			}
		default:
			isCompressed = false
		}
		if err == nil {
			if isCompressed {
				resp.Header.Del("Content-Encoding")
				resp.Header.Set("Content-Length", strconv.Itoa(decompressed.Len()))
			}
			for k, vv := range resp.Header {
				for _, v := range vv {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(resp.StatusCode)
			if isCompressed {
				_, err = io.Copy(w, &decompressed)
			} else {
				_, err = io.Copy(w, resp.Body)
			}
		}
	}
	if err != nil {
		// OpenTelemetry: record the error
		span.SetError(err)
		svc.ForceTrace(ctx)
	} else {
		span.SetOK(http.StatusOK)
	}
	span.End()
	spanEnded = true
	return errors.Trace(err)
}

// newDeflateReader returns a reader that decodes a deflate body: as zlib when it begins with a zlib header, and as raw
// deflate otherwise.
func newDeflateReader(body io.Reader) (io.ReadCloser, error) {
	buffered := bufio.NewReader(body)
	header, _ := buffered.Peek(2)
	if len(header) == 2 && header[0]&0x0F == 8 && (uint16(header[0])<<8|uint16(header[1]))%31 == 0 {
		return zlib.NewReader(buffered)
	}
	return flate.NewReader(buffered), nil
}
