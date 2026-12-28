# smtp.ingress.core

## Design Rationale

### The SMTP server is `emersion/go-smtp`

Do not replace [go-smtp](https://github.com/emersion/go-smtp) with go-guerrilla: its original repository has had no
release since 2019, and its fork releases rarely. Its `Start` can panic when a port is in use, on a goroutine that
nothing can recover, which ends the process, and it keeps processors in a process-wide registry, so two SMTP ingresses
in one process hand their mail to whichever registered last (`TestSMTPIngress_TwoIngressesInOneProcess`).

The microservice opens the listeners itself, one per port, and hands each to a go-smtp server of its own, so a port in
use is an error returned from `OnStartup` or from a config callback, and does not keep the other ports from starting.
`Serve` runs on a plain goroutine rather than one of `svc.Go`, which shutdown cancels before `OnShutdown`, while mail
must be accepted until `OnShutdown` stops the servers.

### A config change replaces only the servers it affects

Replacing a server cuts off its connections, so `updateServers` leaves a server whose settings are what the configs call
for. The retry of a port that cannot start depends on it: the connector calls the failed callback again at each refresh,
within minutes, and would otherwise disconnect the healthy ports each time (`TestSMTPIngress_FailedPortLeavesOthers`).
That retry is the only one, since senders retry for days, so minutes without a listener cost a delay, not a message. A
change to the number of ports does replace every server, as it changes each port's share of `MaxClients`. Configs that
are not settings of a server, such as `MaxParts`, are read for each message and need no callback.

The messages being processed run on when their server is stopped, so the worker slots and the count of the memory held
belong to the `Service`, or each change would allow `Workers` more messages at once. A change to `Workers` resizes the
same slots: those taken beyond a lower number are retired as they are released (`TestSMTPIngress_ResizeWorkers`). A
message that waits for a slot when its connection closes is dropped at once, as its sender retries it, and the ingress
may be disabled by then (`TestSMTPIngress_OnChangedWorkers`).

A callback that does not return once its context is cancelled can run after `OnShutdown`, which therefore marks the
servers stopped under `mux`, so that the callback starts nothing (`TestSMTPIngress_RestartAgainstShutdown`).

### Stopping closes every connection at once

go-smtp registers a connection only once the goroutine that serves it runs, so `Server.Close` can miss one that was just
accepted. Each connection therefore has a context beneath its listener's, whose end closes it, and closing the
`trackingListener` closes them all, including one that an `Accept` in progress returns after. `stop` does this before
`Server.Close`, which closes TLS connections one at a time and waits up to 5 seconds for each whose client stopped
reading; on a raw connection that is closed, it fails at once.

A message in progress at a stop has its connection closed before its reply, so its sender retries it, and the handlers
may receive it twice. They must tolerate that anyway, since a handler that fails has the message delivered again to all
of them. Do not wait for the messages in progress: it takes a count of them, a flag that refuses new ones and a share of
the shutdown budget, each with races of its own, to save a duplicate. Do not use `Server.Shutdown`: a client can hold it
up for as long as it likes by sending a command now and then, and `Server.Close` closes nothing once it has begun.

### What a client can make the ingress hold

The clients are not authenticated, so every resource that they can make the ingress hold is bounded. For SMTP, the
outcome that matters is that an attack delays mail rather than lose it or end the process.

- **Connections.** `MaxClients` is divided among the ports. A connection beyond it waits in the listen backlog. A client
  can keep one with a command every 30 seconds.
- **Time.** `TimeBudget` bounds how long the sinks keep a message, which holds its memory and one of the `Workers`
  meanwhile. Do not raise its cap of 10 minutes to the 15 that the HTTP ingress allows. RFC 5321 (4.5.3.2.6) has a
  sender wait at least 10 minutes for the reply to the end of its data. One that gives up before the reply counts the
  message as not delivered and sends it again, so a longer budget has the sinks work on a second copy beside the first,
  and go on getting copies for as long as they take longer than the sender waits.
- **Workers.** `Workers` bounds the messages that are parsed, or wait for the sinks, at once, as parsing takes more
  memory than the message. At the default `MemoryLimit` and `MaxSize`, some 25 messages of the largest size fit in the
  memory, so beyond that number more workers add throughput for ordinary mail rather than to the worst case.
- **Memory.** `MemoryLimit` bounds the bytes of all the messages being received or processed. One that does not fit in
  what remains gets a transient `452`. The count leaves out the spare capacity of the buffers, up to as much again, and
  what parsing takes, which the limits on the structure bound. A client can still keep the budget full, which takes
  limits at the network's edge to prevent: limits by client IP do not stop a distributed attack.
- **Recipients.** A message takes at most 100, the least that RFC 5321 allows, as go-smtp holds them all. An address takes
  at most 254 bytes, also the least, since the envelope goes to every handler and `MemoryLimit` does not count it: a command
  line can hold 100 KB, so a small message could otherwise carry an envelope of 9 MB. Do not limit the local part to the 64
  bytes that the RFC also names. A sender that encodes the recipient in the address for bounces can exceed them.
- **Size.** `MaxSize` is the largest message accepted, and 0 accepts none. go-smtp refuses a message of exactly its own
  limit, and reads 0 as no limit, so it is given one byte more, and the session enforces the limit itself. A
  `MemoryLimit` below `MaxSize` takes its place, since a larger message can never fit: it gets the permanent `552`, not
  a `452` that has its sender retry for days.

### One deadline bounds a silence, another the message

`trackedConn.Read` gives each read a deadline of 30 seconds, so a slow client that keeps sending is served. Do not set
go-smtp's `ReadTimeout` in its place: go-smtp sets its deadline only when it reads a command, so a whole message would
have to arrive within it, and one of 10 MB would need 2.8 Mbit/s.

The `ReadTimeout` config bounds the whole message, with a timer that closes the connection. Do not replace it with a
check in the reader of the data, which does not run when no data arrives: between the chunks of a `BDAT` transfer, a
client can send a `NOOP` now and then for as long as it likes (`TestSMTPIngress_ReadTimeout`). After a refusal, go-smtp
discards the rest of the upload before it replies, so the timer runs until the next write to the client. It must not run
on after anything else: when the client cancels a `BDAT` transfer, the reply may be written before `Data` returns, and
the timer would then close a connection that did nothing wrong. Nor can `Reset` stop it, as go-smtp may call that while
`Data` still runs on another goroutine.

A read that fails closes the connection. Left open, go-smtp would answer a `BDAT` chunk that stalled with a permanent
`554` that carries the server's internal address (`TestSMTPIngress_StalledChunkIsNotRefused`), and would read the rest
of a stalled `DATA` as commands. The cost is that a silent client is disconnected without go-smtp's `421`.

### A line is limited, and its sender gets the reply

go-smtp applies one limit to the lines of commands and of `DATA`, and its default of 2,000 bytes refuses the HTML that
some software writes on one line. `MaxLineLength` raises it, but cannot remove it, since `MemoryLimit` does not count a
command line. `BDAT` needs no such limit, as `MaxSize` bounds the lines of a message.

Past the limit, go-smtp stops reading, and closes the connection after the reply. Closing a connection whose client is
still sending resets it, and the client sees a broken pipe in place of the reply, and retries for days. `Data` therefore
discards what the client sends, until a second of silence, before it returns the `554`. It reads beneath TLS, as nothing
reads the TLS stream after.

### The structure of a message is checked before it is parsed

Many parts cost memory: a message of 8.4 MB with 200,000 empty attachments holds 141 MB once `letters` parsed it, and
takes 358 MB on the way. Deep nesting is costly to parse, so `MaxNesting` is capped at 1,000. `exceededLimit` walks the
parts first, and stops at the first one past a limit. `MaxHeaderSize` bounds the header section, of which 10 MB takes
some 175 MB to parse.

The walk must see a message as `letters` does, or a message can pass it and still be costly. It uses the same
`mime/multipart` reader, and descends into at least the parts that `letters` does.

Do not replace the walk with a count of `multipart/` in the data: a message that forwards 60 ordinary ones holds it 121
times, with one level of nesting. Nor with the filters of `letters`, which are not called for a multipart and cannot end
the parse.

### `BDAT` cannot be turned off

go-smtp advertises `CHUNKING` regardless. It does not check that a chunk arrived whole: when the client goes away within
the last one, the session sees the data end as if it were complete. `Data` therefore refuses a message whose connection
has closed (`TestSMTPIngress_Chunking`). The check misses a client that ends its TLS session in order within the last
chunk. That is accepted, as it can shorten only its own message.

### What the handlers receive

- **The envelope.** It has every recipient, since the headers of the message can leave some out, and is a field of its own, so
  that `Envelope.From` is not taken for `Headers.From`. Do not add it to the message as a header, such as `Delivered-To`: a
  client can send that header too. go-smtp removes the quotes of a local part, so `"sales@east"@example.org` arrives with
  two `@`. `quoteAddress` puts them back, or a handler would read another address.
- **One transaction.** go-smtp passes on a `MAIL FROM` within a transaction without a `Reset`, and keeps the recipients of
  the first sender. `Mail` refuses it. Do not clear the recipients instead: go-smtp would still count its own, and take a
  message that has none.
- **Malformed addresses.** `letters` refuses a whole message for one address that it cannot parse, and real senders
  write them: a name that holds an unquoted `@`, `root`, or `undisclosed-recipients`. The parsers in `address.go` take
  over when those of `letters` fail. What holds no valid address becomes a name with an empty address, so a handler must
  not assume that `From` holds one. `letters` has no such option for the headers of the parts.
- **Corrections.** `normalizeEmail` removes the `\r` that `letters` leaves at the end of a text with CRLF line ends, and
  leaves zero a date that JSON cannot encode, such as one with an offset of `+2400`. Such a date fails the event before
  it reaches a handler, which counts as the failure of one.

### Certificates come from `httpx.CertStore`

The store outlives the servers, and `OnShutdown` waits for its `Watch`
only as long as its context allows, as a scan of a stalled network filesystem does not observe the cancellation.

A port offers `STARTTLS` only when `Ports` marks it `tls`, and then starts only if a client without SNI is served a
certificate, since many senders, Postfix and Exim among them, send none
(`TestSMTPIngress_TLSPortWithOnlySANCertificate`). A port whose certificate is added later starts at the next config
change or retry.

### Replies say whether to retry, never why

A message that is malformed or exceeds a limit on its content gets a permanent `554`, since a retry would fail the same
way. The failure of a handler or a panic gets a transient `451`, whatever status the handler returned, as it tells
nothing about whether the failure lasts, and a permanent reply would lose the mail. Having no subscribers is not a
failure. `Data` returns only an `*smtp.SMTPError` or nil, because go-smtp sends the text of any other error to the
client.

A message that is refused is the sender's doing, so it neither marks the span as failed nor forces the trace, a
broadcast to every microservice that any client could otherwise set off with each message. `recordRefusal` logs it at
the info level and counts it, with a reason from a fixed set, so that a sender cannot add series to the metric. The log
holds no header other than the message ID and the date, and the span none other than the subject, as a header can carry
a credential. The errors of `letters` quote them, so `malformedCause` names only what could not be parsed, and the error
itself is logged in `LOCAL` and `TESTING` deployments alone.

What go-smtp reports to its `ErrorLog` is logged as a warning, since scanners cause most of it, and an error in the log
is what alerts watch.

### Seams mark what a reply can come before

The ingress counts the bytes of a message once `Data` has read them, which can be after go-smtp replied to a `BDAT` chunk,
and releases them as `Data` returns, which can be after go-smtp replied to a `RSET`, or after the client saw its
connection close. A test therefore cannot tell from what the client sees that the count changed. Checkpoints of `seamster`
mark the count (`checkpointBytesReserved`), the release (`checkpointBytesReleased`) and a message taking a worker
(`checkpointWorkerTaken`), and a test waits for their visits rather than polling. The `Seamster` is created in `OnStartup`
with `testing.Testing()`, for the reason that the notes of the HTTP ingress give.
