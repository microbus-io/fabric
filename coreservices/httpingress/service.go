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

package httpingress

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/accesstoken/accesstokenapi"
	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/coreservices/httpingress/middleware"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/keystore"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/trc"
	"github.com/microbus-io/seamster"
	"go.opentelemetry.io/otel/propagation"
)

// maxRequestPathLen is the length of the longest path the ingress forwards, escaped as in a URL, in bytes.
const maxRequestPathLen = 960 // Leaves room for the rest of the subject, which the connector limits to 1024

// shutdownReserve is the most of the ingress's shutdown budget that draining the HTTP servers and the WebSocket
// connections leaves to the rest of its shutdown. It is capped at half of what remains.
const shutdownReserve = 4 * time.Second

// drainTimeoutNoDeadline bounds the drain of the HTTP servers and the WebSocket connections when the shutdown context
// has no deadline.
const drainTimeoutNoDeadline = time.Minute

// socketDrainTimeoutLocal bounds the drain of the WebSocket connections in LOCAL.
const socketDrainTimeoutLocal = time.Second

/*
Service implements the http.ingress.core microservice.

The HTTP ingress microservice relays HTTP requests from outside the application to its microservices, and calls of
microservices to clients that are connected over WebSockets.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	mux         sync.Mutex // Guards the listeners, those that are retiring, and the retries
	listeners   map[int]*httpListener
	retiring    map[*http.Server]context.CancelFunc
	retiringWG  sync.WaitGroup
	retrying    bool
	retryCtx    context.Context
	retryCancel context.CancelFunc
	retryDone   chan struct{}

	certs                 *httpx.CertStore
	certsCancel           context.CancelFunc
	certsDone             chan struct{}
	credentialedOrigins   atomic.Pointer[map[string]bool]
	uncredentialedOrigins atomic.Pointer[map[string]bool]
	allowedHosts          atomic.Pointer[hostPolicy]
	trustedProxies        atomic.Pointer[[]netip.Prefix]
	allowedInternalPorts  atomic.Pointer[map[int]bool]
	sockets               socketCatalog
	pingInterval          time.Duration // socketPingInterval, unless a test shortens it
	secure443             atomic.Bool
	blockedPaths          atomic.Pointer[map[string]bool]
	middleware            *middleware.Chain
	handler               connector.HTTPHandler
	bearerKeys            *keystore.Store
	seams                 *seamster.Seamster
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.seams == nil { // A test may have set its own, to hold the startup
		svc.seams = seamster.New(testing.Testing())
	}
	if svc.pingInterval == 0 {
		svc.pingInterval = socketPingInterval
	}
	err = svc.OnChangedAllowedCredentialedOrigins(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.OnChangedAllowedUncredentialedOrigins(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.applyAllowedHosts(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.OnChangedTrustedProxies(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.OnChangedAllowedInternalPorts(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	svc.OnChangedBlockedPaths(ctx)
	svc.bearerKeys = keystore.New(svc.fetchBearerTokenKeys, svc.Go,
		keystore.FetchTimeout(func() time.Duration { return bearerKeysFetchTimeout }),
	)

	// Setup the middleware chain
	svc.handler = svc.serveInternal
	mwHandlers := svc.Middleware().Handlers()
	for h := len(mwHandlers) - 1; h >= 0; h-- {
		svc.handler = mwHandlers[h](svc.handler)
	}
	svc.LogInfo(ctx, "Middleware", "chain", svc.Middleware().String())

	svc.certs = httpx.NewCertStore("", svc)
	svc.certs.OnReload(svc.warnHostsWithoutCert)
	svc.certs.Load(ctx)

	// Live before the listeners open, so that a connection can be found and reached once its client has the 101
	svc.sockets.open()
	err = svc.ActivateSubscription(socketSubscriptions...)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.ActivateAutomaticSubscriptions()
	if err != nil {
		return errors.Trace(err)
	}

	svc.mux.Lock()
	svc.retryCtx, svc.retryCancel = context.WithCancel(svc.Lifetime())
	svc.listeners = map[int]*httpListener{}
	svc.retiring = map[*http.Server]context.CancelFunc{}
	err = svc.applyHTTPServers(ctx)
	svc.mux.Unlock()
	if err != nil {
		return errors.Trace(err)
	}
	svc.seams.Checkpoint(ctx, checkpointListening)
	var certsCtx context.Context
	certsCtx, svc.certsCancel = context.WithCancel(svc.Lifetime())
	certsDone := make(chan struct{})
	svc.certsDone = certsDone
	go func() {
		defer close(certsDone)
		_ = svc.certs.Watch(certsCtx) // Returns only once cancelled
	}()

	// ASCII art fun
	if svc.Deployment() == connector.LOCAL {
		fmt.Print(connector.Green, `
8"""8"""8 8  8""""8 8"""8  8"""88 8""""8   8   8 8""""8 
8   8   8 8  8    " 8   8  8    8 8    8   8   8 8      
8e  8   8 8e 8e     8eee8e 8    8 8eeee8ee 8e  8 8eeeee 
88  8   8 88 88     88   8 8    8 88     8 88  8     88 
88  8   8 88 88   e 88   8 8    8 88     8 88  8 e   88 
88  8   8 88 88eee8 88   8 8eeee8 88eeeee8 88ee8 8eee88 

`, connector.Reset)
	}

	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	// The WebSocket connections drain beside the HTTP servers, to the same deadline or sooner
	drainCtx, cancel := drainContext(ctx)
	defer cancel()
	if svc.Deployment() == connector.LOCAL {
		drainCtx, cancel = context.WithTimeout(drainCtx, socketDrainTimeoutLocal)
		defer cancel()
	}
	var socketsDrained sync.WaitGroup
	socketsDrained.Go(func() {
		svc.sockets.drain(drainCtx)
	})
	svc.mux.Lock()
	if svc.retryCancel != nil {
		svc.retryCancel()
	}
	retryDone := svc.retryDone
	svc.mux.Unlock()
	if svc.certsCancel != nil {
		svc.certsCancel()
	}
	errs := []error{svc.stopHTTPServers(ctx)}
	// The retries and the certificate store's watch observe the cancellation once a step in progress completes
	for _, done := range []chan struct{}{retryDone, svc.certsDone} {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	socketsDrained.Wait()
	_ = svc.OnObserveOpenSockets(ctx) // The metrics were last observed before the drain
	errs = append(errs, svc.DeactivateSubscription(ctx, socketSubscriptions...))
	return errors.Trace(errors.Join(errs...))
}

/*
Middleware returns the chain of middleware through which the ingress passes each request. It starts out as a default
chain, which you can customize before the microservice starts. Changing it later has no effect.

	httpIngress := httpingress.NewService()
	httpIngress.Middleware().Append("LoginRedirect", middleware.ErrorPageRedirect(http.StatusUnauthorized, "/login.example/login"))

The constants of this package, such as [Enter] and [Ready], name the middleware of the default chain. Each does a job that
nothing else in the ingress repeats, so if you delete or replace one, its job is yours to do.
Requests to open a WebSocket go through the middleware before [WebSocketConnect] only.
*/
func (svc *Service) Middleware() *middleware.Chain {
	if svc.middleware == nil {
		svc.middleware = svc.defaultMiddleware()
	}
	return svc.middleware
}

/*
OnChangedPorts is called when the Ports config property changes.

Ports is a comma-separated list of the TCP ports on which the ingress listens for HTTP requests, 8080 by default. Each
is a plain number, listed once. A port followed by " tls" serves HTTPS, and any other port serves plain HTTP, e.g.
"80, 443 tls, 8080". Port 80 cannot be marked "tls".
The TLS certificates are pairs of files in the working directory, such as app-cert.pem and app-key.pem, or cert.pem
and key.pem. A port that is marked "tls" does not start without a certificate.
The ingress fails to start if it cannot listen on one of the ports. If the config changes while the ingress is
running, the other ports start, and the ingress keeps trying those that failed.
*/
func (svc *Service) OnChangedPorts(ctx context.Context) (err error) { // MARKER: Ports
	err = svc.updateHTTPServers(ctx)
	svc.warnHostsWithoutCert(ctx)
	return errors.Trace(err)
}

// listenerSpec is the configuration of the HTTP server listening on one port.
type listenerSpec struct {
	port              int
	tls               bool
	readHeaderTimeout time.Duration
	readTimeout       time.Duration
	writeTimeout      time.Duration
}

// httpListener is an HTTP server listening on one port.
type httpListener struct {
	spec     listenerSpec
	server   *http.Server
	listener net.Listener
}

// updateHTTPServers applies a change to the configs of the HTTP servers. The ports that can be listened on are
// activated even when others cannot, and those that failed are retried in the background until they succeed.
func (svc *Service) updateHTTPServers(ctx context.Context) (err error) {
	// Index a pair added since the certificate store's last check, before the next poll would
	svc.certs.ReloadIfChanged(ctx)
	svc.mux.Lock()
	defer svc.mux.Unlock()
	if svc.listeners == nil {
		return nil // Not running
	}
	err = svc.applyHTTPServers(ctx)
	if err != nil {
		svc.retryHTTPServers()
		return errors.Trace(err)
	}
	return nil
}

// applyHTTPServers brings the running HTTP servers in line with the configs. A server whose configuration is
// unchanged keeps running, the others are retired, and the missing ones are started. A port that cannot be listened
// on does not prevent the other ports from starting. svc.mux must be held.
func (svc *Service) applyHTTPServers(ctx context.Context) (err error) {
	entries, err := svc.Ports().Entries()
	if err != nil {
		return errors.Trace(err)
	}
	desired := make(map[int]listenerSpec, len(entries))
	for _, e := range entries {
		desired[e.Port] = listenerSpec{
			port:              e.Port,
			tls:               e.TLS,
			readHeaderTimeout: svc.ReadHeaderTimeout(),
			readTimeout:       svc.ReadTimeout(),
			writeTimeout:      svc.WriteTimeout(),
		}
	}
	for port, l := range svc.listeners {
		if desired[port] != l.spec {
			svc.retireHTTPServer(ctx, l)
			delete(svc.listeners, port)
		}
	}
	var failedPorts []string
	var failures []error
	for _, port := range slices.Sorted(maps.Keys(desired)) {
		if svc.listeners[port] != nil {
			continue
		}
		l, err := svc.startHTTPServer(ctx, desired[port])
		if err != nil {
			failedPorts = append(failedPorts, strconv.Itoa(port))
			failures = append(failures, err)
			continue
		}
		svc.listeners[port] = l
	}
	// SecureRedirect redirects :80 to :443 only when 443 is listening with TLS
	l443 := svc.listeners[443]
	svc.secure443.Store(l443 != nil && l443.spec.tls)
	if len(failedPorts) > 0 {
		return errors.New("failed to listen on port %s: %w", strings.Join(failedPorts, ", "), errors.Join(failures...))
	}
	return nil
}

// startHTTPServer starts an HTTP server listening on the port of the spec.
func (svc *Service) startHTTPServer(ctx context.Context, spec listenerSpec) (l *httpListener, err error) {
	// https://pkg.go.dev/net/http?utm_source=godoc#Server
	httpServer := &http.Server{
		Addr:              ":" + strconv.Itoa(spec.port),
		Handler:           svc,
		ReadHeaderTimeout: spec.readHeaderTimeout,
		ReadTimeout:       spec.readTimeout,
		WriteTimeout:      spec.writeTimeout,
		MaxHeaderBytes:    utils.MaxHeaderBytes, // Go allows 4KB more, and answers a 431 past that
		ErrorLog:          newHTTPLogger(svc),
	}
	if spec.tls {
		// A TLS port with no certificate to serve does not start, rather than fail every handshake. Every HTTP client
		// that addresses the ingress by name sends SNI.
		if !svc.certs.ServesPort(spec.port) && !svc.certs.ServesNames() {
			err = errors.New("no TLS certificate for port %d", spec.port)
			svc.LogError(ctx, "Starting HTTP listener",
				"error", err,
				"port", spec.port,
				"secure", spec.tls,
			)
			return nil, err
		}
		httpServer.TLSConfig = &tls.Config{
			GetCertificate: svc.certs.GetCertificate(spec.port),
		}
	}
	// Bind synchronously, so that a port in use is an error here
	listener, err := net.Listen("tcp", httpServer.Addr)
	if err != nil {
		svc.LogError(ctx, "Starting HTTP listener",
			"error", err,
			"port", spec.port,
			"secure", spec.tls,
		)
		return nil, errors.Trace(err)
	}
	svc.LogInfo(ctx, "Started HTTP listener",
		"port", spec.port,
		"secure", spec.tls,
	)
	go func() {
		var e error
		if spec.tls {
			e = httpServer.ServeTLS(listener, "", "")
		} else {
			e = httpServer.Serve(listener)
		}
		// Closing the server, or closing the listener to retire it, is not a failure
		if e != nil && !errors.Is(e, http.ErrServerClosed) && !errors.Is(e, net.ErrClosed) {
			svc.LogError(ctx, "Serving HTTP listener",
				"error", e,
				"port", spec.port,
				"secure", spec.tls,
			)
		}
	}()
	return &httpListener{
		spec:     spec,
		server:   httpServer,
		listener: listener,
	}, nil
}

// retireHTTPServer frees the port of a server right away, and lets the requests in flight on it complete within
// the server's write timeout. svc.mux must be held.
func (svc *Service) retireHTTPServer(ctx context.Context, l *httpListener) {
	l.listener.Close()
	drainCtx, cancel := context.WithTimeout(context.Background(), l.spec.writeTimeout)
	svc.retiring[l.server] = cancel
	svc.retiringWG.Add(1)
	go func() {
		defer svc.retiringWG.Done()
		defer cancel()
		graceful, _ := drainHTTPServer(drainCtx, l.server)
		if !graceful {
			svc.LogWarn(svc.Lifetime(), "Closed HTTP listener with connections still open",
				"port", l.spec.port,
				"retired", true,
			)
		}
		svc.mux.Lock()
		delete(svc.retiring, l.server)
		svc.mux.Unlock()
	}()
	svc.LogInfo(ctx, "Stopped HTTP listener",
		"port", l.spec.port,
		"secure", l.spec.tls,
	)
}

// retryHTTPServers applies the configs of the HTTP servers in the background until every port is listening, with
// an increasing delay between attempts. svc.mux must be held.
func (svc *Service) retryHTTPServers() {
	if svc.retrying || svc.retryCtx == nil {
		return
	}
	svc.retrying = true
	ctx := svc.retryCtx
	done := make(chan struct{})
	svc.retryDone = done
	go func() {
		defer close(done)
		delay := time.Second
		for {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			svc.certs.ReloadIfChanged(ctx) // A pair may have arrived since the last attempt
			svc.mux.Lock()
			if svc.listeners == nil {
				svc.retrying = false
				svc.mux.Unlock()
				return
			}
			err := svc.applyHTTPServers(ctx)
			if err == nil {
				svc.retrying = false
				svc.mux.Unlock()
				svc.LogInfo(ctx, "Started all HTTP listeners")
				return
			}
			svc.mux.Unlock()
			delay = min(delay*2, 30*time.Second)
		}
	}()
}

// stopHTTPServers stops the HTTP servers, including those still completing requests after being retired. The ports
// are freed at once, and the requests in flight complete within the shutdown budget, less shutdownReserve, or within
// drainTimeoutNoDeadline when the context has no deadline.
func (svc *Service) stopHTTPServers(ctx context.Context) (err error) {
	svc.mux.Lock()
	listeners := svc.listeners
	svc.listeners = nil
	for _, l := range listeners {
		l.listener.Close() // Free the port even if the server has yet to begin serving on it
	}
	retiring := slices.Collect(maps.Values(svc.retiring))
	svc.mux.Unlock()

	drainCtx, cancel := drainContext(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var errMux sync.Mutex
	var lastErr error
	for port, l := range listeners {
		wg.Go(func() {
			graceful, err := drainHTTPServer(drainCtx, l.server)
			switch {
			case err != nil:
				errMux.Lock()
				lastErr = err
				errMux.Unlock()
				svc.LogError(ctx, "Stopping HTTP listener",
					"port", port,
					"error", err,
				)
			case !graceful:
				svc.LogWarn(ctx, "Closed HTTP listener with connections still open",
					"port", port,
				)
			default:
				svc.LogInfo(ctx, "Stopped HTTP listener",
					"port", port,
				)
			}
		})
	}
	for _, cancelRetiring := range retiring {
		// Cut the drain of a retired server short at the same deadline
		stop := context.AfterFunc(drainCtx, cancelRetiring)
		defer stop()
	}
	wg.Wait()
	svc.retiringWG.Wait()
	return lastErr
}

// drainContext returns a context that ends shutdownReserve, or half of what remains if that is less, before the
// deadline of the shutdown context, or after drainTimeoutNoDeadline when the shutdown context has no deadline.
func drainContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithTimeout(ctx, drainTimeoutNoDeadline)
	}
	reserve := min(shutdownReserve, time.Until(deadline)/2)
	return context.WithDeadline(ctx, deadline.Add(-reserve))
}

// drainHTTPServer shuts down a server gracefully, and closes it if any of its connections is still open when ctx is
// done. It reports whether the connections all closed in time.
func drainHTTPServer(ctx context.Context, server *http.Server) (graceful bool, err error) {
	err = server.Shutdown(ctx)
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		server.Close()
		return false, nil
	}
	if err == nil || errors.Is(err, net.ErrClosed) { // The listener may have been closed before the server
		return true, nil
	}
	return true, errors.Trace(err)
}

// ServeHTTP handles incoming requests using the ingress's configured middleware and records their traces and metrics.
func (svc *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := svc.Lifetime()
	handlerStartTime := time.Now()

	// Fill in the gaps
	r.URL.Host = r.Host
	if r.TLS != nil {
		r.URL.Scheme = "https"
	} else {
		r.URL.Scheme = "http"
	}
	if !strings.HasPrefix(r.URL.Path, "/") {
		r.URL.Path = "/" + r.URL.Path
	}
	normalizeInternalHost(r.URL)
	r.Method = strings.ToUpper(r.Method)

	// Normalize method and port
	portNum := listenerPort(r)
	port := strconv.Itoa(portNum)
	method := r.Method
	if !httpx.IsStandardMethod(method) {
		method = "OTHER"
	}

	// Refuse a malformed request fast, before it reaches the span, the middleware or the bus
	refusal := admitRequest(r)

	// OpenTelemetry: create the root span. The ClientIP middleware records the client address and the Hosts
	// middleware the server address.
	span := trc.NewSpan(nil)
	if refusal == nil {
		spanOptions := []trc.Option{
			trc.Server(),
			trc.String("http.method", method),
			trc.String("url.scheme", r.URL.Scheme),
			trc.String("url.path", r.URL.Path),
			trc.PeerAddress(r.RemoteAddr),
		}
		if portNum != 0 {
			spanOptions = append(spanOptions, trc.Int("server.port", portNum))
		}
		if r.ContentLength > 0 {
			spanOptions = append(spanOptions, trc.Int("http.request.body.size", int(r.ContentLength)))
		}
		ctx, span = svc.StartSpan(ctx, requestSpanName(svc.Deployment(), port, r.URL.Path), spanOptions...)
	}
	defer span.End()
	// Set a frame in the context and the request
	ctx = frame.ContextWithFrameOf(ctx, r)
	r = r.WithContext(ctx)

	var statusCode, bodyBytes int
	var err error
	if refusal != nil {
		statusCode, bodyBytes = svc.writeError(w, r, refusal)
	} else {
		returned := false
		err = errors.CatchPanic(func() (err error) {
			statusCode, bodyBytes, err = svc.serveRequest(w, r)
			returned = true
			return err
		})
		if !returned {
			// A panic left the response unwritten, so print the error as the ErrorPrinter middleware does
			svc.LogError(ctx, "Serving request", "error", err)
			statusCode, bodyBytes = svc.writeError(w, r, err)
		}
	}
	if err != nil {
		// OpenTelemetry: record the error
		span.SetError(err)
	} else {
		// OpenTelemetry: record the status code
		span.SetOK(statusCode)
	}
	if refusal == nil && (err != nil || statusCode >= 500 && statusCode != http.StatusServiceUnavailable) {
		svc.ForceTrace(ctx)
	}

	// Meter
	errLabel := "OK"
	if err != nil {
		errLabel = "ERROR"
	}
	_ = svc.RecordHistogram(
		ctx,
		"microbus_server_request_duration_seconds",
		time.Since(handlerStartTime).Seconds(),
		"name", "ServeHTTP",
		"port", port,
		"method", method,
		"code", statusCode,
		"feature", "ingress",
		"error", errLabel,
	)
	_ = svc.RecordHistogram(
		ctx,
		"microbus_server_response_body_bytes",
		float64(bodyBytes),
		"name", "ServeHTTP",
		"port", port,
		"method", method,
		"code", statusCode,
		"feature", "ingress",
		"error", errLabel,
	)
}

// normalizeInternalHost writes the internal host in the path of an external URL in one form, so that the middleware
// sees the same path however the client wrote the host. A host with an escape is left as it is, for resolveInternalURL
// to refuse.
func normalizeInternalHost(externalURL *url.URL) {
	if externalURL.RawPath != "" {
		host, _, _ := strings.Cut(strings.TrimPrefix(externalURL.RawPath, "/"), "/")
		if strings.Contains(host, "%") {
			return
		}
		externalURL.RawPath = utils.NormalizeExternalPath(externalURL.RawPath)
	}
	externalURL.Path = utils.NormalizeExternalPath(externalURL.Path)
}

// listenerPort returns the port of the listener the request arrived on, or 0 if it is not known.
func listenerPort(r *http.Request) int {
	addr, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if addr == nil {
		return 0
	}
	return addr.Port
}

// admitRequest admits a request at the gate of the ingress, or returns the error with which to refuse it when it is
// malformed: a method that microservices do not accept, a Host that is not well formed, a request target with no slash
// after its scheme, such as x:host/path, a path longer than maxRequestPathLen, or a path that is not valid UTF-8 or
// holds a control character.
func admitRequest(r *http.Request) error {
	if !httpx.IsStandardMethod(r.Method) {
		return errors.New("unsupported method", http.StatusNotImplemented)
	}
	if !validHost(r.Host) {
		return errors.New("invalid host", http.StatusBadRequest)
	}
	if r.URL.Opaque != "" {
		return errors.New("invalid request target", http.StatusBadRequest)
	}
	if len(r.URL.EscapedPath()) > maxRequestPathLen {
		return errors.New("", http.StatusRequestURITooLong)
	}
	if !validPath(r.URL.Path) {
		return errors.New("invalid path", http.StatusBadRequest)
	}
	return nil
}

// validPath reports whether the decoded path of a request is valid UTF-8 and holds no control character.
func validPath(path string) bool {
	if !utf8.ValidString(path) {
		return false
	}
	for _, c := range path {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// requestSpanName returns the name of the span of a request to the path that arrived on the port. The name carries the
// path only in the LOCAL and TESTING deployments.
func requestSpanName(deployment string, port string, path string) string {
	if deployment == connector.LOCAL || deployment == connector.TESTING {
		return ":" + port + path
	}
	return ":" + port
}

// serveRequest runs a request through the middleware chain, which ends at serveInternal, and opens a WebSocket if the chain
// responds with a 101. It returns the status code and the size of the body it wrote.
func (svc *Service) serveRequest(w http.ResponseWriter, r *http.Request) (statusCode int, bodyBytes int, err error) {
	ww := httpx.NewResponseRecorder() // This recorder allows modifying the response after it was written
	connection := r.Header["Connection"]
	err = svc.handler(ww, r)
	if err == nil && ww.StatusCode() == http.StatusSwitchingProtocols {
		r.Header["Connection"] = connection // The middleware strips it, and the handshake needs it
		return svc.serveSocketUpgrade(w, r)
	}
	statusCode, bodyBytes = svc.writeRecorded(w, r, ww)
	return statusCode, bodyBytes, err // No trace
}

// writeRecorded sends a recorded response to the client, and reports the status and the size of the body it sent. A
// response with an invalid status is replaced with a 500.
func (svc *Service) writeRecorded(w http.ResponseWriter, r *http.Request, ww *httpx.ResponseRecorder) (statusCode int, bodyBytes int) {
	statusCode = ww.StatusCode()
	if statusCode < 200 || statusCode > 999 {
		// Not a status of a final response, or one that net/http panics on
		err := errors.New("invalid status code %d", statusCode)
		svc.LogError(r.Context(), "Serving request", "error", err)
		return svc.writeError(w, r, err)
	}
	res := ww.Result()
	if res.ContentLength == 0 && r.Method != http.MethodHead {
		// A length declared without a body would break the response, which net/http would end without the body
		res.Header.Del("Content-Length")
	}
	_ = httpx.Copy(w, res)
	return statusCode, ww.ContentLength()
}

// writeError answers a request with an error, as the ErrorPrinter middleware does.
func (svc *Service) writeError(w http.ResponseWriter, r *http.Request, err error) (statusCode int, bodyBytes int) {
	ww := httpx.NewResponseRecorder()
	failing := func(http.ResponseWriter, *http.Request) error { return err }
	_ = middleware.ErrorPrinter(svc.redactErrors)(failing)(ww, r)
	_ = httpx.Copy(w, ww.Result())
	return ww.StatusCode(), ww.ContentLength()
}

// serveInternal forwards a request to the appropriate microservice over the bus.
// An incoming request http://localhost:8080/echo.example/echo is forwarded to
// the microservice at https://echo.example/echo .
// It is the innermost handler of the middleware chain.
func (svc *Service) serveInternal(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	// Use the first segment of the path as the hostname to contact
	u, err := resolveInternalURL(r.URL)
	if err != nil {
		// Ignore requests to invalid internal hostnames, such as via https://example.com/%3Fterms=1 or https://example.com/.env
		return errors.Trace(err)
	}
	// Apply the internal-port firewall
	port, err := strconv.Atoi(httpx.EffectivePort(u))
	if err != nil {
		return errors.New("", http.StatusNotFound)
	}
	if !svc.isInternalPortAllowed(port) {
		return errors.New("", http.StatusNotFound)
	}
	internalURL := u.String()

	// Prepare the internal request options
	var body io.Reader = r.Body
	if body == nil {
		body = http.NoBody
	}
	options := []pub.Option{
		pub.Method(r.Method),
		pub.URL(internalURL),
		pub.Unicast(),
		pub.CopyHeaders(r.Header),                 // Copy all headers
		pub.Body(body),                            // Overwrite the Content-Length header
		pub.GrantURL("ANY https://*:0/{path...}"), // To whichever microservice the request is for
	}

	// OpenTelemetry: pass the span in the headers
	carrier := make(propagation.HeaderCarrier)
	propagation.TraceContext{}.Inject(ctx, carrier)
	for k, v := range carrier {
		options = append(options, pub.Header(k, v[0]))
	}

	// Delegate the request over the bus
	internalRes, err := svc.Request(ctx, options...)
	if err != nil {
		return err // No trace
	}
	err = httpx.Copy(w, internalRes)
	return errors.Trace(err)
}

/*
OnChangedAllowedCredentialedOrigins is called when the AllowedCredentialedOrigins config property changes.

AllowedCredentialedOrigins is a comma-separated list of the CORS origins that are trusted to make credentialed
requests, each an http or https scheme and a host with an optional port, such as https://app.example. Pages of a
listed origin can send requests that carry the user's cookies, and read the responses. The ingress answers them with
their origin in Access-Control-Allow-Origin, and with Access-Control-Allow-Credentials: true.
The wildcard origin * and the null origin, which any sandboxed page sends, are not valid here, since any site could
then act as the user.
When both origin lists are empty (the default), no origin is refused, and browsers permit only same-origin reads,
unless an endpoint sets CORS headers of its own. When either list is set, a request from an origin that neither names
is refused with a 403 unless the ingress recognizes it as same-origin. The ingress uses the browser's Sec-Fetch-Site
header when present. Without it, a plain HTTP origin is recognized only for loopback requests to a loopback host in
LOCAL. List any other plain HTTP origin explicitly if its clients omit the header.
*/
func (svc *Service) OnChangedAllowedCredentialedOrigins(ctx context.Context) (err error) { // MARKER: AllowedCredentialedOrigins
	origins := originSet(svc.AllowedCredentialedOrigins().Origins())
	svc.credentialedOrigins.Store(&origins)
	return nil
}

/*
OnChangedAllowedUncredentialedOrigins is called when the AllowedUncredentialedOrigins config property changes.

AllowedUncredentialedOrigins is a comma-separated list of the CORS origins that are allowed to make uncredentialed
requests, each an http or https scheme and a host with an optional port, such as https://app.example, or * to allow
all origins. Use it for a public API.
Pages of these origins can read only the responses to requests that are made without cookies. The browser can still
attach cookies to a form that they post, so the ingress removes the Authorization cookie from their requests. It
passes on all other cookies. An origin that is also listed in AllowedCredentialedOrigins is credentialed, and * does
not apply to pages of the ingress's own origin.
When both origin lists are empty (the default), no origin is refused, and browsers permit only same-origin reads,
unless an endpoint sets CORS headers of its own. When either list is set, a request from an origin that neither names
is refused with a 403 unless the ingress recognizes it as same-origin. The ingress uses the browser's Sec-Fetch-Site
header when present. Without it, a plain HTTP origin is recognized only for loopback requests to a loopback host in
LOCAL. List any other plain HTTP origin explicitly if its clients omit the header.
*/
func (svc *Service) OnChangedAllowedUncredentialedOrigins(ctx context.Context) (err error) { // MARKER: AllowedUncredentialedOrigins
	origins := originSet(svc.AllowedUncredentialedOrigins().Origins())
	svc.uncredentialedOrigins.Store(&origins)
	return nil
}

/*
OnChangedAllowedInternalPorts is called when the AllowedInternalPorts config property changes.

AllowedInternalPorts is a comma-separated list of the internal ports to which the ingress forwards requests, in
addition to port 443, which is always allowed. Each entry is a port or an inclusive range, e.g. "1234, 10000-11000",
from 1024 to 65535. The ingress does not start with any other value. It is empty by default. A request for a port that
is not allowed is answered with a 404.
Ports 127, 666 and 888 are blocked in every deployment and cannot be allowed. In the LOCAL deployment, all other ports
are allowed, whatever the value, though it still has to be valid.
*/
func (svc *Service) OnChangedAllowedInternalPorts(ctx context.Context) (err error) { // MARKER: AllowedInternalPorts
	set, err := svc.AllowedInternalPorts().Ports()
	if err != nil {
		return errors.Trace(err)
	}
	svc.allowedInternalPorts.Store(&set)
	return nil
}

// isInternalPortAllowed reports whether the firewall permits forwarding to port.
func (svc *Service) isInternalPortAllowed(port int) bool {
	if port <= 0 || port > 65535 {
		return false
	}
	if port == 127 || port == 666 || port == 888 {
		return false
	}
	if svc.Deployment() == connector.LOCAL {
		return true
	}
	if port == 443 {
		return true
	}
	return loadSet(&svc.allowedInternalPorts)[port]
}

// resolveInternalURL extracts the internal NATS URL from the external URL. A first segment that is not a lowercase
// hostname, with an optional port written without leading zeros, is a 404, and so is a hostname with a prefix that
// addresses a replica (id-), a locality (loc-) or something inside a microservice (ext-), which only microservices may
// use. A path with a segment such as {name}, which publishing the request would fill from its query, is a 400.
func resolveInternalURL(externalURL *url.URL) (internalURL *url.URL, err error) {
	externalURI := externalURL.RequestURI()
	if !strings.HasPrefix(externalURI, "/") {
		externalURI = "/" + externalURI
	}
	internalURL, err = httpx.ParseURL("https:/" + externalURI) // First part of the URL is the internal host
	if err != nil {
		return nil, errors.New("", http.StatusNotFound)
	}
	hostname, port, _ := strings.Cut(internalURL.Host, ":")
	if internalURL.User != nil || !validHostname(hostname) || strings.HasPrefix(port, "0") {
		return nil, errors.New("", http.StatusNotFound)
	}
	for _, reserved := range []string{"id-", "loc-", "ext-"} {
		if strings.HasPrefix(hostname, reserved) {
			return nil, errors.New("", http.StatusNotFound)
		}
	}
	path := strings.NewReplacer("%7B", "{", "%7D", "}", "%7b", "{", "%7d", "}").Replace(internalURL.EscapedPath())
	filled, err := httpx.FillPathArguments(path)
	if err != nil || filled != path {
		return nil, errors.New("path argument in URL", http.StatusBadRequest)
	}
	return internalURL, nil
}

/*
OnChangedReadTimeout is called when the ReadTimeout config property changes.

ReadTimeout is the most time that the ingress takes to read a request in full, header and body, at least 1 second and
5 minutes by default. A request whose body is still arriving by then is refused with a 408.
*/
func (svc *Service) OnChangedReadTimeout(ctx context.Context) (err error) { // MARKER: ReadTimeout
	return svc.updateHTTPServers(ctx)
}

/*
OnChangedWriteTimeout is called when the WriteTimeout config property changes.

WriteTimeout is the most time until the response to a request is written in full, at least 1 second and 5m20s by
default. It starts before the body of the request is read, so set it to at least the ReadTimeout plus the longest time
budget of any route. When it runs out, the client may not get the response, though the microservice may have done the
work.
*/
func (svc *Service) OnChangedWriteTimeout(ctx context.Context) (err error) { // MARKER: WriteTimeout
	return svc.updateHTTPServers(ctx)
}

/*
OnChangedReadHeaderTimeout is called when the ReadHeaderTimeout config property changes.

ReadHeaderTimeout is the most time that the ingress takes to read the header of a request, at least 1 second and 20
seconds by default. The connection of a client that takes longer is closed.
*/
func (svc *Service) OnChangedReadHeaderTimeout(ctx context.Context) (err error) { // MARKER: ReadHeaderTimeout
	return svc.updateHTTPServers(ctx)
}

/*
OnChangedBlockedPaths is called when the BlockedPaths config property changes.

BlockedPaths is a newline-separated list of paths and extensions to block with a 404.
A path is matched exactly, or as a prefix if it ends with /*: /.git/* blocks /.git and everything under it, and an
entry of just /* blocks everything. Leave out query arguments. An extension is written as *.ext, such as *.php, and is
matched against the extension of the path only.
The default stops common probes for vulnerabilities early. A value that you set replaces the default list.
This is not access control: an endpoint whose path is blocked can still be reached in other ways, such as a function
that is a tool of the MCP portal. Use required claims to protect an endpoint.
*/
func (svc *Service) OnChangedBlockedPaths(ctx context.Context) (err error) { // MARKER: BlockedPaths
	value := svc.BlockedPaths()
	newPaths := map[string]bool{}
	for _, path := range strings.Split(value, "\n") {
		path = strings.TrimSpace(path)
		if path != "" {
			newPaths[utils.NormalizeExternalPath(path)] = true
		}
	}
	svc.blockedPaths.Store(&newPaths)
	return nil
}

// bearerKeysFetchTimeout is the timeout of a fetch of the JWKS of bearer.token.core.
const bearerKeysFetchTimeout = 2 * time.Second

// fetchBearerTokenKeys fetches the JWKS of bearer.token.core at the given host, naming the key that is needed. The keys
// come from its configs, so they are not ephemeral.
func (svc *Service) fetchBearerTokenKeys(ctx context.Context, host string, kid string) (
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, ephemeral bool, err error,
) {
	jwks, maxAgeSeconds, err := bearertokenapi.NewClient(svc).ForHost(host).JWKS(ctx, kid)
	if err != nil {
		return nil, 0, false, errors.Trace(err)
	}
	keys = make(map[string]ed25519.PublicKey, len(jwks))
	for _, jwk := range jwks {
		if jwk.Compromised {
			keys[jwk.KID] = nil
			continue
		}
		pubBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
		if err != nil || len(pubBytes) != ed25519.PublicKeySize {
			continue
		}
		keys[jwk.KID] = ed25519.PublicKey(pubBytes)
	}
	return keys, maxAgeSeconds, false, nil
}

// exchangeToken returns the internal access token that corresponds to an external bearer token. It is "" without an error if the bearer
// token is refused.
func (svc *Service) exchangeToken(ctx context.Context, bearerToken string) (accessToken string, err error) {
	// Pin the issuer to the framework's bearer token service.
	// External IDPs cannot drop tokens directly through the ingress - they must wrap
	// through bearer.token.core to obtain a framework-issued token.
	issuerHost := utils.TokenIssuer(bearerToken)
	if issuerHost != bearertokenapi.Hostname {
		return "", nil
	}
	parsedToken, _ := jwt.Parse(bearerToken, nil) // Unverified
	if parsedToken == nil {
		return "", nil
	}

	// Extract kid from JWT header
	kid, _ := parsedToken.Header["kid"].(string)
	if kid == "" {
		return "", nil
	}

	// Look up the public key. A token is refused if its key is unknown, or bearer.token.core is absent
	key, err := svc.bearerKeys.Key(ctx, issuerHost, kid)
	if errors.Is(err, keystore.ErrUnknownKey) || errors.StatusCode(err) == http.StatusNotFound {
		return "", nil
	}
	if err != nil {
		return "", errors.Trace(err)
	}

	// Verify the JWT signature
	verified, err := jwt.Parse(bearerToken, func(t *jwt.Token) (any, error) {
		return key, nil
	}, jwt.WithValidMethods([]string{"EdDSA"}))
	if err != nil {
		return "", nil
	}
	verifiedClaims, ok := verified.Claims.(jwt.MapClaims)
	if !ok || verifiedClaims == nil {
		return "", nil
	}

	// A token whose claims cannot be minted is refused, as one that is not valid is
	_, err = utils.NormalizeClaims(verifiedClaims)
	if err != nil {
		return "", nil
	}

	// Mint an internal access token JWT with the validated claims
	accessToken, err = accesstokenapi.NewClient(svc).Mint(ctx, map[string]any(verifiedClaims))
	switch errors.StatusCode(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", nil // A claims transformer refused the actor
	}
	if errors.FaultCode(err) == "undelivered" {
		// access.token.core did not take the request, which says nothing of the URL that the client requested
		return "", errors.Trace(err, http.StatusBadGateway)
	}
	if err != nil {
		return "", errors.Trace(err)
	}
	return accessToken, nil
}

/*
OnChangedAllowedHosts is called when the AllowedHosts config property changes.

AllowedHosts is a list of the hostnames that the ingress serves, separated by commas or whitespace. An entry is a
hostname such as app.example.com, a wildcard such as *.example.com, which covers all names under example.com but not
example.com itself, or * for any hostname. A request addressed to another hostname is refused with a 421. A request
addressed to an IP address, or with no Host, is always allowed.
In the LAB and PROD deployments, AllowedHosts is required: the ingress refuses to start without a usable entry. If the
value is emptied while the ingress is running there, no hostname is served, only IP addresses. When empty in other
deployments, the ingress serves only localhost and *.localhost in LOCAL, and any hostname in TESTING.
A scheme, port or path in an entry is ignored, and an entry that names no hostname is skipped with a warning.
*/
func (svc *Service) OnChangedAllowedHosts(ctx context.Context) (err error) { // MARKER: AllowedHosts
	missing := svc.applyAllowedHosts(ctx)
	if missing != nil {
		// A live change cannot fail, so the ingress serves no hostname, only IP addresses, until the value is fixed
		svc.LogError(ctx, "Serving no hostname", "error", missing)
	}
	svc.warnHostsWithoutCert(ctx)
	return nil
}

// warnHostsWithoutCert logs a warning for each TLS port on which hostnames that AllowedHosts lists have no certificate.
func (svc *Service) warnHostsWithoutCert(ctx context.Context) {
	entries, err := svc.Ports().Entries()
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.TLS {
			continue
		}
		hosts := svc.hostsWithoutCert(e.Port)
		if len(hosts) > 0 {
			svc.LogWarn(ctx, "No TLS certificate for allowed hosts", "port", e.Port, "hosts", strings.Join(hosts, ", "))
		}
	}
}

// hostsWithoutCert returns the hostnames that AllowedHosts lists by name for which a TLS handshake on the port fails
// for lack of a certificate. It returns none if the store has no certificate matched by name, since the port then
// either serves a default certificate to every client or does not start.
func (svc *Service) hostsWithoutCert(port int) (hosts []string) {
	policy := svc.allowedHosts.Load()
	if policy == nil || svc.certs == nil || !svc.certs.ServesNames() {
		return nil
	}
	for _, host := range slices.Sorted(maps.Keys(policy.names)) {
		_, err := svc.certs.Get(port, host)
		if err != nil {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// applyAllowedHosts applies the AllowedHosts config, and returns an error if it is required and has no usable entry.
func (svc *Service) applyAllowedHosts(ctx context.Context) error {
	policy, skipped, err := parseAllowedHosts(svc.AllowedHosts(), svc.Deployment())
	for _, entry := range skipped {
		svc.LogWarn(ctx, "Skipping AllowedHosts entry that names no hostname", "entry", entry)
	}
	svc.allowedHosts.Store(policy)
	return err // No trace
}

/*
OnChangedTrustedProxies is called when the TrustedProxies config property changes.

TrustedProxies is a list of the IP addresses and CIDR ranges of the reverse proxies in front of the ingress, such as a
CDN or a load balancer, separated by commas or whitespace, e.g. "203.0.113.7, 10.0.0.0/24". It is empty by default. It
is used only to tell the IP address of the client of a request, such as for traces.
A request that comes from a listed proxy is attributed to the first address in its X-Forwarded-For, read from the
right, that is not listed, or to no client when none can be verified. Any other request is attributed to the address
that connected to the ingress. Each listed proxy must append the address that it observed to X-Forwarded-For.
An entry that is neither an IP address nor a CIDR range, or that names an IPv6 zone, is skipped with a warning.
*/
func (svc *Service) OnChangedTrustedProxies(ctx context.Context) (err error) { // MARKER: TrustedProxies
	prefixes, skipped := parseTrustedProxies(svc.TrustedProxies())
	for _, entry := range skipped {
		svc.LogWarn(ctx, "Skipping TrustedProxies entry that is neither an IP address nor a CIDR range", "entry", entry)
	}
	svc.trustedProxies.Store(&prefixes)
	return nil
}

// trustedProxyPrefixes returns the parsed TrustedProxies config.
func (svc *Service) trustedProxyPrefixes() []netip.Prefix {
	prefixes := svc.trustedProxies.Load()
	if prefixes == nil {
		return nil
	}
	return *prefixes
}

/*
RelayToSocket relays the requests to port :435 of every host to remote clients, over their WebSocket connections, and
returns their replies.

To reach clients by who they are, do not call this endpoint: define an event on port :435 and fire it with the option
Select. It goes to every client that acts as the host of the event and whose labels match. An event without the
option, or without any labels in it, is refused with a 400.

To reach a single connection, set the Address of its Socket with ForHost. An error that the client replies with is
returned as an error, with its status and no fault code. The call can also fail with one of these errors:
  - socket_gone, a 410: the connection is closed, or closing, and the request did not reach the client. The address
    does not come back, so find the client's new connection, or another client.
  - severed, a 410: the connection closed after the request was sent and before the reply. The client may have done
    the work.
  - undelivered, a 404: the caller could not confirm delivery to the ingress replica. The replica may be gone,
    or its acknowledgement may have been lost. The client may already have received the request.
  - A 504 with no fault code: the client did not reply in time. The client may have done the work.
  - A 431 with no fault code: the request has more than 32KB of headers.
*/
func (svc *Service) RelayToSocket(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: RelayToSocket
	path := r.URL.RequestURI()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return errors.New("invalid WebSocket request path", http.StatusBadRequest)
	}
	host, _, _ := strings.Cut(strings.ToLower(r.Host), ":")
	id, _, ok := svc.parseSocketAddress(host)
	if !ok { // An event, which names the host that its clients act as
		return errors.Trace(svc.relayEvent(w, r, host, path))
	}
	s, err := svc.sockets.find(id)
	if err != nil {
		return errors.Trace(err)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.Trace(err)
	}
	res, err := s.relay(r.Context(), r, path, body)
	if err != nil {
		return errors.Trace(err)
	}
	return errors.Trace(httpx.Copy(w, res))
}

/*
FindSockets returns the WebSocket connections whose labels match the selector, whatever hostname their clients act as.
Each replica of the ingress returns its own connections, so call it with the multicast client, and range over the
responses, to search every replica. A replica that does not acknowledge the call in time is left out without an error.

A connection that its client was asked to replace is still found, marked as draining, for as long as it takes new
calls: until shortly after the client has replaced it, or for about a minute if the client does not.
*/
func (svc *Service) FindSockets(ctx context.Context, selector httpingressapi.SocketSelector) (sockets []httpingressapi.Socket, err error) { // MARKER: FindSockets
	return svc.sockets.list(socketLabelsOf(selector)), nil
}

/*
AddSocketLabels adds values to the labels of the WebSocket connections whose labels match the selector, whatever
hostname their clients act as. The values that they have already stay. Every replica of the ingress acts on its own
connections, so call it with the multicast client, and range over the responses, to wait for all of them. A 503 means
that a connection that was being replaced may have missed the change: make the call again.
*/
func (svc *Service) AddSocketLabels(ctx context.Context, selector httpingressapi.SocketSelector, labels httpingressapi.SocketLabels) (err error) { // MARKER: AddSocketLabels
	return errors.Trace(svc.changeSocketLabels(ctx, selector, labels, changeAdd))
}

/*
RemoveSocketLabels removes the given values from the labels of the WebSocket connections whose labels match the
selector, whatever hostname their clients act as. A label that is left without values is removed, and one that is
given an empty list stays as it is. To remove a label whatever its values, use SetSocketLabels with an empty list.
Every replica of the ingress acts on its own connections, so call it with the multicast client, and range over the
responses, to wait for all of them. A 503 means that a connection that was being replaced may have missed the change:
make the call again.
*/
func (svc *Service) RemoveSocketLabels(ctx context.Context, selector httpingressapi.SocketSelector, labels httpingressapi.SocketLabels) (err error) { // MARKER: RemoveSocketLabels
	return errors.Trace(svc.changeSocketLabels(ctx, selector, labels, changeRemove))
}

/*
KillSockets drops the WebSocket connections whose labels match the selector, whatever hostname their clients act as,
at once, along with the calls that are pending on them. Every replica of the ingress acts on its own connections, so
call it with the multicast client, and range over the responses, to wait for all of them.

A client that is still there connects again, for which the application has to accept it anew. If the clients are to
stay away, or to do anything first, call them with an event instead. KillSockets misses a connection that is just
being opened, such as that of a client that replaces its own.
*/
func (svc *Service) KillSockets(ctx context.Context, selector httpingressapi.SocketSelector) (err error) { // MARKER: KillSockets
	svc.sockets.kill(socketLabelsOf(selector))
	return nil
}

/*
OnChangedWebSocketsEnabled is called when the WebSocketsEnabled config property changes.

WebSocketsEnabled lets clients with an allocation from AllocateSocket open WebSocket connections. It defaults to
true. Disabling it rejects new connections and asks existing clients to replace their connections. The ingress
drops a connection after one minute if its client has not acknowledged a replacement.
*/
func (svc *Service) OnChangedWebSocketsEnabled(ctx context.Context) (err error) { // MARKER: WebSocketsEnabled
	if svc.WebSocketsEnabled() {
		return nil
	}
	for _, s := range svc.sockets.all() {
		s.drain()
	}
	return nil
}

/*
ClientJS serves the JavaScript client with which a page connects to the ingress over a WebSocket, and serves the
functions that microservices call. It is an ES module, which a page imports from /sockets/client.js. It is answered
with a 404 while the config WebSocketsEnabled is off.
*/
func (svc *Service) ClientJS(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: ClientJS
	if !svc.WebSocketsEnabled() {
		return errors.New("", http.StatusNotFound)
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache") // An old copy may not speak the protocol of this version
	err = svc.ServeResFile("client.js", w, r)
	return errors.Trace(err)
}

/*
SetSocketLabels sets labels of the WebSocket connections whose labels match the selector, whatever hostname their
clients act as. The new values take the place of those that the connections have for these labels, such as to move a
page from one room to another. A label that is given an empty list is removed. Their other labels stay. Every replica
of the ingress acts on its own connections, so call it with the multicast client, and range over the responses, to
wait for all of them. A 503 means that a connection that was being replaced may have missed the change: make the call
again.
*/
func (svc *Service) SetSocketLabels(ctx context.Context, selector httpingressapi.SocketSelector, labels httpingressapi.SocketLabels) (err error) { // MARKER: SetSocketLabels
	return errors.Trace(svc.changeSocketLabels(ctx, selector, labels, changeSet))
}

/*
AllocateSocket allocates a WebSocket connection to a client outside the application, such as a browser, and returns
the allocation, with which the client opens the connection at /sockets/connect?alloc=. Call it from the function of
your microservice that accepts the client. Whoever has the allocation can open the connection, once and within 30
seconds, so return it to the client only.

The client acts as a microservice at the hostname, and gets only the events of that hostname, which is that of the
microservice that defines them. The connection has no labels until the application gives it some. If the actor of the
call has a sub claim that is a string, LabelSocket labels the connection only for an actor with the same one. The call
fails with a 503 while the config WebSocketsEnabled is off.
*/
func (svc *Service) AllocateSocket(ctx context.Context, hostname string) (allocation string, err error) { // MARKER: AllocateSocket
	if !svc.WebSocketsEnabled() {
		return "", errors.New("WebSocket connection unavailable", http.StatusServiceUnavailable)
	}
	hostname = strings.ToLower(hostname)
	err = httpx.ValidateHostname(hostname)
	if err != nil {
		return "", errors.Trace(err, http.StatusBadRequest)
	}
	// A random part, and the ID of this replica, which holds the allocation
	random := strings.ToLower(utils.RandomIdentifier(32))
	allocation = base64.RawURLEncoding.EncodeToString([]byte(random + "@" + svc.ID()))
	svc.sockets.allocated.Store(allocation, socketAllocation{
		hostname: hostname,
		sub:      actorSubject(ctx),
	})
	return allocation, nil
}

/*
ClaimSocket takes the allocation of a WebSocket connection from the replica that holds it, and returns the hostname
that the client acts as, and the sub claim of the actor to whom it was allocated, if any. The replica to which a
client connects calls it. An allocation that was already claimed, or that is too old, is a 404.

It is private to the replicas of the ingress.
*/
func (svc *Service) ClaimSocket(ctx context.Context, allocation string) (hostname string, sub string, err error) { // MARKER: ClaimSocket
	allocated, ok := svc.sockets.claim(allocation)
	if !ok {
		return "", "", errAllocationNotFound()
	}
	return allocated.hostname, allocated.sub, nil
}

/*
HandOverSocketLabels gives the labels of the WebSocket connection at the address to the connection at the successor
address, which its client is opening in its place. It returns once the successor has the labels. From then on, the
successor gets changes of them too. The connection goes on as before, until its client gives it up.

The sub is that of the actor to whom the successor was allocated. The call fails with a 403 if it is not the same as
that of the connection. The replica to which a client connects calls it.

It is private to the replicas of the ingress.
*/
func (svc *Service) HandOverSocketLabels(ctx context.Context, address string, successor string, sub string) (err error) { // MARKER: HandOverSocketLabels
	id, err := svc.ownSocketID(address)
	if err != nil {
		return errors.Trace(err)
	}
	replicaID := frame.Of(ctx).FromID() // The one that calls holds the successor
	// Again if they changed while the successor got them, until it has the current ones
	for isHandedOver := false; !isHandedOver; {
		labels, version, err := svc.sockets.labelsFor(id, sub)
		if err != nil {
			return errors.Trace(err)
		}
		err = httpingressapi.NewClient(svc).ForHost(svc.replicaHost(replicaID)).InheritSocketLabels(ctx, successor, labels)
		if err != nil {
			return errors.Trace(err)
		}
		svc.seams.Checkpoint(ctx, checkpointSocketHandOver)
		isHandedOver, err = svc.sockets.handOver(id, successor, replicaID, version)
		if err != nil {
			return errors.Trace(err)
		}
	}
	if svc.seams.IsFault(faultHandOverAnswer) {
		return errors.New("injected after the handover")
	}
	return nil
}

/*
InheritSocketLabels gives the WebSocket connection at the address, which is yet to open, the labels of the connection
that it is to replace. They take the place of any labels that it has. The replica that holds the connection to replace
calls it.

It is private to the replicas of the ingress.
*/
func (svc *Service) InheritSocketLabels(ctx context.Context, address string, labels httpingressapi.SocketLabels) (err error) { // MARKER: InheritSocketLabels
	id, err := svc.ownSocketID(address)
	if err != nil {
		return errors.Trace(err)
	}
	return errors.Trace(svc.sockets.inherit(id, socketLabelsOf(labels), frame.Of(ctx).FromID()))
}

/*
RelabelSockets changes labels of the WebSocket connections to this replica that match the selector, and that have the
labels of a connection to the replica that calls. The change is add, set or remove. A replica that is told to change
labels calls it on the replicas that hold the connections that are taking the place of its own, since the change may
have reached those replicas before the connections had their labels.

It is private to the replicas of the ingress.
*/
func (svc *Service) RelabelSockets(ctx context.Context, selector httpingressapi.SocketSelector, change string, labels httpingressapi.SocketLabels) (err error) { // MARKER: RelabelSockets
	svc.sockets.relabel(socketLabelsOf(selector), socketLabelsOf(labels), change, frame.Of(ctx).FromID(), true)
	return nil
}

/*
LabelSocket sets labels of the WebSocket connection at the address, in place of the values that it has for them, such
as when a page joins a room. A label that is given an empty list is removed. The other labels stay. The ingress tells
a client the address of its connection when it opens, and the client passes the address to the function of the
application that labels it.

The connection of a user who is signed in is labeled only for that user, by the sub claim: a call with another actor,
or with none, fails with a 403. If the client is replacing the connection, the call labels the new one too. It fails
with a 503 if the new one may not have been labeled, and can be made again. If the connection is closed, or was
replaced more than a few seconds ago, the call fails with a 410 and the fault code socket_gone.
*/
func (svc *Service) LabelSocket(ctx context.Context, address string, labels httpingressapi.SocketLabels) (err error) { // MARKER: LabelSocket
	id, replicaID, ok := svc.parseSocketAddress(address)
	if !ok {
		return errors.New("invalid address of a WebSocket connection", http.StatusBadRequest)
	}
	if replicaID != svc.ID() {
		err = httpingressapi.NewClient(svc).ForHost(svc.replicaHost(replicaID)).LabelSocket(ctx, address, labels)
		if errors.FaultCode(err) == "undelivered" {
			return errSocketGone(id) // The replica is gone, and the connection with it
		}
		return errors.Trace(err)
	}
	successors, err := svc.sockets.label(id, actorSubject(ctx), socketLabelsOf(labels))
	if err != nil {
		return errors.Trace(err)
	}
	// The client is moving to another connection, or did since it made its call. An attempt to can fail, so there can be several, of
	// which some are gone. A replica that does not answer may hold one nonetheless.
	jobs := make([]func(ctx context.Context) error, len(successors))
	for i, successor := range successors {
		jobs[i] = func(ctx context.Context) error {
			_, replicaID, _ := svc.parseSocketAddress(successor)
			err := httpingressapi.NewClient(svc).ForHost(svc.replicaHost(replicaID)).LabelSocket(ctx, successor, labels)
			if err != nil && !isSocketGone(err) {
				return errors.New("a connection that takes the place of this one was not labeled: %w", err, http.StatusServiceUnavailable)
			}
			return nil
		}
	}
	return errors.Trace(svc.Parallel(ctx, jobs...))
}

/*
OnObserveOpenSockets emits the observed value of the OpenSockets metric.

OpenSockets is the number of WebSocket connections that are open, by the hostname that their clients act as. A client
has two for a moment while one replaces the other.
*/
func (svc *Service) OnObserveOpenSockets(ctx context.Context) (err error) { // MARKER: OpenSockets
	for hostname, count := range svc.sockets.countByHostname() {
		err = svc.RecordOpenSockets(ctx, count, hostname)
		if err != nil {
			return errors.Trace(err)
		}
		// Each counter is there before it first counts, or that would not show as an increase
		for _, reason := range socketCloseReasons {
			err = svc.IncrementClosedSockets(ctx, 0, hostname, reason)
			if err != nil {
				return errors.Trace(err)
			}
		}
	}
	return nil
}
