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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gosmtp "github.com/emersion/go-smtp"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/configurator"
	"github.com/microbus-io/fabric/coreservices/smtpingress/smtpingressapi"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// Each test listens on ports of its own, from 21000 to 21099, which no other package's tests use. They are below the
// ranges of ephemeral ports (32768 and up on Linux, 49152 and up on macOS), so that no process of the test run can be
// given one of them while the test is not listening on it.

// portsOf returns the value of the Ports config that lists the port.
func portsOf(port int, markers ...string) smtpingressapi.PortsStr {
	return smtpingressapi.PortsStr(strings.Join(append([]string{strconv.Itoa(port)}, markers...), " "))
}

// sendMail sends a small message to the SMTP server on the port.
func sendMail(port int, subject string) error {
	msg := "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: " + subject + "\r\n\r\nHello\r\n"
	return smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
		"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
}

// visited waits until the ingress has passed a checkpoint the given number of times, and reports whether it did
func visited(svc *Service, checkpoint string, visits int) bool {
	deadline := time.After(5 * time.Second)
	for {
		reached := svc.seams.Waiter(checkpoint)
		if svc.seams.Visits(checkpoint) >= visits {
			return true
		}
		select {
		case <-reached:
		case <-deadline:
			return false
		}
	}
}

func TestSMTPIngress_PortInUseAtStartup(t *testing.T) { // MARKER: Port
	t.Parallel()
	assert := testarossa.For(t)

	inUse, err := net.Listen("tcp", ":21000")
	if !assert.NoError(err) {
		return
	}
	defer inUse.Close()
	svc := NewService()
	svc.SetPorts(portsOf(inUse.Addr().(*net.TCPAddr).Port))
	app := application.New()
	app.Add(svc)
	// A port in use fails the startup
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err = app.Startup(ctx)
	if !assert.Error(err) {
		app.Shutdown(t.Context())
	}
}

func TestSMTPIngress_OnChangedEnabled(t *testing.T) { // MARKER: Enabled
	t.Parallel()
	assert := testarossa.For(t)

	port := 21001
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetEnabled(false)
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	assert.Error(sendMail(port, "Disabled"))
	err := svc.SetEnabled(true)
	if assert.NoError(err) {
		assert.NoError(sendMail(port, "Enabled"))
	}
}

func TestSMTPIngress_ShutdownClosesIdleConnection(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := 21002
	svc := NewService()
	svc.SetPorts(portsOf(port))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	if !assert.NoError(err) {
		return
	}
	defer conn.Close()
	if !assert.NoError(conn.SetReadDeadline(time.Now().Add(time.Second))) {
		return
	}
	client := textproto.NewConn(conn)
	if _, _, err := client.ReadResponse(220); !assert.NoError(err) {
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if !assert.NoError(svc.OnShutdown(ctx)) {
		return
	}
	if !assert.NoError(conn.SetReadDeadline(time.Now().Add(time.Second))) {
		return
	}
	if _, err := io.Copy(io.Discard, client.R); err != nil {
		t.Fatalf("SMTP connection did not close after shutdown: %v", err)
	}
}

func TestSMTPIngress_OnChangedMaxSize(t *testing.T) { // MARKER: MaxSize
	t.Parallel()
	assert := testarossa.For(t)

	port := 21003
	svc := NewService()
	svc.SetPorts(portsOf(port))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	err := svc.SetMaxSize(1)
	if assert.NoError(err) {
		t.Run("accepts_message_at_limit", func(t *testing.T) {
			const headers = "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: At limit\r\n\r\n"
			const line = "0123456789\r\n"
			const bodySize = (1 << 20) - len(headers) - len("\r\n")
			body := strings.Repeat(line, bodySize/len(line)) + strings.Repeat("x", bodySize%len(line)) + "\r\n"
			err := smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
				"sender@example.com", []string{"rcpt@example.com"}, []byte(headers+body))
			testarossa.For(t).NoError(err)
		})

		// A message over the limit is refused permanently
		large := "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Large\r\n\r\n" +
			strings.Repeat("0123456789\r\n", 120000)
		err = smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(large))
		var reply *textproto.Error
		if assert.True(errors.As(err, &reply), err) {
			assert.Equal(552, reply.Code)
		}
		assert.NoError(sendMail(port, "Small"))
	}

	// A limit of 0 refuses every message
	err = svc.SetMaxSize(0)
	if assert.NoError(err) {
		err = sendMail(port, "Empty")
		var reply *textproto.Error
		if assert.True(errors.As(err, &reply), err) {
			assert.Equal(552, reply.Code)
		}
	}
}

func TestSMTPIngress_OnChangedMaxClients(t *testing.T) { // MARKER: MaxClients
	t.Parallel()

	svc := NewService()
	svc.SetPorts("21036, 21037")
	svc.SetMaxClients(2)
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	// dial connects to a port, and returns a function that reports whether the server greets the client within the time
	dial := func(port int) (conn net.Conn, greeted func(within time.Duration) bool) {
		conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		return conn, func(within time.Duration) bool {
			conn.SetReadDeadline(time.Now().Add(within))
			n, _ := conn.Read(make([]byte, 100))
			return n > 0
		}
	}

	t.Run("divided_among_the_ports", func(t *testing.T) {
		assert := testarossa.For(t)

		first, greeted := dial(21036)
		assert.True(greeted(5 * time.Second))
		other, greeted := dial(21037)
		defer other.Close()
		assert.True(greeted(5 * time.Second))
		// One more waits until another leaves
		second, greeted := dial(21036)
		defer second.Close()
		assert.False(greeted(300 * time.Millisecond))
		first.Close()
		assert.True(greeted(5 * time.Second))
	})

	t.Run("change_limit", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetMaxClients(4)
		assert.NoError(err)
		for i := range 3 {
			conn, greeted := dial(21036)
			defer conn.Close()
			if i < 2 {
				assert.True(greeted(5 * time.Second))
			} else {
				assert.False(greeted(300 * time.Millisecond))
			}
		}
	})
}

func TestSMTPIngress_OnChangedWorkers(t *testing.T) { // MARKER: Workers
	t.Parallel()
	assert := testarossa.For(t)

	port := 21029
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetWorkers(1)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	entered := make(chan string, 10)
	release := make(chan struct{})
	unsub, err := smtpingressapi.NewHook(tester).OnIncomingEmail(
		func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			entered <- email.Headers.Subject
			<-release
			return nil
		},
	)
	if assert.NoError(err) {
		defer unsub()
	}
	// The first message holds the only slot, and the second waits for it
	go sendMail(port, "Processing")
	assert.Equal("Processing", <-entered)
	one := svc.memUsed.Load()
	reserved := svc.seams.Visits(checkpointBytesReserved)
	go sendMail(port, "Queued")
	assert.True(visited(svc, checkpointBytesReserved, reserved+1))

	// The message that waited is dropped when its server is replaced, and releases its memory. The server that replaces
	// it counts the message still being processed
	released := svc.seams.Visits(checkpointBytesReleased)
	assert.NoError(svc.SetMaxSize(5))
	assert.True(visited(svc, checkpointBytesReleased, released+1))
	assert.Equal(one, svc.memUsed.Load())
	after := make(chan error, 1)
	go func() { after <- sendMail(port, "After") }()
	select {
	case subject := <-entered:
		close(release)
		t.Fatal("processed beyond the limit", subject)
	case <-time.After(500 * time.Millisecond):
	}

	// The message that waited is not delivered, as its sender retries it
	released = svc.seams.Visits(checkpointBytesReleased)
	close(release)
	assert.NoError(<-after)
	assert.Equal("After", <-entered)
	assert.Len(entered, 0)
	assert.True(visited(svc, checkpointBytesReleased, released+2)) // That of the first message, whose client is gone
	assert.Zero(svc.memUsed.Load())
}

func TestSMTPIngress_ResizeWorkers(t *testing.T) { // MARKER: Workers
	t.Parallel()
	assert := testarossa.For(t)

	port := 21034
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetWorkers(2)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	var processing atomic.Int32
	release := make(chan struct{})
	unsub, err := smtpingressapi.NewHook(tester).OnIncomingEmail(
		func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			processing.Add(1)
			<-release
			processing.Add(-1)
			return nil
		},
	)
	if assert.NoError(err) {
		defer unsub()
	}
	// reaches reports whether the messages that took a worker reach the number given, and no more take one, with as many
	// of them being processed as given
	reaches := func(taken int, n int32) bool {
		if !visited(svc, checkpointWorkerTaken, taken) {
			return false
		}
		time.Sleep(200 * time.Millisecond) // No more take one
		return svc.seams.Visits(checkpointWorkerTaken) == taken && processing.Load() == n
	}

	const total = 8
	sent := make(chan error, total)
	for range total {
		go func() { sent <- sendMail(port, "Resize") }()
	}
	assert.True(reaches(2, 2))

	// Below the number being processed, none starts until enough of them finish
	assert.NoError(svc.SetWorkers(1))
	release <- struct{}{}
	assert.True(reaches(2, 1))
	release <- struct{}{}
	assert.True(reaches(3, 1))

	// Above it, those waiting start, on the connections they came on
	assert.NoError(svc.SetWorkers(3))
	assert.True(reaches(5, 3))
	close(release)
	for range total {
		assert.NoError(<-sent)
	}
	assert.Len(svc.workers.free, 3)
}

func TestSMTPIngress_FailedPortLeavesOthers(t *testing.T) { // MARKER: Ports
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	healthy, failing := 21030, 21031
	inUse, err := net.Listen("tcp", ":"+strconv.Itoa(failing))
	if !assert.NoError(err) {
		return
	}
	defer inUse.Close()
	svc := NewService()
	svc.SetPorts(portsOf(healthy))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)
	err = svc.SetPorts(smtpingressapi.PortsStr(strconv.Itoa(healthy) + ", " + strconv.Itoa(failing)))
	assert.Error(err)

	// The connector calls the failed callback again at each refresh, which keeps the connections of the healthy port
	conn := openTransaction(t, healthy)
	defer conn.Close()
	err = svc.OnChangedPorts(ctx)
	assert.Error(err)
	conn.PrintfLine("NOOP")
	_, _, err = conn.ReadResponse(250)
	assert.NoError(err)

	// And starts the port once it is free
	inUse.Close()
	err = svc.OnChangedPorts(ctx)
	assert.NoError(err)
	assert.NoError(sendMail(failing, "Recovered"))
	conn.PrintfLine("NOOP")
	_, _, err = conn.ReadResponse(250)
	assert.NoError(err)
}

func TestSMTPIngress_IdleClientDoesNotHoldStop(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := 21004
	svc := NewService()
	svc.SetPorts(portsOf(port))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	// dialIdle connects a client that reads the greeting and then stays idle
	dialIdle := func() *textproto.Conn {
		conn, err := textproto.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if !assert.NoError(err) {
			return nil
		}
		_, _, err = conn.ReadResponse(220)
		assert.NoError(err)
		return conn
	}
	// closedByServer reports whether the server closed the connection
	closedByServer := func(conn *textproto.Conn) bool {
		for range 2 {
			_, err := conn.ReadLine()
			if err != nil {
				return true
			}
		}
		return false
	}

	// A restart closes the idle connection rather than waiting for it
	idle := dialIdle()
	if idle == nil {
		return
	}
	defer idle.Close()
	start := time.Now()
	err := svc.SetMaxSize(5)
	assert.NoError(err)
	assert.True(time.Since(start) < 5*time.Second, time.Since(start))
	assert.True(closedByServer(idle))
	assert.NoError(sendMail(port, "After restart"))

	// So does a shutdown
	idle = dialIdle()
	if idle == nil {
		return
	}
	defer idle.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start = time.Now()
	err = svc.Shutdown(ctx)
	assert.NoError(err)
	assert.True(time.Since(start) < 5*time.Second, time.Since(start))
	assert.True(closedByServer(idle))
}

func TestSMTPIngress_StopRightAfterStart(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := 21005
	svc := NewService()
	svc.SetPorts(portsOf(port))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	// Each change stops a server that may not have started serving yet
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 50 {
			err := svc.SetMaxSize(1 + i%5)
			assert.NoError(err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("stopping a server that just started hangs")
	}
	assert.NoError(sendMail(port, "After restarts"))
}

func TestSMTPIngress_RecipientLimit(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := 21006
	svc := NewService()
	svc.SetPorts(portsOf(port))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	client, err := smtp.Dial("127.0.0.1:" + strconv.Itoa(port))
	if !assert.NoError(err) {
		return
	}
	defer client.Close()
	err = client.Mail("sender@example.com")
	assert.NoError(err)
	for i := range maxRecipients {
		err = client.Rcpt(fmt.Sprintf("rcpt%d@example.com", i))
		assert.NoError(err)
	}
	err = client.Rcpt("one.too.many@example.com")
	var reply *textproto.Error
	if assert.True(errors.As(err, &reply), err) {
		assert.Equal(452, reply.Code)
	}
}

// TestSMTPIngress_RestartAgainstShutdown pins that a config callback that runs after OnShutdown does not start the
// server again, and that stopping without a server does not panic.
func TestSMTPIngress_RestartAgainstShutdown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts(portsOf(21007))
	err := svc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	err = svc.Shutdown(ctx)
	assert.NoError(err)
	assert.Len(svc.servers, 0)

	// A callback after OnShutdown does not start the server
	err = svc.OnChangedPorts(ctx)
	assert.NoError(err)
	assert.Len(svc.servers, 0)

	// Stopping without a server does nothing
	err = svc.OnShutdown(ctx)
	assert.NoError(err)
}

// writeCert writes a self-signed certificate for the name and its key, named with the prefix, to the working directory.
func writeCert(t *testing.T, prefix string, serial int64, name string) *x509.Certificate {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(prefix+"-cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(prefix+"-key.pem", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestSMTPIngress_StartTLS(t *testing.T) {
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)
	ctx := t.Context()

	port := 21008
	roots := x509.NewCertPool()
	roots.AddCert(writeCert(t, strconv.Itoa(port), 1, "localhost"))

	svc := NewService()
	svc.SetPorts(portsOf(port, "tls"))
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	received := make(chan smtpingressapi.Envelope, 1) // The envelope of the last message
	unsub, err := smtpingressapi.NewHook(tester).OnIncomingEmail(
		func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			received <- email.Envelope
			return nil
		},
	)
	if assert.NoError(err) {
		defer unsub()
	}

	// deliver sends a message over STARTTLS and returns the serial number of the server's certificate
	deliver := func(port int, serverName string) (serial int64, err error) {
		client, err := smtp.Dial("127.0.0.1:" + strconv.Itoa(port))
		if err != nil {
			return 0, err
		}
		defer client.Close()
		err = client.StartTLS(&tls.Config{ServerName: serverName, RootCAs: roots})
		if err != nil {
			return 0, err
		}
		state, _ := client.TLSConnectionState()
		serial = state.PeerCertificates[0].SerialNumber.Int64()
		err = client.Mail("sender@example.com")
		if err != nil {
			return 0, err
		}
		err = client.Rcpt("rcpt@example.com")
		if err != nil {
			return 0, err
		}
		w, err := client.Data()
		if err != nil {
			return 0, err
		}
		_, err = w.Write([]byte("From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: TLS\r\n\r\nHello\r\n"))
		if err != nil {
			return 0, err
		}
		err = w.Close()
		if err != nil {
			return 0, err
		}
		return serial, client.Quit()
	}

	serial, err := deliver(port, "localhost")
	if assert.NoError(err) {
		assert.Equal(int64(1), serial)
		assert.True((<-received).TLS)
	}

	// A renewed certificate is served without a restart
	roots.AddCert(writeCert(t, strconv.Itoa(port), 2, "localhost"))
	svc.certs.ReloadIfChanged(ctx) // The store's own check may have reloaded it already
	serial, err = deliver(port, "localhost")
	if assert.NoError(err) {
		assert.Equal(int64(2), serial)
		<-received
	}

	// A restart serves a certificate added since the store's last check
	legacyPort := 21009
	roots.AddCert(writeCert(t, "smtpingress-"+strconv.Itoa(legacyPort), 3, "legacy.localhost"))
	err = svc.SetPorts(portsOf(legacyPort, "tls"))
	if assert.NoError(err) {
		serial, err = deliver(legacyPort, "legacy.localhost")
		if assert.NoError(err) {
			assert.Equal(int64(3), serial)
			<-received
		}
	}

	// A port not marked "tls" offers no STARTTLS, though certificates are present
	plainPort := 21010
	err = svc.SetPorts(portsOf(plainPort))
	if assert.NoError(err) {
		client, err := smtp.Dial("127.0.0.1:" + strconv.Itoa(plainPort))
		if assert.NoError(err) {
			defer client.Close()
			err = client.Hello("localhost")
			assert.NoError(err)
			ok, _ := client.Extension("STARTTLS")
			assert.False(ok)
		}
		if assert.NoError(sendMail(plainPort, "Plain")) {
			assert.False((<-received).TLS)
		}
	}
}

// openTransaction connects to the SMTP server on the port and opens a transaction with one recipient.
func openTransaction(t *testing.T, port int) *textproto.Conn {
	conn, err := textproto.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		cmd  string
		code int
	}{{"", 220}, {"EHLO localhost", 250}, {"MAIL FROM:<sender@example.com>", 250}, {"RCPT TO:<rcpt@example.com>", 250}} {
		if step.cmd != "" {
			_, err = conn.Cmd("%s", step.cmd)
			if err != nil {
				t.Fatal(err)
			}
		}
		_, _, err = conn.ReadResponse(step.code)
		if err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func TestSMTPIngress_Chunking(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := 21011
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetMaxSize(1)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	var mux sync.Mutex
	subjects := map[string]bool{}
	unsub, err := smtpingressapi.NewHook(tester).WithOptions(sub.Queue("Chunking")).OnIncomingEmail(
		func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			mux.Lock()
			subjects[email.Headers.Subject] = true
			mux.Unlock()
			return nil
		},
	)
	if assert.NoError(err) {
		defer unsub()
	}

	// A message that BDAT transfers whole is accepted
	conn := openTransaction(t, port)
	msg := "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Chunked\r\n\r\nHello\r\n"
	conn.PrintfLine("BDAT %d LAST", len(msg))
	conn.W.WriteString(msg)
	conn.W.Flush()
	_, _, err = conn.ReadResponse(250)
	assert.NoError(err)
	conn.Close()

	// A message over MaxSize is refused, though go-smtp's own limit is one byte higher
	conn = openTransaction(t, port)
	const size = 1<<20 + 1
	large := strings.Repeat("0123456789\r\n", (size-2)/12)
	large += strings.Repeat("x", size-2-len(large)) + "\r\n"
	conn.PrintfLine("BDAT %d LAST", len(large))
	conn.W.WriteString(large)
	conn.W.Flush()
	_, _, err = conn.ReadResponse(250)
	var reply *textproto.Error
	if assert.True(errors.As(err, &reply), err) {
		assert.Equal(552, reply.Code, reply.Msg)
	}
	conn.Close()

	// A chunk that the client cuts short is not delivered, whenever the server notices
	truncated := "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Truncated\r\n\r\nHello\r\n"
	for range 20 {
		conn = openTransaction(t, port)
		conn.PrintfLine("BDAT %d LAST", len(truncated)+100)
		conn.W.WriteString(truncated)
		conn.W.Flush()
		conn.Close()
	}

	// A message sent after it is delivered, and the truncated one is not
	assert.NoError(sendMail(port, "After truncated"))
	time.Sleep(200 * time.Millisecond)
	mux.Lock()
	defer mux.Unlock()
	assert.True(subjects["Chunked"])
	assert.True(subjects["After truncated"])
	assert.False(subjects["Truncated"])
}

func TestSMTPIngress_ReadDeadlinePerRead(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	inner, err := net.Listen("tcp", "127.0.0.1:21023")
	if !assert.NoError(err) {
		return
	}
	listener := newTrackingListener(t.Context(), inner, 500*time.Millisecond)
	defer listener.Close()
	client, err := net.Dial("tcp", "127.0.0.1:21023")
	if !assert.NoError(err) {
		return
	}
	defer client.Close()
	conn, err := listener.Accept()
	if !assert.NoError(err) {
		return
	}
	defer conn.Close()

	// A client that is never silent for the timeout is served for longer than it
	go func() {
		for range 10 {
			time.Sleep(100 * time.Millisecond)
			client.Write([]byte("x"))
		}
	}()
	buf := make([]byte, 1)
	for range 10 {
		_, err = conn.Read(buf)
		assert.NoError(err)
	}

	// One that falls silent is not
	_, err = conn.Read(buf)
	var netErr net.Error
	if assert.True(errors.As(err, &netErr), err) {
		assert.True(netErr.Timeout())
	}
}

func TestSMTPIngress_StalledChunkIsNotRefused(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts(portsOf(21025))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	// Serve the same backend on a listener with a short timeout
	port := 21028
	inner, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if !assert.NoError(err) {
		return
	}
	svc.mux.Lock()
	server := gosmtp.NewServer(svc.servers[0].server.Backend)
	svc.mux.Unlock()
	go server.Serve(newTrackingListener(t.Context(), inner, 500*time.Millisecond))
	defer server.Close()

	// A permanent reply would have the sender bounce the message, and a closed connection has it retry
	conn := openTransaction(t, port)
	defer conn.Close()
	conn.PrintfLine("BDAT 1000 LAST")
	conn.PrintfLine("From: sender@example.com")
	_, err = conn.ReadLine()
	assert.Equal(io.EOF, err)
}

func TestSMTPIngress_ReadTimeout(t *testing.T) { // MARKER: ReadTimeout
	t.Parallel()

	port := 21024
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetReadTimeout(time.Second)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	var delivered atomic.Int32
	unsub, err := smtpingressapi.NewHook(tester).OnIncomingEmail(
		func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			delivered.Add(1)
			return nil
		},
	)
	if testarossa.NoError(t, err) {
		defer unsub()
	}
	const chunk = "From: sender@example.com\r\nTo: rcpt@example.com\r\n\r\nHello\r\n"

	// keepSending sends a line repeatedly until the connection is closed, and returns how long it took
	keepSending := func(t *testing.T, conn *textproto.Conn, line string) time.Duration {
		start := time.Now()
		go io.Copy(io.Discard, conn.R)
		for time.Since(start) < 10*time.Second {
			err := conn.PrintfLine("%s", line)
			if err != nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		return time.Since(start)
	}

	t.Run("slow_data", func(t *testing.T) {
		assert := testarossa.For(t)

		conn := openTransaction(t, port)
		defer conn.Close()
		released := svc.seams.Visits(checkpointBytesReleased)
		conn.PrintfLine("DATA")
		_, _, err := conn.ReadResponse(354)
		assert.NoError(err)
		assert.True(keepSending(t, conn, "Hello") < 5*time.Second)
		assert.True(visited(svc, checkpointBytesReleased, released+1)) // The client can see the close first
		assert.Zero(svc.memUsed.Load())
	})

	t.Run("upload_refused_before_its_end", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.NoError(svc.SetMaxSize(1))
		conn := openTransaction(t, port)
		defer conn.Close()
		conn.PrintfLine("DATA")
		_, _, err := conn.ReadResponse(354)
		assert.NoError(err)
		conn.W.WriteString(strings.Repeat("0123456789\r\n", 100000))
		conn.W.Flush()
		assert.True(keepSending(t, conn, "Hello") < 5*time.Second)
	})

	t.Run("connection_outlives_a_refused_message", func(t *testing.T) {
		assert := testarossa.For(t)

		conn := openTransaction(t, port)
		defer conn.Close()
		conn.PrintfLine("DATA")
		_, _, err := conn.ReadResponse(354)
		assert.NoError(err)
		conn.W.WriteString(strings.Repeat("0123456789\r\n", 100000))
		conn.PrintfLine(".")
		_, _, err = conn.ReadResponse(552)
		assert.NoError(err)
		time.Sleep(1500 * time.Millisecond)
		conn.PrintfLine("NOOP")
		_, _, err = conn.ReadResponse(250)
		assert.NoError(err)
	})

	t.Run("commands_between_chunks", func(t *testing.T) {
		assert := testarossa.For(t)

		conn := openTransaction(t, port)
		defer conn.Close()
		reserved := svc.seams.Visits(checkpointBytesReserved)
		conn.PrintfLine("BDAT %d", len(chunk))
		conn.W.WriteString(chunk)
		conn.W.Flush()
		_, _, err := conn.ReadResponse(250)
		assert.NoError(err)
		assert.True(visited(svc, checkpointBytesReserved, reserved+1)) // The reply can come first
		assert.Equal(int64(len(chunk)), svc.memUsed.Load())
		released := svc.seams.Visits(checkpointBytesReleased)
		assert.True(keepSending(t, conn, "NOOP") < 5*time.Second)
		assert.True(visited(svc, checkpointBytesReleased, released+1)) // The client can see the close first
		assert.Zero(svc.memUsed.Load())
	})

	t.Run("connection_outlives_a_cancelled_message", func(t *testing.T) {
		assert := testarossa.For(t)

		// Several, as the session learns of the reset on another goroutine than the one that replies to it
		var conns []*textproto.Conn
		for range 20 {
			conn := openTransaction(t, port)
			defer conn.Close()
			conn.PrintfLine("BDAT %d", len(chunk))
			conn.W.WriteString(chunk)
			conn.W.Flush()
			_, _, err := conn.ReadResponse(250)
			assert.NoError(err)
			conn.PrintfLine("RSET")
			_, _, err = conn.ReadResponse(250)
			assert.NoError(err)
			conns = append(conns, conn)
		}
		time.Sleep(1500 * time.Millisecond)
		for _, conn := range conns {
			conn.PrintfLine("NOOP")
			_, _, err := conn.ReadResponse(250)
			assert.NoError(err)
		}
	})

	t.Run("connection_outlives_the_timeout_between_messages", func(t *testing.T) {
		assert := testarossa.For(t)

		conn := openTransaction(t, port)
		defer conn.Close()
		time.Sleep(700 * time.Millisecond)
		for range 2 {
			conn.PrintfLine("BDAT %d LAST", len(chunk))
			conn.W.WriteString(chunk)
			conn.W.Flush()
			_, _, err := conn.ReadResponse(250)
			assert.NoError(err)
			time.Sleep(700 * time.Millisecond)
			conn.PrintfLine("MAIL FROM:<sender@example.com>")
			_, _, err = conn.ReadResponse(250)
			assert.NoError(err)
			conn.PrintfLine("RCPT TO:<rcpt@example.com>")
			_, _, err = conn.ReadResponse(250)
			assert.NoError(err)
		}
		assert.Equal(int32(2), delivered.Load())
	})
}

func TestSMTPIngress_TimeBudget(t *testing.T) { // MARKER: TimeBudget
	t.Parallel()
	assert := testarossa.For(t)

	port := 21035
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetTimeBudget(time.Second)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	// The sink works on a message until its time budget runs out
	var sinkBudget atomic.Int64
	sinkOutOfTime := make(chan struct{})
	ranOutOfTime := sync.OnceFunc(func() { close(sinkOutOfTime) })
	unsub, err := smtpingressapi.NewHook(tester).OnIncomingEmail(
		func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			if email.Headers.Subject != "Slow" {
				return nil
			}
			start := time.Now()
			<-ctx.Done()
			sinkBudget.Store(int64(time.Since(start)))
			ranOutOfTime()
			return ctx.Err()
		},
	)
	if assert.NoError(err) {
		defer unsub()
	}

	// The sender is told to try again later, once the sink's time budget ran out
	err = sendMail(port, "Slow")
	if assert.Error(err) {
		assert.Contains(err.Error(), "451")
	}
	select {
	case <-sinkOutOfTime:
	default:
		t.Error("the sender was answered before the sink's time budget ran out")
	}
	assert.True(sinkBudget.Load() <= int64(time.Second), time.Duration(sinkBudget.Load()))

	// The next message is not affected
	assert.NoError(sendMail(port, "Quick"))

	// Senders do not wait for a reply beyond 10 minutes
	assert.Error(svc.SetTimeBudget(11 * time.Minute))
	assert.Error(svc.SetTimeBudget(0))
}

func TestSMTPIngress_TwoIngressesInOneProcess(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	// Each SMTP ingress processes its own mail, which keeps working after the other shuts down
	portA := 21012
	portB := 21013
	svcA := NewService()
	svcA.SetPorts(portsOf(portA))
	svcB := NewService()
	svcB.SetPorts(portsOf(portB))
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svcA, svcB, tester)
	app.RunInTest(t)

	var mux sync.Mutex
	subjects := map[string]bool{}
	unsub, err := smtpingressapi.NewHook(tester).WithOptions(sub.Queue("TwoIngresses")).OnIncomingEmail(
		func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			mux.Lock()
			subjects[email.Headers.Subject] = true
			mux.Unlock()
			return nil
		},
	)
	if assert.NoError(err) {
		defer unsub()
	}
	assert.NoError(sendMail(portA, "To A"))
	err = svcA.Shutdown(ctx)
	assert.NoError(err)
	assert.NoError(sendMail(portB, "To B"))

	mux.Lock()
	defer mux.Unlock()
	assert.True(subjects["To A"])
	assert.True(subjects["To B"])
}

func TestSMTPIngress_OnIncomingEmail(t *testing.T) { // MARKER: OnIncomingEmail
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	port := 21014
	svc := NewService()
	svc.SetPorts(portsOf(port))

	// Initialize the testers
	tester := connector.New("tester.client")
	trigger := smtpingressapi.NewMulticastTrigger(tester)
	hook := smtpingressapi.NewHook(tester)
	_ = trigger
	_ = hook

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Enter distinct alphanumeric queue names in sub.Queue when hooking multiple times to simulate multiple clients.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			unsub, err := hook.WithOptions(sub.Queue("UniqueQueueName")).OnIncomingEmail(
				func(ctx context.Context, email *smtpingressapi.Email) (err error) {
					// Implement event sink here...
					return nil
				},
			)
			if assert.NoError(err) {
				defer unsub()
			}
			for e := range trigger.OnIncomingEmail(ctx, email) {
				if frame.Of(e.HTTPResponse).FromHost() == tester.Hostname() {
					err := e.Get()
					assert.NoError(err)
				}
			}
		})
	*/

	t.Run("concurrent_deliveries", func(t *testing.T) {
		assert := testarossa.For(t)

		var mux sync.Mutex
		subjects := map[string]bool{}
		unsub, err := hook.WithOptions(sub.Queue("ConcurrentDeliveries")).OnIncomingEmail(
			func(ctx context.Context, email *smtpingressapi.Email) (err error) {
				mux.Lock()
				subjects[email.Headers.Subject] = true
				mux.Unlock()
				return nil
			},
		)
		if assert.NoError(err) {
			defer unsub()
		}

		// Deliver several messages at once to the fresh daemon; each client must get a 250 reply
		const n = 8
		start := make(chan struct{})
		errs := make(chan error, n)
		for i := range n {
			go func() {
				<-start
				msg := fmt.Sprintf("From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Message %d\r\n\r\nHello\r\n", i)
				errs <- smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
					"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
			}()
		}
		close(start)
		for range n {
			assert.NoError(<-errs)
		}

		mux.Lock()
		defer mux.Unlock()
		for i := range n {
			assert.True(subjects[fmt.Sprintf("Message %d", i)], i)
		}
	})

	t.Run("handler_error_is_transient", func(t *testing.T) {
		assert := testarossa.For(t)

		unsub, err := hook.WithOptions(sub.Queue("FailingHandler")).OnIncomingEmail(
			func(ctx context.Context, email *smtpingressapi.Email) (err error) {
				return errors.New("internal detail")
			},
		)
		if assert.NoError(err) {
			defer unsub()
		}
		msg := "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Failing\r\n\r\nHello\r\n"
		err = smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
		var reply *textproto.Error
		if assert.True(errors.As(err, &reply), err) {
			assert.Equal(451, reply.Code)
			assert.NotContains(reply.Msg, "internal detail")
		}
	})

	t.Run("handler_bad_request_is_transient", func(t *testing.T) {
		assert := testarossa.For(t)

		unsub, err := hook.WithOptions(sub.Queue("RefusingHandler")).OnIncomingEmail(
			func(ctx context.Context, email *smtpingressapi.Email) (err error) {
				return errors.New("refused", http.StatusBadRequest)
			},
		)
		if assert.NoError(err) {
			defer unsub()
		}
		msg := "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Refused\r\n\r\nHello\r\n"
		err = smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
		var reply *textproto.Error
		if assert.True(errors.As(err, &reply), err) {
			assert.Equal(451, reply.Code)
		}
	})

	t.Run("unparseable_message_is_permanent", func(t *testing.T) {
		assert := testarossa.For(t)

		msg := "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Unparseable\r\n" +
			"Content-Transfer-Encoding: bogus\r\n\r\nHello\r\n"
		err := smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
		var reply *textproto.Error
		if assert.True(errors.As(err, &reply), err) {
			assert.Equal(554, reply.Code)
			assert.NotContains(reply.Msg, "Content-Transfer-Encoding")
		}
	})

	t.Run("no_subscribers_is_accepted", func(t *testing.T) {
		assert := testarossa.For(t)

		msg := "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Unheard\r\n\r\nHello\r\n"
		err := smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
		assert.NoError(err)
	})
}

func TestSMTPIngress_OnChangedMemoryLimit(t *testing.T) { // MARKER: MemoryLimit
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	port := 21015
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetMaxSize(10)
	svc.SetMemoryLimit(1)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.SetMemoryLimit(value)
			assert.NoError(err)
		})
	*/

	replyCode := func(err error) int {
		var reply *textproto.Error
		if errors.As(err, &reply) {
			return reply.Code
		}
		return 0
	}
	declare := func(size int) error {
		conn, err := textproto.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return err
		}
		defer conn.Close()
		conn.ReadResponse(220)
		conn.PrintfLine("EHLO localhost")
		conn.ReadResponse(250)
		conn.PrintfLine("MAIL FROM:<sender@example.com> SIZE=%d", size)
		_, _, err = conn.ReadResponse(250)
		return err
	}
	send := func(size int) error {
		const header = "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Large\r\n\r\n"
		body := strings.Repeat("0123456789\r\n", (size-len(header))/12)
		return smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(header+body))
	}

	t.Run("message_over_the_whole_memory_is_refused", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.Equal(552, replyCode(send(3<<19)))
		assert.Equal(552, replyCode(declare(3<<19)))
		assert.Equal(552, replyCode(declare(1<<20+1)))
		assert.NoError(declare(1 << 20))

		client, err := smtp.Dial("127.0.0.1:" + strconv.Itoa(port))
		if assert.NoError(err) {
			defer client.Close()
			_, size := client.Extension("SIZE")
			assert.Equal(strconv.Itoa(1<<20+1), size)
		}
	})

	t.Run("message_over_the_memory_left_is_deferred", func(t *testing.T) {
		assert := testarossa.For(t)

		// Another message holds over half of the memory
		conn := openTransaction(t, port)
		defer conn.Close()
		const held = 600 << 10
		conn.PrintfLine("BDAT %d", held)
		conn.W.WriteString(strings.Repeat("x", held))
		conn.W.Flush()
		_, _, err := conn.ReadResponse(250)
		assert.NoError(err)

		assert.Equal(452, replyCode(send(600<<10)))
		assert.Equal(452, replyCode(declare(600<<10)))
		assert.NoError(sendMail(port, "Small"))

		// The memory is released with it, which the reply can come before
		released := svc.seams.Visits(checkpointBytesReleased)
		conn.PrintfLine("RSET")
		_, _, err = conn.ReadResponse(250)
		assert.NoError(err)
		assert.True(visited(svc, checkpointBytesReleased, released+1))
		assert.Zero(svc.memUsed.Load())
		assert.NoError(send(600 << 10))
	})

	t.Run("invalid_limit_is_rejected", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetMemoryLimit(0)
		assert.Error(err)
		err = svc.SetMemoryLimit(64)
		assert.NoError(err)
		assert.Equal(64, svc.MemoryLimit())
	})
}

func TestSMTPIngress_MessageStructure(t *testing.T) { // MARKER: MaxHeaderSize MaxParts MaxNesting
	t.Parallel()

	port := 21022
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetMaxHeaderSize(1)
	svc.SetMaxParts(5)
	svc.SetMaxNesting(3)

	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	const header = "From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: Structure\r\n"
	// withHeader returns a message with a header section of the size
	withHeader := func(size int) string {
		return header + "X-Pad: " + strings.Repeat("x", size-len(header)-len("X-Pad: \r\n")) + "\r\n\r\nHello\r\n"
	}
	// withParts returns a message with parts of the content type and body
	withParts := func(n int, contentType string, body string) string {
		return header + "Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
			strings.Repeat("--b\r\nContent-Type: "+contentType+"\r\n\r\n"+body+"\r\n", n) + "--b--\r\n"
	}
	// withNesting returns a message with nested multiparts, whose content types are in mixed case
	withNesting := func(depth int) string {
		var b strings.Builder
		b.WriteString(header + "Content-Type: Multipart/Mixed; boundary=b1\r\n\r\n")
		for i := 2; i <= depth; i++ {
			fmt.Fprintf(&b, "--b%d\r\nContent-Type: Multipart/Mixed; boundary=b%d\r\n\r\n", i-1, i)
		}
		fmt.Fprintf(&b, "--b%d\r\n\r\nHello\r\n", depth)
		return b.String()
	}
	send := func(msg string) error {
		return smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
	}
	accepted := func(t *testing.T, msg string) {
		testarossa.NoError(t, send(msg))
	}
	refused := func(t *testing.T, msg string) {
		assert := testarossa.For(t)
		err := send(msg)
		var reply *textproto.Error
		if assert.True(errors.As(err, &reply), err) {
			assert.Equal(554, reply.Code)
			assert.NotContains(reply.Msg, "Max")
		}
	}

	t.Run("header_size", func(t *testing.T) {
		accepted(t, withHeader(1024))
		refused(t, withHeader(1025))
		// The body does not count, even when the message has no header section
		accepted(t, header+"\r\n"+strings.Repeat("Hello\r\n", 1000))
		accepted(t, "\r\n"+strings.Repeat("Hello\r\n", 1000))
	})

	t.Run("parts", func(t *testing.T) {
		for _, contentType := range []string{"text/plain", "text/html", "application/pdf", "multipart/mixed; boundary=c"} {
			accepted(t, withParts(5, contentType, "Hello"))
			refused(t, withParts(6, contentType, "Hello"))
		}
	})

	t.Run("nesting", func(t *testing.T) {
		accepted(t, withNesting(3))
		refused(t, withNesting(4))
	})

	t.Run("attached_messages_count_as_one_part", func(t *testing.T) {
		accepted(t, withParts(5, "message/rfc822", withNesting(10)))
	})

	t.Run("message_without_a_header", func(t *testing.T) {
		accepted(t, "\r\nHello\r\n")
		refused(t, " x\r\n"+withNesting(3)) // Starts with the continuation of a header
		refused(t, "Hello\r\n")
	})

	t.Run("change_applies_to_the_next_message", func(t *testing.T) {
		assert := testarossa.For(t)

		msg := withNesting(4)
		refused(t, msg)
		err := svc.SetMaxNesting(4)
		assert.NoError(err)
		accepted(t, msg)
	})

	t.Run("invalid_limits_are_rejected", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.Error(svc.SetMaxHeaderSize(0))
		assert.Error(svc.SetMaxParts(0))
		assert.Error(svc.SetMaxNesting(0))
		assert.Error(svc.SetMaxNesting(1001))
	})
}

func TestSMTPIngress_EmailAsDelivered(t *testing.T) { // MARKER: OnIncomingEmail
	t.Parallel()

	port := 21032
	svc := NewService()
	svc.SetPorts(portsOf(port))
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	received := make(chan *smtpingressapi.Email, 1)
	unsub, err := smtpingressapi.NewHook(tester).OnIncomingEmail(
		func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			received <- email
			return nil
		},
	)
	if testarossa.NoError(t, err) {
		defer unsub()
	}
	deliver := func(t *testing.T, rcpt string, msg string) *smtpingressapi.Email {
		t.Helper()
		client, err := smtp.Dial("127.0.0.1:" + strconv.Itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		for _, step := range []func() error{
			func() error { return client.Mail("sender@example.com") },
			func() error { return client.Rcpt(rcpt) },
			func() error {
				w, err := client.Data()
				if err != nil {
					return err
				}
				w.Write([]byte(msg))
				return w.Close()
			},
		} {
			err = step()
			if err != nil {
				t.Fatal(err)
			}
		}
		return <-received
	}
	const header = "From: sender@example.com\r\nTo: rcpt@example.com\r\n"

	t.Run("text_has_no_trailing_line_end", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, body := range []string{"one\r\ntwo", "one\r\ntwo\r\n", "one\r\ntwo\r\n\r\n\r\n"} {
			assert.Equal("one\ntwo", deliver(t, "rcpt@example.com", header+"\r\n"+body).Text)
			assert.Equal("one\ntwo", deliver(t, "rcpt@example.com", header+"Content-Type: text/html\r\n\r\n"+body).HTML)
			assert.Equal("one\ntwo", deliver(t, "rcpt@example.com", header+"Content-Type: text/enriched\r\n\r\n"+body).EnrichedText)
		}
		assert.Equal("", deliver(t, "rcpt@example.com", header+"\r\n\r\n\r\n").Text)
	})

	t.Run("date_that_json_cannot_encode", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, date := range []string{"Mon, 2 Jan 2006 15:04:05 +2400", "Fri, 31 Dec 9999 23:59:59 -2400"} {
			email := deliver(t, "rcpt@example.com", "Date: "+date+"\r\nResent-Date: "+date+"\r\n"+header+"\r\nHello\r\n")
			assert.True(email.Headers.Date.IsZero())
			assert.True(email.Headers.ResentDate.IsZero())
			assert.Equal("Hello", email.Text)
		}
		email := deliver(t, "rcpt@example.com", "Date: Mon, 2 Jan 2006 15:04:05 +0200\r\n"+header+"\r\nHello\r\n")
		assert.Equal("2006-01-02T15:04:05+02:00", email.Headers.Date.Format(time.RFC3339))
	})

	t.Run("envelope", func(t *testing.T) {
		assert := testarossa.For(t)

		// send sends a message in the transaction of the commands
		send := func(commands ...string) smtpingressapi.Envelope {
			t.Helper()
			conn, err := textproto.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.ReadResponse(220)
			for _, command := range append([]string{"EHLO localhost"}, commands...) {
				conn.PrintfLine("%s", command)
				_, _, err := conn.ReadResponse(250)
				assert.NoError(err, command)
			}
			conn.PrintfLine("DATA")
			conn.ReadResponse(354)
			conn.PrintfLine("From: author@example.com\r\nTo: list@example.com\r\nDelivered-To: forged@example.com\r\n\r\nHello\r\n.")
			_, _, err = conn.ReadResponse(250)
			assert.NoError(err)
			email := <-received
			// The headers are those of the message
			assert.Equal("author@example.com", email.Headers.From[0].Address)
			assert.Equal(map[string][]string{"Delivered-To": {"forged@example.com"}}, email.Headers.ExtraHeaders)
			return email.Envelope
		}
		assert.Equal(smtpingressapi.Envelope{
			From:       "bounces@example.com",
			Recipients: []string{"alice@example.org", "bob@example.net", "Postmaster"},
			ClientIP:   "127.0.0.1",
		}, send("MAIL FROM:<bounces@example.com>", "RCPT TO:<alice@example.org>", "RCPT TO:<bob@example.net>", "RCPT TO:<Postmaster>"))

		// A failure to deliver is reported without a sender
		assert.Equal("", send("MAIL FROM:<>", "RCPT TO:<alice@example.org>").From)

		// An address is quoted as it needs to be, so that it is not read as another
		for given, expected := range map[string]string{
			`first.last+tag@example.org`:      `first.last+tag@example.org`,
			`"sales@east"@example.org`:        `"sales@east"@example.org`,
			`"a \" b"@example.org`:            `"a \" b"@example.org`,
			`"plain"@example.org`:             `plain@example.org`,
			`"<x>"@example.org`:               `"<x>"@example.org`,
			`@relay.example:x@example.org`:    `x@example.org`,
			"j\u00fcrgen@b\u00fccher.example": "j\u00fcrgen@b\u00fccher.example",
		} {
			envelope := send("MAIL FROM:<"+given+">", "RCPT TO:<"+given+">")
			assert.Equal(expected, envelope.From, given)
			assert.Equal([]string{expected}, envelope.Recipients, given)
		}
	})

	t.Run("malformed_address_headers", func(t *testing.T) {
		assert := testarossa.For(t)

		email := deliver(t, "rcpt@example.com", "From: a@b.c <a@b.c>\r\nSender: root\r\nTo: undisclosed-recipients\r\n"+
			"Cc: \"Doe, Jane\" <jane@b.c>, root,\r\n =?utf-8?q?J=C3=BCrgen?= @ home <j@b.c>,, x@b.c\r\n\r\nHello\r\n")
		assert.Equal([]*mail.Address{{Name: "a@b.c", Address: "a@b.c"}}, email.Headers.From)
		assert.Equal(&mail.Address{Name: "root"}, email.Headers.Sender)
		assert.Equal([]*mail.Address{{Name: "undisclosed-recipients"}}, email.Headers.To)
		assert.Equal([]*mail.Address{
			{Name: "Doe, Jane", Address: "jane@b.c"},
			{Name: "root"},
			{Name: "J\u00fcrgen @ home", Address: "j@b.c"},
			{Address: "x@b.c"},
		}, email.Headers.Cc)

		email = deliver(t, "rcpt@example.com", "From: sender@example.com\r\n"+
			"To: root, jane@b.c (Sales, (EMEA, \\) APAC)), \"(\" <x@b.c>, y@b.c\r\n\r\nHello\r\n")
		if assert.Len(email.Headers.To, 4) {
			assert.Equal("root", email.Headers.To[0].Name)
			assert.Equal("jane@b.c", email.Headers.To[1].Address)
			assert.Equal("x@b.c", email.Headers.To[2].Address)
			assert.Equal("y@b.c", email.Headers.To[3].Address)
		}
	})

	t.Run("malformed_address_is_refused", func(t *testing.T) {
		assert := testarossa.For(t)

		conn := openTransaction(t, port)
		defer conn.Close()
		command := func(expectedCode int, format string, args ...any) {
			t.Helper()
			conn.PrintfLine(format, args...)
			_, _, err := conn.ReadResponse(expectedCode)
			assert.NoError(err)
		}
		const domain = "@example.org"
		longest := strings.Repeat("a", 254-len(domain)) + domain
		quoted := `"@` + strings.Repeat("a", 254-len(domain)-len(`"@"`)) + `"` + domain // The quotes count
		command(501, "RCPT TO:<\"a\rX: 1\"@example.org>")
		command(501, "RCPT TO:<a%s>", longest)
		command(501, "RCPT TO:<%s>", strings.Replace(quoted, "@", "@a", 1))
		command(250, "RCPT TO:<%s>", longest)
		command(250, "RCPT TO:<%s>", quoted)
		command(250, "RSET")
		command(501, "MAIL FROM:<\"a\rX: 1\"@example.org>")
		command(501, "MAIL FROM:<a%s>", longest)
		command(501, "MAIL FROM:<%s>", strings.Replace(quoted, "@", "@a", 1))
		command(250, "MAIL FROM:<%s>", longest) // None of those refused began a transaction
		command(250, "RSET")
		command(250, "MAIL FROM:<%s>", quoted)
	})

	t.Run("nested_transaction_is_refused", func(t *testing.T) {
		assert := testarossa.For(t)

		conn := openTransaction(t, port)
		defer conn.Close()
		command := func(expectedCode int, command string) {
			t.Helper()
			conn.PrintfLine("%s", command)
			_, _, err := conn.ReadResponse(expectedCode)
			assert.NoError(err, command)
		}
		deliver := func() (from string, recipients []string) {
			t.Helper()
			command(354, "DATA")
			command(250, "Subject: Hello\r\n\r\nHello\r\n.")
			email := <-received
			return email.Envelope.From, email.Envelope.Recipients
		}
		for _, sender := range []string{"a@example.com", ""} {
			command(250, "RSET")
			command(250, "MAIL FROM:<"+sender+">")
			command(250, "RCPT TO:<alice@example.org>")
			command(503, "MAIL FROM:<b@example.com>")
			command(250, "RCPT TO:<bob@example.net>")
			from, recipients := deliver() // The first transaction goes on
			assert.Equal(sender, from)
			assert.Equal([]string{"alice@example.org", "bob@example.net"}, recipients)

			// The end of a transaction, RSET and EHLO each allow another
			command(250, "MAIL FROM:<c@example.com>")
			command(250, "RCPT TO:<alice@example.org>")
			command(250, "RSET")
			command(250, "MAIL FROM:<d@example.com>")
			command(250, "RCPT TO:<alice@example.org>")
			command(250, "EHLO localhost")
			command(250, "MAIL FROM:<e@example.com>")
			command(250, "RCPT TO:<carol@example.org>")
			from, recipients = deliver()
			assert.Equal("e@example.com", from)
			assert.Equal([]string{"carol@example.org"}, recipients)
		}
	})
}

func TestSMTPIngress_RefusedEmails(t *testing.T) { // MARKER: RefusedEmails
	// No parallel - sets an environment variable
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")
	assert := testarossa.For(t)

	port := 21033
	svc := NewService()
	svc.SetPorts(portsOf(port))
	svc.SetMaxHeaderSize(1)
	svc.SetMaxParts(1)
	svc.SetMaxNesting(1)
	svc.SetMaxLineLength(10)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	const header = "From: sender@example.com\r\nTo: rcpt@example.com\r\n"
	const mixed = header + "Content-Type: multipart/mixed; boundary=b\r\n\r\n"
	messages := map[string]string{
		"max_line_length": header + "\r\n" + strings.Repeat("x", 11<<10) + "\r\n",
		"max_header_size": header + "X-Pad: " + strings.Repeat("x", 1<<10) + "\r\n\r\nHello\r\n",
		"max_parts":       mixed + "--b\r\n\r\nHello\r\n--b\r\n\r\nHello\r\n--b--\r\n",
		"max_nesting":     mixed + "--b\r\nContent-Type: multipart/mixed; boundary=c\r\n\r\n--c\r\n\r\nHello\r\n",
		"malformed":       header + "Content-Transfer-Encoding: bogus\r\n\r\nHello\r\n",
	}
	for _, msg := range messages {
		err := smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
		assert.Error(err)
	}
	assert.NoError(sendMail(port, "Accepted"))

	res, err := tester.Request(t.Context(), pub.GET("https://"+Hostname+":888/metrics"))
	if !assert.NoError(err) {
		return
	}
	body, err := io.ReadAll(res.Body)
	assert.NoError(err)
	counted := 0
	for line := range strings.Lines(string(body)) {
		if strings.HasPrefix(line, "microbus_smtp_refused_emails_total{") {
			counted++
			assert.True(strings.HasSuffix(line, " 1\n"), line)
		}
	}
	assert.Equal(len(messages), counted)
	for reason := range messages {
		assert.Contains(string(body), `reason="`+reason+`"`)
	}

	// Those that are refused once they are read are failures in the metrics of the requests
	failed := false
	for line := range strings.Lines(string(body)) {
		if strings.HasPrefix(line, "microbus_server_request_duration_seconds_count{") && strings.Contains(line, `error="ERROR"`) {
			failed = strings.HasSuffix(line, " "+strconv.Itoa(len(messages)-1)+"\n") // All but the one with the long line
		}
	}
	assert.True(failed)
}

// TestSMTPIngress_Telemetry checks what is recorded of a message outside the server: nothing that identifies it on the span of
// one that is delivered, and only the start of a long message ID in the log.
func TestSMTPIngress_Telemetry(t *testing.T) {
	// No parallel - sets environment variables
	assert := testarossa.For(t)

	var mux sync.Mutex
	exported := map[string]string{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mux.Lock()
		exported[r.URL.Path] += string(body)
		mux.Unlock()
	}))
	defer collector.Close()
	env.Push("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	defer env.Pop("OTEL_EXPORTER_OTLP_ENDPOINT")
	env.Push("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	defer env.Pop("OTEL_EXPORTER_OTLP_PROTOCOL")

	port := 21038
	t.Run("send", func(t *testing.T) { // The telemetry is exported by the end of it, when the app shuts down
		assert := testarossa.For(t)

		svc := NewService()
		svc.SetPorts(portsOf(port))
		tester := connector.New("tester.client")
		app := application.New()
		app.Add(svc, tester)
		app.RunInTest(t)
		_, err := smtpingressapi.NewHook(tester).OnIncomingEmail(func(ctx context.Context, email *smtpingressapi.Email) (err error) {
			if email.Headers.Subject == "Failing" {
				return errors.New("failing")
			}
			return nil
		})
		assert.NoError(err)

		send := func(sender string, headers string) error {
			return smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil, sender, []string{"rcpt@example.com"},
				[]byte("From: a@example.com\r\n"+headers+"\r\nHello\r\n"))
		}
		assert.NoError(send("delivered@example.com", "Subject: Delivered\r\nMessage-ID: <"+strings.Repeat("i", 5000)+"@example.com>\r\n"))
		assert.Error(send("failing@example.com", "Subject: Failing\r\nMessage-ID: <short@example.com>\r\n"))
	})

	mux.Lock()
	defer mux.Unlock()
	spans, logs := exported["/v1/traces"], exported["/v1/logs"]
	assert.Contains(spans, "failing@example.com")
	assert.NotContains(spans, "delivered@example.com")
	assert.NotContains(spans, "Delivered")
	assert.Contains(logs, "short@example.com")
	assert.Contains(logs, strings.Repeat("i", 512-len("..."))+"...")
	assert.NotContains(logs, strings.Repeat("i", 512-len("...")+1))
}

// TestSMTPIngress_LateHandlerForcesTrace checks that the trace of a message whose handler does not respond in time is exported in
// PROD, where only the traces that are forced are. The microservice of a handler that returns an error forces it by itself.
func TestSMTPIngress_LateHandlerForcesTrace(t *testing.T) {
	// No parallel - sets environment variables, and the configurator reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)
	ctx := t.Context()

	var mux sync.Mutex
	spans := ""
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/traces") {
			mux.Lock()
			spans += string(body)
			mux.Unlock()
		}
	}))
	defer collector.Close()
	for name, value := range map[string]string{
		"MICROBUS_DEPLOYMENT":         connector.PROD,
		"MICROBUS_PLANE":              utils.RandomIdentifier(12),
		"OTEL_EXPORTER_OTLP_ENDPOINT": collector.URL,
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
	} {
		env.Push(name, value)
		defer env.Pop(name)
	}

	port := 21039
	err := os.WriteFile("config.yaml", []byte(Hostname+":\n  Ports: "+strconv.Itoa(port)+"\n  TimeBudget: 1s\n"), 0o600)
	assert.NoError(err)
	svc := NewService()
	tester := connector.New("tester.client")
	app := application.New() // RunInTest would run it in TESTING, where every trace is exported
	app.Add(configurator.NewService())
	app.Add(svc, tester)
	err = app.Startup(ctx)
	if err != nil && strings.Contains(err.Error(), "insecure transport") {
		t.Skip("PROD does not start over NATS without TLS")
	}
	if !assert.NoError(err) {
		return
	}
	_, err = smtpingressapi.NewHook(tester).OnIncomingEmail(func(ctx context.Context, email *smtpingressapi.Email) (err error) {
		if email.Headers.Subject == "Late" {
			time.Sleep(1500 * time.Millisecond) // Does not heed its context
		}
		return nil
	})
	assert.NoError(err)
	for _, subject := range []string{"Delivered", "Late"} {
		err = smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil, subject+"@example.com", []string{"rcpt@example.com"},
			[]byte("From: a@example.com\r\nSubject: "+subject+"\r\n\r\nHello\r\n"))
		assert.Equal(subject == "Late", err != nil)
	}
	err = app.Shutdown(ctx) // Exports the spans
	assert.NoError(err)

	mux.Lock()
	defer mux.Unlock()
	assert.Contains(spans, "Late@example.com")
	assert.NotContains(spans, "Delivered")
	assert.Equal(1, strings.Count(spans, ":"+strconv.Itoa(port)), "One root span")
}

// TestSMTPIngress_ClientFaultIsAWarning checks that a client that resets its connection, as scanners do, does not log an error.
func TestSMTPIngress_ClientFaultIsAWarning(t *testing.T) {
	// No parallel - sets an environment variable
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")
	assert := testarossa.For(t)

	port := 21040
	svc := NewService()
	svc.SetPorts(portsOf(port))
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	conn := openTransaction(t, port)
	assert.NoError(conn.Close())
	raw, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if !assert.NoError(err) {
		return
	}
	raw.Read(make([]byte, 100)) // The greeting
	raw.(*net.TCPConn).SetLinger(0)
	raw.Close()

	logged := func(severity string) bool {
		res, err := tester.Request(t.Context(), pub.GET("https://"+Hostname+":888/metrics"))
		if !assert.NoError(err) {
			return false
		}
		body, err := io.ReadAll(res.Body)
		assert.NoError(err)
		for line := range strings.Lines(string(body)) {
			if strings.HasPrefix(line, "microbus_log_messages_total{") && strings.Contains(line, `severity="`+severity+`"`) {
				return true
			}
		}
		return false
	}
	for deadline := time.Now().Add(5 * time.Second); !logged("WARN") && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	assert.True(logged("WARN"))
	assert.False(logged("ERROR"))
}

// TestSMTPIngress_ReplyTimeout checks that a client that does not read its replies cannot hold a connection for good.
func TestSMTPIngress_ReplyTimeout(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts("21041")
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	svc.mux.Lock()
	defer svc.mux.Unlock()
	if assert.Len(svc.servers, 1) {
		assert.Equal(connTimeout, svc.servers[0].server.WriteTimeout)
	}
}

// TestSMTPIngress_RefusalDetails checks that the error of the parser, which quotes the message, stays out of the log where a
// credential in it would matter.
func TestSMTPIngress_RefusalDetails(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	_, parserErr := emailParser.Parse(strings.NewReader("Content-Disposition: secret\r\n\r\nHello\r\n"))
	assert.Error(parserErr)
	for deployment, quoted := range map[string]bool{
		connector.LOCAL:   true,
		connector.TESTING: true,
		connector.LAB:     false,
		connector.PROD:    false,
	} {
		svc := NewService()
		err := svc.SetDeployment(deployment)
		assert.NoError(err)
		details := fmt.Sprint(svc.refusalDetails("malformed", parserErr)...)
		assert.Contains(details, "malformed")
		assert.Contains(details, "Content-Disposition")
		assert.Equal(quoted, strings.Contains(details, "secret"), deployment)
	}
}

func TestSMTPIngress_MalformedCause(t *testing.T) { // MARKER: RefusedEmails
	t.Parallel()
	assert := testarossa.For(t)

	const header = "From: sender@example.com\r\n"
	const part = header + "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n"
	for msg, cause := range map[string]string{
		header + "X-Secret no-colon\r\n\r\nHello\r\n":                                          "header section",
		header + "Content-Type: text/plain; a=my secret\r\n\r\nHello\r\n":                      "Content-Type",
		header + "Content-Disposition: secret\r\n\r\nHello\r\n":                                "Content-Disposition",
		header + "Content-Transfer-Encoding: secret\r\n\r\nHello\r\n":                          "Content-Transfer-Encoding",
		header + "Content-Type: text/plain; charset=secret\r\n\r\nHello\r\n":                   "charset",
		part + "Content-Type: a/b; name=my secret\r\n\r\nHello\r\n--b--\r\n":                   "Content-Type",
		part + "Content-Disposition: attachment; filename=my secret\r\n\r\nHello\r\n--b--\r\n": "Content-Disposition",
		part + "Content-Transfer-Encoding: base64\r\n\r\n!secret!\r\n--b--\r\n":                "base64",
		part + "X-Secret no-colon\r\n\r\nHello\r\n--b--\r\n":                                   "part",
	} {
		_, err := emailParser.Parse(strings.NewReader(msg))
		if assert.Error(err, msg) {
			assert.Equal(cause, malformedCause(err), err)
		}
	}
	assert.Equal("other", malformedCause(errors.New("secret")))
}

func TestSMTPIngress_OnChangedPorts(t *testing.T) { // MARKER: Ports
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts(portsOf(21016))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	// A port in use is an error of the change, not a crash of the process
	inUse, err := net.Listen("tcp", ":21017")
	if !assert.NoError(err) {
		return
	}
	defer inUse.Close()
	err = svc.SetPorts(portsOf(inUse.Addr().(*net.TCPAddr).Port))
	assert.Error(err)

	port := 21018
	err = svc.SetPorts(portsOf(port))
	if assert.NoError(err) {
		assert.NoError(sendMail(port, "Moved"))
	}

	// Several ports serve at once
	other := 21019
	err = svc.SetPorts(smtpingressapi.PortsStr(strconv.Itoa(port) + ", " + strconv.Itoa(other)))
	if assert.NoError(err) {
		assert.NoError(sendMail(port, "First"))
		assert.NoError(sendMail(other, "Second"))
	}

	// A value that does not parse is rejected
	for _, value := range []smtpingressapi.PortsStr{"025", "25, 25", "25 ssl", "70000"} {
		err = svc.SetPorts(value)
		assert.Error(err, string(value))
	}
}

func TestSMTPIngress_TLSPortWithoutCertificate(t *testing.T) {
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts(portsOf(21020, "tls"))
	app := application.New()
	app.Add(svc)
	err := app.Startup(t.Context())
	if assert.Error(err) {
		assert.Contains(err.Error(), "no TLS certificate")
	} else {
		app.Shutdown(t.Context())
	}
}

func TestSMTPIngress_TLSPortWithOnlySANCertificate(t *testing.T) {
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)

	// A certificate matched only by its SAN is not served to a sender that sends no SNI, as many do
	writeCert(t, "mail", 1, "mail.example.com")
	svc := NewService()
	svc.SetPorts(portsOf(21021, "tls"))
	app := application.New()
	app.Add(svc)
	err := app.Startup(t.Context())
	if assert.Error(err) {
		assert.Contains(err.Error(), "without SNI")
	} else {
		app.Shutdown(t.Context())
	}
}

func TestSMTPIngress_OnChangedMaxLineLength(t *testing.T) { // MARKER: MaxLineLength
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	port := 21026
	svc := NewService()
	svc.SetPorts(portsOf(port))

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.SetMaxLineLength(value)
			assert.NoError(err)
		})
	*/

	// messageWithLine returns a message with a line of the length
	messageWithLine := func(length int) string {
		return "From: sender@example.com\r\nTo: rcpt@example.com\r\n\r\n" + strings.Repeat("x", length) + "\r\n"
	}
	send := func(msg string) error {
		return smtp.SendMail("127.0.0.1:"+strconv.Itoa(port), nil,
			"sender@example.com", []string{"rcpt@example.com"}, []byte(msg))
	}

	t.Run("line_within_limit", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.NoError(send(messageWithLine(5000)))
		assert.NoError(send(messageWithLine(100<<10 - 2)))
	})

	t.Run("sender_of_longer_line_gets_the_reply", func(t *testing.T) {
		assert := testarossa.For(t)

		// The sender writes the whole message before it reads the reply
		err := send(messageWithLine(5 << 20))
		var reply *textproto.Error
		if assert.True(errors.As(err, &reply), err) {
			assert.Equal(554, reply.Code)
		}
	})

	t.Run("chunk_in_one_segment_with_its_command", func(t *testing.T) {
		assert := testarossa.For(t)

		conn := openTransaction(t, port)
		defer conn.Close()
		msg := messageWithLine(3000)
		fmt.Fprintf(conn.W, "BDAT %d LAST\r\n%s", len(msg), msg)
		conn.W.Flush()
		_, _, err := conn.ReadResponse(250)
		assert.NoError(err)
	})

	t.Run("long_command", func(t *testing.T) {
		assert := testarossa.For(t)

		conn := openTransaction(t, port)
		defer conn.Close()
		conn.PrintfLine("NOOP %s", strings.Repeat("x", 100<<10))
		_, _, err := conn.ReadResponse(500)
		assert.NoError(err)
	})

	t.Run("change_limit", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.Error(svc.SetMaxLineLength(9))
		assert.NoError(svc.SetMaxLineLength(200))
		assert.NoError(send(messageWithLine(150 << 10)))
	})
}

func TestSMTPIngress_LongLineOverTLS(t *testing.T) { // MARKER: MaxLineLength
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)

	port := 21027
	roots := x509.NewCertPool()
	roots.AddCert(writeCert(t, strconv.Itoa(port), 1, "localhost"))
	svc := NewService()
	svc.SetPorts(portsOf(port, "tls"))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	client, err := smtp.Dial("127.0.0.1:" + strconv.Itoa(port))
	if !assert.NoError(err) {
		return
	}
	defer client.Close()
	assert.NoError(client.StartTLS(&tls.Config{ServerName: "localhost", RootCAs: roots}))
	assert.NoError(client.Mail("sender@example.com"))
	assert.NoError(client.Rcpt("rcpt@example.com"))
	w, err := client.Data()
	if !assert.NoError(err) {
		return
	}
	_, err = w.Write([]byte("From: sender@example.com\r\n\r\n" + strings.Repeat("x", 5<<20) + "\r\n"))
	assert.NoError(err)
	err = w.Close()
	var reply *textproto.Error
	if assert.True(errors.As(err, &reply), err) {
		assert.Equal(554, reply.Code)
	}
}
