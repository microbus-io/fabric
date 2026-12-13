# smtp.ingress.core

## Design Rationale

### The SMTP server is `emersion/go-smtp`

The ingress serves SMTP with [go-smtp](https://github.com/emersion/go-smtp). Do not replace it with go-guerrilla: its
original repository has had no release since 2019, and its fork releases rarely, leaving fixes on its `master` untagged.
Two of its defects would reach the ingress: its `Start` can panic with "send on closed channel" when a port is in use,
on a goroutine nothing can recover, crashing the process; and it keeps processors in a process-wide registry, so two
SMTP ingresses in one process hand their mail to whichever registered last. Its shared canned replies also race on first
use. go-smtp releases regularly and has none of these shapes: the microservice opens the listener, each server has its
own backend, and replies are written per connection.

### The microservice opens the listeners

`Ports` lists the ports, in the HTTP ingress's syntax, and each gets a go-smtp server of its own. `startServer` listens
on each port itself and hands the listener to `Server.Serve`, so a port in use is an error of `net.Listen`, returned
from `OnStartup` or from the config callback that changed the ports, and the process lives on
(`TestSMTPIngress_PortInUseAtStartup`, `TestSMTPIngress_OnChangedPorts`). A port that cannot start does not keep the
others from starting. `Serve` runs on a goroutine of its own rather than one launched with `svc.Go`, which shutdown
drains and cancels before `OnShutdown`, while the server must accept mail until `OnShutdown` stops it. `stop` waits for
that goroutine.

The limits are the microservice's, whatever the number of ports, but for rounding. `MaxClients` is divided evenly among
the ports, rounded down and at least one per port, each listener wrapped in `netutil.LimitListener` with its share: a
connection beyond it waits in the listen backlog until one closes, rather than being refused. `Workers` limits the
messages processed at once, and `MemoryLimit` the memory they hold, both counted by the microservice for every port, so
a slow `OnIncomingEmail` handler holds back the parsing of more messages, not their reception. A message takes at most
100 recipients (`MaxRecipients`, the minimum RFC 5321 asks a server to accept), since the session and go-smtp hold every
recipient in memory, and a client can keep a transaction open by sending a command now and then.

### The messages being received share a memory budget

`Data` holds a whole message in memory until its handlers are done, and the client is not authenticated, so without a
bound, `MaxClients` connections could hold `MaxSize` each. `MemoryLimit` bounds the bytes of all the messages being
received together: `Data` reserves each chunk as it reads it, and refuses a message that does not fit with a transient
`452 4.3.1`, which its sender retries later, and `Mail` refuses one whose declared `SIZE` does not fit in what remains,
before any data is sent. A flood of messages then delays mail rather than exhaust memory, which for SMTP is the outcome
that matters, since senders retry for days. The budget counts the bytes received, not the capacity of the buffer that
`io.ReadAll` grows to hold them, which can be up to twice as large, nor what parsing them takes, which the limits on
the structure of a message bound. It does not stop a client from keeping the budget full: that takes limits at the
network's edge. Limits by client IP were considered and dropped, since a distributed attack circumvents them.

### One deadline bounds a silence, another the message

`trackedConn.Read` gives each read a deadline of 30 seconds, so a client that goes silent is dropped, and a slow one
that keeps sending is served. Do not set go-smtp's `ReadTimeout` in its place: go-smtp sets its deadline only when it
reads a command, so a whole message would have to arrive within it, and one of 10 MB would need 2.8 Mbit/s.

The `ReadTimeout` config bounds the whole message instead, since a client that trickles its message would otherwise hold
its share of `MemoryLimit` for days. It is a timer that closes the connection, rather than a check in the reader of the
data, because that reader does not run when no data arrives: between the chunks of a `BDAT` transfer, a client can send
a `NOOP` now and then for as long as it likes. The sender sees the connection drop without a reply, which has it retry.
Time spent before the transfer does not count (`TestSMTPIngress_ReadTimeout`).

When `Data` refuses a message before its end, go-smtp reads and discards the rest before it replies, so the timer runs
until the next write to the client. It runs on only for a refusal: when the client cancels a `BDAT` transfer with a
`RSET`, there is nothing to discard, and the reply may be written before `Data` returns, which would leave the timer to
close a connection that is idle or at its next message. Do not stop it in the session's `Reset` instead: for a `BDAT`
transfer, go-smtp calls `Reset` while `Data` may still be running on another goroutine.

Neither keeps a client from holding a connection open, which takes only a command every 30 seconds. `MaxClients` bounds
those.

A read that fails closes the connection. Left open, it would have go-smtp answer a `BDAT` chunk that stalled with a
permanent `554` that carries the text of the error, the server's internal address included, and the sender would bounce
a message that a retry could deliver (`TestSMTPIngress_StalledChunkIsNotRefused`). After a stalled `DATA`, go-smtp would
go on to read the rest of the message as commands. The cost is that a client that goes silent is disconnected without
go-smtp's `421`.

### A line is limited, and its sender gets the reply

go-smtp applies one limit to the lines of `DATA` and to commands, and its default of 2,000 bytes refuses the HTML that
some software writes on one line. `MaxLineLength` raises it. It does not apply within a `BDAT` chunk, where go-smtp
lifts its limit, and needs no equivalent there: the lines of a message are bounded by `MaxSize`, and the limit is there
for the commands. It cannot be lifted, since `MemoryLimit` does not count a command line, which every client could
otherwise grow without end.

Past the limit, go-smtp reads nothing more, and closes the connection after the reply. Closing a connection whose client
is still sending resets it, and the client loses the reply: it sees a broken pipe and retries for days a message that
can never be accepted. `Data` therefore discards what the client sends, until it has been silent for a second, before it
returns the `554`. It reads the raw connection, beneath TLS, as nothing reads the TLS stream after.

### The structure of a message is checked before it is parsed

`letters` bounds neither the parts of a message nor how deep they nest, and its cost grows with the square of both: 1 MB
of one-letter parts takes it 5.5 seconds, and 0.3 MB of 5,000 nested multiparts 2.4. The client can disconnect at once
while its message holds a worker. Each nested level is also a recursive call, and a stack that passes Go's limit of 1 GB
ends the process, which no `recover` catches; `MaxNesting` is capped at 1,000 for that reason. `exceededLimit` therefore
walks the parts first and stops at the first one past `MaxParts` or `MaxNesting`. `MaxHeaderSize` bounds the header
section, of which 10 MB takes some 175 MB to parse.

The walk must see a message as `letters` does, or a message can pass it and still be costly to parse:

- It uses the same `mime/multipart` reader, and descends into at least every part that `letters` descends into.
- It reads the message with the delivery header prepended. A message that starts with a space continues that header, and
  is malformed without it.

Do not replace the walk with a count of `multipart/` in the data: a message that forwards 60 ordinary ones as
attachments holds it 121 times, with one level of nesting. Nor with the filters of `letters`, which are not called for a
multipart, and cannot end the parse.

The defaults are far above ordinary mail, and an application that receives more raises them. They are read for each
message, so a change needs no restart of the server.

### A config change does not outlive the shutdown

The config callbacks update the servers under `mux`, and `OnShutdown` takes `mux` and marks them stopped, so a callback
that runs after it returns without starting a server that nothing would stop. The connector cancels a refresh before
`OnShutdown`, but a callback that does not return once its context is cancelled can outlast the drain
(`TestSMTPIngress_RestartAgainstShutdown`).

### A server that fails to start is retried by the connector, not by a loop

A port that a config change cannot start is left without a server, and the callback returns the error. The connector
calls a failed callback again at the next refresh, which the configurator sends within minutes of a failed one, and that
is the retry: the ingress does not run a background retry, as the HTTP ingress does for its listeners. Mail is delivered
by servers that retry for days, so minutes without a listener cost a delay, not a message.

### Each server has its own backend

Every server gets a `backend` of its own, whose sessions call back into the `Service` that created them. Nothing is
registered process-wide, so two SMTP ingresses in one process, or two tests, keep their mail apart, and the package's
tests run in parallel (`TestSMTPIngress_TwoIngressesInOneProcess`).

### A config change replaces only the servers it affects

Replacing a server cuts off its connections, so `updateServers` compares the settings that each server was started with
to those the configs call for, and leaves a server whose settings are the same. The retry of a port that cannot start
depends on it: the connector repeats it within minutes for as long as the port fails, and would otherwise disconnect the
healthy ports each time (`TestSMTPIngress_FailedPortLeavesOthers`). A change to `Ports` that changes how many there are
does replace every server, unless each port's share of `MaxClients` stays the same. Configs that are not settings of a
server, such as `MaxParts`, are read for each message and need no callback.

The messages being processed run on when their server is stopped. The worker slots and the count of the memory held
therefore belong to the `Service`, and outlive the servers, or each change would allow `Workers` more messages at once.
A change to `Workers` resizes the same slots: those that are taken beyond a lower number are retired as they are
released, and no server is replaced (`TestSMTPIngress_ResizeWorkers`). A message that waits for a slot when its
connection is closed is dropped at once and releases its memory, since its sender retries it, and the ingress may be
disabled by then (`TestSMTPIngress_OnChangedWorkers`).

### Stopping closes every connection at once

`stop` closes the listener that the microservice owns, so nothing new is accepted even when `Serve` has not yet
registered it, which it does only once its goroutine runs, and then closes every connection with `Server.Close`
(`TestSMTPIngress_IdleClientDoesNotHoldStop`, `TestSMTPIngress_ShutdownClosesIdleConnection`). go-smtp registers a
connection on the goroutine that serves it, after `Accept` returns it, so `Server.Close` can miss one it accepted just
before. Each connection therefore has a context beneath the listener's, whose end closes it, so closing the
`trackingListener` closes them all, including any that an `Accept` in progress returns after. `stop` does so before
`Server.Close`, since closing a TLS connection sends a `close_notify` with a write deadline of 5 seconds, which a client
that stopped reading would make `Server.Close` wait out, one connection at a time; on a closed raw connection, the write
fails at once. Each read from a connection, and each reply written to it, is bounded by 30 seconds.

The tradeoff is a message in progress at a stop, on shutdown or on a config change. Its connection is closed before its
reply, so the sender retries it, and if the handlers had already received it, they receive it again. They must tolerate
that anyway, since a handler that fails has the sender retry the message to every handler. A stop that waits for
messages in progress is not worth its machinery: it takes a count of the messages from `DATA` until go-smtp calls the
session's `Reset` after the reply, a flag that refuses new messages while stopping, and a grace period carved out of the
shutdown budget, each with races of its own, to save a duplicate that the handlers tolerate. Waiting for every
connection, as `Server.Shutdown` does, is not an option either: any client can hold a connection open indefinitely by
sending a command now and then, and the wait would spend the shutdown budget of every microservice shut down after the
ingress. Once `Server.Shutdown` has begun, `Server.Close` does not close connections either.

### `MaxSize` is the limit, including 0

`MaxSize` is the largest message accepted, in megabytes, and its default is 10. A message of exactly that size is
accepted, and a larger one is refused with go-smtp's `552 5.3.4` as it streams in. go-smtp refuses a message of exactly
its `MaxMessageBytes`: once the allowance is used up, its next read fails before it looks for the end of the data. The
server is therefore given one byte more than `MaxSize`, so `SIZE` is advertised one byte high. That also keeps a
`MaxSize` of 0 from reaching go-smtp as 0, which it reads as no limit; the session enforces 0 itself, by refusing `MAIL
FROM` with the same `552`, before any data is read. go-smtp checks a `BDAT` transfer against its own limit only, the one
byte higher, so the session also refuses data longer than `MaxSize` with the same `552`.

A `MemoryLimit` below `MaxSize` takes its place, since a message larger than all of the memory can never fit: it gets
the `552` and the smaller `SIZE` is advertised, rather than a `452` that has its sender retry for days. The `452` is for
a message that the others being received leave no room for.

### The message gets the headers of its delivery

Before the message is parsed, the session prepends `Delivered-To` and `Received` headers, as RFC 5321 asks of a server
that accepts a message. `Delivered-To` is the user of the first recipient at the server's host name. `Received` names
the client's address, the first recipient's domain, the protocol and the time. It carries no `id`, and the protocol is
`ESMTP`, or `ESMTPS` over TLS, even for a client that greeted with `HELO`, since go-smtp does not tell the session which
greeting it got. The log and span record neither header, nor any other.

go-smtp removes the quotes of a recipient's local part, so `"sales@east"@example.org` reaches the session with two `@`.
`deliveryHeader` splits it at the last one, and quotes the local part again, or a handler would read another address in
`Delivered-To`. `Rcpt` refuses a recipient with a control character, which go-smtp accepts within the quotes.

go-smtp advertises `CHUNKING` and accepts `BDAT`, and it cannot be turned off. The session
sees the same data either way, and the size limit applies to both. go-smtp does not check that a chunk arrived whole:
when the client goes away within the last chunk, the session sees the data end as if it were complete. The listener
therefore wraps each connection in a `trackedConn`, which closes it when a read fails, and the session refuses data that
ended after its connection closed with the transient `451` rather than deliver a truncated message
(`TestSMTPIngress_Chunking`). The plain `DATA` transfer needs no such check, since its reader reports a missing
terminator as an error.

The check sees the raw connection, so it misses a client that ends its TLS session in order, with a `close_notify`,
within the last chunk: the TLS stream ends without a failed read underneath. That gap is accepted. Only the client
chooses to close its own session in order, it can shorten only its own message, which it could have sent short anyway,
and a network failure or a crashed client still fails the raw read. Closing it would take go-smtp checking that a
chunk arrived whole, which is a fix for go-smtp itself.

### Address headers need not be well-formed

`letters` refuses the whole message for one address that it cannot parse, and real senders write such addresses: a
display name that holds an unquoted `@`, `root`, or `undisclosed-recipients` without its `:;`. The parsers in
`address.go` take over only when those of `letters` fail, and parse the entries of the list one by one. An entry that
ends with an address in angle brackets keeps it, and any other that is malformed becomes a name with an empty address,
so a handler must not assume that `From` holds one. `letters` offers no such option for the headers of the parts, so a
malformed `Content-Type` or an unknown charset still has the message refused.

### What the parser leaves is corrected before the handlers see it

`normalizeEmail` corrects two things that `letters` gets wrong. It trims the last `\n` of a body before it turns CRLF
into LF, so a message with CRLF line ends, as go-smtp passes them on, would reach the handlers with a stray `\r` at the
end of its text. And it accepts a `Date` that JSON cannot encode, such as one with an offset of `+2400`, with which
`OnIncomingEmail` fails before it reaches any handler. That would count as a failure of a handler, so any client could
set off the retry, the error in the log and the forced trace. Such a date is left zero, as `letters` leaves one it
cannot parse (`TestSMTPIngress_EmailAsDelivered`).

### Certificates come from `httpx.CertStore`

`STARTTLS` serves certificates from an `httpx.CertStore` over the working directory, as the HTTP ingress does, and the
store's `CLAUDE.md` in `httpx` explains its rules: matching by SAN, a per-port default, the server-wide `cert.pem`, and
a reload within a minute of a change to the files, so a renewed certificate is served without a restart
(`TestSMTPIngress_StartTLS`). The store is created in `OnStartup` and outlives the restarts of the server on a config
change. Its `Watch` runs on a goroutine of its own, which `OnShutdown` cancels and waits for, for as long as its context
allows: a scan observes the cancellation only once it completes, and a read of a stalled network filesystem would
otherwise hold up the shutdown.

A port offers `STARTTLS` only when `Ports` marks it `tls`, since go-smtp advertises it whenever the server has a TLS
config. A `tls` port that the store holds no certificate for (`CertStore.ServesPort`) does not start, rather than
advertise `STARTTLS` and fail every handshake (`TestSMTPIngress_TLSPortWithoutCertificate`). The certificate must be one
that a client without SNI is served, named for the port or the server-wide default: many senders send no SNI, Postfix
and Exim among them, and a certificate matched only by its SAN fails their handshakes
(`TestSMTPIngress_TLSPortWithOnlySANCertificate`). The ingress reads no certificate file names itself; the naming
convention belongs to the store. A `tls` port whose certificate is added later starts at the next config change or
retry, which refreshes the store before it takes `mux`.

### Replies say whether to retry, never why

The session's reply tells the sending server one thing: whether to retry. A message that cannot be parsed gets a
permanent `554 5.6.0`, as does one whose lines or structure exceed the limits, since a retry would fail the same way.
Any other failure, an error from an `OnIncomingEmail` handler or a recovered panic, gets a transient `451 4.3.0`, so the
sender keeps the message and tries again later. A permanent reply to a temporary failure would make the sender bounce
mail that a retry could deliver, and a handler that failed tells nothing about whether the failure lasts. The reply
texts are fixed and carry no internal detail; the error goes to the log and the span. A message that cannot be parsed is
the sender's to choose, so it is only logged, at the info level, and counted: it neither marks the span as failed nor
forces the trace, a broadcast to every microservice that any client on the internet could otherwise set off with each
message. A handler's failure does both, and gets the `451` whatever status the handler returned. `Data` returns only an
`*smtp.SMTPError` or nil, because go-smtp builds a `554` that carries the error's text from any other error.

The sender learns only that its message is refused, so `recordRefusal` tells the operator why: a log line and the
`RefusedEmails` counter carry the reason, which for a limit is the config to raise, in snake_case, such as `max_parts`.
For a malformed message, the log also names what could not be parsed, such as `Content-Type`. The errors of `letters`
quote the value at fault, which can hold a credential, so `malformedCause` picks the name from a fixed set, and the
error itself is logged in `LOCAL` and `TESTING` deployments only. The reason is one of a fixed set, so that a sender
cannot add series to the metric.

No replies at all is not a failure: an event without subscribers completes with no responses, which can simply mean
there are no consumers, so the message is accepted with `250`.

Retrying after a handler failed re-delivers the message to every handler, including those that already succeeded, so
handlers must tolerate duplicates.

### Errors of the SMTP server are warnings

go-smtp reports what goes wrong outside a session's handlers to its `ErrorLog`, such as an error reading from a
connection, or a panic it recovered, after which it answers `421`. A failed `STARTTLS` handshake is answered but not
reported. `errorLog` logs each as a warning: the ingress faces the internet, where scanners cause most of them, and a
logged error is what alerts watch.
