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
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"sync"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/smtpingress/smtpingressapi"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// Each config callback restarts the SMTP daemon on its configured port.
// These placeholders keep the boilerplate generator from scaffolding tests for them.

func TestSMTPIngress_OnChangedPort(t *testing.T) { // MARKER: Port
	t.Skip("requires an SMTP daemon")
}

func TestSMTPIngress_OnChangedEnabled(t *testing.T) { // MARKER: Enabled
	t.Skip("requires an SMTP daemon")
}

func TestSMTPIngress_OnChangedMaxSize(t *testing.T) { // MARKER: MaxSize
	t.Skip("requires an SMTP daemon")
}

func TestSMTPIngress_OnChangedMaxClients(t *testing.T) { // MARKER: MaxClients
	t.Skip("requires an SMTP daemon")
}

func TestSMTPIngress_OnChangedWorkers(t *testing.T) { // MARKER: Workers
	t.Skip("requires an SMTP daemon")
}

// TestSMTPIngress_RestartAgainstShutdown pins that a config callback that runs after OnShutdown does not start the
// daemon again, and that stopping without a daemon does not panic.
func TestSMTPIngress_RestartAgainstShutdown(t *testing.T) {
	// No parallel - go-guerrilla registers the processor process-wide
	ctx := t.Context()
	assert := testarossa.For(t)

	listener, err := net.Listen("tcp", ":0")
	if !assert.NoError(err) {
		return
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	svc := NewService()
	svc.SetPort(port)
	err = svc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	err = svc.Shutdown(ctx)
	assert.NoError(err)
	assert.Nil(svc.daemon)

	// A callback after OnShutdown does not start the daemon
	err = svc.OnChangedPort(ctx)
	assert.NoError(err)
	assert.Nil(svc.daemon)

	// Stopping without a daemon does nothing
	err = svc.OnShutdown(ctx)
	assert.NoError(err)
}

func TestSMTPIngress_OnIncomingEmail(t *testing.T) { // MARKER: OnIncomingEmail
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test, listening on a free port
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	svc := NewService()
	svc.SetPort(port)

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
