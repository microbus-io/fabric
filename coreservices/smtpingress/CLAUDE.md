# smtp.ingress.core

## Design Rationale

### Canned replies are formatted before the daemon serves

go-guerrilla keeps its standard SMTP replies as shared, process-wide `*response.Response` values in `response.Canned`.
`Response.String()` formats a reply on first use and stores the text in an unexported `cached` field without
synchronization, so two sessions sending the same reply for the first time at once race on that field. `startDaemon`
therefore calls `warmReplies`, which formats every field of `response.Canned` before the daemon accepts a connection;
from then on `String()` only reads. The guard is a package-level `sync.Once` because `Canned` belongs to the process,
not to a daemon: several instances of this microservice in one bundle, or a daemon restarted by a config change, warm it
once. `v1.6.7` is the fork's latest release, so there is no fixed revision to move to. A shared reply that go-guerrilla
someday keeps outside `Canned` would not be covered.

The cold state exists only until the first reply in the process is formatted, so a test can observe the race only if it
is the first to deliver mail in its test binary. `TestSMTPIngress_OnIncomingEmail` delivers several messages at once to
a fresh daemon and is the package's only delivery test; another test that delivers mail before it would warm the replies
and hide a regression of the warm-up.

### Replies say whether to retry, never why

The processor's reply tells the sending server one thing: whether to retry. A message that cannot be parsed gets a
permanent `554 5.6.0`, since a retry would fail the same way. Any other failure, an error from an `OnIncomingEmail`
handler or a recovered panic, gets a transient `451 4.3.0`, so the sender keeps the message and tries again later. A
permanent reply to a temporary failure would make the sender bounce mail that a retry could deliver, and a handler
that failed tells nothing about whether the failure lasts. The reply texts are fixed and carry no internal detail; the
error goes to the log and the span. The processor always returns a result, because go-guerrilla builds a `554` from
the error's text when the result is nil.

No replies at all is not a failure: an event without subscribers completes with no responses, which can simply mean
there are no consumers, so the message is accepted with `250`.

Retrying after a handler failed re-delivers the message to every handler, including those that already succeeded, so
handlers must tolerate duplicates.

### A restart does not outlive the shutdown

The config callbacks restart the daemon under `mux`, and `OnShutdown` takes `mux` and marks the daemon stopped, so a
callback that runs after it returns without starting a daemon that nothing would stop. The connector cancels a refresh
before `OnShutdown`, but a callback that does not return once its context is cancelled can outlast the drain. A daemon
that fails to start is shut down at once, since go-guerrilla may have started its backend workers before a listener
failed, and is not kept, so `stopDaemon` stops one only if there is one (`TestSMTPIngress_RestartAgainstShutdown`).

### A daemon that fails to start is retried by the connector, not by a loop

A config change that restarts the daemon onto a port in use leaves the SMTP ingress without a daemon, and the callback
returns the error. The connector calls a failed callback again at the next refresh, which the configurator sends
within 5 minutes of a failed one, and that is the retry: the ingress does not run a background retry, as the HTTP
ingress does for its listeners. go-guerrilla's `Start` can panic on a port in use instead of returning an error
(`_WORK.md` item 88), and a loop that retried it every second would keep provoking the panic.
