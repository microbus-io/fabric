## SMTP Ingress Core Service

Create a core microservice at hostname `smtp.ingress.core` that listens for incoming SMTP email and fires an `OnIncomingEmail` outbound event for each received message.

The microservice serves SMTP with `github.com/emersion/go-smtp`, one server per port in `Ports`, and holds the servers, the `Workers` slots, a count of the memory held by the messages being received, and a mutex that serializes starts and stops. `OnStartup` starts the servers and `OnShutdown` stops them. The config callbacks refresh the certificate store, then call `updateServers` while holding the mutex, unless the microservice has shut down. Each server keeps the settings it was started with, a comparable struct of the port, its share of `MaxClients`, the size limit, which is the smaller of `MaxSize` and `MemoryLimit`, and the line limit. `updateServers` computes the settings that the configs call for, none when `Enabled` is false, stops the servers whose settings are not among them, and starts those that are missing, so a server whose settings did not change keeps its connections. It resizes the slots to `Workers`: the free ones are tokens in a channel, and those that are taken beyond a lower number are retired when they are released.

`startServer` opens the listener itself with `net.Listen("tcp", ":"+port)`, so a port in use is returned as an error without keeping the other ports from starting, wraps it in `netutil.LimitListener` with `MaxClients` divided evenly among the ports, rounded down and at least one per port, and runs `Server.Serve` on a goroutine of its own. A port marked `tls` gets a `TLSConfig` whose `GetCertificate` is the certificate store's for the port, which makes go-smtp offer `STARTTLS`, and does not start when the store's `ServesPort` reports no certificate that a client without SNI is served. Each server gets a backend of its own, holding the port and the size limit. Set the server's `Domain` to the host name, `MaxMessageBytes` to the size limit plus one byte (go-smtp refuses a message of exactly its limit, and reads 0 as no limit), `MaxLineLength` to the config's kilobytes, `MaxRecipients` to 100, `WriteTimeout` to 30 seconds, and an `ErrorLog` that logs each error as a warning. The listener wraps each connection in a `trackedConn` that sets a deadline of 30 seconds before each read (not go-smtp's `ReadTimeout`, which would bound a whole message) and closes the connection when a read fails, and gives each a context beneath the listener's, whose end closes the connection, so that closing the listener closes any that `Server.Close` would miss; `Data` refuses with the `451` a message whose connection was closed, as when a `BDAT` transfer is cut short or the server stopped while the message waited for a worker slot, without waiting for the slot, and refuses with `552` data longer than the size limit, before it counts it against the memory. Stopping a server closes the listener the microservice owns, and the connections with it, then calls `Server.Close` to close every connection, idle ones and those of messages in progress included, whose senders retry them, and waits for `Serve` to return. Do not use `Server.Shutdown`, which waits for idle connections and makes a later `Close` a no-op.

The session records the sender and recipients. `Mail` refuses every message with go-smtp's `ErrDataTooLarge` (`552 5.3.4`) when the size limit is 0 or less than the declared `SIZE`, and a message whose declared `SIZE` does not fit in what remains of `MemoryLimit` with a fixed `452 4.3.1`. `Mail` refuses with a `503` a sender within a transaction that `Reset` did not end. `Mail` and `Rcpt` refuse with a `501` an address with a control character, or longer than 254 bytes with its quotes. `Data` starts a timer that closes the connection unless the message is read within the `ReadTimeout` config, or, if it is refused before its end, unless the server replies within it, and reads the message, counting its bytes against `MemoryLimit`, which the messages being received on every port share, and refusing it with the same `452` when they do not fit, takes a worker slot, creates an OpenTelemetry root span using `svc.StartSpan(svc.Lifetime(), ":"+port, trc.Server())`, checks the structure of the message, parses it with a `letters.EmailParser` (`github.com/go-letters/letters`) whose address headers need not be well-formed, trims the `\r` that the parser leaves at the end of a text, leaves a date that JSON cannot encode zero, logs the message ID, cut to 512 bytes, and the date, and multicasts `OnIncomingEmail` to all subscribers with the `TimeBudget` config as the `pub.Timeout`. It records the request duration and size histograms. It replies with a fixed `554 5.6.0` `*smtp.SMTPError` when the message cannot be parsed or its structure exceeds the limits, which is only metered, not recorded in the span or traced, and a fixed `451 4.3.0` when any subscriber returns an error or runs out of time, or the processing panics, never with the error text; no responses at all still accepts the message. Only attach the subject, sender and client IP to the span in `LOCAL` deployment or on error. Force-trace on error.

When a line exceeds `MaxLineLength`, `Data` first discards what the client is still sending from the raw connection, until a second of silence, so that the client gets the reply, then refuses with the same `554`.

The structure check runs before the parser, whose cost grows with the square of the parts and of their nesting. It measures the header section up to the first empty line against `MaxHeaderSize`, and walks the parts with `mime/multipart`, recursing into every `multipart/*` part, stopping at the first part past `MaxParts` or multipart past `MaxNesting`.

An address header that `letters` cannot parse is split at the commas outside quotes, comments and angle brackets, and each entry parsed on its own: one that ends with a valid address in angle brackets keeps it, with the rest as its name, and any other malformed one becomes a name with an empty address.

A message refused with the `554` is logged at the info level and counted by `RefusedEmails`, with a reason: the snake_case name of the config whose limit it exceeds, such as `max_parts`, or `malformed`, for which the log also names what could not be parsed, such as `Content-Type`, from a fixed set of names. The parser's error, which quotes the message, is logged in `LOCAL` and `TESTING` deployments only.

The `Email` type in `smtpingressapi` embeds `letters.Email` (the parsed email struct from the `go-letters/letters` library) and has an `Envelope` field: a struct with `From` (the `MAIL FROM` address, empty for a failure report), `Recipients` (every `RCPT TO` address), `ClientIP` and `TLS`. The local part of an address is quoted again if needed, since go-smtp removes the quotes.

`OnStartup` creates an `httpx.CertStore` over the working directory, loads it, and runs its `Watch` on a goroutine of its own that closes a channel when it returns, which `OnShutdown` cancels and waits for, for no longer than its context allows.

Config properties (with `callback: true`, updating the servers on change):

- `Ports` - comma-separated TCP ports to listen on, each a plain number listed once and optionally followed by ` tls` to offer `STARTTLS`, default `25`
- `Enabled` - whether the server starts, default `true`
- `MaxSize` - maximum message size in megabytes, default `10`, range `[0, 1024]`; 0 accepts no message
- `MaxClients` - maximum concurrent client connections, divided evenly among the ports, rounded down and at least one per port, default `128`, range `[1, 1024]`
- `Workers` - number of messages processed at once, default `32`, range `[1, 1024]`
- `MemoryLimit` - memory for the messages being received, in megabytes, default `256`, at least 1
- `MaxLineLength` - maximum length of a line of a command, or of a message sent with `DATA`, in kilobytes, default `100`, at least 10

Config properties without a callback, read for each message:

- `ReadTimeout` - time for fully reading a message, from the start of its transfer, default `5m`, range `[1s, 24h]`
- `TimeBudget` - time given to the sinks of `OnIncomingEmail` to process a message, default `20s`, range `[1s, 10m]`
- `MaxHeaderSize` - maximum size of a message's header section in kilobytes, default `100`, at least 1
- `MaxParts` - maximum number of MIME parts of a message, default `100`, at least 1
- `MaxNesting` - maximum depth of nested multiparts, default `10`, range `[1, 1000]`

Metric:

- `RefusedEmails` - counter `microbus_smtp_refused_emails` of the messages refused for good because of what they hold, labeled by `reason`

Outbound event:

- `OnIncomingEmail` on `:417/on-incoming-email` - fires with an `*Email` payload when a message is received.
