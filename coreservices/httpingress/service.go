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
	"bytes"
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
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/accesstoken/accesstokenapi"
	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
	"github.com/microbus-io/fabric/coreservices/httpingress/middleware"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/keystore"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/trc"
	"go.opentelemetry.io/otel/propagation"
)

// maxRequestURILen is the length of the longest request URI the ingress forwards, in bytes.
const maxRequestURILen = 1024

// shutdownReserve is the part of the shutdown budget that draining the HTTP servers leaves to the rest of the
// application.
const shutdownReserve = 4 * time.Second

// drainTimeoutNoDeadline bounds the drain of the HTTP servers when the shutdown context has no deadline.
const drainTimeoutNoDeadline = 20 * time.Second

/*
Service implements the http.ingress.core microservice.

The HTTP ingress microservice relays incoming HTTP requests to the NATS bus.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	listeners             map[int]*httpListener
	retiring              map[*http.Server]context.CancelFunc
	retiringWG            sync.WaitGroup
	retrying              bool
	retryCtx              context.Context
	retryCancel           context.CancelFunc
	retryWG               sync.WaitGroup
	certs                 *httpx.CertStore
	certsCancel           context.CancelFunc
	certsWG               sync.WaitGroup
	mux                   sync.Mutex
	credentialedOrigins   atomic.Pointer[map[string]bool]
	uncredentialedOrigins atomic.Pointer[map[string]bool]
	allowedHosts          atomic.Pointer[hostPolicy]
	trustedProxies        atomic.Pointer[[]netip.Prefix]
	allowedInternalPorts  atomic.Pointer[map[int]bool]
	reqMemoryUsed         int64
	secure443             atomic.Bool
	blockedPaths          atomic.Pointer[map[string]bool]
	middleware            *middleware.Chain
	handler               connector.HTTPHandler
	bearerKeys            *keystore.Store
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	err = svc.OnChangedAllowedOrigins(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.OnChangedAllowedCredentialedOrigins(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.OnChangedAllowedUncredentialedOrigins(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = requireAllowedHosts(svc.AllowedHosts(), svc.Deployment())
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.OnChangedAllowedHosts(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.OnChangedTrustedProxies(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.OnChangedPortMappings(ctx)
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
	svc.handler = svc.serveHTTP
	mwHandlers := svc.Middleware().Handlers()
	for h := len(mwHandlers) - 1; h >= 0; h-- {
		svc.handler = mwHandlers[h](svc.handler)
	}
	svc.LogInfo(ctx, "Middleware", "chain", svc.Middleware().String())

	svc.certs = httpx.NewCertStore("", svc)
	svc.certs.Load(ctx)

	svc.mux.Lock()
	svc.retryCtx, svc.retryCancel = context.WithCancel(svc.Lifetime())
	svc.retrying = false
	svc.listeners = map[int]*httpListener{}
	svc.retiring = map[*http.Server]context.CancelFunc{}
	err = svc.applyHTTPServers(ctx)
	svc.mux.Unlock()
	if err != nil {
		return errors.Trace(err)
	}
	var certsCtx context.Context
	certsCtx, svc.certsCancel = context.WithCancel(svc.Lifetime())
	svc.certsWG.Go(func() {
		_ = svc.certs.Watch(certsCtx) // Returns only once cancelled
	})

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
	svc.mux.Lock()
	if svc.retryCancel != nil {
		svc.retryCancel()
	}
	svc.mux.Unlock()
	svc.retryWG.Wait()
	if svc.certsCancel != nil {
		svc.certsCancel()
	}
	svc.certsWG.Wait()
	err = svc.stopHTTPServers(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// Middleware returns the middleware chain set for the ingress proxy.
// The chain is initialized to a default that can be customized.
// Changing the middleware after the server starts has no effect.
func (svc *Service) Middleware() *middleware.Chain {
	if svc.middleware == nil {
		svc.middleware = svc.defaultMiddleware()
	}
	return svc.middleware
}

/*
OnChangedPorts is called when the Ports config property changes.

Ports is a comma-separated list of HTTP ports on which to listen for requests. A port may be
followed by a "tls" marker, e.g. "80, 443 tls, 8080", to terminate TLS using the SAN-indexed
certificates; a bare port enables TLS only when its legacy httpingress-{port}-cert.pem and -key.pem
files are present. Port 80 is always plaintext.
*/
func (svc *Service) OnChangedPorts(ctx context.Context) (err error) { // MARKER: Ports
	return svc.updateHTTPServers(ctx)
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
	specs, err := parsePorts(svc.Ports())
	if err != nil {
		return errors.Trace(err)
	}
	desired := make(map[int]listenerSpec, len(specs))
	for _, s := range specs {
		desired[s.port] = listenerSpec{
			port:              s.port,
			tls:               s.tls,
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
	var failures []any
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
		args := append([]any{strings.Join(failedPorts, ", ")}, failures...)
		return errors.New("failed to listen on port %s", args...)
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
		ErrorLog:          newHTTPLogger(svc),
	}
	if spec.tls {
		httpServer.TLSConfig = &tls.Config{
			GetCertificate: svc.certs.GetCertificate(spec.port),
		}
	}
	// Bind synchronously so a bind error (e.g. the port is already in use) surfaces here
	// deterministically, rather than racing a fixed timer for it to appear on a channel.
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
	return &httpListener{spec: spec, server: httpServer, listener: listener}, nil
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
	svc.retryWG.Add(1)
	go func() {
		defer svc.retryWG.Done()
		delay := time.Second
		for {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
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

// drainContext returns a context that ends shutdownReserve before the deadline of the shutdown context, or after
// drainTimeoutNoDeadline when the shutdown context has no deadline.
func drainContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithTimeout(ctx, drainTimeoutNoDeadline)
	}
	return context.WithDeadline(ctx, deadline.Add(-shutdownReserve))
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

// portSpec is a single parsed entry of the Ports config.
type portSpec struct {
	port int
	tls  bool
}

// portCertExists reports whether {prefix}{port}-cert.pem and -key.pem both exist in the working
// directory. It backs the bare-port TLS auto-detection in parsePorts.
func portCertExists(port, prefix string) bool {
	if _, err := os.Stat(prefix + port + "-cert.pem"); err != nil {
		return false
	}
	if _, err := os.Stat(prefix + port + "-key.pem"); err != nil {
		return false
	}
	return true
}

// isPortsSpace reports whether r separates the fields of a Ports entry, the same characters as \s in the config's
// validation rule.
func isPortsSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
}

// parsePorts parses the Ports config grammar: a comma-separated list where each entry is a port
// optionally followed by a "tls" marker, e.g. "80, 443 tls, 8080". A bare port keeps legacy
// behavior: TLS iff its legacy port-named cert/key files are present. Port 80 is always plaintext
// and an explicit "80 tls" is an error. Any other marker is ignored. A port listed more than once
// yields a single spec, with TLS if any of its entries enables it.
func parsePorts(value string) (specs []portSpec, err error) {
	index := map[int]int{}
	for _, entry := range strings.Split(value, ",") {
		fields := strings.FieldsFunc(entry, isPortsSpace)
		if len(fields) == 0 {
			continue
		}
		portInt, convErr := strconv.Atoi(fields[0])
		if convErr != nil || portInt < 1 || portInt > 65535 {
			return nil, errors.New("invalid port '%s'", fields[0])
		}
		marked := false
		for _, marker := range fields[1:] {
			if strings.EqualFold(marker, "tls") {
				marked = true
			}
		}
		secure := false
		switch {
		case portInt == 80:
			if marked {
				return nil, errors.New("port 80 cannot be TLS")
			}
		case marked:
			secure = true
		default:
			// Bare port: TLS iff a port-named cert and key pair is present. Mirrors the
			// httpx.CertStore convention and accepts both the new "{port}-..." form and the
			// legacy "httpingress-{port}-..." form for backward compatibility.
			secure = portCertExists(fields[0], "") || portCertExists(fields[0], "httpingress-")
		}
		if i, ok := index[portInt]; ok {
			specs[i].tls = specs[i].tls || secure
			continue
		}
		index[portInt] = len(specs)
		specs = append(specs, portSpec{port: portInt, tls: secure})
	}
	return specs, nil
}

// ServeHTTP forwards incoming HTTP requests to the appropriate microservice.
// An incoming request http://localhost:8080/echo.example/echo is forwarded to
// the microservice at https://echo.example/echo .
// ServeHTTP implements the http.Handler interface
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
	spanEnded := false
	defer func() {
		if !spanEnded {
			span.End()
		}
	}()
	// Set a frame in the context and the request
	ctx = frame.ContextWithFrameOf(ctx, r)
	r = r.WithContext(ctx)

	ww := httpx.NewResponseRecorder() // This recorder allows modifying the response after it was written
	printError := func(err error) {
		failing := func(http.ResponseWriter, *http.Request) error { return err }
		_ = middleware.ErrorPrinter(svc.redactErrors)(failing)(ww, r)
	}
	var err error
	if refusal != nil {
		printError(refusal)
	} else {
		returned := false
		err = errors.CatchPanic(func() error {
			err := svc.handler(ww, r)
			returned = true
			return err
		})
		if !returned {
			// A panic left the response unwritten, so print the error as the ErrorPrinter middleware does
			svc.LogError(ctx, "Serving request", "error", err)
			ww.Clear()
			printError(err)
		}
	}
	if err != nil {
		// OpenTelemetry: record the error
		span.SetError(err)
	} else {
		// OpenTelemetry: record the status code
		span.SetOK(ww.StatusCode())
	}
	if refusal == nil && (err != nil || ww.StatusCode() >= 500) {
		svc.ForceTrace(ctx)
	}
	_ = httpx.Copy(w, ww.Result())

	// Meter
	_ = svc.RecordHistogram(
		ctx,
		"microbus_server_request_duration_seconds",
		time.Since(handlerStartTime).Seconds(),
		"name", "ServeHTTP",
		"port", port,
		"method", method,
		"code", ww.StatusCode(),
		"feature", "ingress",
		"error", func() string {
			if err != nil {
				return "ERROR"
			}
			return "OK"
		}(),
	)
	_ = svc.RecordHistogram(
		ctx,
		"microbus_server_response_body_bytes",
		float64(ww.ContentLength()),
		"name", "ServeHTTP",
		"port", port,
		"method", method,
		"code", ww.StatusCode(),
		"feature", "ingress",
		"error", func() string {
			if err != nil {
				return "ERROR"
			}
			return "OK"
		}(),
	)
	span.End()
	spanEnded = true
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
// malformed: a method other than the standard ones, a Host that is not well formed, a request URI or a path longer
// than maxRequestURILen, or a path that is not valid UTF-8 or holds a control character.
func admitRequest(r *http.Request) error {
	if !httpx.IsStandardMethod(r.Method) {
		return errors.New("unsupported method", http.StatusNotImplemented)
	}
	if !validHost(r.Host) {
		return errors.New("invalid host", http.StatusBadRequest)
	}
	if len(r.RequestURI) > maxRequestURILen || len(r.URL.Path) > maxRequestURILen {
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

// serveHTTP forwards incoming HTTP requests to the appropriate microservice on NATS.
// An incoming request http://localhost:8080/echo.example/echo is forwarded to
// the microservice at https://echo.example/echo .
// serveHTTP implements the http.Handler interface
func (svc *Service) serveHTTP(w http.ResponseWriter, r *http.Request) error {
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

	// Read the body fully
	body, err := svc.readRequestBody(r)
	if err != nil {
		return errors.Trace(err)
	}
	defer svc.releaseRequestBody(body)

	// Prepare the internal request options
	options := []pub.Option{
		pub.Method(r.Method),
		pub.URL(internalURL),
		pub.Body(body),
		pub.Unicast(),
		pub.CopyHeaders(r.Header),    // Copy all headers
		pub.ContentLength(len(body)), // Overwrite the Content-Length header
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
		return gatewayTimeout(err) // No trace
	}
	err = httpx.Copy(w, internalRes)
	return errors.Trace(err)
}

// gatewayTimeout returns a 408, a time budget that ran out behind the ingress, as a 504, and any other error as is.
func gatewayTimeout(err error) error {
	if errors.StatusCode(err) == http.StatusRequestTimeout {
		return errors.Trace(err, http.StatusGatewayTimeout)
	}
	return err
}

// readRequestBody reads the body of the request into memory, within the memory limit set for the proxy.
func (svc *Service) readRequestBody(r *http.Request) (body []byte, err error) {
	if r.Body == nil || r.ContentLength == 0 {
		return []byte{}, nil
	}
	defer r.Body.Close()
	limit := int64(svc.RequestMemoryLimit()) * 1024 * 1024
	limit /= 2 // Because body is duplicated when creating the NATS request
	if r.ContentLength > 0 {
		used := atomic.LoadInt64(&svc.reqMemoryUsed)
		if used+r.ContentLength > limit {
			return nil, errors.New("insufficient memory", http.StatusRequestEntityTooLarge)
		}
	}
	bufSize := r.ContentLength
	if bufSize < 0 || bufSize > 64*1024 {
		// Max 64KB
		bufSize = 64 * 1024
	}
	var result bytes.Buffer
	buf := make([]byte, bufSize)
	nn := 0
	done := false
	for !done {
		n, err := io.ReadFull(r.Body, buf)
		if err == io.EOF {
			break
		}
		if err == io.ErrUnexpectedEOF {
			err = nil
			done = true
		}
		if err != nil {
			atomic.AddInt64(&svc.reqMemoryUsed, -int64(nn))
			return nil, errors.Trace(err)
		}
		nn += n
		used := atomic.AddInt64(&svc.reqMemoryUsed, int64(n))
		if used > limit {
			atomic.AddInt64(&svc.reqMemoryUsed, -int64(nn))
			return nil, errors.New("insufficient memory", http.StatusRequestEntityTooLarge)
		}
		result.Write(buf[:n])
	}
	return result.Bytes(), nil
}

// releaseRequestBody should be called when the request is done to update the used memory counter.
func (svc *Service) releaseRequestBody(body []byte) {
	atomic.AddInt64(&svc.reqMemoryUsed, -int64(len(body)))
}

/*
OnChangedAllowedOrigins is called when the AllowedOrigins config property changes.

AllowedOrigins is DEPRECATED. It has been split into AllowedCredentialedOrigins and
AllowedUncredentialedOrigins so that an origin's access to credentials is always explicit.
Setting this config to any non-empty value causes the microservice to refuse to start,
rather than silently ignore an operator's intended posture.

Deprecated: Use AllowedCredentialedOrigins or AllowedUncredentialedOrigins instead
*/
func (svc *Service) OnChangedAllowedOrigins(ctx context.Context) (err error) { // MARKER: AllowedOrigins
	if strings.TrimSpace(svc.AllowedOrigins()) != "" {
		return errors.New(
			"AllowedOrigins has been split into AllowedCredentialedOrigins and AllowedUncredentialedOrigins (got '%s')",
			svc.AllowedOrigins(),
		)
	}
	return nil
}

/*
OnChangedAllowedCredentialedOrigins is called when the AllowedCredentialedOrigins config property changes.

AllowedCredentialedOrigins is a comma-separated list of CORS origins trusted to make credentialed requests.
A listed origin is reflected in Access-Control-Allow-Origin along with Access-Control-Allow-Credentials: true,
permitting the browser to send and read authenticated (cookie-bearing) requests cross-origin.
The wildcard origin is rejected: combining any-origin with credentials is the classic CORS vulnerability,
and this config exists to make it inexpressible.
When both origin lists are empty (the default), no origin is refused and no Access-Control-Allow-Origin is sent, so
browsers permit only same-origin reads. When either list is set, an origin it does not name is refused, except the
page's own: one the browser marks same-origin in Sec-Fetch-Site or, without that header, an https origin naming the
host the request addressed, or, in the LOCAL deployment, an http origin naming a loopback host on a plain HTTP
request from a loopback address. The page's own origin gets no CORS headers, which a same-origin request does not
need.
*/
func (svc *Service) OnChangedAllowedCredentialedOrigins(ctx context.Context) (err error) { // MARKER: AllowedCredentialedOrigins
	newOrigins := map[string]bool{}
	for origin := range strings.SplitSeq(svc.AllowedCredentialedOrigins(), ",") {
		origin = strings.TrimSpace(origin)
		if origin == "*" {
			return errors.New("the wildcard origin cannot be credentialed; list it in AllowedUncredentialedOrigins instead")
		}
		if origin != "" {
			newOrigins[browserOrigin(origin)] = true
		}
	}
	svc.credentialedOrigins.Store(&newOrigins)
	return nil
}

/*
OnChangedAllowedUncredentialedOrigins is called when the AllowedUncredentialedOrigins config property changes.

AllowedUncredentialedOrigins is a comma-separated list of CORS origins allowed to make uncredentialed
requests, or * to allow all origins. The browser blocks credentials for these origins, which is the
correct semantics for a public API. An origin listed in AllowedCredentialedOrigins takes precedence.
When both origin lists are empty (the default), no origin is refused and no Access-Control-Allow-Origin is sent, so
browsers permit only same-origin reads. When either list is set, an origin it does not name is refused, except the
page's own: one the browser marks same-origin in Sec-Fetch-Site or, without that header, an https origin naming the
host the request addressed, or, in the LOCAL deployment, an http origin naming a loopback host on a plain HTTP
request from a loopback address. The page's own origin gets no CORS headers, which a same-origin request does not
need.
*/
func (svc *Service) OnChangedAllowedUncredentialedOrigins(ctx context.Context) (err error) { // MARKER: AllowedUncredentialedOrigins
	newOrigins := map[string]bool{}
	for origin := range strings.SplitSeq(svc.AllowedUncredentialedOrigins(), ",") {
		origin = strings.TrimSpace(origin)
		if origin != "" {
			newOrigins[browserOrigin(origin)] = true
		}
	}
	svc.uncredentialedOrigins.Store(&newOrigins)
	return nil
}

/*
OnChangedPortMappings is called when the PortMappings config property changes.

PortMappings is REMOVED. The x:y->z port-rewrite model has been replaced by AllowedInternalPorts
(internal-port allowlist, no rewrite). Setting this config to any non-empty value causes the
microservice to refuse to start, rather than silently ignore an operator's intended posture.
*/
func (svc *Service) OnChangedPortMappings(ctx context.Context) (err error) { // MARKER: PortMappings
	if strings.TrimSpace(svc.PortMappings()) != "" {
		return errors.New(
			"PortMappings has been removed; use AllowedInternalPorts (got '%s')",
			svc.PortMappings(),
		)
	}
	return nil
}

/*
OnChangedAllowedInternalPorts is called when the AllowedInternalPorts config property changes.

AllowedInternalPorts is the operator-tunable allowlist of internal destination ports the
ingress is willing to forward to, in addition to the implicitly-allowed :443. Entries are
comma-separated and may be a single port or an inclusive range "N-M", e.g. "1234, 10000-11000".
All entries must satisfy 1024 <= port <= 65535; the microservice refuses to start otherwise.
Ports :666 and :888 are hard-blocked in every deployment mode and cannot be allowlisted. In LOCAL
deployment this config is ignored and every port except :666 and :888 is reachable.
*/
func (svc *Service) OnChangedAllowedInternalPorts(ctx context.Context) (err error) { // MARKER: AllowedInternalPorts
	set, err := parseAllowedInternalPorts(svc.AllowedInternalPorts())
	if err != nil {
		return errors.Trace(err)
	}
	svc.allowedInternalPorts.Store(&set)
	return nil
}

// parseAllowedInternalPorts parses comma-separated ports and inclusive ranges "N-M". Every port
// must satisfy 1024 <= port <= 65535.
func parseAllowedInternalPorts(value string) (map[int]bool, error) {
	set := map[int]bool{}
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		start, end, isRange := strings.Cut(entry, "-")
		startPort, err := strconv.Atoi(strings.TrimSpace(start))
		if err != nil {
			return nil, errors.New("invalid port '%s' in AllowedInternalPorts", entry)
		}
		endPort := startPort
		if isRange {
			endPort, err = strconv.Atoi(strings.TrimSpace(end))
			if err != nil {
				return nil, errors.New("invalid port range '%s' in AllowedInternalPorts", entry)
			}
			if endPort < startPort {
				return nil, errors.New("inverted port range '%s' in AllowedInternalPorts", entry)
			}
		}
		if startPort < 1024 || endPort > 65535 {
			return nil, errors.New("port '%s' out of range [1024,65535] in AllowedInternalPorts", entry)
		}
		for p := startPort; p <= endPort; p++ {
			set[p] = true
		}
	}
	return set, nil
}

// isInternalPortAllowed reports whether the firewall permits forwarding to port.
func (svc *Service) isInternalPortAllowed(port int) bool {
	if port <= 0 || port > 65535 {
		return false
	}
	if port == 666 || port == 888 {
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

// resolveInternalURL extracts the internal NATS URL from the external URL.
func resolveInternalURL(externalURL *url.URL) (natsURL *url.URL, err error) {
	externalURI := externalURL.RequestURI()
	if !strings.HasPrefix(externalURI, "/") {
		externalURI = "/" + externalURI
	}
	// NATS subject caps at 1024 so reject outright
	if len(externalURI) > maxRequestURILen {
		return nil, errors.New("", http.StatusRequestURITooLong)
	}
	internalURL, err := httpx.ParseURL("https:/" + externalURI) // First part of the URL is the internal host
	if err != nil {
		return nil, errors.New("", http.StatusNotFound)
	}
	internalURL.Host = strings.ToLower(internalURL.Host)
	return internalURL, nil
}

/*
OnChangedReadTimeout is called when the ReadTimeout config property changes.

ReadTimeout specifies the timeout for fully reading a request.
*/
func (svc *Service) OnChangedReadTimeout(ctx context.Context) (err error) { // MARKER: ReadTimeout
	return svc.updateHTTPServers(ctx)
}

/*
OnChangedWriteTimeout is called when the WriteTimeout config property changes.

WriteTimeout specifies the timeout for fully writing the response to a request.
*/
func (svc *Service) OnChangedWriteTimeout(ctx context.Context) (err error) { // MARKER: WriteTimeout
	return svc.updateHTTPServers(ctx)
}

/*
OnChangedReadHeaderTimeout is called when the ReadHeaderTimeout config property changes.

ReadHeaderTimeout specifies the timeout for fully reading the header of a request.
*/
func (svc *Service) OnChangedReadHeaderTimeout(ctx context.Context) (err error) { // MARKER: ReadHeaderTimeout
	return svc.updateHTTPServers(ctx)
}

/*
OnChangedBlockedPaths is called when the BlockedPaths config property changes.

A newline-separated list of paths or extensions to block with a 404.
Paths should not include any arguments and are matched exactly.
Extensions are specified with "*.ext" and are matched against the extension of the path only.
*/
func (svc *Service) OnChangedBlockedPaths(ctx context.Context) (err error) { // MARKER: BlockedPaths
	value := svc.BlockedPaths()
	newPaths := map[string]bool{}
	for _, path := range strings.Split(value, "\n") {
		path = strings.TrimSpace(path)
		if path != "" {
			newPaths[path] = true
		}
	}
	svc.blockedPaths.Store(&newPaths)
	return nil
}

// bearerKeysFetchTimeout is the timeout of a fetch of the bearer token service's JWKS.
const bearerKeysFetchTimeout = 2 * time.Second

// fetchBearerTokenKeys fetches the JWKS of the bearer token service at the given host. Its response is the complete
// key set of the replica that answers.
func (svc *Service) fetchBearerTokenKeys(ctx context.Context, host string) (
	keys map[string]ed25519.PublicKey, maxAgeSeconds int, complete bool, err error,
) {
	jwks, maxAgeSeconds, err := bearertokenapi.NewClient(svc).ForHost(host).JWKS(ctx)
	if err != nil {
		return nil, 0, false, errors.Trace(err)
	}
	keys = make(map[string]ed25519.PublicKey, len(jwks))
	for _, jwk := range jwks {
		pubBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
		if err != nil || len(pubBytes) != ed25519.PublicKeySize {
			continue
		}
		keys[jwk.KID] = ed25519.PublicKey(pubBytes)
	}
	return keys, maxAgeSeconds, true, nil
}

// exchangeToken validates the external bearer token and returns a corresponding internal access token.
func (svc *Service) exchangeToken(ctx context.Context, bearerToken string) (accessToken string, err error) {
	if !utils.LooksLikeJWT(bearerToken) {
		return "", nil
	}

	// Parse the external bearer JWT (unverified) to extract issuer and kid
	parsedToken, _ := jwt.Parse(bearerToken, nil)
	if parsedToken == nil {
		return "", nil
	}
	claims, ok := parsedToken.Claims.(jwt.MapClaims)
	if !ok {
		return "", nil
	}

	// Extract the issuer hostname and pin it to the framework's bearer token service.
	// External IDPs cannot drop tokens directly through the ingress - they must wrap
	// through bearer.token.core to obtain a framework-issued token.
	issStr, _ := claims["iss"].(string)
	_, issuerHost, ok := strings.Cut(issStr, "://")
	if !ok {
		issuerHost = issStr
	}
	if issuerHost != bearertokenapi.Hostname {
		return "", nil
	}

	// Extract kid from JWT header
	kid, _ := parsedToken.Header["kid"].(string)
	if kid == "" {
		return "", nil
	}

	// Look up the public key. An unknown key, or an absent bearer token service, leaves the request anonymous
	key, err := svc.bearerKeys.Key(ctx, issuerHost, kid)
	if errors.Is(err, keystore.ErrUnknownKey) || errors.StatusCode(err) == http.StatusNotFound {
		return "", nil
	}
	if err != nil {
		return "", errors.Trace(gatewayTimeout(err))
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

	// Mint an internal access token JWT with the validated claims
	accessToken, err = accesstokenapi.NewClient(svc).Mint(ctx, map[string]any(verifiedClaims))
	if err != nil {
		return "", errors.Trace(gatewayTimeout(err))
	}
	return accessToken, nil
}

/*
OnChangedAllowedHosts is called when the AllowedHosts config property changes.

AllowedHosts is a list of the hostnames the ingress serves, separated by commas or whitespace, such as
app.example.com or *.example.com, or * for any hostname. A request addressed to another hostname is refused with 421.
A request addressed to an IP address, or with no Host, is always allowed. It is required in the LAB and PROD
deployments, where the ingress refuses to start without a usable entry, and an empty value applied while running
serves no hostname, only IP addresses. When empty, the ingress serves only localhost and *.localhost in LOCAL, and
any hostname in TESTING. A scheme, port or path in an entry is ignored, and an entry that names no hostname is
skipped with a warning.
*/
func (svc *Service) OnChangedAllowedHosts(ctx context.Context) (err error) { // MARKER: AllowedHosts
	policy, skipped := parseAllowedHosts(svc.AllowedHosts(), svc.Deployment())
	for _, entry := range skipped {
		svc.LogWarn(ctx, "Skipping AllowedHosts entry that names no hostname", "entry", entry)
	}
	missing := requireAllowedHosts(svc.AllowedHosts(), svc.Deployment())
	if missing != nil {
		// A live change cannot fail, so the ingress serves no hostname, only IP addresses, until the value is fixed
		svc.LogError(ctx, "Serving no hostname", "error", missing)
	}
	svc.allowedHosts.Store(policy)
	return nil
}

/*
OnChangedTrustedProxies is called when the TrustedProxies config property changes.

TrustedProxies is a list of the IP addresses and CIDR ranges of the reverse proxies (CDN, load balancer) in front of
the ingress, separated by commas or whitespace, such as 203.0.113.7 or 10.0.0.0/24. It is used only to attribute a
request to its client IP. A request from a listed proxy is attributed to the first address in its X-Forwarded-For,
read from the right, that is not listed, or to no client when none can be verified. Any other request is attributed
to the address that connected to the ingress. Each listed proxy must append the address it observed to
X-Forwarded-For. An entry that is neither an IP address nor a CIDR range, or that names an IPv6 zone, is skipped with
a warning.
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
