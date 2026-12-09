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
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-smtp"
	"github.com/go-letters/letters"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/smtpingress/smtpingressapi"
	"github.com/microbus-io/fabric/trc"
)

// SMTP replies to a message that is not accepted. They carry no internal detail.
var (
	replyUnparseable = &smtp.SMTPError{
		Code:         554,
		EnhancedCode: smtp.EnhancedCode{5, 6, 0},
		Message:      "Error: message could not be parsed",
	}
	replyTemporaryFailure = &smtp.SMTPError{
		Code:         451,
		EnhancedCode: smtp.EnhancedCode{4, 3, 0},
		Message:      "Error: temporary failure, try again later",
	}
)

// backend creates the sessions of one SMTP server.
type backend struct {
	svc     *Service
	domain  string
	port    string
	maxSize int64
	workers chan struct{}

	mux      sync.Mutex
	draining bool
	inFlight sync.WaitGroup
}

// enter counts a message being received or processed, and reports false once the server is stopping.
func (b *backend) enter() bool {
	b.mux.Lock()
	defer b.mux.Unlock()
	if b.draining {
		return false
	}
	b.inFlight.Add(1)
	return true
}

// drain refuses new messages and waits for those being received or processed, for as long as ctx allows.
func (b *backend) drain(ctx context.Context) {
	b.mux.Lock()
	b.draining = true
	b.mux.Unlock()
	done := make(chan struct{})
	go func() {
		b.inFlight.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// NewSession implements smtp.Backend.
func (b *backend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	remoteIP := ""
	if addr, ok := c.Conn().RemoteAddr().(*net.TCPAddr); ok {
		remoteIP = addr.IP.String()
	}
	_, tls := c.TLSConnectionState()
	return &session{
		backend:  b,
		remoteIP: remoteIP,
		tls:      tls,
	}, nil
}

// session collects a message's sender and recipients, and processes its data.
type session struct {
	backend  *backend
	remoteIP string
	tls      bool
	from     string
	rcptTo   []string
}

// Reset implements smtp.Session.
func (s *session) Reset() {
	s.from = ""
	s.rcptTo = nil
}

// Logout implements smtp.Session.
func (s *session) Logout() error {
	return nil
}

// Mail implements smtp.Session.
func (s *session) Mail(from string, opts *smtp.MailOptions) error {
	if s.backend.maxSize == 0 {
		return smtp.ErrDataTooLarge
	}
	s.from = from
	return nil
}

// Rcpt implements smtp.Session.
func (s *session) Rcpt(to string, opts *smtp.RcptOptions) error {
	s.rcptTo = append(s.rcptTo, to)
	return nil
}

// Data implements smtp.Session. It returns an [smtp.SMTPError], or nil to accept the message.
func (s *session) Data(r io.Reader) error {
	svc := s.backend.svc
	if !s.backend.enter() {
		return replyTemporaryFailure
	}
	defer s.backend.inFlight.Done()
	data, err := io.ReadAll(r)
	if err != nil {
		var smtpErr *smtp.SMTPError
		if errors.As(err, &smtpErr) {
			return smtpErr
		}
		return replyTemporaryFailure
	}

	// Limit the messages processed at once
	select {
	case s.backend.workers <- struct{}{}:
	case <-svc.Lifetime().Done():
		return replyTemporaryFailure
	}
	defer func() { <-s.backend.workers }()

	// OpenTelemetry: create the root span
	ctx, span := svc.StartSpan(svc.Lifetime(), ":"+s.backend.port, trc.Server())
	defer span.End()

	var subject string
	var reply *smtp.SMTPError
	err = errors.CatchPanic(func() error {
		subject, reply, err = svc.processMessage(ctx, s.backend.port, s.deliveryHeader(), data)
		return errors.Trace(err)
	})
	if err != nil || svc.Deployment() == connector.LOCAL {
		// Record identifying attributes only in LOCAL deployment or if there's an error.
		// Email headers are deliberately not recorded: they are attacker-influenced and
		// occasionally credential-bearing, and must never reach the span exporter
		span.SetAttributes(
			"email.subject", subject,
			"email.from", s.from,
		)
		span.SetClientIP(s.remoteIP)
	}
	if err != nil {
		// OpenTelemetry: record the error, adding the request attributes
		span.SetError(err)
		svc.ForceTrace(ctx)
		if reply == nil {
			reply = replyTemporaryFailure
		}
		return reply
	}
	// OpenTelemetry: record the status code
	span.SetOK(250)
	return nil
}

// deliveryHeader returns the Delivered-To and Received headers that the server prepends to the message.
func (s *session) deliveryHeader() string {
	if len(s.rcptTo) == 0 {
		return ""
	}
	user, toHost, ok := strings.Cut(s.rcptTo[0], "@")
	if !ok || toHost == "" {
		toHost = s.backend.domain
	}
	protocol := "ESMTP"
	if s.tls {
		protocol = "ESMTPS"
	}
	var b strings.Builder
	b.WriteString("Delivered-To: " + strings.TrimSpace(user) + "@" + s.backend.domain + "\r\n")
	b.WriteString("Received: from " + s.remoteIP + " ([" + s.remoteIP + "])\r\n")
	b.WriteString("\tby " + toHost + " with " + protocol + ";\r\n")
	b.WriteString("\t" + time.Now().Format(time.RFC1123Z) + "\r\n")
	return b.String()
}

// processMessage parses the message and fires OnIncomingEmail. It returns the reply to send when the message is not
// accepted.
func (svc *Service) processMessage(ctx context.Context, port string, deliveryHeader string, data []byte) (subject string, reply *smtp.SMTPError, err error) {
	startTime := time.Now()
	reply = replyTemporaryFailure
	parsed, err := letters.ParseEmail(io.MultiReader(strings.NewReader(deliveryHeader), bytes.NewReader(data)))
	if err != nil {
		err = errors.Trace(err)
		reply = replyUnparseable
	} else {
		subject = parsed.Headers.Subject
		svc.LogInfo(
			ctx,
			"Received email",
			"messageID", string(parsed.Headers.MessageID),
			"date", parsed.Headers.Date.UTC(),
		)
		for i := range smtpingressapi.NewMulticastTrigger(svc).OnIncomingEmail(ctx, &parsed) {
			dispatchErr := i.Get()
			if dispatchErr != nil {
				svc.LogError(ctx, "Dispatching save mail event", "error", dispatchErr)
				err = dispatchErr
			}
		}
	}

	// Meter the inbound message
	errLabel := "OK"
	if err != nil {
		errLabel = "ERROR"
	}
	_ = svc.RecordHistogram(
		ctx,
		"microbus_server_request_duration_seconds",
		time.Since(startTime).Seconds(),
		"port", port,
		"name", "ProcessEnvelope",
		"type", "ingress",
		"error", errLabel,
	)
	_ = svc.RecordHistogram(
		ctx,
		"microbus_server_response_body_bytes",
		float64(len(data)),
		"port", port,
		"name", "ProcessEnvelope",
		"type", "ingress",
		"error", errLabel,
	)
	if err != nil {
		return subject, reply, err
	}
	return subject, nil, nil
}
