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
	"net"
	"net/http"
	"net/http/httptest"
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
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
	"golang.org/x/net/http/httpproxy"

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

func TestHttpegress_MakeRequest(t *testing.T) { // MARKER: MakeRequest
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
		// the upstream saw its request cancelled.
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

		// A caller that asks for a coding, or for a range, gets the response as the upstream encoded it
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

		// A body that does not decode is the upstream's error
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
		svc.SetResponseMemoryLimit(1) // 1MB, half of which holds responses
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

// MARKER: MakeRequest

func TestHttpegress_IsBlockedIP(t *testing.T) { // MARKER: MakeRequest
	assert := testarossa.For(t)

	blocked := []string{
		"127.0.0.1", "::1", // loopback
		"169.254.169.254",                       // cloud metadata (link-local)
		"10.1.2.3", "172.16.0.1", "192.168.1.1", // RFC1918 private
		"fd00:ec2::254", // IPv6 unique-local (AWS metadata)
		"0.0.0.0", "::", // unspecified
		"::ffff:127.0.0.1",              // IPv4-mapped loopback
		"100.64.0.1", "100.127.255.254", // shared address space (carrier-grade NAT)
		"0.1.2.3", "192.0.0.1", "198.18.0.1", "198.19.255.255", "240.0.0.1", "255.255.255.255", // reserved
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
		"2001:4860:4860::8888",                                          // public IPv6
		"100.63.255.255", "100.128.0.1", "198.17.255.255", "198.20.0.1", // just outside the blocked ranges
		"64:ff9b::808:808", "2002:808:808::1", // NAT64 and 6to4 of 8.8.8.8
	}
	for _, s := range allowed {
		assert.False(isBlockedIP(net.ParseIP(s)), "expected %s to be allowed", s)
	}
}

func TestHttpegress_CheckProxiedHost(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	assert := testarossa.For(t)

	allowed := []string{
		"example.com", "Example.COM", "example.com.", "www.example.co.uk", "123.example.com", "xn--bcher-kva.de",
		"b\u00fccher.de", "8.8.8.8", "2001:4860:4860::8888",
	}
	for _, host := range allowed {
		assert.NoError(checkProxiedHost(host), "expected %s to be allowed", host)
	}
	blocked := []string{
		"169.254.169.254", "10.0.0.1", "127.0.0.1", "::1", "::ffff:127.0.0.1", // non-public IP literals
		"localhost", "LOCALHOST", "localhost.", "api.localhost", // localhost and names under it
		"2852039166", "0x7f000001", "0177.0.0.1", "0x7f.0.0.1", "127.1", "127.0.1", "0x", // non-standard IPv4 forms
		"example.123", "under_score.example.com", "-example.com", "example-.com", "a..b", "", // not standard hostnames
		"fe80::1%eth0",
	}
	for _, host := range blocked {
		err := checkProxiedHost(host)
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
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("direct"))
	}))
	defer upstream.Close()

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
	res, err := client.Do(req)
	if assert.NoError(err) {
		res.Body.Close()
	}
	assert.Equal(int32(2), proxied.Load())

	// The config never proxies loopback destinations, so they are dialed directly and the dial check refuses them,
	// including the proxy itself
	for _, u := range []string{upstream.URL, proxy.URL} {
		_, err := get(u)
		if assert.Error(err, "expected %s to be refused", u) {
			assert.Equal(http.StatusForbidden, errors.StatusCode(err), u)
		}
	}
	assert.Equal(int32(2), proxied.Load())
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
		err := checkProxyConfig(&httpproxy.Config{HTTPSProxy: invalid})
		if assert.Error(err, invalid) {
			assert.Contains(err.Error(), "HTTPS_PROXY")
			assert.NotContains(err.Error(), "s3cret")
		}
	}
}

func TestHttpegress_RefusedDestinationIsForbidden(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("reached"))
	}))
	defer upstream.Close()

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
	err := callMakeRequest(reqCtx, svc, httptest.NewRecorder(), upstream.URL)
	if assert.Error(err) {
		assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	}
}

// trackedServer is an upstream web server that tracks its connections by remote address.
type trackedServer struct {
	*httptest.Server
	mu   sync.Mutex
	open map[string]bool
}

// newTrackedServer creates an upstream web server that is closed when the test completes. The caller starts it.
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

func TestHttpegress_ReleasesUpstreamConnections(t *testing.T) { // MARKER: MakeRequest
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

	// Only the handler can release the upstream connection, because the context outlives the handler. A released
	// connection is either closed or idle, and closing the idle connections then closes it upstream.
	released := func() bool {
		svc.client.CloseIdleConnections()
		return ts.openConns() == 0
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
		assert.True(waitUntil(5*time.Second, released), "upstream connection not released")
	})

	t.Run("decoder_error", func(t *testing.T) {
		assert := testarossa.For(t)
		reqCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()

		err := callMakeRequest(reqCtx, svc, httptest.NewRecorder(), ts.URL+"/bad-gzip")
		assert.Error(err)
		assert.True(waitUntil(5*time.Second, released), "upstream connection not released")
	})

	t.Run("writer_error", func(t *testing.T) {
		assert := testarossa.For(t)
		reqCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()

		err := callMakeRequest(reqCtx, svc, failingWriter{httptest.NewRecorder()}, ts.URL+"/large")
		assert.Error(err)
		assert.True(waitUntil(5*time.Second, released), "upstream connection not released")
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
			// The redirect makes the egress begin a new upstream request while the shutdown drains it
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

	// Hold a request upstream while the microservice shuts down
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
		t.Fatal("request did not reach upstream")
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

	c := newEgressClient(&http.Transport{})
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

	// Replace the client with one that trusts the upstream's certificate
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
		t.Fatal("request did not reach upstream")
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

func TestHTTPEgress_MakeRequest(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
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

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.MakeRequest(ctx, "", nil)
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/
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

// TestHttpegress_ConnectionHeader checks that the Connection and Keep-Alive headers of the upstream, which are about its
// connection to the egress, are not passed on.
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
