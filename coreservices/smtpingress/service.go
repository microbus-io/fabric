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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-smtp"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/smtpingress/smtpingressapi"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/seamster"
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
	workers *workerSlots // Shared by the servers of every port
	stopped bool
	mux     sync.Mutex
	memUsed atomic.Int64 // The bytes held of the messages being received
	seams   *seamster.Seamster

	certs       *httpx.CertStore
	certsCancel context.CancelFunc
	certsDone   chan struct{}
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	svc.seams = seamster.New(testing.Testing())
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
	svc.workers = newWorkerSlots()
	err = svc.updateServers()
	return errors.Trace(err)
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	svc.mux.Lock()
	svc.stopped = true
	for _, s := range svc.servers {
		s.stop()
	}
	svc.servers = nil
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
	settings serverSettings
	server   *smtp.Server
	listener *trackingListener
	done     chan struct{} // Closed when the server no longer serves
}

// serverSettings are what a server is started with. A server whose settings change is replaced.
type serverSettings struct {
	entry         smtpingressapi.PortEntry
	maxClients    int
	maxSize       int64 // In bytes
	maxLineLength int   // In bytes
}

// updateServers brings the servers in line with the configs: it stops those that are not wanted or whose settings
// changed, and starts those that are missing. A port that cannot start does not keep the others from starting. svc.mux
// must be held.
func (svc *Service) updateServers() (err error) {
	svc.workers.resize(svc.Workers())
	var wanted []serverSettings
	if svc.Enabled() {
		entries, err := svc.Ports().Entries()
		if err != nil {
			return errors.Trace(err)
		}
		for _, entry := range entries {
			wanted = append(wanted, serverSettings{
				entry:         entry,
				maxClients:    max(1, svc.MaxClients()/len(entries)),
				maxSize:       int64(min(svc.MaxSize(), svc.MemoryLimit())) << 20,
				maxLineLength: svc.MaxLineLength() << 10,
			})
		}
	}
	svc.servers = slices.DeleteFunc(svc.servers, func(s *smtpServer) bool {
		if slices.Contains(wanted, s.settings) {
			return false
		}
		s.stop()
		return true
	})
	var failures []error
	for _, settings := range wanted {
		running := slices.ContainsFunc(svc.servers, func(s *smtpServer) bool { return s.settings == settings })
		if running {
			continue
		}
		err := svc.startServer(settings)
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// startServer listens on a port and starts serving SMTP on it, with STARTTLS if the port is marked "tls". svc.mux must
// be held.
func (svc *Service) startServer(settings serverSettings) error {
	entry := settings.entry
	domain, err := os.Hostname()
	if err != nil || domain == "" {
		domain = "localhost"
	}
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
	be := &backend{
		svc:     svc,
		port:    strconv.Itoa(entry.Port),
		maxSize: settings.maxSize,
	}
	server := smtp.NewServer(be)
	server.Domain = domain
	// go-smtp refuses a DATA message of exactly its limit, and takes 0 for no limit, so it gets one byte more, and
	// the session enforces the limit itself
	server.MaxMessageBytes = settings.maxSize + 1
	server.MaxLineLength = settings.maxLineLength
	server.MaxRecipients = maxRecipients
	server.WriteTimeout = connTimeout
	server.TLSConfig = tlsConfig
	server.ErrorLog = errorLog{svc: svc}
	tracking := newTrackingListener(svc.Lifetime(), netutil.LimitListener(listener, settings.maxClients), connTimeout)
	done := make(chan struct{})
	svc.servers = append(svc.servers, &smtpServer{
		settings: settings,
		server:   server,
		listener: tracking,
		done:     done,
	})
	go func() {
		defer close(done)
		err := server.Serve(tracking)
		if err != nil && !errors.Is(err, net.ErrClosed) {
			svc.LogError(svc.Lifetime(), "Serving SMTP", "error", err, "port", entry.Port)
		}
	}()
	return nil
}

// stop stops accepting connections and closes every connection, including those of messages in progress, whose senders
// retry them.
func (s *smtpServer) stop() {
	// Close the raw connections first, including those go-smtp accepted but had yet to register, so that closing a TLS
	// connection does not wait to send its close_notify
	s.listener.Close()
	s.server.Close()
	<-s.done
}

// applyConfigs updates the servers after a config change, unless the microservice has shut them down. It refreshes the
// certificate store first, so that a port whose certificate was added since the store's last check can start.
func (svc *Service) applyConfigs(ctx context.Context) (err error) {
	svc.certs.ReloadIfChanged(ctx)
	svc.mux.Lock()
	defer svc.mux.Unlock()
	if svc.stopped {
		return nil
	}
	err = svc.updateServers()
	return errors.Trace(err)
}

// trackingListener wraps each connection it accepts in a trackedConn, and closes them all when it is closed.
type trackingListener struct {
	net.Listener
	ctx         context.Context // The parent of the context of each connection
	cancel      context.CancelFunc
	readTimeout time.Duration // Bounds each read from a connection
}

// newTrackingListener wraps a listener. Its connections are closed when the context ends, if not before.
func newTrackingListener(ctx context.Context, listener net.Listener, readTimeout time.Duration) *trackingListener {
	ctx, cancel := context.WithCancel(ctx)
	return &trackingListener{
		Listener:    listener,
		ctx:         ctx,
		cancel:      cancel,
		readTimeout: readTimeout,
	}
}

// Accept implements net.Listener. A connection that it returns after the listener was closed is closed too.
func (l *trackingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(l.ctx)
	context.AfterFunc(ctx, func() { conn.Close() })
	return &trackedConn{
		Conn:        conn,
		ctx:         ctx,
		cancel:      cancel,
		readTimeout: l.readTimeout,
	}, nil
}

// Close implements net.Listener. It closes the connections too.
func (l *trackingListener) Close() error {
	l.cancel()
	return l.Listener.Close()
}

// trackedConn gives each read from the connection a deadline of its own, and closes the connection when a read fails,
// such as when the client went away or timed out.
type trackedConn struct {
	net.Conn
	ctx         context.Context // Ends when the connection is closed
	cancel      context.CancelFunc
	readTimeout time.Duration
	timer       atomic.Pointer[time.Timer] // Stopped by the next write
}

// Read implements net.Conn.
func (c *trackedConn) Read(b []byte) (int, error) {
	err := c.Conn.SetReadDeadline(time.Now().Add(c.readTimeout))
	n := 0
	if err == nil {
		n, err = c.Conn.Read(b)
	}
	if err != nil {
		c.Close()
	}
	return n, err
}

// Write implements net.Conn.
func (c *trackedConn) Write(b []byte) (int, error) {
	timer := c.timer.Swap(nil)
	if timer != nil {
		timer.Stop()
	}
	return c.Conn.Write(b)
}

// stopOnReply leaves the timer running until the server next writes to the client.
func (c *trackedConn) stopOnReply(timer *time.Timer) {
	c.timer.Store(timer)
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
	c.cancel()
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

Enabled determines whether the ingress accepts email. It is on by default. Turning it off closes all connections,
including those of messages in progress, which their senders send again later.
*/
func (svc *Service) OnChangedEnabled(ctx context.Context) (err error) { // MARKER: Enabled
	err = svc.applyConfigs(ctx)
	return errors.Trace(err)
}

/*
OnChangedMaxSize is called when the MaxSize config property changes.

MaxSize is the size of the largest message that is accepted, in megabytes, up to 1024 and 10 by default. A larger
message is refused for good, and 0 refuses every message. If the MemoryLimit is lower, it applies instead.
*/
func (svc *Service) OnChangedMaxSize(ctx context.Context) (err error) { // MARKER: MaxSize
	err = svc.applyConfigs(ctx)
	return errors.Trace(err)
}

/*
OnChangedMaxClients is called when the MaxClients config property changes.

MaxClients is the most client connections that can be open at the same time, from 1 to 1024, and 128 by default. They
are divided evenly among the ports, rounded down, with at least one for each port. Once a port has its share, further
clients wait until one of its connections closes.
*/
func (svc *Service) OnChangedMaxClients(ctx context.Context) (err error) { // MARKER: MaxClients
	err = svc.applyConfigs(ctx)
	return errors.Trace(err)
}

/*
OnChangedWorkers is called when the Workers config property changes.

Workers is the most messages that are processed at the same time, across all ports, from 1 to 1024, and 32 by default.
Processing a message includes waiting for the sinks of OnIncomingEmail. A message that arrives while all workers are
busy waits for one.
*/
func (svc *Service) OnChangedWorkers(ctx context.Context) (err error) { // MARKER: Workers
	err = svc.applyConfigs(ctx)
	return errors.Trace(err)
}

/*
OnChangedMemoryLimit is called when the MemoryLimit config property changes.

MemoryLimit is the memory capacity used to hold the messages that are being received or processed, in megabytes, at
least 1 and 256 by default. A message that does not fit in what remains of it is refused with a transient 452, and its
sender retries it later. A message that is larger than all of it is refused for good, whatever the MaxSize. Only the
size of the messages as they arrive is counted, and parsing them takes more memory.
*/
func (svc *Service) OnChangedMemoryLimit(ctx context.Context) (err error) { // MARKER: MemoryLimit
	err = svc.applyConfigs(ctx)
	return errors.Trace(err)
}

/*
OnChangedPorts is called when the Ports config property changes.

Ports is a comma-separated list of the TCP ports on which the ingress listens for email, 25 by default. Each is a plain
number, listed once. A port followed by " tls", e.g. "25, 587 tls", lets clients encrypt the connection with STARTTLS,
but does not require it.

A port that is marked "tls" does not start without a default certificate, which is a pair of files in the working
directory: either one named for the port, such as 587-cert.pem and 587-key.pem, or cert.pem and key.pem, for all ports.

The ingress fails to start if it cannot listen on one of the ports. If the config changes while the ingress is running,
the other ports start, and the ingress keeps trying those that failed.
*/
func (svc *Service) OnChangedPorts(ctx context.Context) (err error) { // MARKER: Ports
	err = svc.applyConfigs(ctx)
	return errors.Trace(err)
}

/*
OnChangedMaxLineLength is called when the MaxLineLength config property changes.

MaxLineLength is the maximum length of a line, whether of a command or of a message sent with DATA, in kilobytes, at
least 10 and 100 by default. A message with a longer line is refused for good. The limit does not apply to a message
sent in chunks with BDAT, whose lines are limited only by the size of the message.
*/
func (svc *Service) OnChangedMaxLineLength(ctx context.Context) (err error) { // MARKER: MaxLineLength
	err = svc.applyConfigs(ctx)
	return errors.Trace(err)
}
