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
Ports is a comma-separated list of the TCP ports to listen to, each a plain number listed once. A port followed by
" tls", e.g. "25, 587 tls", offers STARTTLS using the certificates in the working directory, and does not start without
one. Defaults to 25.
*/
var Ports = define.Config{ // MARKER: Ports
	Name:     "Ports",
	Value:    PortsStr(""),
	Default:  "25",
	Callback: true,
}

// Enabled determines whether the email server is started.
var Enabled = define.Config{ // MARKER: Enabled
	Name:       "Enabled",
	Value:      bool(false),
	Default:    "true",
	Validation: "bool",
	Callback:   true,
}

// MaxSize is the maximum size of messages that will be accepted, in megabytes, and 0 refuses every message. Defaults
// to 10 megabytes.
var MaxSize = define.Config{ // MARKER: MaxSize
	Name:       "MaxSize",
	Value:      int(0),
	Default:    "10",
	Validation: "int [0,1024]",
	Callback:   true,
}

// MaxClients controls how many client connections can be opened in parallel, divided evenly among the ports, rounded
// down and at least one per port. Defaults to 128.
var MaxClients = define.Config{ // MARKER: MaxClients
	Name:       "MaxClients",
	Value:      int(0),
	Default:    "128",
	Validation: "int [1,1024]",
	Callback:   true,
}

// Workers controls how many messages are processed at once, across all ports. Defaults to 32.
var Workers = define.Config{ // MARKER: Workers
	Name:       "Workers",
	Value:      int(0),
	Default:    "32",
	Validation: "int [1,1024]",
	Callback:   true,
}

/*
MemoryLimit is the memory capacity used to hold the messages being received, in megabytes. A message that does not fit
in what remains of it is refused with a transient 452, which its sender retries later. No message larger than all of it
is accepted, whatever the MaxSize. Defaults to 256 megabytes.
*/
var MemoryLimit = define.Config{ // MARKER: MemoryLimit
	Name:       "MemoryLimit",
	Value:      int(0),
	Default:    "256",
	Validation: "int [1,]",
	Callback:   true,
}

/*
MaxHeaderSize is the maximum size of the header section of a message, in kilobytes. A message with a larger one is
refused for good. Defaults to 100 kilobytes.
*/
var MaxHeaderSize = define.Config{ // MARKER: MaxHeaderSize
	Name:       "MaxHeaderSize",
	Value:      int(0),
	Default:    "100",
	Validation: "int [1,]",
}

/*
MaxParts is the maximum number of MIME parts of a message, counting its texts, its attachments and the multiparts that
group them. A message attached to another counts as one part, whatever it holds. A message with more parts is refused
for good. Defaults to 100.
*/
var MaxParts = define.Config{ // MARKER: MaxParts
	Name:       "MaxParts",
	Value:      int(0),
	Default:    "100",
	Validation: "int [1,]",
}

/*
MaxNesting is the maximum depth to which the multiparts of a message may nest, where 1 allows a multipart that holds
no other. A message that nests deeper is refused for good. Defaults to 10.
*/
var MaxNesting = define.Config{ // MARKER: MaxNesting
	Name:       "MaxNesting",
	Value:      int(0),
	Default:    "10",
	Validation: "int [1,1000]",
}

/*
ReadTimeout specifies the timeout for fully reading a message, from the start of its transfer. The connection of a
message that takes longer is closed, and its sender retries it. A client that sends nothing for 30 seconds is
disconnected regardless. Defaults to 5 minutes.
*/
var ReadTimeout = define.Config{ // MARKER: ReadTimeout
	Name:       "ReadTimeout",
	Value:      time.Duration(0),
	Default:    "5m",
	Validation: "dur [1s,24h]",
}

/*
TimeBudget is the time that the sinks of OnIncomingEmail are given to process a message, after it has been read. When it
runs out, the sender is told to try again later. A message holds one of the Workers for as long. A sender is expected to
wait 10 minutes for the reply, and one that gives up sooner sends the message again. Defaults to 20 seconds.
*/
var TimeBudget = define.Config{ // MARKER: TimeBudget
	Name:       "TimeBudget",
	Value:      time.Duration(0),
	Default:    "20s",
	Validation: "dur [1s,10m]",
}

/*
MaxLineLength is the maximum length of a line, whether of a command or of a message sent with DATA, in kilobytes. A
message with a longer line is refused for good. It does not apply to a message sent in chunks with BDAT, whose lines
only the MaxSize limits. Defaults to 100 kilobytes.
*/
var MaxLineLength = define.Config{ // MARKER: MaxLineLength
	Name:       "MaxLineLength",
	Value:      int(0),
	Default:    "100",
	Validation: "int [10,]",
	Callback:   true,
}

/*
RefusedEmails counts the messages that are refused for good because of what they hold. The reason is malformed for a
message that cannot be parsed, or the config whose limit the message exceeds: max_line_length, max_header_size,
max_parts or max_nesting. A message over the MaxSize is not counted.
*/
var RefusedEmails = define.Metric{ // MARKER: RefusedEmails
	Name:     "RefusedEmails",
	Kind:     define.Counter,
	Value:    int(0),
	Labels:   []string{"reason"},
	OTelName: "microbus_smtp_refused_emails",
}

/*
OnIncomingEmail is triggered when a new email message is received. A sink that returns an error has the sender told
to try again later, so the sender delivers the message again, to every sink. Sinks must therefore tolerate a message
delivered twice, and a sink that refuses a message for good logs it and returns no error.
The Envelope of the email has the addresses that it is sent from and to, which its headers need not agree with. Any client can
name any address, so do not take the sender for verified.
An address in the headers of the email that is malformed, such as "undisclosed-recipients", has its text as the Name and
an empty Address.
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
