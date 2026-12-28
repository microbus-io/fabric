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
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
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
		Message:      "Error: recipient address malformed or too long",
	}
	replyBadSender = &smtp.SMTPError{
		Code:         501,
		EnhancedCode: smtp.EnhancedCode{5, 1, 7},
		Message:      "Error: sender address malformed or too long",
	}
	replyNestedMail = &smtp.SMTPError{
		Code:         503,
		EnhancedCode: smtp.EnhancedCode{5, 5, 1},
		Message:      "Error: nested MAIL command",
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
	port    string
	maxSize int64
}

// Seams for tests
const (
	checkpointBytesReserved = "bytesReserved" // budgetReader.Read, once it counted the bytes that it read
	checkpointBytesReleased = "bytesReleased" // Data, once it released the bytes of its message
	checkpointWorkerTaken   = "workerTaken"   // Data, once its message took a worker
)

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
		if br.svc.memUsed.Add(int64(n)) > br.limit {
			br.svc.memUsed.Add(-int64(n))
			return 0, replyInsufficientStorage
		}
		br.reserved += int64(n)
		br.svc.seams.Checkpoint(br.svc.Lifetime(), checkpointBytesReserved)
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
	begun    bool // A sender was accepted, which can be empty
	from     string
	rcptTo   []string
}

// Reset implements smtp.Session.
func (s *session) Reset() {
	s.begun = false
	s.from = ""
	s.rcptTo = nil
}

// Logout implements smtp.Session.
func (s *session) Logout() error {
	return nil
}

// Mail implements smtp.Session.
func (s *session) Mail(from string, opts *smtp.MailOptions) error {
	if s.begun {
		return replyNestedMail
	}
	if s.backend.maxSize == 0 || opts != nil && opts.Size > s.backend.maxSize {
		return smtp.ErrDataTooLarge
	}
	from, ok := quoteAddress(from)
	if !ok {
		return replyBadSender
	}
	svc := s.backend.svc
	if opts != nil && opts.Size > int64(svc.MemoryLimit())<<20-svc.memUsed.Load() {
		// The declared size does not fit in what remains of the memory for messages being received
		return replyInsufficientStorage
	}
	s.begun = true
	s.from = from
	return nil
}

// Rcpt implements smtp.Session.
func (s *session) Rcpt(to string, opts *smtp.RcptOptions) error {
	to, ok := quoteAddress(to)
	if !ok {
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
	defer func() {
		svc.memUsed.Add(-br.reserved)
		svc.seams.Checkpoint(svc.Lifetime(), checkpointBytesReleased)
	}()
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
	case <-s.conn.ctx.Done():
		return replyTemporaryFailure
	}
	defer svc.workers.release()
	svc.seams.Checkpoint(svc.Lifetime(), checkpointWorkerTaken)
	if s.conn.ctx.Err() != nil {
		// The client went away before its data was complete, such as within the last chunk of a BDAT transfer, or the
		// server was stopped while the message waited
		return replyTemporaryFailure
	}

	// OpenTelemetry: create the root span
	ctx, span := svc.StartSpan(svc.Lifetime(), ":"+s.backend.port, trc.Server())
	defer span.End()

	startTime := time.Now()
	var email *smtpingressapi.Email
	err = errors.CatchPanic(func() error {
		parsed := svc.parseMessage(ctx, data)
		if parsed == nil {
			return nil
		}
		email = &smtpingressapi.Email{
			Email:    *parsed,
			Envelope: s.envelope(),
		}
		return errors.Trace(svc.deliver(ctx, email))
	})
	refused := err == nil && email == nil
	svc.meterMessage(ctx, s.backend.port, startTime, len(data), err != nil || refused)
	if refused {
		// The message is at fault, which the metrics count, so neither the span nor the trace records it
		return replyUnparseable
	}
	if err != nil || svc.Deployment() == connector.LOCAL {
		// Record identifying attributes only in LOCAL deployment or if there's an error.
		// Email headers are deliberately not recorded: they are attacker-influenced and
		// occasionally credential-bearing, and must never reach the span exporter
		if email != nil {
			span.SetAttributes("email.subject", email.Headers.Subject)
		}
		span.SetAttributes("email.from", s.from)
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

// envelope returns what is known of the message apart from its content.
func (s *session) envelope() smtpingressapi.Envelope {
	return smtpingressapi.Envelope{
		From:       s.from,
		Recipients: s.rcptTo,
		ClientIP:   s.remoteIP,
		TLS:        s.tls,
	}
}

// quoteAddress restores the quotes of a local part that needs them, which the SMTP server removes. It may hold an @.
// It returns false for an address that has control characters, or that is longer than what RFC 5321 has every server take.
func quoteAddress(address string) (quoted string, ok bool) {
	if strings.ContainsFunc(address, unicode.IsControl) {
		return "", false // Quoting would drop them
	}
	quoted = "<" + address + ">"
	if strings.Contains(address, "@") { // Neither empty nor postmaster
		quoted = (&mail.Address{Address: address}).String()
	}
	return quoted[1 : len(quoted)-1], len(quoted) <= 256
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
	svc.LogInfo(ctx, "Refused email", svc.refusalDetails(reason, err)...)
	_ = svc.IncrementRefusedEmails(ctx, 1, reason)
}

// refusalDetails returns what is logged of a message that is refused, as arguments of the logger.
func (svc *Service) refusalDetails(reason string, err error) (args []any) {
	args = []any{"reason", reason}
	if err != nil {
		args = append(args, "cause", malformedCause(err))
		if svc.Deployment() == connector.LOCAL || svc.Deployment() == connector.TESTING {
			// The error quotes the header at fault, which can hold a credential
			args = append(args, "error", err)
		}
	}
	return args
}

// malformedCause names what the parser could not parse, such as a header, from a fixed set of names that hold nothing
// of the message.
func malformedCause(err error) string {
	text := err.Error()
	for _, known := range []struct{ phrase, cause string }{
		{"cannot read message: ", "header section"},
		{"cannot parse Content-Type: ", "Content-Type"},
		{"cannot parse Content-Disposition: ", "Content-Disposition"},
		{"unknown Content-Transfer-Encoding", "Content-Transfer-Encoding"},
		{"cannot decode Content-ID header", "Content-ID"},
		{"cannot lookup encoding", "charset"},
		{"illegal base64 data", "base64"},
		{"cannot decode quoted-printable", "quoted-printable"},
		{"cannot read part: ", "part"},
	} {
		if strings.Contains(text, known.phrase) {
			return known.cause
		}
	}
	return "other"
}

// parseMessage parses the message. It returns nil for one that is refused, which exceeds the limits on its structure or
// is malformed.
func (svc *Service) parseMessage(ctx context.Context, data []byte) *letters.Email {
	exceeded := svc.exceededLimit(data)
	if exceeded != "" {
		svc.recordRefusal(ctx, exceeded, nil)
		return nil
	}
	email, err := emailParser.Parse(bytes.NewReader(data))
	if err != nil {
		svc.recordRefusal(ctx, "malformed", err)
		return nil
	}
	normalizeEmail(&email)
	return &email
}

// deliver fires OnIncomingEmail, and returns an error with a 500 status if a sink fails, whatever the sink returned, or
// does not respond within the TimeBudget.
func (svc *Service) deliver(ctx context.Context, email *smtpingressapi.Email) (err error) {
	svc.LogInfo(
		ctx,
		"Received email",
		"messageID", utils.TruncateString(string(email.Headers.MessageID), 512),
		"date", email.Headers.Date.UTC(),
	)
	opt := pub.Timeout(svc.TimeBudget())
	for i := range smtpingressapi.NewMulticastTrigger(svc).WithOptions(opt).OnIncomingEmail(ctx, email) {
		sinkErr := i.Get()
		if sinkErr != nil {
			svc.LogError(ctx, "Handling incoming email", "error", sinkErr)
			err = errors.New("dispatching email: %w", sinkErr, http.StatusInternalServerError)
		}
	}
	return err
}

// meterMessage records the duration of processing a message and its size.
func (svc *Service) meterMessage(ctx context.Context, port string, startTime time.Time, size int, failed bool) {
	errLabel := "OK"
	if failed {
		errLabel = "ERROR"
	}
	labels := []any{"port", port, "name", "ProcessEnvelope", "type", "ingress", "error", errLabel}
	_ = svc.RecordHistogram(ctx, "microbus_server_request_duration_seconds", time.Since(startTime).Seconds(), labels...)
	_ = svc.RecordHistogram(ctx, "microbus_server_response_body_bytes", float64(size), labels...)
}
