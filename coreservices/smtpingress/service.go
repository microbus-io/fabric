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

package smtpingress

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emersion/go-smtp"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/smtpingress/smtpingressapi"
	"github.com/microbus-io/fabric/httpx"
	"golang.org/x/net/netutil"
)

const (
	// connTimeout bounds each read from a connection and each reply written to it.
	connTimeout = 30 * time.Second
	// drainSilence is how long a client must send nothing for drain to take its upload as finished.
	drainSilence = time.Second
	// maxRecipients is the most recipients a message may have, the minimum that RFC 5321 asks a server to accept.
	maxRecipients = 100
)

/*
Service implements the smtp.ingress.core microservice.

The SMTP ingress microservice listens for incoming emails and fires corresponding events.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	servers []*smtpServer
	serving sync.WaitGroup
	stopped bool
	mux     sync.Mutex

	certs       *httpx.CertStore
	certsCancel context.CancelFunc
	certsDone   chan struct{}
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	svc.certs = httpx.NewCertStore("", svc)
	svc.certs.Load(ctx)
	var certsCtx context.Context
	certsCtx, svc.certsCancel = context.WithCancel(svc.Lifetime())
	certsDone := make(chan struct{})
	svc.certsDone = certsDone
	go func() {
		defer close(certsDone)
		_ = svc.certs.Watch(certsCtx) // Returns only once cancelled
	}()

	svc.mux.Lock()
	defer svc.mux.Unlock()
	err = svc.startServer(ctx)
	return errors.Trace(err)
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	svc.mux.Lock()
	svc.stopped = true
	svc.stopServer(ctx)
	svc.mux.Unlock()

	if svc.certsCancel != nil {
		svc.certsCancel()
		// A scan in progress observes the cancellation only once it completes
		select {
		case <-svc.certsDone:
		case <-ctx.Done():
		}
	}
	return nil
}

// smtpServer is the SMTP server of one port.
type smtpServer struct {
	server   *smtp.Server
	listener *trackingListener
}

// startServer listens on the ports and starts serving SMTP on them, unless the server is disabled. A port that cannot
// start does not keep the others from starting. svc.mux must be held.
func (svc *Service) startServer(_ context.Context) (err error) {
	if !svc.Enabled() {
		return nil
	}
	entries, err := svc.Ports().Entries()
	if err != nil {
		return errors.Trace(err)
	}
	if len(entries) == 0 {
		return nil
	}
	domain, err := os.Hostname()
	if err != nil || domain == "" {
		domain = "localhost"
	}
	shared := &limits{
		workers:  make(chan struct{}, svc.Workers()),
		memLimit: int64(svc.MemoryLimit()) << 20,
	}
	maxClients := max(1, svc.MaxClients()/len(entries))
	var failures []error
	for _, entry := range entries {
		err := svc.startPort(entry, domain, maxClients, shared)
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// startPort listens on a port and starts serving SMTP on it, with STARTTLS if the port is marked "tls". svc.mux must
// be held.
func (svc *Service) startPort(entry smtpingressapi.PortEntry, domain string, maxClients int, shared *limits) error {
	var tlsConfig *tls.Config
	if entry.TLS {
		// Many senders send no SNI, so the port needs a certificate that a client without SNI is served
		if !svc.certs.ServesPort(entry.Port) {
			return errors.New("no TLS certificate for port %d that a client without SNI is served", entry.Port)
		}
		tlsConfig = &tls.Config{
			GetCertificate: svc.certs.GetCertificate(entry.Port),
			MinVersion:     tls.VersionTLS12,
		}
	}
	listener, err := net.Listen("tcp", ":"+strconv.Itoa(entry.Port))
	if err != nil {
		return errors.Trace(err)
	}
	maxSize := int64(svc.MaxSize()) << 20
	be := &backend{
		svc:     svc,
		domain:  domain,
		port:    strconv.Itoa(entry.Port),
		maxSize: maxSize,
		limits:  shared,
	}
	server := smtp.NewServer(be)
	server.Domain = domain
	// go-smtp refuses a DATA message of exactly its limit, and takes 0 for no limit, so it gets one byte more, and
	// the session enforces the limit itself
	server.MaxMessageBytes = maxSize + 1
	server.MaxLineLength = svc.MaxLineLength() << 10
	server.MaxRecipients = maxRecipients
	server.WriteTimeout = connTimeout
	server.TLSConfig = tlsConfig
	server.ErrorLog = errorLog{svc: svc}
	tracking := &trackingListener{
		Listener:    netutil.LimitListener(listener, maxClients),
		readTimeout: connTimeout,
		conns:       map[*trackedConn]bool{},
	}
	svc.servers = append(svc.servers, &smtpServer{server: server, listener: tracking})
	svc.serving.Add(1)
	go func() {
		defer svc.serving.Done()
		err := server.Serve(tracking)
		if err != nil && !errors.Is(err, net.ErrClosed) {
			svc.LogError(svc.Lifetime(), "Serving SMTP", "error", err, "port", entry.Port)
		}
	}()
	return nil
}

// stopServer stops accepting connections and closes every connection, including those of messages in progress,
// whose senders retry them. svc.mux must be held.
func (svc *Service) stopServer(_ context.Context) {
	for _, s := range svc.servers {
		s.listener.Close()
		// Close the raw connections first, including those go-smtp accepted but had yet to register, so that closing
		// a TLS connection does not wait to send its close_notify
		s.listener.closeConns()
		s.server.Close()
	}
	svc.serving.Wait()
	svc.servers = nil
}

// restartServer stops the server and starts it again with the current configs, unless the microservice has shut it
// down. It refreshes the certificate store first, so that a certificate added since the store's last check is served
// at once.
func (svc *Service) restartServer(ctx context.Context) (err error) {
	svc.certs.ReloadIfChanged(ctx)
	svc.mux.Lock()
	defer svc.mux.Unlock()
	if svc.stopped {
		return nil
	}
	svc.stopServer(ctx)
	err = svc.startServer(ctx)
	return errors.Trace(err)
}

// trackingListener wraps each connection it accepts in a trackedConn, and keeps those that are open.
type trackingListener struct {
	net.Listener
	readTimeout time.Duration // Bounds each read from a connection
	mux         sync.Mutex
	conns       map[*trackedConn]bool
	closed      bool
}

// Accept implements net.Listener.
func (l *trackingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tracked := &trackedConn{Conn: conn, listener: l}
	l.mux.Lock()
	defer l.mux.Unlock()
	if l.closed {
		conn.Close()
		return nil, net.ErrClosed
	}
	l.conns[tracked] = true
	return tracked, nil
}

// closeConns closes the connections that are still open, and any that Accept returns after.
func (l *trackingListener) closeConns() {
	l.mux.Lock()
	l.closed = true
	conns := l.conns
	l.conns = map[*trackedConn]bool{}
	l.mux.Unlock()
	for c := range conns {
		c.Close()
	}
}

// trackedConn gives each read from the connection a deadline of its own, and records that a read failed, such as when
// the client went away or timed out, or that the connection was closed. A read that fails closes the connection.
type trackedConn struct {
	net.Conn
	listener *trackingListener
	failed   atomic.Bool
}

// Read implements net.Conn.
func (c *trackedConn) Read(b []byte) (int, error) {
	err := c.Conn.SetReadDeadline(time.Now().Add(c.listener.readTimeout))
	n := 0
	if err == nil {
		n, err = c.Conn.Read(b)
	}
	if err != nil {
		c.Close()
	}
	return n, err
}

// drain discards what the client is still sending, until it falls silent or the connection is closed, so that closing
// the connection after a reply does not reset it before the client reads the reply.
func (c *trackedConn) drain() {
	buf := make([]byte, 32<<10)
	for {
		err := c.Conn.SetReadDeadline(time.Now().Add(drainSilence))
		if err != nil {
			return
		}
		_, err = c.Conn.Read(buf)
		if err != nil {
			return
		}
	}
}

// Close implements net.Conn.
func (c *trackedConn) Close() error {
	c.failed.Store(true)
	c.listener.mux.Lock()
	delete(c.listener.conns, c)
	c.listener.mux.Unlock()
	return c.Conn.Close()
}

// errorLog diverts the errors that the SMTP server reports to the microservice's log.
type errorLog struct {
	svc *Service
}

// Printf logs a warning.
func (l errorLog) Printf(format string, v ...any) {
	l.svc.LogWarn(l.svc.Lifetime(), "SMTP server", "error", fmt.Sprintf(format, v...))
}

// Println logs a warning.
func (l errorLog) Println(v ...any) {
	l.svc.LogWarn(l.svc.Lifetime(), "SMTP server", "error", strings.TrimSuffix(fmt.Sprintln(v...), "\n"))
}

/*
OnChangedEnabled is called when the Enabled config property changes.

Enabled determines whether the email server is started.
*/
func (svc *Service) OnChangedEnabled(ctx context.Context) (err error) { // MARKER: Enabled
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}

/*
OnChangedMaxSize is called when the MaxSize config property changes.

MaxSize is the maximum size of messages that will be accepted, in megabytes, and 0 refuses every message. Defaults
to 10 megabytes.
*/
func (svc *Service) OnChangedMaxSize(ctx context.Context) (err error) { // MARKER: MaxSize
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}

/*
OnChangedMaxClients is called when the MaxClients config property changes.

MaxClients controls how many client connections can be opened in parallel, divided evenly among the ports, rounded
down and at least one per port. Defaults to 128.
*/
func (svc *Service) OnChangedMaxClients(ctx context.Context) (err error) { // MARKER: MaxClients
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}

/*
OnChangedWorkers is called when the Workers config property changes.

Workers controls how many messages are processed at once, across all ports. Defaults to 8.
*/
func (svc *Service) OnChangedWorkers(ctx context.Context) (err error) { // MARKER: Workers
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}

/*
OnChangedMemoryLimit is called when the MemoryLimit config property changes.

MemoryLimit is the memory capacity used to hold the messages being received, in megabytes. A message that does not fit
in what remains of it is refused with a transient 452, which its sender retries later. Defaults to 256 megabytes.
*/
func (svc *Service) OnChangedMemoryLimit(ctx context.Context) (err error) { // MARKER: MemoryLimit
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}

/*
OnChangedPorts is called when the Ports config property changes.

Ports is a comma-separated list of the TCP ports to listen to, each a plain number listed once. A port followed by
" tls", e.g. "25, 587 tls", offers STARTTLS using the certificates in the working directory, and does not start without
one. Defaults to 25.
*/
func (svc *Service) OnChangedPorts(ctx context.Context) (err error) { // MARKER: Ports
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}

/*
OnChangedMaxLineLength is called when the MaxLineLength config property changes.

MaxLineLength is the maximum length of a line, whether of a message or a command, in kilobytes. A message with a longer
line is refused for good. Defaults to 100 kilobytes.
*/
func (svc *Service) OnChangedMaxLineLength(ctx context.Context) (err error) { // MARKER: MaxLineLength
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}
