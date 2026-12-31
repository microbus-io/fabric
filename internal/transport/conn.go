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

package transport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/nats-io/nats.go"
)

var (
	shortCircuit trie
	pool         = map[string]*refCountedNATSConn{}
	poolLock     sync.Mutex
)

// refCountedNATSConn counts references to the real NATS connection.
type refCountedNATSConn struct {
	*nats.Conn
	refCount int
	cacheKey string
	secure   bool // Connects only with TLS, also when it reconnects
}

// publish sends a message to NATS. If nats.go rejects it because it is reconnecting, the error is a 503 with the fault code
// undelivered, and the message is not sent later. A publish that blocks inside nats.go can still succeed after it reconnects.
func (c *refCountedNATSConn) publish(subject string, data []byte) error {
	err := c.Publish(subject, data)
	if errors.Is(err, nats.ErrReconnectBufExceeded) { // What nats.go returns while it reconnects, since its buffer is off
		return errors.New("disconnected from NATS", http.StatusServiceUnavailable, "[undelivered]")
	}
	return errors.Trace(err)
}

// Logger is what the transport logs to, with the context that was given to [Conn.Open]. It must be safe for concurrent use.
// Transports with the same NATS configuration share a connection, whose events go to the logger of the one that made the
// connection, even after that one closes.
type Logger interface {
	LogInfo(ctx context.Context, msg string, args ...any)
	LogError(ctx context.Context, msg string, args ...any)
}

// Conn is a microservice's connection to the transport. The zero value is ready for [Conn.Open]. All methods are safe to
// call concurrently, but send only once Open has returned. Do not copy a Conn after its first use.
type Conn struct {
	natsConn            atomic.Pointer[refCountedNATSConn]
	shortCircuitEnabled atomic.Bool
	head                *Subscription
	mux                 sync.Mutex
	lifecycleMu         sync.Mutex
}

// resolveArtifact returns the path of an auth artifact in CWD: the per-service
// form {hostname}_{artifact} if it exists, else the bare {artifact}, else "".
func resolveArtifact(hostname, artifact string) string {
	stat := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if hostname != "" {
		if prefixed := hostname + "_" + artifact; stat(prefixed) {
			return prefixed
		}
	}
	if stat(artifact) {
		return artifact
	}
	return ""
}

// natsServerAddresses returns the schemes and hosts suitable for connection diagnostics.
func natsServerAddresses(raw string) string {
	var addresses []string
	for address := range strings.SplitSeq(raw, ",") {
		address = strings.TrimSpace(address)
		if address == "" {
			continue
		}
		if !strings.Contains(address, "://") {
			address = "nats://" + address
		}
		u, err := url.Parse(address)
		if err != nil || u.Host == "" {
			addresses = append(addresses, "<invalid NATS URL>")
			continue
		}
		addresses = append(addresses, (&url.URL{Scheme: u.Scheme, Host: u.Host}).String())
	}
	return strings.Join(addresses, ", ")
}

/*
Open connects to the transports that the environment selects. MICROBUS_NATS is the URL of the NATS server, and the
short-circuit transport is on unless MICROBUS_SHORT_CIRCUIT is 0 or false. If MICROBUS_NATS is not set, only the
short-circuit transport is used, or if that is off, NATS at nats://127.0.0.1:4222.

The credentials for NATS are read from the files nats.creds, ca.pem, cert.pem and key.pem in the current directory. A
file whose name is prefixed with the hostname and an underscore, such as my.service_nats.creds, is used in place of the
shared one. An empty hostname looks only for the shared files. A client certificate is used only if both of its files
exist.

Transports in the process with the same URL and credentials share one connection to NATS, and Open takes one that exists
even while it is reconnecting. Otherwise, Open does not retry a NATS server that it cannot reach or that refuses the
credentials: it returns an error, and can be called again. Once connected, the transport never stops trying to reconnect.
The ctx is only passed to the logger, which can be nil, and its end does not interrupt Open.

With requireTLS, a tls:// URL, a ca.pem or a client certificate, NATS is used only with TLS: Open returns an error if the
server does not offer it, and the transport does not reconnect to a server without it. Otherwise, whether a connection
uses TLS is up to the server, each time that the transport connects. The short-circuit transport is not affected.

Opening a transport that is already open does nothing, even with another hostname. Call [Conn.Close] to release it.
*/
func (c *Conn) Open(ctx context.Context, hostname string, requireTLS bool, logger Logger) error {
	c.lifecycleMu.Lock()
	var deprecated []string
	var logOpened func()
	defer func() {
		c.lifecycleMu.Unlock()
		if len(deprecated) > 0 {
			logger.LogInfo(ctx,
				"Deprecated NATS env-var auth in use; switch to <hostname>_nats.creds or nats.creds files",
				"env", strings.Join(deprecated, ","),
			)
		}
		if logOpened != nil {
			logOpened()
		}
	}()
	if c.natsConn.Load() != nil || c.shortCircuitEnabled.Load() {
		return nil
	}

	v := env.Get("MICROBUS_SHORT_CIRCUIT")
	shortCircuitEnabled := v != "0" && !strings.EqualFold(v, "false")
	u := env.Get("MICROBUS_NATS")
	if u == "" && !shortCircuitEnabled {
		u = "nats://127.0.0.1:4222"
	}
	if u == "" {
		c.shortCircuitEnabled.Store(true)
		if logger != nil {
			logOpened = func() { logger.LogInfo(ctx, "Using short-circuit only") }
		}
		return nil
	}
	opts := []nats.Option{}

	hasher := sha256.New()
	hasher.Write([]byte(u))
	hasher.Write([]byte{'|'})
	if requireTLS {
		opts = append(opts, nats.Secure())
	}

	// Deprecated env-var auth. Kept functional for backward compatibility;
	user := env.Get("MICROBUS_NATS_USER")
	pw := env.Get("MICROBUS_NATS_PASSWORD")
	token := env.Get("MICROBUS_NATS_TOKEN")
	userJWT := env.Get("MICROBUS_NATS_USER_JWT")
	seed := env.Get("MICROBUS_NATS_NKEY_SEED")
	if logger != nil {
		for _, name := range []string{
			"MICROBUS_NATS_USER", "MICROBUS_NATS_PASSWORD", "MICROBUS_NATS_TOKEN",
			"MICROBUS_NATS_USER_JWT", "MICROBUS_NATS_NKEY_SEED",
		} {
			if env.Get(name) != "" {
				deprecated = append(deprecated, name)
			}
		}
	}
	if user != "" && pw != "" {
		hasher.Write([]byte(user))
		hasher.Write([]byte{'|'})
		hasher.Write([]byte(pw))
		hasher.Write([]byte{'|'})
		opts = append(opts, nats.UserInfo(user, pw))
	}
	if token != "" {
		hasher.Write([]byte(token))
		hasher.Write([]byte{'|'})
		opts = append(opts, nats.Token(token))
	}
	if userJWT != "" && seed != "" {
		hasher.Write([]byte(userJWT))
		hasher.Write([]byte{'|'})
		hasher.Write([]byte(seed))
		hasher.Write([]byte{'|'})
		opts = append(opts, nats.UserJWTAndSeed(userJWT, seed))
	}

	// Root CA, client cert/key, and NATS user creds.
	if caPath := resolveArtifact(hostname, "ca.pem"); caPath != "" {
		content, _ := os.ReadFile(caPath)
		hasher.Write(content)
		hasher.Write([]byte{'|'})
		opts = append(opts, nats.RootCAs(caPath))
	}
	certPath := resolveArtifact(hostname, "cert.pem")
	keyPath := resolveArtifact(hostname, "key.pem")
	if certPath != "" && keyPath != "" {
		content, _ := os.ReadFile(certPath)
		hasher.Write(content)
		hasher.Write([]byte{'|'})
		content, _ = os.ReadFile(keyPath)
		hasher.Write(content)
		hasher.Write([]byte{'|'})
		opts = append(opts, nats.ClientCert(certPath, keyPath))
	}
	if credsPath := resolveArtifact(hostname, "nats.creds"); credsPath != "" {
		content, _ := os.ReadFile(credsPath)
		hasher.Write(content)
		hasher.Write([]byte{'|'})
		opts = append(opts, nats.UserCredentials(credsPath))
	}

	// Other options
	opts = append(opts, nats.MaxReconnects(-1), nats.IgnoreAuthErrorAbort()) // Never give up reconnecting
	opts = append(opts, nats.ReconnectBufSize(-1))                           // Never send a message after an outage
	if logger != nil {
		opts = append(opts, nats.ErrorHandler(func(c *nats.Conn, s *nats.Subscription, err error) {
			sub := ""
			if s != nil {
				sub = s.Subject
			}
			logger.LogError(ctx, "NATS connection",
				"error", err,
				"subject", sub,
				"server", c.ConnectedServerId(),
			)
		}))
	}

	cacheKey := hex.EncodeToString(hasher.Sum(nil))
	if requireTLS {
		cacheKey += " with TLS" // Apart from the hash, in which it could be taken for a credential
	}
	cached := acquireNATSConn(cacheKey, nil)
	if cached != nil {
		c.natsConn.Store(cached)
		c.shortCircuitEnabled.Store(shortCircuitEnabled)
		return nil
	}

	// Connect
	cn, err := nats.Connect(u, opts...)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			// URL parser errors include the original input, which can contain credentials.
			err = errors.New("invalid NATS server URL")
		}
		if errors.Is(err, nats.ErrSecureConnWanted) {
			err = errors.New("refusing an insecure transport, NATS server does not offer TLS: %w", err)
		}
		return errors.Trace(err, "url", natsServerAddresses(u))
	}

	cached = acquireNATSConn(cacheKey, cn)
	if cached.Conn != cn {
		cn.Close()
	} else if logger != nil {
		natsURL := natsServerAddresses(cn.ConnectedUrl())
		natsServerID := cn.ConnectedServerId()
		connectedArgs := []any{"url", natsURL, "server", natsServerID}
		logOpened = func() { logger.LogInfo(ctx, "Connected to NATS", connectedArgs...) }
		cn.SetDisconnectErrHandler(func(cn *nats.Conn, err error) {
			logger.LogInfo(ctx, "Disconnected from NATS",
				"url", natsURL,
				"server", natsServerID,
			)
		})
		cn.SetReconnectHandler(func(cn *nats.Conn) {
			natsURL = natsServerAddresses(cn.ConnectedUrl())
			natsServerID = cn.ConnectedServerId()
			logger.LogInfo(ctx, "Reconnected to NATS",
				"url", natsURL,
				"server", natsServerID,
			)
		})
	}

	c.natsConn.Store(cached)
	c.shortCircuitEnabled.Store(shortCircuitEnabled)
	return nil
}

// acquireNATSConn borrows a live pooled connection or publishes a dialed candidate.
func acquireNATSConn(cacheKey string, candidate *nats.Conn) *refCountedNATSConn {
	poolLock.Lock()
	defer poolLock.Unlock()

	cached := pool[cacheKey]
	if cached != nil && !cached.IsClosed() {
		cached.refCount++
		return cached
	}
	if candidate == nil {
		return nil
	}
	cached = &refCountedNATSConn{
		Conn:     candidate,
		refCount: 1,
		cacheKey: cacheKey,
		secure:   candidate.Opts.Secure,
	}
	pool[cacheKey] = cached
	return cached
}

// Close removes the subscriptions that are left and disconnects from the transport. Transports with the same NATS
// configuration share a connection, which stays open until the last of them closes. The messages that NATS delivered
// and that no handler took yet are then dropped, while on a connection that stays open, handlers can still be called for
// them after Close returns. Close completes even if it returns an error, which is one that NATS reported for a
// subscription. The transport can be opened again. Closing one that is not open does nothing.
func (c *Conn) Close() error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.shortCircuitEnabled.Store(false)
	natsConn := c.natsConn.Swap(nil)

	// Lingering subscriptions
	var unsubErrs []error
	for {
		c.mux.Lock()
		sub := c.head
		c.mux.Unlock()
		if sub == nil {
			break
		}
		err := c.unsubscribe(sub)
		if err != nil {
			unsubErrs = append(unsubErrs, err)
		}
	}
	if natsConn != nil {
		poolLock.Lock()
		natsConn.refCount--
		lastRef := natsConn.refCount == 0
		if lastRef && pool[natsConn.cacheKey] == natsConn {
			delete(pool, natsConn.cacheKey)
		}
		poolLock.Unlock()
		if lastRef {
			natsConn.Close()
		}
	}
	return errors.Join(unsubErrs...)
}

// MaxPayload returns the largest size of a message in bytes, headers included, which the NATS server sets in its
// configuration. Sending a larger one over NATS is an error. Without a NATS connection it returns 1MB, which the
// short-circuit transport does not enforce.
func (c *Conn) MaxPayload() int64 {
	natsConn := c.natsConn.Load()
	if natsConn != nil {
		return natsConn.MaxPayload()
	} else {
		return 1 << 20
	}
}

// Secure reports whether the transport keeps messages off an unencrypted wire. The short-circuit transport is always secure,
// since its messages do not leave the process. NATS is secure only if the transport connects to it only with TLS. If TLS is
// in use but up to the server, NATS is not secure, since the transport can reconnect without it.
func (c *Conn) Secure() bool {
	natsConn := c.natsConn.Load()
	return natsConn == nil || natsConn.secure
}

// Publish sends a request to all the subscribers of a subject, or to one member of each queue group. It goes over NATS if
// connected, and otherwise over the short-circuit transport.
//
// A nil error does not mean that anyone received the request, and there is none if the subject has no subscribers. An
// error is returned if the transport is not open, or if the request cannot be serialized or is larger than
// [Conn.MaxPayload]. If nats.go rejects the publish because it is reconnecting, the error is a 503 with the fault code
// undelivered, and the request is not sent later. Do not use httpReq again after the call: a handler in the process may
// have received the object itself.
func (c *Conn) Publish(subject string, httpReq *http.Request) (err error) {
	natsConn := c.natsConn.Load()
	shortCircuitEnabled := c.shortCircuitEnabled.Load()
	if !shortCircuitEnabled && natsConn == nil {
		return errors.New("no transport")
	}

	if natsConn != nil {
		sz := 1<<10 + 1 + int(httpReq.ContentLength) // 2KB block minimum
		block := mem.Alloc(sz)
		defer mem.Free(block)
		buf := bytes.NewBuffer(*block)
		err = httpReq.WriteProxy(buf)
		if err != nil {
			return errors.Trace(err)
		}
		err = natsConn.publish(subject, buf.Bytes())
		if err != nil {
			return errors.Trace(err)
		}
		return nil
	}

	// Use short-circuit for multicast only if NATS is disabled, because all subscribers, not just local ones, must be reached
	if shortCircuitEnabled {
		_, err = c.deliverWithShortCircuit(subject, &Msg{Subject: subject, Request: httpReq})
		if err != nil {
			return errors.Trace(err)
		}
		return nil
	}

	return nil
}

// Request sends a request to a subject that a single recipient, or a single queue group, is expected to subscribe to. It
// goes over the short-circuit transport, if on, to the subscribers in the process, and over NATS only if there are none, so
// subscribers in other processes do not hear a request that has one here. Use [Conn.Publish] to reach them all.
//
// A nil error does not mean that anyone received the request, and there is none if the subject has no subscribers. An
// error is returned if the transport is not open, or if the request cannot be serialized or, over NATS, is larger than
// [Conn.MaxPayload]. If nats.go rejects the publish because it is reconnecting, the error is a 503 with the fault code
// undelivered, and the request is not sent later. Do not use httpReq again after the call: a handler in the process may
// have received the object itself.
func (c *Conn) Request(subject string, httpReq *http.Request) (err error) {
	natsConn := c.natsConn.Load()
	shortCircuitEnabled := c.shortCircuitEnabled.Load()
	if !shortCircuitEnabled && natsConn == nil {
		return errors.New("no transport")
	}

	if shortCircuitEnabled {
		// Try over short circuit
		ok, err := c.deliverWithShortCircuit(subject, &Msg{Subject: subject, Request: httpReq})
		if err != nil {
			return errors.Trace(err)
		}
		if ok {
			return nil
		}
		// If !ok, try with NATS
	}

	// Go over NATS
	if natsConn != nil {
		sz := 1<<10 + 1 + int(httpReq.ContentLength) // 2KB block minimum
		block := mem.Alloc(sz)
		defer mem.Free(block)
		buf := bytes.NewBuffer(*block)
		err = httpReq.WriteProxy(buf)
		if err != nil {
			return errors.Trace(err)
		}
		err = natsConn.publish(subject, buf.Bytes())
		if err != nil {
			return errors.Trace(err)
		}
		return nil
	}

	return nil
}

// Response sends a response to the subject on which the sender of the request listens for it. It goes over the
// short-circuit transport if it is on and that sender is in the process, and over NATS if not.
//
// A nil error does not mean that anyone received the response, and there is none if the subject has no subscribers. An
// error is returned if the transport is not open, or if the response cannot be serialized or, over NATS, is larger than
// [Conn.MaxPayload]. If nats.go rejects the publish because it is reconnecting, the error is a 503 with the fault code
// undelivered, and the response is not sent later. Do not use httpRes again after the call: a handler in the process may
// have received the object itself.
func (c *Conn) Response(subject string, httpRes *http.Response) (err error) {
	natsConn := c.natsConn.Load()
	shortCircuitEnabled := c.shortCircuitEnabled.Load()
	if !shortCircuitEnabled && natsConn == nil {
		return errors.New("no transport")
	}

	if shortCircuitEnabled {
		// Try over short circuit
		ok, err := c.deliverWithShortCircuit(subject, &Msg{Subject: subject, Response: httpRes})
		if err != nil {
			return errors.Trace(err)
		}
		if ok {
			return nil
		}
		// If !ok, try with NATS
	}

	// Go over NATS
	if natsConn != nil {
		sz := 1<<10 + 1 + int(httpRes.ContentLength) // 2KB block minimum
		block := mem.Alloc(sz)
		defer mem.Free(block)
		buf := bytes.NewBuffer(*block)
		err = httpx.WriteResponse(buf, httpRes)
		if err != nil {
			return errors.Trace(err)
		}
		err = natsConn.publish(subject, buf.Bytes())
		if err != nil {
			return errors.Trace(err)
		}
		return nil
	}

	return nil
}

// deliverWithShortCircuit delivers the message via the short-circuit, if appropriate.
func (c *Conn) deliverWithShortCircuit(subject string, msg *Msg) (delivered bool, err error) {
	handlers := shortCircuit.Handlers(subject)
	if len(handlers) == 0 {
		// No handlers available locally, try via NATS
		return false, nil
	}
	if len(handlers) == 1 {
		// A single handler can be called directly with the request or response object
		handlers[0](msg)
		return true, nil
	}
	if msg.Request != nil {
		sz := 1<<10 + 1 + int(msg.Request.ContentLength)
		buf := bytes.NewBuffer(make([]byte, 0, sz))
		err := msg.Request.WriteProxy(buf)
		if err != nil {
			return false, errors.Trace(err)
		}
		// One serialized copy of the request, shared by every subscriber
		msg.Data = buf.Bytes()
		msg.Request = nil
	} else if msg.Response != nil {
		sz := 1<<10 + 1 + int(msg.Response.ContentLength)
		buf := bytes.NewBuffer(make([]byte, 0, sz))
		err := httpx.WriteResponse(buf, msg.Response)
		if err != nil {
			return false, errors.Trace(err)
		}
		// One serialized copy of the response, shared by every subscriber
		msg.Data = buf.Bytes()
		msg.Response = nil
	}
	if msg.Data != nil {
		for _, h := range handlers {
			h(&Msg{Subject: subject, Data: msg.Data})
		}
		return true, nil
	}
	return false, errors.New("malformed msg")
}

/*
QueueSubscribe expresses interest in a subject, which may contain wildcards, as a member of a queue group. The
subscriptions with the same queue name whose subjects match a message form the group, even if their subjects differ, and
only one of them receives the message. An empty queue name is the same as [Conn.Subscribe].

The asterisk wildcard matches a single segment of the subject: america.usa.* matches america.usa.ca but not
america.usa.ca.sfo. The > wildcard must come at the end of the subject and matches one or more segments: america.usa.>
matches america.usa.ca and america.usa.ca.sfo, but not america.usa.

Subscribe after [Conn.Open]. Over NATS, the subscription takes effect a moment after the call returns: use
[Conn.WaitForSub] to wait for the server to register it. A subject that NATS does not accept is an error.
*/
func (c *Conn) QueueSubscribe(subject string, queue string, handler MsgHandler) (sub *Subscription, err error) {
	// Serialized with Close
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	sub = &Subscription{
		conn: c,
	}

	natsConn := c.natsConn.Load()
	if natsConn != nil {
		sub.natsSub, err = natsConn.QueueSubscribe(subject, queue, func(msg *nats.Msg) {
			handler(&Msg{Subject: msg.Subject, Data: msg.Data})
		})
		if err != nil {
			return nil, errors.Trace(err)
		}
		sub.natsSub.SetPendingLimits(-1, -1)
	}

	if c.shortCircuitEnabled.Load() {
		sub.shortCircuitUnsub = shortCircuit.Sub(subject, queue, handler)
	}

	c.mux.Lock()
	if c.head == nil {
		c.head = sub
	} else {
		c.head.prev = sub
		sub.next = c.head
		c.head = sub
	}
	c.mux.Unlock()

	return sub, nil
}

/*
Subscribe expresses interest in a subject, which may contain wildcards. Every such subscription whose subject matches a
message receives it, unlike the members of a queue group, of which one does.

The asterisk wildcard matches a single segment of the subject: america.usa.* matches america.usa.ca but not
america.usa.ca.sfo. The > wildcard must come at the end of the subject and matches one or more segments: america.usa.>
matches america.usa.ca and america.usa.ca.sfo, but not america.usa.

Subscribe after [Conn.Open]. Over NATS, the subscription takes effect a moment after the call returns: use
[Conn.WaitForSub] to wait for the server to register it. A subject that NATS does not accept is an error.
*/
func (c *Conn) Subscribe(subject string, handler MsgHandler) (sub *Subscription, err error) {
	// Serialized with Close
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	sub = &Subscription{
		conn: c,
	}

	natsConn := c.natsConn.Load()
	if natsConn != nil {
		sub.natsSub, err = natsConn.Subscribe(subject, func(msg *nats.Msg) {
			handler(&Msg{Subject: msg.Subject, Data: msg.Data})
		})
		if err != nil {
			return nil, errors.Trace(err)
		}
		sub.natsSub.SetPendingLimits(-1, -1)
	}

	if c.shortCircuitEnabled.Load() {
		sub.shortCircuitUnsub = shortCircuit.Sub(subject, "", handler)
	}

	c.mux.Lock()
	if c.head == nil {
		c.head = sub
	} else {
		c.head.prev = sub
		sub.next = c.head
		c.head = sub
	}
	c.mux.Unlock()

	return sub, nil
}

// NumSubscriptions returns the number of subscriptions that were made with this transport and not removed yet.
func (c *Conn) NumSubscriptions() int {
	c.mux.Lock()
	defer c.mux.Unlock()
	n := 0
	for sub := c.head; sub != nil; sub = sub.next {
		n++
	}
	return n
}

// waitForSubTimeout bounds how long WaitForSub waits for the NATS server to confirm.
const waitForSubTimeout = time.Second

// WaitForSub waits until the NATS server confirms that it has processed the subscription changes made so far. In a NATS
// cluster, only the server that the transport is connected to confirms, and the others may learn of them later.
// It returns an error if the confirmation does not arrive within a second, or before ctx ends. The subscriptions stay in
// place nonetheless, and are registered when the connection comes back. Without a NATS connection it does nothing.
func (c *Conn) WaitForSub(ctx context.Context) error {
	natsConn := c.natsConn.Load()
	if natsConn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, waitForSubTimeout)
	defer cancel()
	err := natsConn.FlushWithContext(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// unsubscribe removes interest in the subject of the subscription. It does not wait for the messages already received,
// whose handler can still be called after it returns.
// The subscription is detached locally even if NATS rejects the unsubscribe, in which case the error is returned.
func (c *Conn) unsubscribe(sub *Subscription) (err error) {
	sub.mux.Lock()
	defer sub.mux.Unlock()
	if sub.done {
		return nil
	}
	natsSub := sub.natsSub
	if natsSub != nil {
		err = natsSub.Drain() // Messages that the server already sent are still delivered
		if errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrBadSubscription) {
			// The broker no longer holds the interest
			err = nil
		}
		sub.natsSub = nil
	}
	shortCircuitUnsub := sub.shortCircuitUnsub
	if shortCircuitUnsub != nil {
		shortCircuitUnsub()
		sub.shortCircuitUnsub = nil
	}

	c.mux.Lock()
	if sub.prev == nil {
		if c.head == sub {
			c.head = sub.next
		}
	} else {
		sub.prev.next = sub.next
	}
	if sub.next != nil {
		sub.next.prev = sub.prev
	}
	sub.prev = nil
	sub.next = nil
	c.mux.Unlock()

	sub.done = true
	return errors.Trace(err)
}

// Latency returns an estimate of the longest roundtrip between any publisher and subscriber, from which the connector sets
// its ack timeout. It is 10ms for the short-circuit transport alone. With a single NATS server, each call measures the
// roundtrip to it, which can block for up to 10 seconds, and returns twice that with a margin, at least 100ms, or 250ms if
// the measurement fails. With several NATS servers, it is 300ms.
func (c *Conn) Latency() time.Duration {
	natsConn := c.natsConn.Load()
	if natsConn != nil {
		if len(natsConn.Servers()) == 1 {
			// Single NATS server
			rtt, err := natsConn.RTT()
			if err != nil {
				return time.Millisecond * 250
			}
			// Add 50ms and round up to nearest 100ms
			roundTo := time.Duration(100)
			return (rtt*2 + (roundTo/2+roundTo-1)*time.Millisecond) / roundTo / time.Millisecond * roundTo * time.Millisecond
		}
	} else if c.shortCircuitEnabled.Load() {
		// Short circuit only
		return time.Millisecond * 10
	}
	// Default to 300ms
	return time.Millisecond * 300
}
