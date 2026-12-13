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
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode"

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
	replyBadRecipient = &smtp.SMTPError{
		Code:         501,
		EnhancedCode: smtp.EnhancedCode{5, 1, 3},
		Message:      "Error: malformed recipient address",
	}
	replyTemporaryFailure = &smtp.SMTPError{
		Code:         451,
		EnhancedCode: smtp.EnhancedCode{4, 3, 0},
		Message:      "Error: temporary failure, try again later",
	}
	replyInsufficientStorage = &smtp.SMTPError{
		Code:         452,
		EnhancedCode: smtp.EnhancedCode{4, 3, 1},
		Message:      "Error: insufficient system storage, try again later",
	}
)

// backend creates the sessions of one SMTP server.
type backend struct {
	svc     *Service
	domain  string
	port    string
	maxSize int64
}

// reserveMemory takes bytes from the memory for the messages being received, and reports whether they fit in the limit.
func (svc *Service) reserveMemory(n int64, limit int64) bool {
	for {
		used := svc.memUsed.Load()
		if used+n > limit {
			return false
		}
		if svc.memUsed.CompareAndSwap(used, used+n) {
			return true
		}
	}
}

// budgetReader reserves the bytes it reads from the memory for the messages being received, and fails with a 452 once
// they do not fit, or with a 552 once they exceed the size limit, which no retry can change.
type budgetReader struct {
	r        io.Reader
	svc      *Service
	maxSize  int64
	limit    int64
	reserved int64
}

// Read implements io.Reader.
func (br *budgetReader) Read(p []byte) (n int, err error) {
	n, err = br.r.Read(p)
	if n > 0 {
		if br.reserved+int64(n) > br.maxSize {
			return 0, smtp.ErrDataTooLarge
		}
		if !br.svc.reserveMemory(int64(n), br.limit) {
			return 0, replyInsufficientStorage
		}
		br.reserved += int64(n)
	}
	return n, err
}

// NewSession implements smtp.Backend.
func (b *backend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	remoteIP := ""
	if addr, ok := c.Conn().RemoteAddr().(*net.TCPAddr); ok {
		remoteIP = addr.IP.String()
	}
	_, tls := c.TLSConnectionState()
	conn := c.Conn()
	if tlsConn, ok := conn.(interface{ NetConn() net.Conn }); ok {
		conn = tlsConn.NetConn()
	}
	tracked := conn.(*trackedConn) // As every connection of a trackingListener is
	return &session{
		backend:  b,
		conn:     tracked,
		remoteIP: remoteIP,
		tls:      tls,
	}, nil
}

// session collects a message's sender and recipients, and processes its data.
type session struct {
	backend  *backend
	conn     *trackedConn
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
	if s.backend.maxSize == 0 || opts != nil && opts.Size > s.backend.maxSize {
		return smtp.ErrDataTooLarge
	}
	svc := s.backend.svc
	if opts != nil && opts.Size > int64(svc.MemoryLimit())<<20-svc.memUsed.Load() {
		// The declared size does not fit in what remains of the memory for messages being received
		return replyInsufficientStorage
	}
	s.from = from
	return nil
}

// Rcpt implements smtp.Session.
func (s *session) Rcpt(to string, opts *smtp.RcptOptions) error {
	if strings.ContainsFunc(to, unicode.IsControl) {
		return replyBadRecipient
	}
	s.rcptTo = append(s.rcptTo, to)
	return nil
}

// Data implements smtp.Session. It returns an [smtp.SMTPError], or nil to accept the message.
func (s *session) Data(r io.Reader) error {
	svc := s.backend.svc
	br := &budgetReader{
		r:       r,
		svc:     svc,
		maxSize: s.backend.maxSize,
		limit:   int64(svc.MemoryLimit()) << 20,
	}
	defer func() { svc.memUsed.Add(-br.reserved) }()
	timer := time.AfterFunc(svc.ReadTimeout(), func() { s.conn.Close() })
	data, err := io.ReadAll(br)
	if errors.Is(err, smtp.ErrTooLongLine) {
		// The SMTP server reads no further, and closes the connection after the reply
		s.conn.drain()
		timer.Stop()
		svc.recordRefusal(svc.Lifetime(), "max_line_length", nil)
		return replyUnparseable
	}
	var smtpErr *smtp.SMTPError
	if errors.As(err, &smtpErr) {
		// The message is refused, and the SMTP server discards the rest of the upload before it replies
		s.conn.stopOnReply(timer)
		return smtpErr
	}
	timer.Stop()
	if err != nil {
		// The connection failed, or the client cancelled the message
		return replyTemporaryFailure
	}

	// Limit the messages processed at once
	select {
	case <-svc.workers.free:
	case <-s.conn.closed:
		return replyTemporaryFailure
	case <-svc.Lifetime().Done():
		return replyTemporaryFailure
	}
	defer svc.workers.release()
	if s.conn.isClosed() {
		// The client went away before its data was complete, such as within the last chunk of a BDAT transfer, or the
		// server was stopped while the message waited
		return replyTemporaryFailure
	}

	// OpenTelemetry: create the root span
	ctx, span := svc.StartSpan(svc.Lifetime(), ":"+s.backend.port, trc.Server())
	defer span.End()

	var subject string
	err = errors.CatchPanic(func() error {
		subject, err = svc.processMessage(ctx, s.backend.port, s.deliveryHeader(), data)
		return errors.Trace(err)
	})
	if errors.StatusCode(err) == http.StatusBadRequest {
		// The message is at fault, which the metrics count, so neither the span nor the trace records it
		return replyUnparseable
	}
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
		return replyTemporaryFailure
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
	// The SMTP server removes the quotes of a local part, which may hold an @
	user, toHost := s.rcptTo[0], s.backend.domain
	at := strings.LastIndex(user, "@")
	if at >= 0 {
		user, toHost = user[:at], user[at+1:]
	}
	deliveredTo := mail.Address{Address: user + "@" + s.backend.domain} // Quotes the local part if needed
	protocol := "ESMTP"
	if s.tls {
		protocol = "ESMTPS"
	}
	var b strings.Builder
	b.WriteString("Delivered-To: " + strings.Trim(deliveredTo.String(), "<>") + "\r\n")
	b.WriteString("Received: from " + s.remoteIP + " ([" + s.remoteIP + "])\r\n")
	b.WriteString("\tby " + toHost + " with " + protocol + ";\r\n")
	b.WriteString("\t" + time.Now().Format(time.RFC1123Z) + "\r\n")
	return b.String()
}

// normalizeEmail corrects what the parser leaves in an email that its sinks should not see.
func normalizeEmail(email *letters.Email) {
	// The parser trims the last \n of a text but not the \r before it, which keeps any blank lines before it too
	for _, text := range []*string{&email.Text, &email.EnrichedText, &email.HTML} {
		trimmed, ok := strings.CutSuffix(*text, "\r")
		if ok {
			*text = strings.TrimRight(trimmed, "\n ")
		}
	}
	// A date that JSON cannot encode, such as one with an offset of +2400, would keep the email from its sinks. It is
	// left zero, as the parser leaves one that it cannot parse
	for _, date := range []*time.Time{&email.Headers.Date, &email.Headers.ResentDate} {
		_, err := date.MarshalJSON()
		if err != nil {
			*date = time.Time{}
		}
	}
}

// recordRefusal logs and counts a message that is refused for good, with the error of the parser if it is malformed.
func (svc *Service) recordRefusal(ctx context.Context, reason string, err error) {
	args := []any{"reason", reason}
	if err != nil {
		args = append(args, "cause", malformedCause(err))
		if svc.Deployment() == connector.LOCAL || svc.Deployment() == connector.TESTING {
			// The error quotes the header at fault, which can hold a credential
			args = append(args, "error", err)
		}
	}
	svc.LogInfo(ctx, "Refused email", args...)
	_ = svc.IncrementRefusedEmails(ctx, 1, reason)
}

// malformedCause names what the parser could not parse, such as a header, from a fixed set of names that hold nothing of
// the message.
func malformedCause(err error) string {
	var badBase64 base64.CorruptInputError
	switch {
	case errors.Is(err, letters.ErrUnknownCharset):
		return "charset"
	case errors.Is(err, letters.ErrUnknownContentDisposition):
		return "Content-Disposition"
	case errors.Is(err, letters.ErrUnknownContentTransferEncoding):
		return "Content-Transfer-Encoding"
	case errors.As(err, &badBase64):
		return "base64"
	}
	text := err.Error()
	for _, known := range []struct{ phrase, cause string }{
		{"cannot read message: ", "header section"},
		{"cannot parse Content-Type: ", "Content-Type"},
		{"cannot parse Content-Disposition: ", "Content-Disposition"},
		{"cannot decode Content-ID header", "Content-ID"},
		{"cannot decode quoted-printable", "quoted-printable"},
		{"cannot read part: ", "part"},
	} {
		if strings.Contains(text, known.phrase) {
			return known.cause
		}
	}
	return "other"
}

// processMessage parses the message and fires OnIncomingEmail. A message that exceeds the limits on its structure, or
// cannot be parsed, is an error with a 400 status, and a failure of a sink is an error with a 500 status, whatever the
// sink returned.
func (svc *Service) processMessage(ctx context.Context, port string, deliveryHeader string, data []byte) (subject string, err error) {
	startTime := time.Now()
	var parsed letters.Email
	exceeded := exceededLimit(deliveryHeader, data, structureLimits{
		maxHeaderSize: svc.MaxHeaderSize() << 10,
		maxParts:      svc.MaxParts(),
		maxNesting:    svc.MaxNesting(),
	})
	if exceeded != "" {
		svc.recordRefusal(ctx, exceeded, nil)
		err = errors.New("message exceeds %s", exceeded, http.StatusBadRequest)
	} else {
		parsed, err = emailParser.Parse(messageReader(deliveryHeader, data))
		if err != nil {
			svc.recordRefusal(ctx, "malformed", err)
			err = errors.Trace(err, http.StatusBadRequest)
		}
	}
	if err == nil {
		normalizeEmail(&parsed)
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
				err = errors.New("dispatching email", dispatchErr, http.StatusInternalServerError)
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
		return subject, err
	}
	return subject, nil
}
