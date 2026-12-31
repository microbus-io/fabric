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
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

type poolTestAuth func()

func (auth poolTestAuth) Check(_ natsserver.ClientAuthentication) bool {
	auth()
	return true
}

// startPoolTestNATS isolates the test's broker and credentials.
func startPoolTestNATS(t *testing.T, auth natsserver.Authentication) *natsserver.Server {
	t.Helper()
	t.Chdir(t.TempDir())
	opts := &natsserver.Options{
		Host:                       "127.0.0.1",
		Port:                       -1,
		NoLog:                      true,
		NoSigs:                     true,
		AuthTimeout:                10,
		AlwaysEnableNonce:          true, // For a client to sign with the key of its nats.creds
		CustomClientAuthentication: auth,
	}
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("NATS server did not become ready")
	}
	t.Setenv("MICROBUS_SHORT_CIRCUIT", "0")
	t.Setenv("MICROBUS_NATS", srv.ClientURL())
	t.Setenv("MICROBUS_NATS_USER", "")
	t.Setenv("MICROBUS_NATS_PASSWORD", "")
	t.Setenv("MICROBUS_NATS_TOKEN", "")
	t.Setenv("MICROBUS_NATS_USER_JWT", "")
	t.Setenv("MICROBUS_NATS_NKEY_SEED", "")
	return srv
}

func openPoolTestTransport(t *testing.T) *Conn {
	t.Helper()
	conn := &Conn{}
	t.Cleanup(func() { _ = conn.Close() })
	err := conn.Open(t.Context(), "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestTransport_NATSPoolConcurrentOpen(t *testing.T) {
	dialing := make(chan struct{}, 2)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	srv := startPoolTestNATS(t, poolTestAuth(func() {
		dialing <- struct{}{}
		<-resume
	}))

	first, second := &Conn{}, &Conn{}
	t.Cleanup(func() {
		release()
		_ = first.Close()
		_ = second.Close()
	})
	results := make(chan error, 2)
	go func() { results <- first.Open(t.Context(), "", false, nil) }()
	go func() { results <- second.Open(t.Context(), "", false, nil) }()
	for range 2 {
		select {
		case <-dialing:
		case err := <-results:
			t.Fatalf("open returned before both dials reached the broker: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for concurrent broker dials")
		}
	}
	release()
	for range 2 {
		err := <-results
		if err != nil {
			t.Fatal(err)
		}
	}

	shared := first.natsConn.Load()
	if shared == nil || second.natsConn.Load() != shared {
		t.Fatal("simultaneous opens did not converge on one NATS connection")
	}
	deadline := time.Now().Add(2 * time.Second)
	for clients := srv.NumClients(); clients != 1; clients = srv.NumClients() {
		if time.Now().After(deadline) {
			t.Fatalf("expected the duplicate dial to close, got %d broker clients", clients)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = first.Close()
	if first.natsConn.Load() != nil || shared.IsClosed() {
		t.Fatal("closing the first transport failed to detach it or closed the shared connection")
	}
	_ = second.Close()
	if !shared.IsClosed() {
		t.Fatal("last close did not close the shared connection")
	}
}

func TestTransport_NATSPoolCloseEachOwnerOnce(t *testing.T) {
	startPoolTestNATS(t, nil)
	first := openPoolTestTransport(t)
	peer := openPoolTestTransport(t)
	shared := peer.natsConn.Load()
	if shared == nil || first.natsConn.Load() != shared {
		t.Fatal("transports did not share a NATS connection")
	}

	err := first.Open(t.Context(), "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var closers sync.WaitGroup
	for range 2 {
		closers.Go(func() { _ = first.Close() })
	}
	closers.Wait()

	req, err := http.NewRequest(http.MethodGet, "http://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	err = first.Publish("pool.test", req)
	if err == nil || first.natsConn.Load() != nil {
		t.Fatal("closed transport retained access to the shared connection")
	}
	err = peer.Publish("pool.test", req)
	if err != nil {
		t.Fatalf("closing one owner disabled a peer: %v", err)
	}

	err = first.Open(t.Context(), "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.natsConn.Load() != shared {
		t.Fatal("reopened transport did not join the remaining peer")
	}
	_ = peer.Close()
	_ = first.Close()
	if !shared.IsClosed() {
		t.Fatal("repeated open leaked a shared reference")
	}
}

func TestTransport_NATSPoolRetiresClosedConnection(t *testing.T) {
	startPoolTestNATS(t, nil)
	retiredOwner := openPoolTestTransport(t)
	retired := retiredOwner.natsConn.Load()
	retired.Conn.Close()

	currentOwner := openPoolTestTransport(t)
	current := currentOwner.natsConn.Load()
	if current == retired || current.IsClosed() {
		t.Fatal("open reused a permanently closed connection")
	}
	_ = retiredOwner.Close()

	peer := openPoolTestTransport(t)
	if peer.natsConn.Load() != current {
		t.Fatal("releasing the retired connection removed its replacement from the pool")
	}
}

func TestTransport_OpenCanRetryAfterFailure(t *testing.T) {
	t.Setenv("MICROBUS_NATS", "nats://[::1")
	t.Setenv("MICROBUS_SHORT_CIRCUIT", "1")
	var conn Conn
	t.Cleanup(func() { _ = conn.Close() })

	err := conn.Open(t.Context(), "", false, nil)
	if err == nil || conn.shortCircuitEnabled.Load() || conn.natsConn.Load() != nil {
		t.Fatal("failed broker open left the transport active")
	}
	t.Setenv("MICROBUS_NATS", "")
	err = conn.Open(t.Context(), "", false, nil)
	if err != nil || !conn.shortCircuitEnabled.Load() {
		t.Fatalf("short-circuit open after failure: %v", err)
	}
}

func TestTransport_NATSReconnectsIndefinitely(t *testing.T) {
	startPoolTestNATS(t, nil)
	conn := openPoolTestTransport(t)
	natsConn := conn.natsConn.Load()
	if natsConn == nil || natsConn.Opts.MaxReconnect != -1 {
		t.Fatal("NATS connection would stop reconnecting after a long broker outage")
	}
}

func TestTransport_WaitForSubConfirmsRegistration(t *testing.T) {
	srv := startPoolTestNATS(t, nil)
	conn := openPoolTestTransport(t)

	// An independent client publishes, so the message arrives only if the server has registered the subscription
	publisher, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()

	received := make(chan struct{}, 1)
	_, err = conn.Subscribe("wait.for.sub", func(msg *Msg) {
		received <- struct{}{}
	})
	if err != nil {
		t.Fatal(err)
	}
	err = conn.WaitForSub(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = publisher.Publish("wait.for.sub", []byte("ping"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("message published after WaitForSub was not delivered")
	}

	// A closed connection cannot confirm
	conn.natsConn.Load().Close()
	if conn.WaitForSub(t.Context()) == nil {
		t.Fatal("WaitForSub confirmed on a closed connection")
	}
}

// TestTransport_UnsubscribeDeliversPending pins that the messages that NATS delivered before an unsubscribe reach the
// handler, since the server does not give them to another member of the queue.
func TestTransport_UnsubscribeDeliversPending(t *testing.T) {
	srv := startPoolTestNATS(t, nil)
	conn := openPoolTestTransport(t)
	publisher, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()

	const count = 10
	entered := make(chan struct{}, count+1)
	release := make(chan struct{})
	sub, err := conn.QueueSubscribe("unsubscribe.delivers.pending", "q", func(msg *Msg) {
		entered <- struct{}{}
		<-release
	})
	if err != nil {
		t.Fatal(err)
	}
	err = conn.WaitForSub(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// The first message holds up the others, which wait in the client
	for range count {
		err = publisher.Publish("unsubscribe.delivers.pending", []byte("ping"))
		if err != nil {
			t.Fatal(err)
		}
	}
	err = publisher.Flush()
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	err = conn.WaitForSub(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = sub.Unsubscribe()
	if err != nil {
		t.Fatal(err)
	}
	err = conn.WaitForSub(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = publisher.Publish("unsubscribe.delivers.pending", []byte("late"))
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	for i := 1; i < count; i++ {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d messages were delivered", i, count)
		}
	}

	// None that was published after the unsubscribe
	select {
	case <-entered:
		t.Fatal("a message published after Unsubscribe was delivered")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestTransport_WaitForSubObservesContext(t *testing.T) {
	srv := startPoolTestNATS(t, nil)
	conn := openPoolTestTransport(t)

	// With the server gone, a confirmation never arrives, and the wait ends with the context
	srv.Shutdown()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	if conn.WaitForSub(ctx) == nil {
		t.Fatal("WaitForSub confirmed without a server")
	}
	if dur := time.Since(t0); dur > 500*time.Millisecond {
		t.Fatalf("WaitForSub waited %v past its context", dur)
	}

	// An expired context returns at once
	expired, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	t0 = time.Now()
	if conn.WaitForSub(expired) == nil {
		t.Fatal("WaitForSub confirmed on an expired context")
	}
	if dur := time.Since(t0); dur > 100*time.Millisecond {
		t.Fatalf("WaitForSub waited %v on an expired context", dur)
	}
}

// denyPublishAuth lets clients connect, and denies them every publish.
type denyPublishAuth struct{}

func (denyPublishAuth) Check(c natsserver.ClientAuthentication) bool {
	c.RegisterUser(&natsserver.User{
		Permissions: &natsserver.Permissions{
			Publish: &natsserver.SubjectPermission{Deny: []string{">"}},
		},
	})
	return true
}

// errorRecorder is a logger that passes on the errors that are logged.
type errorRecorder chan [2]string

func (r errorRecorder) LogInfo(ctx context.Context, msg string, args ...any) {}

func (r errorRecorder) LogError(ctx context.Context, msg string, args ...any) {
	r <- [2]string{msg, fmt.Sprint(args...)}
}

// TestTransport_ErrorsShareAMessage checks that the subject of an error is not in the message of the log, which labels a metric.
func TestTransport_ErrorsShareAMessage(t *testing.T) {
	startPoolTestNATS(t, denyPublishAuth{})
	logged := make(errorRecorder, 2)
	conn := &Conn{}
	defer conn.Close()
	err := conn.Open(t.Context(), "", false, logged)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"orders.1001", "orders.1002"} {
		err = conn.Publish(subject, httptest.NewRequest("GET", "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		select {
		case entry := <-logged:
			if entry[0] != "NATS connection" || !strings.Contains(entry[1], subject) {
				t.Errorf("expected the subject beside a fixed message, got %q", entry)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the violation was not logged")
		}
	}
}

// keyAuth accepts the clients that sign with one user key, and tells of those that it refuses.
type keyAuth struct {
	accepted atomic.Pointer[nkeys.KeyPair]
	refused  chan struct{}
}

func (a *keyAuth) Check(c natsserver.ClientAuthentication) bool {
	sig, err := base64.RawURLEncoding.DecodeString(c.GetOpts().Sig)
	if err == nil && (*a.accepted.Load()).Verify(c.GetNonce(), sig) == nil {
		return true
	}
	a.refused <- struct{}{}
	return false
}

// TestTransport_ReconnectsAfterRefusedCredentials checks that a connection whose credentials are refused time and again keeps
// trying, and connects with those of a nats.creds that is replaced.
func TestTransport_ReconnectsAfterRefusedCredentials(t *testing.T) {
	newKey := func() nkeys.KeyPair {
		key, err := nkeys.CreateUser()
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	writeCreds := func(key nkeys.KeyPair) {
		seed, err := key.Seed()
		if err != nil {
			t.Fatal(err)
		}
		creds := "-----BEGIN NATS USER JWT-----\njwt\n------END NATS USER JWT------\n\n" +
			"-----BEGIN USER NKEY SEED-----\n" + string(seed) + "\n------END USER NKEY SEED------\n"
		err = os.WriteFile("nats.creds", []byte(creds), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	oldKey, freshKey := newKey(), newKey()
	auth := &keyAuth{refused: make(chan struct{}, 100)}
	auth.accepted.Store(&oldKey)
	startPoolTestNATS(t, auth)
	writeCreds(oldKey)
	conn := openPoolTestTransport(t)
	natsConn := conn.natsConn.Load()

	// The credentials are no longer good. nats.go gives up by default when they are refused twice
	auth.accepted.Store(&freshKey)
	for i := range 4 {
		err := natsConn.ForceReconnect() // Skips the wait between attempts
		if err != nil {
			t.Fatalf("connection closed after %d refusals: %v", i, err)
		}
		select {
		case <-auth.refused:
		case <-time.After(5 * time.Second):
			t.Fatalf("no attempt to connect after %d refusals", i)
		}
	}

	writeCreds(freshKey)
	deadline := time.Now().Add(10 * time.Second)
	for !natsConn.IsConnected() {
		if time.Now().After(deadline) {
			t.Fatalf("not connected with the new credentials, but %v", natsConn.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
	err := natsConn.FlushTimeout(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
}
