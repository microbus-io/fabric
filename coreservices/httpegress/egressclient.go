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
	"context"
	"net"
	"net/http"
	"sync"

	"github.com/microbus-io/errors"
)

// egressClient is the HTTP client of the microservice.
// Once retired, it closes every connection it dialed as soon as it has no requests in flight.
type egressClient struct {
	*http.Client
	mu       sync.Mutex
	conns    map[*trackedConn]bool
	inFlight int
	retired  bool
}

// newEgressClient creates a client that sends requests over the transport and tracks the connections it dials.
func newEgressClient(transport *http.Transport) *egressClient {
	c := &egressClient{
		conns: map[*trackedConn]bool{},
	}
	dial := transport.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err // No trace
		}
		return c.track(conn), nil
	}
	c.Client = &http.Client{
		Transport:     transport,
		CheckRedirect: checkRedirect,
	}
	return c
}

// checkRedirect limits the redirects of a request to 10, as Go's default does, and removes the Referer that Go adds to one
// that leads to another host.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	setByCaller := via[0].Header.Get("Referer") != ""
	if !setByCaller && req.URL.Host != via[len(via)-1].URL.Host {
		req.Header.Del("Referer")
	}
	return nil
}

// acquire registers a request in flight.
func (c *egressClient) acquire() {
	c.mu.Lock()
	c.inFlight++
	c.mu.Unlock()
}

// release unregisters a request in flight. It is called after the request's response body is closed.
func (c *egressClient) release() {
	c.mu.Lock()
	c.inFlight--
	done := c.retired && c.inFlight == 0
	c.mu.Unlock()
	if done {
		c.closeConns()
	}
}

// retire marks the client to close its connections once it has no requests in flight.
func (c *egressClient) retire() {
	c.mu.Lock()
	c.retired = true
	done := c.inFlight == 0
	c.mu.Unlock()
	if done {
		c.closeConns()
	}
}

// closeConns closes the idle connections, and then every other connection that is still open, as long as the client
// is retired and has no requests in flight. A request cannot acquire the client while the connections are closing.
func (c *egressClient) closeConns() {
	c.CloseIdleConnections()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.retired || c.inFlight != 0 {
		return
	}
	for conn := range c.conns {
		delete(c.conns, conn)
		conn.Conn.Close()
	}
}

// track wraps a newly dialed connection so that the client can close it.
func (c *egressClient) track(conn net.Conn) net.Conn {
	tc := &trackedConn{Conn: conn, client: c}
	c.mu.Lock()
	c.conns[tc] = true
	c.mu.Unlock()
	return tc
}

// trackedConn is a connection dialed by an egress client.
type trackedConn struct {
	net.Conn
	client *egressClient
}

// Close closes the connection and stops tracking it.
func (tc *trackedConn) Close() error {
	tc.client.mu.Lock()
	delete(tc.client.conns, tc)
	tc.client.mu.Unlock()
	return tc.Conn.Close()
}
