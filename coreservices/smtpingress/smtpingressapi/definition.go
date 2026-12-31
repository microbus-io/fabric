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

package smtpingressapi

import (
	"time"

	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "smtp.ingress.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "SMTPIngress"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 198

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The SMTP ingress microservice listens for incoming emails and fires corresponding events.`

/*
Ports is a comma-separated list of the TCP ports on which the ingress listens for email, 25 by default. Each is a plain
number, listed once. A port followed by " tls", e.g. "25, 587 tls", lets clients encrypt the connection with STARTTLS,
but does not require it.

A port that is marked "tls" does not start without a default certificate, which is a pair of files in the working
directory: either one named for the port, such as 587-cert.pem and 587-key.pem, or cert.pem and key.pem, for all ports.

The ingress fails to start if it cannot listen on one of the ports. If the config changes while the ingress is running,
the other ports start, and the ingress keeps trying those that failed.
*/
var Ports = define.Config{ // MARKER: Ports
	Name:     "Ports",
	Value:    PortsStr(""),
	Default:  "25",
	Callback: true,
}

/*
Enabled determines whether the ingress accepts email. It is on by default. Turning it off closes all connections,
including those of messages in progress, which their senders send again later.
*/
var Enabled = define.Config{ // MARKER: Enabled
	Name:       "Enabled",
	Value:      bool(false),
	Default:    "true",
	Validation: "bool",
	Callback:   true,
}

/*
MaxSize is the size of the largest message that is accepted, in megabytes, up to 1024 and 10 by default. A larger
message is refused for good, and 0 refuses every message. If the MemoryLimit is lower, it applies instead.
*/
var MaxSize = define.Config{ // MARKER: MaxSize
	Name:       "MaxSize",
	Value:      int(0),
	Default:    "10",
	Validation: "int [0,1024]",
	Callback:   true,
}

/*
MaxClients is the most client connections that can be open at the same time, from 1 to 1024, and 128 by default. They
are divided evenly among the ports, rounded down, with at least one for each port. Once a port has its share, further
clients wait until one of its connections closes.
*/
var MaxClients = define.Config{ // MARKER: MaxClients
	Name:       "MaxClients",
	Value:      int(0),
	Default:    "128",
	Validation: "int [1,1024]",
	Callback:   true,
}

/*
Workers is the most messages that are processed at the same time, across all ports, from 1 to 1024, and 32 by default.
Processing a message includes waiting for the sinks of OnIncomingEmail. A message that arrives while all workers are
busy waits for one.
*/
var Workers = define.Config{ // MARKER: Workers
	Name:       "Workers",
	Value:      int(0),
	Default:    "32",
	Validation: "int [1,1024]",
	Callback:   true,
}

/*
MemoryLimit is the memory capacity used to hold the messages that are being received or processed, in megabytes, at
least 1 and 256 by default. A message that does not fit in what remains of it is refused with a transient 452, and its
sender retries it later. A message that is larger than all of it is refused for good, whatever the MaxSize. Only the
size of the messages as they arrive is counted, and parsing them takes more memory.
*/
var MemoryLimit = define.Config{ // MARKER: MemoryLimit
	Name:       "MemoryLimit",
	Value:      int(0),
	Default:    "256",
	Validation: "int [1,]",
	Callback:   true,
}

/*
MaxHeaderSize is the maximum size of the header section of a message, in kilobytes, at least 1 and 100 by default. A
message with a larger one is refused for good.
*/
var MaxHeaderSize = define.Config{ // MARKER: MaxHeaderSize
	Name:       "MaxHeaderSize",
	Value:      int(0),
	Default:    "100",
	Validation: "int [1,]",
}

/*
MaxParts is the maximum number of MIME parts of a message, at least 1 and 100 by default. It counts the texts of the
message, its attachments, and the multiparts that group them, other than the outermost. A message attached to another
counts as one part, whatever it holds. A message with more parts is refused for good.
*/
var MaxParts = define.Config{ // MARKER: MaxParts
	Name:       "MaxParts",
	Value:      int(0),
	Default:    "100",
	Validation: "int [1,]",
}

/*
MaxNesting is the maximum depth to which the multiparts of a message may nest, from 1 to 1000, and 10 by default. A
value of 1 allows a multipart that holds no other. A message that nests deeper is refused for good.
*/
var MaxNesting = define.Config{ // MARKER: MaxNesting
	Name:       "MaxNesting",
	Value:      int(0),
	Default:    "10",
	Validation: "int [1,1000]",
}

/*
ReadTimeout is the most time that receiving a message may take, from the start of its transfer, from 1 second to 24
hours, and 5 minutes by default. The connection of a message that takes longer is closed, and its sender retries it. A
client that sends nothing for 30 seconds is disconnected regardless.
*/
var ReadTimeout = define.Config{ // MARKER: ReadTimeout
	Name:       "ReadTimeout",
	Value:      time.Duration(0),
	Default:    "5m",
	Validation: "dur [1s,24h]",
}

/*
TimeBudget is the most time that the sinks of OnIncomingEmail may take to process a message, once it has been received,
from 1 second to 10 minutes, and 20 seconds by default. When it runs out, the sender is told to try again later, and the
sinks get the message again when it does. A message holds one of the Workers until its sinks are done. A sender is
expected to wait 10 minutes for the reply, and one that gives up sooner sends the message again.
*/
var TimeBudget = define.Config{ // MARKER: TimeBudget
	Name:       "TimeBudget",
	Value:      time.Duration(0),
	Default:    "20s",
	Validation: "dur [1s,10m]",
}

/*
MaxLineLength is the maximum length of a line, whether of a command or of a message sent with DATA, in kilobytes, at
least 10 and 100 by default. A message with a longer line is refused for good. The limit does not apply to a message
sent in chunks with BDAT, whose lines are limited only by the size of the message.
*/
var MaxLineLength = define.Config{ // MARKER: MaxLineLength
	Name:       "MaxLineLength",
	Value:      int(0),
	Default:    "100",
	Validation: "int [10,]",
	Callback:   true,
}

/*
RefusedEmails counts the messages that are refused for good because of what they hold. The label reason is malformed for
a message that cannot be parsed, or else names the config whose limit the message exceeds: max_line_length,
max_header_size, max_parts or max_nesting. A message over the MaxSize is not counted.
*/
var RefusedEmails = define.Metric{ // MARKER: RefusedEmails
	Name:     "RefusedEmails",
	Kind:     define.Counter,
	Value:    int(0),
	Labels:   []string{"reason"},
	OTelName: "microbus_smtp_refused_emails",
}

/*
OnIncomingEmail is triggered when an email message is received.

If a sink returns an error, or does not respond within the TimeBudget config, the sender is told to try again later. The
message is then delivered again, to every sink, including those that succeeded. A sink must therefore tolerate getting a
message twice. To refuse a message for good, a sink logs it and returns no error.

The Envelope of the email has the addresses that the message is sent from and to, which its headers need not agree with.
Any client can name any address, so do not take the sender for verified.

An address in the headers that is malformed, such as "undisclosed-recipients", has its text as the Name and an empty
Address. A date that is missing or malformed is the zero time.
*/
var OnIncomingEmail = define.OutboundEvent{ // MARKER: OnIncomingEmail
	Name: "OnIncomingEmail",
	Host: Hostname, Method: "POST", Route: ":417/on-incoming-email",
	In: OnIncomingEmailIn{}, Out: OnIncomingEmailOut{},
}

// OnIncomingEmailIn are the input arguments of OnIncomingEmail.
type OnIncomingEmailIn struct { // MARKER: OnIncomingEmail
	Email *Email `json:"email,omitzero"`
}

// OnIncomingEmailOut are the output arguments of OnIncomingEmail.
type OnIncomingEmailOut struct { // MARKER: OnIncomingEmail
}
