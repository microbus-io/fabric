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
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"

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
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(time.Second):
		case <-r.Context().Done():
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

		// Shorter deadline: the egress call is now bounded by the caller's context, so the outbound request
		// is cancelled at the deadline instead of running to completion (or leaking) behind the bus timeout.
		shortCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err = client.Get(shortCtx, ts.URL+"/slow")
		cancel()
		if assert.Error(err) {
			assert.Contains(err.Error(), "deadline exceeded")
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

		for _, algo := range []string{"br", "gzip", "deflate"} {
			req, err := http.NewRequest(http.MethodGet, ts.URL+"/"+algo+"-compressed", nil)
			assert.NoError(err)
			req.Header.Set("Accept-Encoding", "gzip")

			resp, err := client.Do(ctx, req)
			if assert.NoError(err) {
				assert.Equal(http.StatusOK, resp.StatusCode)
				raw, _ := io.ReadAll(resp.Body)
				// Response is never encoded
				assert.Equal("", resp.Header.Get("Content-Encoding"))
				assert.Equal("The quick brown fox jumps over the lazy dog", string(raw))
				assert.Equal(strconv.Itoa(len("The quick brown fox jumps over the lazy dog")), resp.Header.Get("Content-Length"))
			}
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
		"::ffff:127.0.0.1", // IPv4-mapped loopback
	}
	for _, s := range blocked {
		assert.True(isBlockedIP(net.ParseIP(s)), "expected %s to be blocked", s)
	}

	allowed := []string{
		"8.8.8.8", "1.1.1.1", "93.184.216.34", // public IPv4
		"2001:4860:4860::8888", // public IPv6
	}
	for _, s := range allowed {
		assert.False(isBlockedIP(net.ParseIP(s)), "expected %s to be allowed", s)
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
		svc.client.Load().CloseIdleConnections()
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
			// The redirect makes the egress begin a new upstream request after the shutdown hook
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
	retiring := svc.client.Load()
	shutDown := make(chan error, 1)
	go func() {
		shutDown <- svc.Shutdown(ctx)
	}()
	assert.True(waitUntil(5*time.Second, retiring.isRetired), "client not retired")

	// The request completes after the shutdown hook, and its connections are closed rather than left idle
	releaseHold()
	res := <-responded
	if assert.NoError(res.err) {
		assert.Equal("ok", res.body)
	}
	assert.NoError(<-shutDown)
	assert.True(waitUntil(5*time.Second, func() bool { return ts.openConns() == 0 }), "connection left open")
	assert.Zero(retiring.openConns())
}

func TestHttpegress_RetiredClientOutlivesRestart(t *testing.T) { // MARKER: MakeRequest
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	entered := make(chan string, 1)
	release := make(chan bool)
	ts := newTrackedServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			entered <- r.RemoteAddr
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		w.Write([]byte(r.RemoteAddr))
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

	// Hold a request of the first lifetime upstream, through a shutdown and a restart
	reqCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	held := make(chan error, 1)
	go func() {
		held <- callMakeRequest(reqCtx, svc, httptest.NewRecorder(), ts.URL+"/hold")
	}()
	var holdAddr string
	select {
	case holdAddr = <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("request did not reach upstream")
	}
	retiring := svc.client.Load()
	err := svc.Shutdown(ctx)
	assert.NoError(err)
	assert.True(retiring.isRetired())
	assert.True(ts.isOpen(holdAddr))
	err = svc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	fresh := svc.client.Load()
	assert.True(fresh != retiring, "client not replaced")

	// The second lifetime pools a connection of its own
	readAddr := func(resp *http.Response, err error) string {
		if !assert.NoError(err) {
			return ""
		}
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	freshAddr := readAddr(client.Get(ctx, ts.URL+"/ok"))
	assert.NotEqual("", freshAddr)
	assert.NotEqual(holdAddr, freshAddr)

	// Completing the held request closes the retired client's connection, and not the new client's
	releaseHold()
	assert.NoError(<-held)
	assert.True(waitUntil(5*time.Second, func() bool { return !ts.isOpen(holdAddr) }), "retired connection left open")
	assert.Zero(retiring.openConns())
	assert.True(ts.isOpen(freshAddr), "new client's connection closed")
	assert.Equal(freshAddr, readAddr(client.Get(ctx, ts.URL+"/ok")))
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
	svc.client.Store(newEgressClient(ts.Client().Transport.(*http.Transport).Clone()))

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
	retiring := svc.client.Load()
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
