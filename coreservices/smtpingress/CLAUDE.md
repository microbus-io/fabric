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
