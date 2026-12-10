# smtp.ingress.core

## Design Rationale

### The SMTP server is `emersion/go-smtp`

The ingress serves SMTP with [go-smtp](https://github.com/emersion/go-smtp), which replaced go-guerrilla. go-guerrilla's
original repository has had no release since 2019, and the fork the ingress used released rarely, leaving fixes on its
`master` untagged. Two of its defects reached the ingress: its `Start` could panic with "send on closed channel" when a
port was in use, on a goroutine nothing could recover, crashing the process; and it kept processors in a process-wide
registry, so two SMTP ingresses in one process handed their mail to whichever registered last. Its shared canned
replies also raced on first use. go-smtp releases regularly and has none of these shapes: the microservice opens the
listener, each server has its own backend, and replies are written per connection.

### The microservice opens the listener

`startServer` listens on the port itself and hands the listener to `Server.Serve`, so a port in use is an error of
`net.Listen`, returned from `OnStartup` or from the config callback that changed the port, and the process lives on
(`TestSMTPIngress_PortInUseAtStartup`, `TestSMTPIngress_OnChangedPort`). `Serve` runs on a goroutine of its own rather
than one launched with `svc.Go`, which shutdown drains and cancels before `OnShutdown`, while the server must accept
mail until `OnShutdown` stops it. `stopServer` waits for that goroutine.

`MaxClients` wraps the listener in `netutil.LimitListener`: a connection beyond the limit waits in the listen backlog
until one closes, rather than being refused, much as go-guerrilla's client pool held it after accepting it. `Workers`
limits the messages processed at once with a channel of that size per server, so a slow `OnIncomingEmail` handler
holds back the parsing of more messages, not their reception. A message takes at most 100 recipients
(`MaxRecipients`, the minimum RFC 5321 asks a server to accept, and go-guerrilla's limit), since the session and
go-smtp hold every recipient in memory, and the read deadline resets with each command.

### The messages being received share a memory budget

`Data` holds a whole message in memory until its handlers are done, and the client is not authenticated, so without a
bound, `MaxClients` connections could hold `MaxSize` each. `MemoryLimit` bounds the bytes of all the messages being
received together: `Data` reserves each chunk as it reads it, and refuses a message that does not fit with a transient
`452 4.3.1`, which its sender retries later, and `Mail` refuses one whose declared `SIZE` does not fit in what remains,
before any data is sent. An attack then delays mail rather than exhaust memory, which for SMTP is the outcome that
matters, since senders retry for days. The budget counts the bytes received, not the capacity of the buffer that
`io.ReadAll` grows to hold them, which can be up to twice as large. It does not stop a client from keeping the budget
full: that takes limits at the network's edge. Limits by client IP were considered and dropped, since a distributed
attack circumvents them.

### A restart does not outlive the shutdown

The config callbacks restart the server under `mux`, and `OnShutdown` takes `mux` and marks the server stopped, so a
callback that runs after it returns without starting a server that nothing would stop. The connector cancels a refresh
before `OnShutdown`, but a callback that does not return once its context is cancelled can outlast the drain
(`TestSMTPIngress_RestartAgainstShutdown`).

### A server that fails to start is retried by the connector, not by a loop

A config change that restarts the server onto a port in use leaves the SMTP ingress without a server, and the callback
returns the error. The connector calls a failed callback again at the next refresh, which the configurator sends
within 5 minutes of a failed one, and that is the retry: the ingress does not run a background retry, as the HTTP
ingress does for its listeners. Mail is delivered by servers that retry for days, so minutes without a listener cost
a delay, not a message.

### Each server has its own backend

A config change restarts the server, and every server gets a new `backend`, holding its worker slots and size limit,
whose sessions call back into the `Service` that created them. Nothing is registered process-wide, so two SMTP ingresses
in one process, or two tests, keep their mail apart, and the package's tests run in parallel
(`TestSMTPIngress_TwoIngressesInOneProcess`).

### Stopping closes every connection at once

`stopServer` closes the listener that the microservice owns, so nothing new is accepted even when `Serve` has not yet
registered it, which it does only once its goroutine runs, and then closes every connection with `Server.Close`
(`TestSMTPIngress_IdleClientDoesNotHoldStop`, `TestSMTPIngress_ShutdownClosesIdleConnection`). go-smtp registers a
connection on the goroutine that serves it, after `Accept` returns it, so `Server.Close` can miss one it accepted just
before. The listener therefore keeps the connections it returned that are still open, and `stopServer` closes them too,
including any that an `Accept` in progress returns after. It closes them before `Server.Close`, since closing a TLS
connection sends a `close_notify` with a write deadline of 5 seconds, which a client that stopped reading would make
`Server.Close` wait out, one connection at a time; on a closed raw connection, the write fails at once. Reads and
writes of a connection are bounded by 30 seconds.

The tradeoff is a message in progress at a stop, on shutdown or on a config change. Its connection is closed before
its reply, so the sender retries it, and if the handlers had already received it, they receive it again. They must
tolerate that anyway, since a handler that fails has the sender retry the message to every handler. A stop that waited
for messages in progress was built and removed: it took a count of the messages from `DATA` until go-smtp called the
session's `Reset` after the reply, a flag that refused new messages while stopping, and a grace period carved out of
the shutdown budget, and each review of it found another window, for a duplicate that the handlers tolerate. Waiting
for every connection, as `Server.Shutdown` does, is not an option either: any client can hold a connection open
indefinitely by sending a command now and then, and the wait would spend the shutdown budget of every microservice
shut down after the ingress. Once `Server.Shutdown` has begun, `Server.Close` does not close connections either.

### `MaxSize` is the limit, including 0

`MaxSize` is the largest message accepted, in megabytes, and its default is 10. A message of exactly that size is
accepted, and a larger one is refused with go-smtp's `552 5.3.4` as it streams in. go-smtp refuses a message of
exactly its `MaxMessageBytes`: once the allowance is used up, its next read fails before it looks for the end of the
data. The server is therefore given one byte more than `MaxSize`, so `SIZE` is advertised one byte high. That also
keeps a `MaxSize` of 0 from reaching go-smtp as 0, which it reads as no limit; the session enforces 0 itself, by
refusing `MAIL FROM` with the same `552`, before any data is read. go-smtp checks a `BDAT` transfer against its own
limit only, the one byte higher, so the session also refuses data longer than `MaxSize` with the same `552`.

### The message gets the headers of its delivery

Before the message is parsed, the session prepends `Delivered-To` and `Received` headers, as RFC 5321 asks of a
server that accepts a message, and in the form go-guerrilla's `Header` processor wrote them, so `OnIncomingEmail`
handlers see much the same headers. `Delivered-To` is the user of the first recipient at the server's host name.
`Received` names the client's address, the first recipient's domain, the protocol and the time. Two details differ:
`Received` carries no `id`, and the protocol is `ESMTP`, or `ESMTPS` over TLS, even for a client that greeted with
`HELO`, which go-guerrilla wrote as `SMTP`, since go-smtp does not tell the session which greeting it got. The log and
span record neither header, nor any other.

go-smtp advertises `CHUNKING` and accepts `BDAT`, which go-guerrilla did not, and it cannot be turned off. The session
sees the same data either way, and the size limit applies to both. go-smtp does not check that a chunk arrived whole:
when the client goes away within the last chunk, the session sees the data end as if it were complete. The listener
therefore wraps each connection in a `trackedConn`, which records that a read failed, and the session refuses data that
ended after its connection failed with the transient `451` rather than deliver a truncated message
(`TestSMTPIngress_Chunking`). The plain `DATA` transfer needs no such check, since its reader reports a missing
terminator as an error.

The check sees the raw connection, so it misses a client that ends its TLS session in order, with a `close_notify`,
within the last chunk: the TLS stream ends without a failed read underneath. That gap is accepted. Only the client
chooses to close its own session in order, it can shorten only its own message, which it could have sent short anyway,
and a network failure or a crashed client still fails the raw read. Closing it would take go-smtp checking that a
chunk arrived whole, which is a fix for go-smtp itself.

### Certificates come from `httpx.CertStore`

`STARTTLS` serves certificates from an `httpx.CertStore` over the working directory, as the HTTP ingress does, and the
store's `CLAUDE.md` in `httpx` explains its rules: matching by SAN, a per-port default, the server-wide `cert.pem`, and
a reload within a minute of a change to the files, so a renewed certificate is served without a restart
(`TestSMTPIngress_StartTLS`). The store is created in `OnStartup` and outlives the restarts of the server on a config
change. Its `Watch` runs on a goroutine of its own, which `OnShutdown` cancels and waits for, for as long as its context
allows: a scan observes the cancellation only once it completes, and a read of a stalled network filesystem would
otherwise hold up the shutdown. The watch closes a channel of its own when it returns, rather than signal a `WaitGroup`
that the next startup reuses: a wait that timed out may still be waiting when the microservice restarts in place, and
adding to a `WaitGroup` that is being waited on can panic.

Whether `STARTTLS` is offered at all is decided when the server starts, since go-smtp advertises it whenever the
server has a TLS config. It is offered when a pair named for the port is present, `{port}-cert.pem` and
`{port}-key.pem`, or the legacy `smtpingress-{port}-cert.pem` and `smtpingress-{port}-key.pem`, whose token the store
reads as the port, as the HTTP ingress decides for a bare port. A server-wide `cert.pem` alone does not turn it on, so a
deployment whose only certificate is for the HTTP ingress does not start offering `STARTTLS` on mail. A pair added
later takes effect at the next restart of the server, which refreshes the store before it takes `mux`, so that the
pair is in the store's index rather than waiting for the next poll.

Only a missing file counts as no pair. A file that cannot be checked, such as for a permission denied, counts as
present, so `STARTTLS` is offered and its handshakes fail, with the store's warning naming the file. The tradeoff is
that the problem shows only in those failed handshakes and the log, not in the startup: failing the start was built and
removed, since it added an error path to every restart for a misconfiguration that the store already reports, and
treating the file as absent would quietly serve mail without `STARTTLS`. A pair that is present but does not load is
likewise skipped by the store with a warning.

### Replies say whether to retry, never why

The session's reply tells the sending server one thing: whether to retry. A message that cannot be parsed gets a
permanent `554 5.6.0`, since a retry would fail the same way. Any other failure, an error from an `OnIncomingEmail`
handler or a recovered panic, gets a transient `451 4.3.0`, so the sender keeps the message and tries again later. A
permanent reply to a temporary failure would make the sender bounce mail that a retry could deliver, and a handler that
failed tells nothing about whether the failure lasts. The reply texts are fixed and carry no internal detail; the error
goes to the log and the span. A message that cannot be parsed is the sender's to choose, so it is only counted, with the
`ERROR` label of the request metrics: it neither marks the span as failed nor forces the trace, a broadcast to every
microservice that any client on the internet could otherwise set off with each message. A handler's failure does both,
and gets the `451` whatever status the handler returned. `Data` returns only an `*smtp.SMTPError` or nil, because
go-smtp builds a `554` that carries the error's text from any other error.

No replies at all is not a failure: an event without subscribers completes with no responses, which can simply mean
there are no consumers, so the message is accepted with `250`.

Retrying after a handler failed re-delivers the message to every handler, including those that already succeeded, so
handlers must tolerate duplicates.

### Errors of the SMTP server are warnings

go-smtp reports what goes wrong outside a session's handlers to its `ErrorLog`, such as an error reading from a
connection, or a panic it recovered, after which it answers `421`. A failed `STARTTLS` handshake is answered but not
reported. `errorLog` logs each as a warning: the ingress faces the internet, where scanners cause most of them, and a
logged error is what alerts watch.
