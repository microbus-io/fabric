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
	listener net.Listener
	backend  *backend
	serving  sync.WaitGroup
	stopped  bool
	mux      sync.Mutex

	certs       *httpx.CertStore
	certsCancel context.CancelFunc
	certsWG     sync.WaitGroup
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	svc.certs = httpx.NewCertStore("", svc)
	svc.certs.Load(ctx)
	var certsCtx context.Context
	certsCtx, svc.certsCancel = context.WithCancel(svc.Lifetime())
	svc.certsWG.Go(func() {
		_ = svc.certs.Watch(certsCtx) // Returns only once cancelled
	})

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
	// A scan in progress observes the cancellation only once it completes
	watched := make(chan struct{})
	go func() {
		svc.certsWG.Wait()
		close(watched)
	}()
	select {
	case <-watched:
	case <-ctx.Done():
	}
	return nil
}

// startServer listens on the port and starts serving SMTP on it, unless the server is disabled.
func (svc *Service) startServer(ctx context.Context) (err error) {
	if !svc.Enabled() {
		return nil
	}
	tlsConfig, err := svc.tlsConfig(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	listener, err := net.Listen("tcp", ":"+strconv.Itoa(svc.Port()))
	if err != nil {
		return errors.Trace(err)
	}
	maxSize := int64(svc.MaxSize()) << 20
	domain, err := os.Hostname()
	if err != nil || domain == "" {
		domain = "localhost"
	}
	be := &backend{
		svc:     svc,
		domain:  domain,
		port:    strconv.Itoa(svc.Port()),
		maxSize: maxSize,
		workers: make(chan struct{}, svc.Workers()),
	}
	server := smtp.NewServer(be)
	server.Domain = domain
	// go-smtp refuses a message of exactly its limit, and takes 0 for no limit, so it gets one byte more
	server.MaxMessageBytes = maxSize + 1
	server.MaxRecipients = maxRecipients
	server.ReadTimeout = connTimeout
	server.WriteTimeout = connTimeout
	server.TLSConfig = tlsConfig
	server.ErrorLog = errorLog{svc: svc}
	svc.server = server
	svc.listener = netutil.LimitListener(listener, svc.MaxClients())
	svc.backend = be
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

// stopServer stops accepting connections, waits for the messages being received or processed, for no longer than
// connTimeout or half of what remains of ctx, and then closes every connection.
func (svc *Service) stopServer(ctx context.Context) {
	if svc.server == nil {
		return
	}
	svc.listener.Close()
	grace := connTimeout
	deadline, ok := ctx.Deadline()
	if ok {
		grace = min(grace, time.Until(deadline)/2)
	}
	drainCtx, cancel := context.WithTimeout(ctx, grace)
	svc.backend.drain(drainCtx)
	cancel()
	svc.server.Close()
	svc.serving.Wait()
	svc.server = nil
	svc.listener = nil
	svc.backend = nil
}

// restartServer stops the server and starts it again with the current configs, unless the microservice has shut it
// down.
func (svc *Service) restartServer(ctx context.Context) (err error) {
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
// certificate and key pair named for the port is in the working directory, or nil when there is none. It refreshes the
// store, so that a pair added since its last check is served at once, and returns an error when it cannot tell whether
// a pair is present.
func (svc *Service) tlsConfig(ctx context.Context) (*tls.Config, error) {
	port := strconv.Itoa(svc.Port())
	for _, prefix := range []string{"", "smtpingress-"} {
		present := true
		for _, name := range []string{prefix + port + "-cert.pem", prefix + port + "-key.pem"} {
			_, err := os.Stat(name)
			if errors.Is(err, os.ErrNotExist) {
				present = false
			} else if err != nil {
				return nil, errors.Trace(err)
			}
		}
		if present {
			svc.certs.ReloadIfChanged(ctx)
			return &tls.Config{
				GetCertificate: svc.certs.GetCertificate(svc.Port()),
				MinVersion:     tls.VersionTLS12,
			}, nil
		}
	}
	return nil, nil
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
