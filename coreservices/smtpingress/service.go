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
	"github.com/microbus-io/fabric/httpx"
	"golang.org/x/net/netutil"
)

const (
	// connTimeout bounds each read and write of a connection.
	connTimeout = 30 * time.Second
	// maxRecipients is the most recipients a message may have, the limit of RFC 5321 that go-guerrilla enforced.
	maxRecipients = 100
)

/*
Service implements the smtp.ingress.core microservice.

The SMTP ingress microservice listens for incoming emails and fires corresponding events.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	server   *smtp.Server
	listener *trackingListener
	serving  sync.WaitGroup
	stopped  bool
	mux      sync.Mutex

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
	svc.stopped = false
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
		svc.certsCancel = nil
	}
	if svc.certsDone != nil {
		// A scan in progress observes the cancellation only once it completes
		select {
		case <-svc.certsDone:
		case <-ctx.Done():
		}
		svc.certsDone = nil
	}
	return nil
}

// startServer listens on the port and starts serving SMTP on it, unless the server is disabled. svc.mux must be held.
func (svc *Service) startServer(_ context.Context) (err error) {
	if !svc.Enabled() {
		return nil
	}
	port := svc.Port()
	listener, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return errors.Trace(err)
	}
	maxSize := int64(svc.MaxSize()) << 20
	domain, err := os.Hostname()
	if err != nil || domain == "" {
		domain = "localhost"
	}
	be := &backend{
		svc:      svc,
		domain:   domain,
		port:     strconv.Itoa(port),
		maxSize:  maxSize,
		workers:  make(chan struct{}, svc.Workers()),
		memLimit: int64(svc.MemoryLimit()) << 20,
	}
	server := smtp.NewServer(be)
	server.Domain = domain
	// go-smtp refuses a DATA message of exactly its limit, and takes 0 for no limit, so it gets one byte more, and
	// the session enforces the limit itself
	server.MaxMessageBytes = maxSize + 1
	server.MaxRecipients = maxRecipients
	server.ReadTimeout = connTimeout
	server.WriteTimeout = connTimeout
	server.TLSConfig = svc.tlsConfig(port)
	server.ErrorLog = errorLog{svc: svc}
	svc.server = server
	svc.listener = &trackingListener{
		Listener: netutil.LimitListener(listener, svc.MaxClients()),
		conns:    map[*trackedConn]bool{},
	}
	svc.serving.Add(1)
	go func() {
		defer svc.serving.Done()
		err := server.Serve(svc.listener)
		if err != nil && !errors.Is(err, net.ErrClosed) {
			svc.LogError(svc.Lifetime(), "Serving SMTP", "error", err)
		}
	}()
	return nil
}

// stopServer stops accepting connections and closes every connection, including those of messages in progress,
// whose senders retry them. svc.mux must be held.
func (svc *Service) stopServer(_ context.Context) {
	if svc.server == nil {
		return
	}
	svc.listener.Close()
	// Close the raw connections first, including those go-smtp accepted but had yet to register, so that closing a TLS
	// connection does not wait to send its close_notify
	svc.listener.closeConns()
	svc.server.Close()
	svc.serving.Wait()
	svc.server = nil
	svc.listener = nil
}

// restartServer stops the server and starts it again with the current configs, unless the microservice has shut it
// down. It refreshes the certificate store first, so that a pair added since the store's last check is served at once.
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

// tlsConfig returns the TLS config that enables STARTTLS, with certificates from the certificate store, when a
// certificate and key pair named for the port is in the working directory, or nil when there is none. A file that
// cannot be checked counts as present, so that STARTTLS is not dropped quietly.
func (svc *Service) tlsConfig(port int) *tls.Config {
	p := strconv.Itoa(port)
	for _, prefix := range []string{"", "smtpingress-"} {
		_, certErr := os.Stat(prefix + p + "-cert.pem")
		_, keyErr := os.Stat(prefix + p + "-key.pem")
		if !errors.Is(certErr, os.ErrNotExist) && !errors.Is(keyErr, os.ErrNotExist) {
			return &tls.Config{
				GetCertificate: svc.certs.GetCertificate(port),
				MinVersion:     tls.VersionTLS12,
			}
		}
	}
	return nil
}

// trackingListener wraps each connection it accepts in a trackedConn, and keeps those that are open.
type trackingListener struct {
	net.Listener
	mux    sync.Mutex
	conns  map[*trackedConn]bool
	closed bool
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

// trackedConn records that a read from the connection failed, such as when the client went away or timed out.
type trackedConn struct {
	net.Conn
	listener *trackingListener
	failed   atomic.Bool
}

// Read implements net.Conn.
func (c *trackedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		c.failed.Store(true)
	}
	return n, err
}

// Close implements net.Conn.
func (c *trackedConn) Close() error {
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
OnChangedPort is called when the Port config property changes.

Port is the TCP port to listen to.
*/
func (svc *Service) OnChangedPort(ctx context.Context) (err error) { // MARKER: Port
	err = svc.restartServer(ctx)
	return errors.Trace(err)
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

MaxSize is the maximum size of messages that will be accepted, in megabytes. Defaults to 10 megabytes.
*/
func (svc *Service) OnChangedMaxSize(ctx context.Context) (err error) { // MARKER: MaxSize
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}

/*
OnChangedMaxClients is called when the MaxClients config property changes.

MaxClients controls how many client connections can be opened in parallel. Defaults to 128.
*/
func (svc *Service) OnChangedMaxClients(ctx context.Context) (err error) { // MARKER: MaxClients
	err = svc.restartServer(ctx)
	return errors.Trace(err)
}

/*
OnChangedWorkers is called when the Workers config property changes.

Workers controls how many workers process incoming mail. Defaults to 8.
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
