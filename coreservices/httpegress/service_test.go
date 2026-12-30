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
	"crypto/tls"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/configurator"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	prototrace "go.opentelemetry.io/proto/otlp/trace/v1"
	"golang.org/x/net/http/httpproxy"
	"google.golang.org/protobuf/proto"

	"github.com/microbus-io/fabric/coreservices/httpegress/httpegressapi"
)

var (
	_ context.Context
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ pub.Option
	_ testarossa.Asserter
	_ httpegressapi.Client
)

// doubleGzipped is a text compressed twice with gzip.
var doubleGzipped = func() []byte {
	var inner, outer bytes.Buffer
	zw := gzip.NewWriter(&inner)
	zw.Write([]byte("The quick brown fox jumps over the lazy dog"))
	zw.Close()
	zw = gzip.NewWriter(&outer)
	zw.Write(inner.Bytes())
	zw.Close()
	return outer.Bytes()
}()

func TestHTTPEgress_MakeRequest(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	// Start a standard web server
	mux := http.NewServeMux()
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		r.Write(w)
	})
	slowCancelled := make(chan struct{}, 1)
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(time.Minute):
		case <-r.Context().Done():
			slowCancelled <- struct{}{}
		}
	})
	mux.HandleFunc("/br-compressed", func(w http.ResponseWriter, r *http.Request) {
		// Egress proxy should know to decompress
		w.Header().Set("Content-Encoding", "br")
		compressor := brotli.NewWriterLevel(w, brotli.BestSpeed)
		compressor.Write([]byte("The quick brown fox jumps over the lazy dog"))
		compressor.Close()
	})
	mux.HandleFunc("/gzip-compressed", func(w http.ResponseWriter, r *http.Request) {
		// Egress proxy should know to decompress
		w.Header().Set("Content-Encoding", "gzip")
		compressor := gzip.NewWriter(w)
		compressor.Write([]byte("The quick brown fox jumps over the lazy dog"))
		compressor.Close()
	})
	for path, coding := range map[string]string{"/x-gzip-compressed": "x-gzip", "/upper-gzip-compressed": "GZip"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			// Egress proxy should know to decompress any spelling of gzip
			w.Header().Set("Content-Encoding", coding)
			compressor := gzip.NewWriter(w)
			compressor.Write([]byte("The quick brown fox jumps over the lazy dog"))
			compressor.Close()
		})
	}
	mux.HandleFunc("/zlib-deflate-compressed", func(w http.ResponseWriter, r *http.Request) {
		// Egress proxy should know to decompress deflate in the zlib format that RFC 9110 specifies
		w.Header().Set("Content-Encoding", "deflate")
		compressor := zlib.NewWriter(w)
		compressor.Write([]byte("The quick brown fox jumps over the lazy dog"))
		compressor.Close()
	})
	incompressible := make([]byte, 512<<10) // Slightly longer in gzip
	rand.New(rand.NewSource(1)).Read(incompressible)
	mux.HandleFunc("/incompressible-gzip", func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		compressor := gzip.NewWriter(&buf)
		compressor.Write(incompressible)
		compressor.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		w.Write(buf.Bytes())
	})
	mux.HandleFunc("/sized", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if r.URL.Query().Get("chunked") == "" {
			w.Header().Set("Content-Length", strconv.Itoa(n))
		}
		w.Write(bytes.Repeat([]byte("x"), n))
	})
	mux.HandleFunc("/stall", func(w http.ResponseWriter, r *http.Request) {
		// Declares a length, then sends nothing until the request is abandoned
		w.Header().Set("Content-Length", "600000")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/empty-encoded", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", r.URL.Query().Get("coding"))
	})
	mux.HandleFunc("/corrupt-gzip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Write([]byte("not gzip"))
	})
	mux.HandleFunc("/double-gzip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Content-Encoding", "gzip")
		w.Header().Add("Content-Encoding", "gzip")
		w.Write(doubleGzipped)
	})
	mux.HandleFunc("/bomb", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		compressor := gzip.NewWriter(w)
		compressor.Write(make([]byte, 1024*1024))
		compressor.Close()
	})
	mux.HandleFunc("/deflate-compressed", func(w http.ResponseWriter, r *http.Request) {
		// Egress proxy should know to decompress
		w.Header().Set("Content-Encoding", "deflate")
		compressor, _ := flate.NewWriter(w, flate.BestSpeed)
		compressor.Write([]byte("The quick brown fox jumps over the lazy dog"))
		compressor.Close()
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	host := ts.Listener.Addr().String()

	t.Run("get", func(t *testing.T) {
		assert := testarossa.For(t)

		// Echo
		resp, err := client.Get(ctx, ts.URL+"/echo")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, resp.StatusCode)
			raw, _ := io.ReadAll(resp.Body)
			assert.Contains(string(raw), "GET /echo HTTP/1.1\r\n")
			assert.Contains(string(raw), "Host: "+host+"\r\n")
			assert.Contains(string(raw), "User-Agent: Go-http-client")
		}

		// Not found
		resp, err = client.Get(ctx, ts.URL+"/x")
		if assert.NoError(err) {
			assert.Equal(http.StatusNotFound, resp.StatusCode)
		}

		// Bad URL
		_, err = client.Get(ctx, "not a url")
		assert.Error(err)

		// Shorter deadline: the egress call is bounded by the caller's context, so the outbound request is cancelled
		// at the deadline instead of running to completion (or leaking) behind the bus timeout. Whether the caller
		// sees egress's own deadline error or its own timeout first depends on scheduling, so the test checks that
		// the remote server saw its request cancelled.
		shortCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err = client.Get(shortCtx, ts.URL+"/slow")
		cancel()
		assert.Error(err)
		select {
		case <-slowCancelled:
		case <-time.After(10 * time.Second):
			assert.True(false, "the outbound request was not cancelled at the deadline")
		}
	})

	t.Run("post", func(t *testing.T) {
		assert := testarossa.For(t)

		// Echo
		resp, err := client.Post(ctx, ts.URL+"/echo", "text/plain", strings.NewReader("Lorem Ipsum Dolor Sit Amet"))
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, resp.StatusCode)
			raw, _ := io.ReadAll(resp.Body)
			assert.Contains(string(raw), "POST /echo HTTP/1.1\r\n")
			assert.Contains(string(raw), "Host: "+host+"\r\n")
			assert.Contains(string(raw), "User-Agent: Go-http-client")
			assert.Contains(string(raw), "Content-Type: text/plain\r\n")
			assert.Contains(string(raw), "Lorem Ipsum Dolor Sit Amet")
		}

		// Not found
		resp, err = client.Post(ctx, ts.URL+"/x", "", strings.NewReader("nothing"))
		if assert.NoError(err) {
			assert.Equal(http.StatusNotFound, resp.StatusCode)
		}

		// Bad URL
		_, err = client.Post(ctx, "not a url", "", strings.NewReader("nothing"))
		assert.Error(err)
	})

	t.Run("do", func(t *testing.T) {
		assert := testarossa.For(t)

		// Echo
		req, err := http.NewRequest(http.MethodPut, ts.URL+"/echo", bytes.NewReader([]byte("Lorem Ipsum")))
		req.Header["Multi-Value"] = []string{"Foo", "Bar"}
		assert.NoError(err)
		req.Header.Set("Content-Type", "text/plain")

		resp, err := client.Do(ctx, req)
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, resp.StatusCode)
			raw, _ := io.ReadAll(resp.Body)
			assert.Contains(string(raw), "PUT /echo HTTP/1.1\r\n")
			assert.Contains(string(raw), "Host: "+host+"\r\n")
			assert.Contains(string(raw), "User-Agent: Go-http-client")
			assert.Contains(string(raw), "Content-Type: text/plain\r\n")
			assert.Contains(string(raw), "Multi-Value: Foo\r\n")
			assert.Contains(string(raw), "Multi-Value: Bar\r\n")
			assert.Contains(string(raw), "\r\n\r\nLorem Ipsum")
		}

		// Not found
		req, err = http.NewRequest(http.MethodPatch, ts.URL+"/x", bytes.NewReader([]byte("Lorem Ipsum")))
		assert.NoError(err)
		req.Header.Set("Content-Type", "text/plain")

		resp, err = client.Do(ctx, req)
		if assert.NoError(err) {
			assert.Equal(http.StatusNotFound, resp.StatusCode)
		}

		// Bad URL
		req, err = http.NewRequest(http.MethodDelete, "not a url", nil)
		assert.NoError(err)
		req.Header.Set("Content-Type", "text/plain")

		_, err = client.Do(ctx, req)
		assert.Error(err)
	})

	t.Run("compression", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, algo := range []string{"br", "gzip", "deflate", "x-gzip", "upper-gzip", "zlib-deflate"} {
			req, err := http.NewRequest(http.MethodGet, ts.URL+"/"+algo+"-compressed", nil)
			assert.NoError(err)

			resp, err := client.Do(ctx, req)
			if assert.NoError(err) {
				assert.Equal(http.StatusOK, resp.StatusCode)
				raw, _ := io.ReadAll(resp.Body)
				// The egress asked for the coding, so it decodes the response
				assert.Equal("", resp.Header.Get("Content-Encoding"))
				assert.Equal("The quick brown fox jumps over the lazy dog", string(raw))
				assert.Equal(strconv.Itoa(len("The quick brown fox jumps over the lazy dog")), resp.Header.Get("Content-Length"))
			}
		}

		// A caller that asks for a coding, or for a range, gets the response as the server encoded it
		for _, header := range []string{"Accept-Encoding", "Range"} {
			req, err := http.NewRequest(http.MethodGet, ts.URL+"/gzip-compressed", nil)
			assert.NoError(err)
			if header == "Accept-Encoding" {
				req.Header.Set(header, "gzip")
			} else {
				req.Header.Set(header, "bytes=0-")
			}
			resp, err := client.Do(ctx, req)
			if assert.NoError(err, header) {
				assert.Equal("gzip", resp.Header.Get("Content-Encoding"), header)
				raw, _ := io.ReadAll(resp.Body)
				assert.NotEqual("The quick brown fox jumps over the lazy dog", string(raw), header)
			}
		}
	})

	t.Run("empty_compressed", func(t *testing.T) {
		assert := testarossa.For(t)

		// A response to HEAD has no body to decode, and keeps its Content-Encoding, as with http.Client
		codings := map[string]string{"br": "br", "gzip": "gzip", "deflate": "deflate", "zlib-deflate": "deflate"}
		for algo, coding := range codings {
			req, err := http.NewRequest(http.MethodHead, ts.URL+"/"+algo+"-compressed", nil)
			assert.NoError(err)
			resp, err := client.Do(ctx, req)
			if assert.NoError(err, algo) {
				raw, _ := io.ReadAll(resp.Body)
				assert.Equal(http.StatusOK, resp.StatusCode, algo)
				assert.Equal(coding, resp.Header.Get("Content-Encoding"), algo)
				assert.Len(raw, 0, algo)
			}
		}
		for _, coding := range []string{"br", "gzip", "deflate"} {
			resp, err := client.Get(ctx, ts.URL+"/empty-encoded?coding="+coding)
			if assert.NoError(err, coding) {
				assert.Equal(http.StatusOK, resp.StatusCode, coding)
				raw, _ := io.ReadAll(resp.Body)
				assert.Len(raw, 0, coding)
			}
		}
	})

	t.Run("undecodable", func(t *testing.T) {
		assert := testarossa.For(t)

		// A body that does not decode is the server's error
		_, err := client.Get(ctx, ts.URL+"/corrupt-gzip")
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))

		// A list of codings is passed on as it arrived
		resp, err := client.Get(ctx, ts.URL+"/double-gzip")
		if assert.NoError(err) {
			assert.Equal([]string{"gzip", "gzip"}, resp.Header.Values("Content-Encoding"))
			raw, _ := io.ReadAll(resp.Body)
			assert.Equal(doubleGzipped, raw)
		}
	})

	t.Run("response_memory_limit", func(t *testing.T) {
		assert := testarossa.For(t)

		origLimit := svc.ResponseMemoryLimit()
		svc.SetResponseMemoryLimit(2) // 2MB, a quarter of which holds responses
		defer svc.SetResponseMemoryLimit(origLimit)

		// A response over the limit is refused, before it is read when it declares its length
		_, err := client.Get(ctx, ts.URL+"/sized?n=600000")
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
		stallCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err = client.Get(stallCtx, ts.URL+"/stall")
		cancel()
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))

		// A response to a HEAD request has no body to hold, whatever length it declares
		req, err := http.NewRequest(http.MethodHead, ts.URL+"/sized?n=600000", nil)
		assert.NoError(err)
		headResp, err := client.Do(ctx, req)
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, headResp.StatusCode)
		}
		_, err = client.Get(ctx, ts.URL+"/sized?n=600000&chunked=1")
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))

		// So is a compressed response that decodes past the limit, however small it was sent
		_, err = client.Get(ctx, ts.URL+"/bomb")
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))

		// The memory is released, so a response that fits is written
		resp, err := client.Get(ctx, ts.URL+"/sized?n=400000&chunked=1")
		if assert.NoError(err) {
			raw, _ := io.ReadAll(resp.Body)
			assert.Len(raw, 400000)
		}

		// A compressed response is measured by its decoded length, whatever length it declares
		resp, err = client.Get(ctx, ts.URL+"/incompressible-gzip")
		if assert.NoError(err) {
			raw, _ := io.ReadAll(resp.Body)
			assert.True(bytes.Equal(incompressible, raw))
		}
	})

	t.Run("responses_share_the_memory_limit", func(t *testing.T) {
		assert := testarossa.For(t)

		origLimit := svc.ResponseMemoryLimit()
		svc.SetResponseMemoryLimit(2) // 2MB, a quarter of which holds responses
		defer svc.SetResponseMemoryLimit(origLimit)

		// One response holds 400KB until it is released, and another one declares 200KB that do not arrive
		released := make(chan struct{})
		release := sync.OnceFunc(func() { close(released) })
		holding := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/declared" {
				w.Header().Set("Content-Length", "200000")
				w.WriteHeader(http.StatusOK)
			} else {
				w.Write(bytes.Repeat([]byte("x"), 400000))
			}
			w.(http.Flusher).Flush()
			<-released
		}))
		defer holding.Close()
		defer release()
		held := make(chan error, 1)
		go func() {
			_, err := client.Get(ctx, holding.URL)
			held <- err
		}()
		for deadline := time.Now().Add(8 * time.Second); svc.respMemoryUsed.Load() < 400000; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the response is not held")
			}
		}

		// Another one has only what the first one leaves. It is refused before it is read if it declares its length
		declaredCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		_, err := client.Get(declaredCtx, holding.URL+"/declared")
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
		_, err = client.Get(ctx, ts.URL+"/sized?n=200000&chunked=1")
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
		_, err = client.Get(ctx, ts.URL+"/sized?n=100000")
		assert.NoError(err)
		release()
		assert.NoError(<-held)
		_, err = client.Get(ctx, ts.URL+"/sized?n=200000")
		assert.NoError(err)
	})

	t.Run("error", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := client.Get(ctx, "!@#$^")
		assert.Error(err)
	})
}

func TestHttpegress_Mocked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Initialize the mocked microservice
	mock := NewMock().
		MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
			req, _ := http.ReadRequest(bufio.NewReader(r.Body))
			if req.Method == "DELETE" && req.URL.String() == "https://example.com/ex/5" {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"deleted":true}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return nil
		})

	// Initialize the testers
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		mock,
		tester,
	)
	app.RunInTest(t)

	req, err := http.NewRequest("DELETE", "https://example.com/ex/5", nil)
	assert.NoError(err)
	resp, err := client.Do(ctx, req)
	if assert.NoError(err) && assert.Equal(http.StatusOK, resp.StatusCode) {
		assert.Equal("application/json", resp.Header.Get("Content-Type"))
		raw, err := io.ReadAll(resp.Body)
		if assert.NoError(err) {
			assert.Equal(string(raw), `{"deleted":true}`)
		}
	}
}

func TestHttpegress_IsBlockedIP(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	blocked := []string{
		"127.0.0.1", "::1", // loopback
		"169.254.169.254",                       // cloud metadata (link-local)
		"10.1.2.3", "172.16.0.1", "192.168.1.1", // RFC1918 private
		"fd00:ec2::254", // IPv6 unique-local (AWS metadata)
		"0.0.0.0", "::", // unspecified
		"224.0.0.1", "239.255.255.250", "ff01::1", "ff02::1", "ff05::2", // multicast, of any scope
		"::ffff:127.0.0.1",              // IPv4-mapped loopback
		"100.64.0.1", "100.127.255.254", // shared address space (carrier-grade NAT)
		"0.1.2.3", "192.0.0.1", "198.18.0.1", "198.19.255.255", "240.0.0.1", "255.255.255.255", // reserved
		"168.63.129.16", "64:ff9b::a83f:8110", // Azure's platform endpoint, and its NAT64
		"fec0::1",                              // IPv6 site-local
		"64:ff9b::a9fe:a9fe", "64:ff9b::a00:1", // NAT64 of the metadata endpoint and of 10.0.0.1
		"64:ff9b:1::808:808",                // local-use NAT64
		"2002:a9fe:a9fe::1", "2002:a00:1::", // 6to4 of the metadata endpoint and of 10.0.0.1
		"::7f00:1", "::a9fe:a9fe", // IPv4-compatible loopback and metadata endpoint
	}
	for _, s := range blocked {
		assert.True(isBlockedIP(net.ParseIP(s)), "expected %s to be blocked", s)
	}

	allowed := []string{
		"8.8.8.8", "1.1.1.1", "93.184.216.34", // public IPv4
		"2001:4860:4860::8888",                                                                            // public IPv6
		"100.63.255.255", "100.128.0.1", "198.17.255.255", "198.20.0.1", "168.63.129.15", "168.63.129.17", // just outside the blocked ranges
		"64:ff9b::808:808", "2002:808:808::1", // NAT64 and 6to4 of 8.8.8.8
	}
	for _, s := range allowed {
		assert.False(isBlockedIP(net.ParseIP(s)), "expected %s to be allowed", s)
	}
}

func TestHttpegress_CheckHostBehindProxy(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	allowed := []string{
		"example.com", "Example.COM", "example.com.", "www.example.co.uk", "123.example.com", "xn--bcher-kva.de",
		"b\u00fccher.de", "8.8.8.8", "2001:4860:4860::8888",
	}
	for _, host := range allowed {
		assert.NoError(checkHostBehindProxy(host), "expected %s to be allowed", host)
	}
	blocked := []string{
		"169.254.169.254", "10.0.0.1", "127.0.0.1", "::1", "::ffff:127.0.0.1", // non-public IP literals
		"localhost", "LOCALHOST", "localhost.", "api.localhost", // localhost and names under it
		"2852039166", "0x7f000001", "0177.0.0.1", "0x7f.0.0.1", "127.1", "127.0.1", "0x", // non-standard IPv4 forms
		"example.123", "under_score.example.com", "-example.com", "example-.com", "a..b", "", // not standard hostnames
		"fe80::1%eth0",
	}
	for _, host := range blocked {
		err := checkHostBehindProxy(host)
		if assert.Error(err, "expected %s to be blocked", host) {
			assert.Equal(http.StatusForbidden, errors.StatusCode(err))
		}
	}
}

func TestHttpegress_GuardedTransportThroughProxy(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	// A proxy on a loopback address, which the guard would refuse to dial directly
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.Write([]byte("via proxy to " + r.URL.Host))
	}))
	defer proxy.Close()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("direct"))
	}))
	defer remote.Close()

	// An unguarded transport sends requests through the proxy too
	unguarded := newEgressTransport(false, &httpproxy.Config{HTTPProxy: proxy.URL})
	defer unguarded.CloseIdleConnections()
	res, err := (&http.Client{Transport: unguarded}).Get("http://public.example/path")
	if assert.NoError(err) {
		res.Body.Close()
	}
	assert.Equal(int32(1), proxied.Load())
	proxied.Store(0)

	transport := newEgressTransport(true, &httpproxy.Config{HTTPProxy: proxy.URL})
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	get := func(u string) (string, error) {
		res, err := client.Get(u)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return string(body), err
	}

	// A public destination goes through the proxy
	body, err := get("http://public.example/path")
	if assert.NoError(err) {
		assert.Equal("via proxy to public.example", body)
	}
	assert.Equal(int32(1), proxied.Load())

	// Internal destinations are refused before they reach the proxy
	for _, u := range []string{
		"http://169.254.169.254/latest/meta-data/", "http://10.0.0.1/", "http://api.localhost/",
		"http://2852039166/", "http://0177.0.0.1/", "http://0x7f.0.0.1/",
	} {
		_, err := get(u)
		if assert.Error(err, "expected %s to be refused", u) {
			assert.Equal(http.StatusForbidden, errors.StatusCode(err), u)
		}
	}
	assert.Equal(int32(1), proxied.Load())

	// So is an internal host in the Host header of an http request, which the proxy receives
	for _, host := range []string{"169.254.169.254", "10.0.0.1:8080", "api.localhost", "[::1]"} {
		req, _ := http.NewRequest(http.MethodGet, "http://public.example/path", nil)
		req.Host = host
		_, err := client.Do(req)
		if assert.Error(err, "expected Host %s to be refused", host) {
			assert.Equal(http.StatusForbidden, errors.StatusCode(err), host)
		}
	}
	assert.Equal(int32(1), proxied.Load())

	// A public Host header goes through
	req, _ := http.NewRequest(http.MethodGet, "http://public.example/path", nil)
	req.Host = "virtual.example"
	res, err = client.Do(req)
	if assert.NoError(err) {
		res.Body.Close()
	}
	assert.Equal(int32(2), proxied.Load())

	// The config never proxies loopback destinations, so they are dialed directly and the dial check refuses them,
	// including the proxy itself
	for _, u := range []string{remote.URL, proxy.URL} {
		_, err := get(u)
		if assert.Error(err, "expected %s to be refused", u) {
			assert.Equal(http.StatusForbidden, errors.StatusCode(err), u)
		}
	}
	assert.Equal(int32(2), proxied.Load())
}

// TestHttpegress_GuardedTunnelThroughProxy checks that an https request goes through a proxy on an internal address, which the
// guard would refuse to dial directly, and that one to an internal destination does not reach it.
func TestHttpegress_GuardedTunnelThroughProxy(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	var mu sync.Mutex
	var tunnels []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tunnels = append(tunnels, r.Method+" "+r.Host)
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway) // Opens no tunnel
	}))
	defer proxy.Close()

	transport := newEgressTransport(true, &httpproxy.Config{HTTPSProxy: proxy.URL})
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	_, err := client.Get("https://public.example/path")
	if assert.Error(err) {
		assert.NotEqual(http.StatusForbidden, errors.StatusCode(err))
	}
	_, err = client.Get("https://169.254.169.254/latest/meta-data/")
	assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	assert.Equal([]string{"CONNECT public.example:443"}, tunnels)
}

func TestHttpegress_DirectRequestToProxyIsRefused(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	var reached atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	defer proxy.Close()
	port := proxy.URL[strings.LastIndex(proxy.URL, ":")+1:]

	// The proxy is named by hostname, and no request is sent through it
	transport := newEgressTransport(true, &httpproxy.Config{HTTPProxy: "http://localhost:" + port, NoProxy: "*"})
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	// Every spelling of the proxy's address that the transport dials as the proxy is refused, including one in
	// fullwidth letters that IDNA maps to localhost
	for _, host := range []string{"localhost", "LOCALHOST", "\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54"} {
		res, err := client.Get("http://" + host + ":" + port + "/")
		if err == nil {
			res.Body.Close()
		}
		if assert.Error(err, host) {
			assert.Equal(http.StatusForbidden, errors.StatusCode(err), host)
		}
	}
	assert.Equal(int32(0), reached.Load())
}

func TestHttpegress_CheckProxyConfig(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	for _, valid := range []string{"", "http://proxy.example:3128", "proxy.example:3128", "https://user:pass@proxy.example",
		"socks5://127.0.0.1:1080"} {
		assert.NoError(checkProxyConfig(&httpproxy.Config{HTTPProxy: valid, HTTPSProxy: valid}), valid)
	}
	for _, invalid := range []string{"%zz", "http://user:s3cret@proxy%zz:3128"} {
		for name, config := range map[string]*httpproxy.Config{
			"HTTP_PROXY":  {HTTPProxy: invalid, HTTPSProxy: "http://proxy.example:3128"},
			"HTTPS_PROXY": {HTTPSProxy: invalid, HTTPProxy: "http://proxy.example:3128"},
		} {
			err := checkProxyConfig(config)
			if assert.Error(err, invalid) {
				assert.Contains(err.Error(), " "+name)
				assert.NotContains(err.Error(), "s3cret")
			}
		}
	}
}

func TestHttpegress_RefusedDestinationIsForbidden(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("reached"))
	}))
	defer remote.Close()

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	// Replace the client with the one an internet-reachable deployment uses
	svc.client = newEgressClient(newEgressTransport(true, &httpproxy.Config{}))

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := callMakeRequest(reqCtx, svc, httptest.NewRecorder(), remote.URL)
	if assert.Error(err) {
		assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	}
}

// trackedServer is a remote web server that tracks its connections by remote address.
type trackedServer struct {
	*httptest.Server
	mu   sync.Mutex
	open map[string]bool
}

// newTrackedServer creates a remote web server that is closed when the test completes. The caller starts it.
func newTrackedServer(t *testing.T, handler http.HandlerFunc) *trackedServer {
	ts := &trackedServer{open: map[string]bool{}}
	ts.Server = httptest.NewUnstartedServer(handler)
	ts.Config.ConnState = func(c net.Conn, state http.ConnState) {
		ts.mu.Lock()
		defer ts.mu.Unlock()
		switch state {
		case http.StateNew:
			ts.open[c.RemoteAddr().String()] = true
		case http.StateClosed, http.StateHijacked:
			delete(ts.open, c.RemoteAddr().String())
		}
	}
	t.Cleanup(ts.Close)
	return ts
}

// openConns returns the number of connections the server has not yet seen closed.
func (ts *trackedServer) openConns() int {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return len(ts.open)
}

// isOpen reports whether the server has not yet seen the connection from the remote address closed.
func (ts *trackedServer) isOpen(remoteAddr string) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.open[remoteAddr]
}

// isRetired reports whether the client is retired.
func (c *egressClient) isRetired() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.retired
}

// openConns returns the number of connections the client dialed that are still open.
func (c *egressClient) openConns() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.conns)
}

// waitUntil polls cond until it returns true or the timeout elapses.
func waitUntil(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// failingWriter is a response writer that fails every write of the body.
type failingWriter struct {
	*httptest.ResponseRecorder
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

// callMakeRequest calls the handler directly with a GET request to the URL. Unlike a call over the bus, the
// context is not canceled when the handler returns, nor when the microservice shuts down.
func callMakeRequest(ctx context.Context, svc *Service, w http.ResponseWriter, url string) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	err = req.WriteProxy(&buf)
	if err != nil {
		return err
	}
	return svc.MakeRequest(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/make-request", &buf))
}

func TestHttpegress_ReleasesConnections(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	ts := newTrackedServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad-gzip":
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(bytes.Repeat([]byte("x"), 64*1024))
		case "/large":
			w.Write(bytes.Repeat([]byte("x"), 128*1024))
		default:
			w.Write([]byte("ok"))
		}
	})
	ts.Start()

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	// Only the handler can release the connection to the server, because the context outlives the handler. A released
	// connection is either closed or idle, and closing the idle connections then closes it.
	released := func() bool {
		svc.client.CloseIdleConnections()
		return ts.openConns() == 0 && svc.client.openConns() == 0
	}

	t.Run("fully_read", func(t *testing.T) {
		assert := testarossa.For(t)
		reqCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()

		w := httptest.NewRecorder()
		err := callMakeRequest(reqCtx, svc, w, ts.URL+"/ok")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, w.Code)
			assert.Equal("ok", w.Body.String())
		}
		assert.True(waitUntil(5*time.Second, released), "connection not released")
	})

	t.Run("decoder_error", func(t *testing.T) {
		assert := testarossa.For(t)
		reqCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()

		err := callMakeRequest(reqCtx, svc, httptest.NewRecorder(), ts.URL+"/bad-gzip")
		assert.Error(err)
		assert.True(waitUntil(5*time.Second, released), "connection not released")
	})

	t.Run("writer_error", func(t *testing.T) {
		assert := testarossa.For(t)
		reqCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()

		err := callMakeRequest(reqCtx, svc, failingWriter{httptest.NewRecorder()}, ts.URL+"/large")
		assert.Error(err)
		assert.True(waitUntil(5*time.Second, released), "connection not released")
	})
}

func TestHttpegress_RetiresTransportOnShutdown(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	entered := make(chan bool, 1)
	release := make(chan bool)
	ts := newTrackedServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			entered <- true
			select {
			case <-release:
			case <-r.Context().Done():
			}
			// The redirect makes the egress begin a new request while the shutdown drains it
			http.Redirect(w, r, "/ok", http.StatusFound)
			return
		}
		w.Write([]byte("ok"))
	})
	ts.Start()
	var releaseOnce sync.Once
	releaseHold := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseHold)

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	// Hold a request at the server while the microservice shuts down
	type result struct {
		body string
		err  error
	}
	responded := make(chan result, 1)
	go func() {
		resp, err := client.Get(ctx, ts.URL+"/hold")
		if err != nil {
			responded <- result{err: err}
			return
		}
		body, err := io.ReadAll(resp.Body)
		responded <- result{body: string(body), err: err}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("request did not reach the server")
	}
	retiring := svc.client
	shutDown := make(chan error, 1)
	go func() {
		shutDown <- svc.Shutdown(ctx)
	}()

	// The shutdown waits for the request in flight before the shutdown hook retires the client
	time.Sleep(200 * time.Millisecond)
	assert.False(retiring.isRetired())
	releaseHold()
	res := <-responded
	if assert.NoError(res.err) {
		assert.Equal("ok", res.body)
	}

	// The connections are closed rather than left idle
	assert.NoError(<-shutDown)
	assert.True(retiring.isRetired())
	assert.True(waitUntil(5*time.Second, func() bool { return ts.openConns() == 0 }), "connection left open")
	assert.Zero(retiring.openConns())
}

// closeProbe is a connection that only reports being closed.
type closeProbe struct {
	net.Conn
	onClose func()
}

// Close implements net.Conn.
func (p *closeProbe) Close() error {
	p.onClose()
	return nil
}

func TestHttpegress_RetiredClientSparesConnectionsInUse(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	c := newEgressClient(newEgressTransport(false, &httpproxy.Config{}))
	var inUse, closedInUse atomic.Bool
	acquired := make(chan struct{})
	var once sync.Once
	onClose := func() {
		if inUse.Load() {
			closedInUse.Store(true)
		}
		// While the first connection closes, a request acquires the client, as a handler accepted before
		// shutdown may
		once.Do(func() {
			go func() {
				c.acquire()
				inUse.Store(true)
				close(acquired)
			}()
			select {
			case <-acquired:
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
	c.track(&closeProbe{onClose: onClose})
	c.track(&closeProbe{onClose: onClose})

	c.retire()
	<-acquired
	// No connection was closed while the request was in flight
	assert.False(closedInUse.Load())
	c.release()
}

func TestHttpegress_RetiresHTTP2Connections(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	entered := make(chan int, 1)
	ts := newTrackedServer(t, func(w http.ResponseWriter, r *http.Request) {
		entered <- r.ProtoMajor
		<-r.Context().Done()
	})
	ts.EnableHTTP2 = true
	ts.StartTLS()

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	// Replace the client with one that trusts the server's certificate
	svc.client = newEgressClient(ts.Client().Transport.(*http.Transport).Clone())

	// Cancel the only request after the client is retired
	reqCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- callMakeRequest(reqCtx, svc, httptest.NewRecorder(), ts.URL+"/hold")
	}()
	select {
	case proto := <-entered:
		assert.Equal(2, proto)
	case <-time.After(10 * time.Second):
		t.Fatal("request did not reach the server")
	}
	retiring := svc.client
	err := svc.Shutdown(ctx)
	assert.NoError(err)
	assert.Equal(1, ts.openConns())
	cancel()
	assert.Error(<-done)

	// The connection is closed even though the stream is reset after the request returns
	assert.True(waitUntil(5*time.Second, func() bool { return ts.openConns() == 0 }), "connection left open")
	assert.Zero(retiring.openConns())
}

// TestHttpegress_HeadContentLength checks that a response to HEAD reports the length that its Content-Length header
// declares, as it does with http.Client.
func TestHttpegress_HeadContentLength(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unsized" {
			// A response to HEAD that declares no length
			return
		}
		if r.URL.Path == "/compressing" && r.Header.Get("Accept-Encoding") != "" {
			// A server that compresses when asked declares the length of the compressed body
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", "47")
			return
		}
		w.Header().Set("Content-Length", "1234")
		if r.Method != http.MethodHead {
			w.Write(make([]byte, 1234))
		}
	}))
	defer server.Close()

	// A response to HEAD that declares no length reports -1, as with http.Client
	req, _ := http.NewRequest(http.MethodHead, server.URL+"/unsized", nil)
	res, err := client.Do(ctx, req)
	if assert.NoError(err) {
		assert.Expect(
			res.ContentLength, int64(-1),
			res.Header.Values("Content-Length"), []string(nil),
		)
	}

	// The egress does not ask for compression for HEAD, as http.Client does not
	req, _ = http.NewRequest(http.MethodHead, server.URL+"/compressing", nil)
	res, err = client.Do(ctx, req)
	if assert.NoError(err) {
		assert.Expect(
			res.ContentLength, int64(1234),
			res.Header.Get("Content-Encoding"), "",
		)
	}

	// A response to HEAD that is compressed keeps its headers, since there is no body to decode
	req, _ = http.NewRequest(http.MethodHead, server.URL+"/compressing", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err = client.Do(ctx, req)
	if assert.NoError(err) {
		assert.Expect(
			res.ContentLength, int64(47),
			res.Header.Get("Content-Encoding"), "gzip",
		)
	}

	req, _ = http.NewRequest(http.MethodHead, server.URL+"/file", nil)
	res, err = client.Do(ctx, req)
	if assert.NoError(err) {
		body, _ := io.ReadAll(res.Body)
		assert.Expect(
			res.StatusCode, http.StatusOK,
			res.ContentLength, int64(1234),
			res.Header.Get("Content-Length"), "1234",
			len(body), 0,
		)
	}

	req, _ = http.NewRequest(http.MethodGet, server.URL+"/file", nil)
	res, err = client.Do(ctx, req)
	if assert.NoError(err) {
		body, _ := io.ReadAll(res.Body)
		assert.Expect(
			res.ContentLength, int64(1234),
			len(body), 1234,
		)
	}
}

// TestHttpegress_ConnectionHeader checks that the Connection and Keep-Alive headers of the remote server, which are about
// its connection to the egress, are not passed on.
func TestHttpegress_ConnectionHeader(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", r.URL.Query().Get("connection"))
		w.Header().Set("Keep-Alive", "timeout=5")
		w.Header().Set("X-Other", "kept")
		w.Write([]byte("ok"))
	}))
	defer server.Close()

	for _, value := range []string{"keep-alive", "close"} {
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/?connection="+value, nil)
		res, err := client.Do(ctx, req)
		if assert.NoError(err) {
			assert.Expect(
				res.Header.Values("Connection"), []string(nil),
				res.Header.Values("Keep-Alive"), []string(nil),
				res.Header.Get("X-Other"), "kept",
			)
		}
	}
}

// TestHttpegress_FailedRequest checks the status of a request that fails before there is a response, and that its error
// quotes the URL in TESTING, but no more than its hostname in LAB and PROD.
func TestHttpegress_FailedRequest(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/stall"):
			<-release
		case strings.HasPrefix(r.URL.Path, "/body"):
			if strings.Contains(r.URL.Path, "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
				zw := gzip.NewWriter(w)
				zw.Write([]byte("the start"))
				zw.Flush()
			} else {
				w.Write([]byte("the start"))
			}
			w.(http.Flusher).Flush()
			if strings.Contains(r.URL.Path, "drop") {
				panic(http.ErrAbortHandler)
			}
			<-release
		case strings.HasPrefix(r.URL.Path, "/loop"):
			http.Redirect(w, r, r.URL.RequestURI(), http.StatusFound)
		case r.URL.Path == "/malformed":
			w.Header().Set("Location", "http://%zz/s3cret?key=s3cret")
			w.WriteHeader(http.StatusFound)
		default:
			panic(http.ErrAbortHandler)
		}
	}))
	defer server.Close()
	defer close(release)
	refusing := httptest.NewServer(nil)
	refusing.Close()

	for _, tc := range []struct {
		name   string
		url    string
		status int
		quoted bool // In TESTING
	}{
		{"connection_refused", refusing.URL + "/s3cret?key=s3cret", http.StatusBadGateway, true},
		{"connection_dropped", server.URL + "/s3cret?key=s3cret", http.StatusBadGateway, true},
		{"redirect_loop", server.URL + "/loop/s3cret?key=s3cret", http.StatusBadGateway, true},
		{"time_budget", server.URL + "/stall/s3cret?key=s3cret", http.StatusGatewayTimeout, true},
		{"time_budget_in_the_body", server.URL + "/body/stall/s3cret", http.StatusGatewayTimeout, false},
		{"time_budget_in_a_compressed_body", server.URL + "/body/stall/gzip/s3cret", http.StatusGatewayTimeout, false},
		{"connection_dropped_in_the_body", server.URL + "/body/drop/s3cret", http.StatusBadGateway, false},
		{"connection_dropped_in_a_compressed_body", server.URL + "/body/drop/gzip/s3cret", http.StatusBadGateway, false},
		{"unsupported_scheme", "ftp://example.com/s3cret?key=s3cret", http.StatusBadRequest, false},
		{"space_in_query", server.URL + "/s3cret?key=s3cret s3cret", http.StatusBadRequest, true},
		{"malformed_redirect", server.URL + "/malformed", http.StatusBadGateway, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timeout := 10 * time.Second
			isTimeout := tc.status == http.StatusGatewayTimeout
			if isTimeout {
				timeout = time.Second
			}

			t.Run("TESTING", func(t *testing.T) {
				assert := testarossa.For(t)
				callCtx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				_, err := client.Get(callCtx, tc.url)
				if assert.Error(err) {
					assert.Equal(tc.status, errors.StatusCode(err))
					// The time budget can run out at the caller before the reply of the egress arrives, and the caller's
					// own timeout names only the endpoint of the egress
					isCallerTimeout := isTimeout && strings.HasPrefix(err.Error(), "timeout: ")
					if !isCallerTimeout {
						assert.Equal(tc.quoted, strings.Contains(err.Error(), "s3cret"), err.Error())
					}
				}
			})

			for _, deployment := range []string{connector.LAB, connector.PROD} {
				t.Run(deployment, func(t *testing.T) {
					assert := testarossa.For(t)

					// Call the handler of a microservice of the deployment, with a transport that reaches loopback
					hiding := NewService()
					hiding.SetDeployment(deployment)
					hiding.client = newEgressClient(newEgressTransport(false, &httpproxy.Config{}))
					callCtx, cancel := context.WithTimeout(ctx, timeout)
					defer cancel()
					err := callMakeRequest(callCtx, hiding, httptest.NewRecorder(), tc.url)
					if assert.Error(err) {
						if isTimeout {
							assert.True(errors.Is(err, context.DeadlineExceeded)) // A 504 once it leaves the connector
							assert.Equal(http.StatusInternalServerError, errors.StatusCode(err))
						} else {
							assert.Equal(tc.status, errors.StatusCode(err))
						}
						assert.NotContains(err.Error(), "s3cret")
						assert.NotContains(err.Error(), "://")
					}
				})
			}
		})
	}

	t.Run("invalid_url", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := client.Get(ctx, server.URL+"/\n")
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		_, err = client.Post(ctx, server.URL+"/\n", "", nil)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})
}

// TestHttpegress_DialTimeout checks that a server that does not answer the dial is a 502, though Go's error for it matches
// context.DeadlineExceeded as that of a request whose own time ran out does.
func TestHttpegress_DialTimeout(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	dialErr := func() error {
		_, err := (&net.Dialer{Timeout: time.Nanosecond}).Dial("tcp", "127.0.0.1:1")
		return &url.Error{Op: "Get", URL: "http://127.0.0.1:1/", Err: err}
	}
	assert.True(errors.Is(dialErr(), context.DeadlineExceeded))
	svc := NewService()
	assert.Equal(http.StatusBadGateway, errors.StatusCode(svc.remoteError(t.Context(), dialErr())))
	ended, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	assert.Equal(http.StatusInternalServerError, errors.StatusCode(svc.remoteError(ended, dialErr())))
}

// TestHttpegress_BusHeaders checks that the headers that the bus adds to a message do not pass between the bus and the
// remote server, in either direction.
func TestHttpegress_BusHeaders(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	var received http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		w.Header().Set("Microbus-Fragment", "1/3")
		w.Header().Set("Microbus-Actor", "remote")
		w.Header().Set("Traceparent", "remote")
		w.Header().Set("Tracestate", "remote")
		w.Header().Set("X-Other", "kept")
		w.Write([]byte("ok"))
	}))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	req.Header.Set("Microbus-Actor", "caller")
	req.Header["microbus-baggage-x"] = []string{"caller"}
	req.Header.Set("Traceparent", "caller")
	req.Header.Set("Tracestate", "caller")
	req.Header.Set("X-Other", "kept")
	res, err := client.Do(ctx, req)
	if !assert.NoError(err) {
		return
	}
	body, err := io.ReadAll(res.Body)
	assert.Expect(
		err, nil,
		string(body), "ok",
		res.Header.Get("X-Other"), "kept",
		res.Header.Values("Microbus-Actor"), []string(nil),
		res.Header.Get("Traceparent") != "remote", true,
		res.Header.Get("Tracestate") != "remote", true,
		received.Get("X-Other"), "kept",
	)
	for k := range received {
		k = strings.ToLower(k)
		assert.False(strings.HasPrefix(k, "microbus-") || k == "traceparent" || k == "tracestate", k)
	}
}

// closeRecorder is a body that records whether it was closed.
type closeRecorder struct {
	io.Reader
	closed bool
}

// Close implements io.Closer.
func (cr *closeRecorder) Close() error {
	cr.closed = true
	return nil
}

// TestHttpegress_RequestHost checks that the client refuses a request whose Host is not that of its URL, which would
// reach another server than the one the URL names.
func TestHttpegress_RequestHost(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	var reached string
	egressMock := NewMock()
	egressMock.MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
		req, err := http.ReadRequest(bufio.NewReader(r.Body))
		if err != nil {
			return errors.Trace(err)
		}
		reached = req.URL.Hostname()
		return nil
	})
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(egressMock, tester)
	app.RunInTest(t)

	for _, tc := range []struct {
		url  string
		host string
		ok   bool
	}{
		{"https://a.example/x", "", true},
		{"https://a.example/x", "a.example", true},
		{"https://a.example/x", "A.Example:443", true},
		{"http://a.example:80/x", "a.example", true},
		{"https://a.example/x", "b.example", false},
		{"https://a.example/x", "a.example:444", false},
		{"http://a.example/x", "a.example:443", false},
	} {
		t.Run(tc.url+"_"+tc.host, func(t *testing.T) {
			assert := testarossa.For(t)

			reached = ""
			body := &closeRecorder{Reader: strings.NewReader("body")}
			req, err := http.NewRequest(http.MethodPost, tc.url, body)
			assert.NoError(err)
			req.Host = tc.host
			_, err = client.Do(ctx, req)
			assert.True(body.closed) // As http.Client does, whether or not it sends the request
			if tc.ok {
				assert.NoError(err)
				assert.Equal("a.example", strings.ToLower(reached))
			} else {
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
				assert.Equal("", reached)
			}
		})
	}

	t.Run("no_url", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := client.Do(ctx, &http.Request{})
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})
}

// TestHttpegress_URLCredentials checks that the user and password of a URL are sent as basic authentication, as
// http.Client sends them.
func TestHttpegress_URLCredentials(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(r.Header.Get("Authorization")))
	}))
	defer server.Close()

	received := func(res *http.Response, err error) string {
		if !assert.NoError(err) {
			return ""
		}
		body, err := io.ReadAll(res.Body)
		assert.NoError(err)
		return string(body)
	}

	for _, userInfo := range []string{"user:p%40ss", "user", ":pass"} {
		url := strings.Replace(server.URL, "://", "://"+userInfo+"@", 1)
		expected := received(http.Get(url))
		assert.True(strings.HasPrefix(expected, "Basic "), userInfo)
		assert.Equal(expected, received(client.Get(ctx, url)), userInfo)
		assert.Equal(expected, received(client.Post(ctx, url, "text/plain", "x")), userInfo)

		// The request of the caller is left as it is
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		assert.Equal(expected, received(client.Do(ctx, req)), userInfo)
		assert.Len(req.Header, 0, userInfo)

		// A header that the caller set is kept
		req.Header.Set("Authorization", "Bearer token")
		assert.Equal("Bearer token", received(client.Do(ctx, req)), userInfo)
	}
}

// TestHttpegress_UnparsableURL checks that the error of a URL that does not parse tells its hostname only, and none of
// what can hold a secret.
func TestHttpegress_UnparsableURL(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	client := httpegressapi.NewClient(connector.New("tester.client"))
	cases := []struct {
		url      string
		expected string
	}{
		{"https://api.example.com/v1?key=SECRET&q=\n", "invalid URL of host 'api.example.com'"},
		{"https://api.example.com:8443/SECRET/%zz", "invalid URL of host 'api.example.com'"},
		{"HTTP://API.example.com?key=SECRET\x00", "invalid URL of host 'API.example.com'"},
		{"https://192.0.2.1/%zz?key=SECRET", "invalid URL of host '192.0.2.1'"},
		{"https://user:SECRET@api.example.com/%zz", "invalid URL"},
		{"https://SECRET@api.example.com/%zz", "invalid URL"},
		{"https://SECRET:123/456@api.example.com/%zz", "invalid URL"},
		{"https://SECRET/456@api.example.com/%zz", "invalid URL"},
		{"https://SECRET?456@api.example.com/\x00", "invalid URL"},
		{"https://SECRET:123/456%40api.example.com/%zz", "invalid URL"},
		{"https://user:SECRET/", "invalid URL"},
		{"https://api.example.com:SECRET/", "invalid URL"},
		{"https://api.example.com%SECRET/", "invalid URL"},
		{"https://api example.com/SECRET", "invalid URL"},
		{"https://[SECRET/", "invalid URL"},
		{"://SECRET", "invalid URL"},
		{"SECRET\x7f", "invalid URL"},
	}
	for _, tc := range cases {
		t.Run(tc.url, func(t *testing.T) {
			assert := testarossa.For(t)
			_, getErr := client.Get(ctx, tc.url)
			_, postErr := client.Post(ctx, tc.url, "text/plain", "x")
			for _, err := range []error{getErr, postErr} {
				if assert.Error(err) {
					assert.Equal(tc.expected, err.Error())
					assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
					assert.NotContains(fmt.Sprintf("%+v", err), "SECRET") // In the properties, or in an error that it wraps
				}
			}
		})
	}
}

// TestHttpegress_ReusesConnections checks that the connections of concurrent requests to one host are kept for the
// requests that follow.
func TestHttpegress_ReusesConnections(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	const concurrent = 10
	var arrived sync.WaitGroup // Holds the requests of a round until all have arrived, each on a connection of its own
	var mu sync.Mutex
	conns := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		conns[r.RemoteAddr] = true
		mu.Unlock()
		arrived.Done()
		arrived.Wait()
		w.Write([]byte("ok"))
	}))
	defer server.Close()

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for range 3 {
		arrived.Add(concurrent)
		var done sync.WaitGroup
		for range concurrent {
			done.Go(func() {
				assert.NoError(callMakeRequest(reqCtx, svc, httptest.NewRecorder(), server.URL))
			})
		}
		done.Wait()
	}
	assert.Equal(concurrent, len(conns))
}

// TestHttpegress_ProtocolUpgrade checks that a response that switches protocols is refused, rather than read until the
// deadline of the request.
func TestHttpegress_ProtocolUpgrade(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	closed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"))
		io.Copy(io.Discard, conn) // Until the egress closes the connection
		close(closed)
	}))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	_, err := client.Do(ctx, req)
	assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		assert.True(false, "connection left open")
	}
}

// TestHttpegress_LargeResponseHeaders checks that a response is refused when its headers do not fit the messages of the
// bus, and that one just below the limit arrives whole.
func TestHttpegress_LargeResponseHeaders(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size, _ := strconv.Atoi(r.URL.Query().Get("headers"))
		for i := range size / 1024 {
			w.Header().Set("X-Large-"+strconv.Itoa(i), strings.Repeat("x", 1000))
		}
		length, _ := strconv.Atoi(r.URL.Query().Get("body"))
		w.Write(make([]byte, length))
	})
	http1 := httptest.NewServer(handler)
	defer http1.Close()
	http2 := httptest.NewUnstartedServer(handler)
	http2.EnableHTTP2 = true
	http2.StartTLS()
	defer http2.Close()
	trusting := newEgressTransport(false, &httpproxy.Config{})
	trusting.TLSClientConfig = http2.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	svc.client = newEgressClient(trusting)

	for _, url := range []string{http1.URL, http2.URL} {
		for _, body := range []int{2, 3 << 20} {
			t.Run(url+"_"+strconv.Itoa(body), func(t *testing.T) {
				assert := testarossa.For(t)

				res, err := client.Get(ctx, url+"?headers=28000&body="+strconv.Itoa(body))
				if assert.NoError(err) {
					received, err := io.ReadAll(res.Body)
					assert.NoError(err)
					assert.Len(received, body)
					assert.Len(res.Header.Get("X-Large-26"), 1000)
				}
				_, err = client.Get(ctx, url+"?headers=40000&body="+strconv.Itoa(body))
				assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
			})
		}
	}
}

// TestHttpegress_FragmentedRequestBuffer checks that a request that is not in one buffer is copied into one of its
// size.
func TestHttpegress_FragmentedRequestBuffer(t *testing.T) { // MARKER: MakeRequest
	// No parallel: measures what the process allocates
	assert := testarossa.For(t)

	body := strings.Repeat("0123456789abcdef", 1<<20) // 16MB
	proxied := "POST http://example.com/x HTTP/1.1\r\nHost: example.com\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\n\r\n" + body
	for _, length := range []int64{int64(len(proxied)), -1} {
		r := httptest.NewRequest(http.MethodPost, "/make-request", io.NopCloser(strings.NewReader(proxied)))
		r.ContentLength = length
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		req, err := NewService().readProxiedRequest(r)
		runtime.ReadMemStats(&after)
		if !assert.NoError(err) {
			return
		}
		if length > 0 {
			assert.True(after.TotalAlloc-before.TotalAlloc < uint64(len(proxied))*5/4)
		}
		for range 2 {
			received, err := io.ReadAll(req.Body)
			assert.NoError(err)
			assert.True(string(received) == body)
			req.Body, err = req.GetBody()
			assert.NoError(err)
		}
	}
}

// TestHttpegress_ReplacedDefaultTransport checks that the egress has a transport of its own when the application
// replaced Go's default with a round tripper of another type.
func TestHttpegress_ReplacedDefaultTransport(t *testing.T) { // MARKER: MakeRequest
	// No parallel - Replaces http.DefaultTransport
	assert := testarossa.For(t)

	original := http.DefaultTransport.(*http.Transport)
	http.DefaultTransport = roundTripperFunc(original.RoundTrip)
	defer func() { http.DefaultTransport = original }()

	transport := newEgressTransport(true, &httpproxy.Config{})
	expected := original.Clone()
	assert.Expect(
		transport.ForceAttemptHTTP2, expected.ForceAttemptHTTP2,
		transport.MaxIdleConns, expected.MaxIdleConns,
		transport.IdleConnTimeout, expected.IdleConnTimeout,
		transport.TLSHandshakeTimeout, expected.TLSHandshakeTimeout,
		transport.ExpectContinueTimeout, expected.ExpectContinueTimeout,
		transport.DialContext != nil, true,
		transport.Proxy != nil, true,
	)
}

// TestHttpegress_DefaultTLSDialer checks that the egress does not dial with the TLS dialer that the application gave Go's
// default transport, which would bypass its own dialer, and that it logs a warning of it.
func TestHttpegress_DefaultTLSDialer(t *testing.T) { // MARKER: MakeRequest
	// No parallel: replaces http.DefaultTransport, and sets environment variables
	original := http.DefaultTransport.(*http.Transport)
	defer func() { http.DefaultTransport = original }()
	server := httptest.NewTLSServer(nil)
	defer server.Close()

	const warning = "Ignoring the TLS dialer of http.DefaultTransport"
	var dialed atomic.Bool
	dial := func(network string, addr string) (net.Conn, error) {
		dialed.Store(true)
		return tls.Dial(network, addr, &tls.Config{InsecureSkipVerify: true})
	}
	for _, name := range []string{"none", "DialTLS", "DialTLSContext"} {
		t.Run(name, func(t *testing.T) {
			assert := testarossa.For(t)

			var mux sync.Mutex
			logs := ""
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.URL.Path == "/v1/logs" {
					mux.Lock()
					logs += string(body)
					mux.Unlock()
				}
			}))
			defer collector.Close()
			for name, value := range map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": collector.URL,
				"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
			} {
				env.Push(name, value)
				defer env.Pop(name)
			}
			dialed.Store(false)
			customized := original.Clone()
			switch name {
			case "DialTLS":
				customized.DialTLS = dial
			case "DialTLSContext":
				customized.DialTLSContext = func(_ context.Context, network string, addr string) (net.Conn, error) {
					return dial(network, addr)
				}
			}
			http.DefaultTransport = customized

			t.Run("app", func(t *testing.T) { // The logs are exported by the end of it, when the app shuts down
				assert := testarossa.For(t)

				svc := NewService()
				tester := connector.New("tester.client")
				app := application.New()
				app.Add(svc, tester)
				app.RunInTest(t)
				_, err := httpegressapi.NewClient(tester).Get(t.Context(), server.URL)
				assert.Equal(http.StatusBadGateway, errors.StatusCode(err)) // The certificate of the server is not trusted
			})
			mux.Lock()
			assert.Equal(name != "none", strings.Contains(logs, warning))
			mux.Unlock()

			// The guard of LAB and PROD
			guarded := newEgressClient(newEgressTransport(true, &httpproxy.Config{}))
			_, err := guarded.Get(server.URL)
			assert.Equal(http.StatusForbidden, errors.StatusCode(err))
			assert.False(dialed.Load())
		})
	}
}

// TestHttpegress_UnlimitedIdleConnections checks that a host may take all the idle connections also when the application
// removed the limit on them from Go's default transport.
func TestHttpegress_UnlimitedIdleConnections(t *testing.T) { // MARKER: MakeRequest
	// No parallel: replaces http.DefaultTransport
	assert := testarossa.For(t)

	original := http.DefaultTransport.(*http.Transport)
	unlimited := original.Clone()
	unlimited.MaxIdleConns = 0
	http.DefaultTransport = unlimited
	defer func() { http.DefaultTransport = original }()

	transport := newEgressTransport(true, &httpproxy.Config{})
	assert.Expect(
		transport.MaxIdleConns, 0,
		transport.MaxIdleConnsPerHost, math.MaxInt,
	)
}

// roundTripperFunc is a function that implements http.RoundTripper.
type roundTripperFunc func(req *http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// TestHttpegress_RedirectWithBody checks that the egress follows a redirect that keeps the method and the body, with a
// body of any framing, and that it does not send the body to a destination it refuses.
func TestHttpegress_RedirectWithBody(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	var reached atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if err == nil {
			http.Redirect(w, r, "/final", status)
			return
		}
		reached.Add(1)
		w.Header().Set("X-Method", r.Method)
		w.Header().Set("X-Length", strconv.FormatInt(r.ContentLength, 10))
		io.Copy(w, r.Body)
	}))
	defer server.Close()

	small := "hello"
	large := strings.Repeat("0123456789abcdef", 3<<16) // 3MB, which arrives at the egress in fragments
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		chunked bool
		method  string // At the final destination
	}{
		{"307", http.StatusTemporaryRedirect, small, false, "POST"},
		{"308", http.StatusPermanentRedirect, small, false, "POST"},
		{"307_fragmented", http.StatusTemporaryRedirect, large, false, "POST"},
		{"307_chunked", http.StatusTemporaryRedirect, small, true, "POST"},
		{"307_without_body", http.StatusTemporaryRedirect, "", false, "POST"},
		{"303", http.StatusSeeOther, small, false, "GET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)

			req, err := http.NewRequest("POST", server.URL+"/"+strconv.Itoa(tc.status), strings.NewReader(tc.body))
			assert.NoError(err)
			length := strconv.Itoa(len(tc.body))
			if tc.chunked {
				req.ContentLength = -1
				length = "-1"
			}
			expected := tc.body
			if tc.method == "GET" {
				expected, length = "", "0"
			}
			res, err := client.Do(ctx, req)
			if assert.NoError(err) {
				body, err := io.ReadAll(res.Body)
				assert.NoError(err)
				assert.Expect(
					res.StatusCode, http.StatusOK,
					res.Header.Get("X-Method"), tc.method,
					res.Header.Get("X-Length"), length,
					string(body) == expected, true,
				)
			}
		})
	}

	t.Run("refused_destination", func(t *testing.T) {
		assert := testarossa.For(t)

		// The transport of an internet-reachable deployment, with a public site that redirects to an internal address
		guarded := newEgressClient(newEgressTransport(true, &httpproxy.Config{}))
		transport := guarded.Transport
		guarded.Transport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Hostname() != "public.example" {
				return transport.RoundTrip(req)
			}
			return &http.Response{
				StatusCode: http.StatusTemporaryRedirect,
				Header:     http.Header{"Location": []string{server.URL + "/final"}},
				Body:       http.NoBody,
				Request:    req,
			}, nil
		})
		svc.client = guarded
		reached.Store(0)
		_, err := client.Post(ctx, "http://public.example/", "", small)
		if assert.Error(err) {
			assert.Equal(http.StatusForbidden, errors.StatusCode(err))
		}
		assert.Equal(int32(0), reached.Load())
	})
}

// TestHttpegress_Referer checks that a redirect to another host does not tell it the URL that redirected, whose query can
// carry a credential, and that a Referer that the caller set is kept.
func TestHttpegress_Referer(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	// Redirects to each of the URLs in turn, and responds with the Referer that the last of them received
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		to := r.URL.Query()["to"]
		if len(to) == 0 {
			w.Write([]byte(r.Header.Get("Referer")))
			return
		}
		http.Redirect(w, r, to[0]+"/?"+url.Values{"key": {"s3cret"}, "to": to[1:]}.Encode(), http.StatusFound)
	})
	first := httptest.NewServer(handler)
	defer first.Close()
	other := httptest.NewServer(handler)
	defer other.Close()

	for _, tc := range []struct {
		name     string
		to       []string
		set      string
		expected string
	}{
		{"same_host", []string{first.URL}, "", first.URL + "/?key=s3cret&to=" + url.QueryEscape(first.URL)},
		{"other_host", []string{other.URL}, "", ""},
		{"there_and_back", []string{other.URL, first.URL}, "", ""},
		{"within_other_host", []string{other.URL, other.URL}, "", other.URL + "/?key=s3cret&to=" + url.QueryEscape(other.URL)},
		{"set_by_caller", []string{other.URL}, "https://page.example/", "https://page.example/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)

			req, err := http.NewRequest(http.MethodGet, first.URL+"/?"+url.Values{"key": {"s3cret"}, "to": tc.to}.Encode(), nil)
			assert.NoError(err)
			if tc.set != "" {
				req.Header.Set("Referer", tc.set)
			}
			res, err := client.Do(ctx, req)
			if assert.NoError(err) {
				referer, err := io.ReadAll(res.Body)
				assert.NoError(err)
				assert.Equal(tc.expected, string(referer))
			}
		})
	}
}

// TestHttpegress_UserAgent checks that the User-Agent is the one the caller set, and that none is sent when the caller set
// it to blank, as with http.Client.
func TestHttpegress_UserAgent(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	var received []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Values("User-Agent")
	}))
	defer server.Close()

	for _, userAgent := range []string{"", "Custom/1.0"} {
		req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
		req.Header.Set("User-Agent", userAgent)
		_, err := client.Do(ctx, req)
		if assert.NoError(err) {
			assert.Equal(userAgent, strings.Join(received, ","))
			assert.Equal(userAgent != "", len(received) > 0)
		}
	}
}

// TestHttpegress_BodilessResponse checks that a 204 and a 304 keep the headers that describe a body that is not there, and
// that the length they declare does not count against the memory limit.
func TestHttpegress_BodilessResponse(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)
	svc.SetResponseMemoryLimit(2) // 2MB, a quarter of which holds responses

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", "600000")
		w.WriteHeader(status)
	}))
	server.EnableHTTP2 = true // Go's client ignores the length that these declare over HTTP/1.1
	server.StartTLS()
	defer server.Close()
	trusting := newEgressTransport(false, &httpproxy.Config{})
	trusting.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	svc.client = newEgressClient(trusting)

	for _, status := range []int{http.StatusNoContent, http.StatusNotModified} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.Get(ctx, server.URL+"/"+strconv.Itoa(status))
			if assert.NoError(err) {
				length := "600000"
				if status == http.StatusNoContent {
					length = "" // The bus sends none with a 204
				}
				assert.Expect(
					res.StatusCode, status,
					res.Header.Get("Content-Encoding"), "gzip",
					res.Header.Get("Content-Length"), length,
					res.ContentLength, int64(0),
				)
			}
		})
	}
}

// TestHttpegress_MaxResponseSize checks that a response over the limit is refused, whatever its framing, that a request can
// set a limit of its own, and that the remote server is not told of it.
func TestHttpegress_MaxResponseSize(t *testing.T) { // MARKER: MaxResponseSize
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := httpegressapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)
	svc.SetMaxResponseSize(1)

	const mb = 1 << 20
	var told atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Max-Response-Size")) > 0 {
			told.Store(true)
		}
		size, _ := strconv.Atoi(r.URL.Query().Get("size"))
		body := make([]byte, size)
		switch r.URL.Path {
		case "/declared":
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.Write(body)
		case "/chunked":
			w.(http.Flusher).Flush()
			w.Write(body)
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			zw.Write(body)
			zw.Close()
		case "/stalled":
			// Declares a length, then sends nothing until the request is abandoned
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	defer server.Close()

	for _, tc := range []struct {
		name   string
		size   int
		header []string // On the request
		option string   // On the message to the egress
		status int
	}{
		{"at_config", mb, nil, "", http.StatusOK},
		{"over_config", mb + 1, nil, "", http.StatusBadGateway},
		{"raised", 2 * mb, []string{"2097152"}, "", http.StatusOK},
		{"over_raised", 2*mb + 1, []string{"2097152"}, "", http.StatusBadGateway},
		{"over_lowered", 1001, []string{"1000"}, "", http.StatusBadGateway},
		{"raised_by_option", 2 * mb, nil, "2097152", http.StatusOK},
		{"header_before_option", 1001, []string{"1000"}, "2097152", http.StatusBadGateway},
		{"zero", 1, []string{"0"}, "", http.StatusBadRequest},
		{"negative", 1, []string{"-1"}, "", http.StatusBadRequest},
		{"not_a_number", 1, []string{"2MB"}, "", http.StatusBadRequest},
		{"blank", 1, []string{""}, "", http.StatusBadRequest},
		{"blank_before_option", 1, []string{""}, "2097152", http.StatusBadRequest},
		{"repeated", 1, []string{"1000", "2000"}, "", http.StatusBadRequest},
		{"blank_and_number", 1, []string{"", "1000"}, "", http.StatusBadRequest},
	} {
		for _, framing := range []string{"declared", "chunked", "gzip"} {
			t.Run(tc.name+"_"+framing, func(t *testing.T) {
				assert := testarossa.For(t)

				req, err := http.NewRequest(http.MethodGet, server.URL+"/"+framing+"?size="+strconv.Itoa(tc.size), nil)
				assert.NoError(err)
				if tc.header != nil {
					req.Header["Max-Response-Size"] = tc.header
				}
				res, err := client.WithOptions(pub.Header("Max-Response-Size", tc.option)).Do(ctx, req)
				if tc.status == http.StatusOK {
					if assert.NoError(err) {
						body, err := io.ReadAll(res.Body)
						assert.NoError(err)
						assert.Len(body, tc.size)
					}
					return
				}
				if assert.Error(err) {
					assert.Equal(tc.status, errors.StatusCode(err))
					assert.NotContains(err.Error(), "memory") // That is temporary, where this is not
				}
			})
		}
	}
	assert := testarossa.For(t)
	assert.False(told.Load())

	// A response that declares a length over the limit is refused before it is read
	stallCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, err := client.Get(stallCtx, server.URL+"/stalled?size="+strconv.Itoa(2*mb))
	assert.Equal(http.StatusBadGateway, errors.StatusCode(err))

	// A response without a body is not refused for the length that it declares
	req, _ := http.NewRequest(http.MethodHead, server.URL+"/declared?size="+strconv.Itoa(2*mb), nil)
	res, err := client.Do(ctx, req)
	if assert.NoError(err) {
		assert.Equal(int64(2*mb), res.ContentLength)
	}
}

// TestHttpegress_DialAddr checks the address that identifies a proxy, which must be the one that the transport dials.
func TestHttpegress_DialAddr(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	for u, expected := range map[string]string{
		"http://proxy.example":         "proxy.example:80",
		"https://proxy.example":        "proxy.example:443",
		"socks5://proxy.example":       "proxy.example:1080",
		"socks5h://proxy.example":      "proxy.example:1080",
		"http://PROXY.example:3128/x":  "proxy.example:3128",
		"https://b\u00fccher.example/": "xn--bcher-kva.example:443",
		"http://[::1]":                 "[::1]:80",
	} {
		parsed, err := url.Parse(u)
		if assert.NoError(err) {
			assert.Equal(expected, dialAddr(parsed), u)
		}
	}
}

// TestHttpegress_InvalidProxyFailsStartup checks that the egress does not start in LAB and PROD with a proxy setting that
// does not parse, and that the error does not tell its value.
func TestHttpegress_InvalidProxyFailsStartup(t *testing.T) { // MARKER: MakeRequest
	// No parallel: sets an environment variable
	t.Setenv("HTTPS_PROXY", "http://user:s3cret@proxy%zz:3128")
	for _, deployment := range []string{connector.LAB, connector.PROD} {
		t.Run(deployment, func(t *testing.T) {
			assert := testarossa.For(t)

			svc := NewService()
			svc.SetDeployment(deployment)
			err := svc.OnStartup(t.Context())
			if assert.Error(err) {
				assert.Contains(err.Error(), "HTTPS_PROXY")
				assert.NotContains(err.Error(), "s3cret")
			}
		})
	}
}

// TestHttpegress_Deployed checks the egress as it starts in LAB and PROD: that it refuses an internal destination, sends the
// others through the proxy that the environment names, and records the status of each response, but no credentials.
func TestHttpegress_Deployed(t *testing.T) { // MARKER: MakeRequest
	for _, deployment := range []string{connector.LAB, connector.PROD} {
		t.Run(deployment, func(t *testing.T) {
			// No parallel: sets environment variables, and the configurator reads the working directory
			t.Chdir(t.TempDir())
			ctx := t.Context()
			assert := testarossa.For(t)

			var mux sync.Mutex
			exported := ""
			spans := map[string]int64{} // The status of the span of each request to a remote server, by its hostname
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mux.Lock()
				defer mux.Unlock()
				exported += string(body)
				var req collectortrace.ExportTraceServiceRequest
				if r.URL.Path != "/v1/traces" || proto.Unmarshal(body, &req) != nil {
					return
				}
				for _, rs := range req.ResourceSpans {
					for _, ss := range rs.ScopeSpans {
						for _, span := range ss.Spans {
							for _, attr := range span.Attributes {
								if span.Kind == prototrace.Span_SPAN_KIND_CLIENT && attr.Key == "http.status_code" {
									spans[span.Name] = attr.Value.GetIntValue()
								}
							}
						}
					}
				}
			}))
			defer collector.Close()
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Hostname() {
				case "failing.example":
					w.WriteHeader(http.StatusServiceUnavailable)
				case "dropped.example":
					panic(http.ErrAbortHandler)
				}
			}))
			defer proxy.Close()
			var reached atomic.Bool
			internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached.Store(true)
			}))
			defer internal.Close()

			for name, value := range map[string]string{
				"MICROBUS_DEPLOYMENT":         deployment,
				"MICROBUS_PLANE":              utils.RandomIdentifier(12),
				"OTEL_EXPORTER_OTLP_ENDPOINT": collector.URL,
				"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
				"HTTP_PROXY":                  strings.Replace(proxy.URL, "://", "://user:s3cret@", 1),
			} {
				env.Push(name, value)
				defer env.Pop(name)
			}
			svc := NewService()
			tester := connector.New("tester.client")
			client := httpegressapi.NewClient(tester)
			app := application.New() // RunInTest would run it in TESTING
			app.Add(configurator.NewService())
			app.Add(svc, tester)
			err := app.Startup(ctx)
			if err != nil && strings.Contains(err.Error(), "insecure transport") {
				t.Skip("PROD does not start over NATS without TLS")
			}
			if !assert.NoError(err) {
				return
			}

			for u, expected := range map[string]int{
				"http://ok.example":      http.StatusOK,
				"http://failing.example": http.StatusServiceUnavailable,
				"http://dropped.example": http.StatusBadGateway,
				internal.URL:             http.StatusForbidden,
			} {
				res, err := client.Get(ctx, u+"/s3cret?key=s3cret")
				if err != nil {
					assert.Equal(expected, errors.StatusCode(err), u)
				} else {
					assert.Equal(expected, res.StatusCode, u)
				}
			}
			assert.False(reached.Load())
			err = app.Shutdown(ctx) // Exports the spans
			assert.NoError(err)

			expected := map[string]int64{
				"ok.example":      http.StatusOK,
				"failing.example": http.StatusServiceUnavailable,
				"dropped.example": http.StatusBadGateway,
				"127.0.0.1":       http.StatusForbidden,
			}
			if deployment == connector.PROD {
				// Only the traces that are forced are exported, and a refusal, which a client can cause, forces none
				expected = map[string]int64{"dropped.example": http.StatusBadGateway}
			}
			mux.Lock()
			defer mux.Unlock()
			assert.Equal(expected, spans)
			assert.NotContains(exported, "s3cret")
		})
	}
}
