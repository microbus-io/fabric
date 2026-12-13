# metrics.core

## Design Rationale

### Scrape aggregation is the opt-in path

The default telemetry pipeline is OpenTelemetry push over gRPC, configured on the connector, and it is the
recommended one: a scrape aggregation transiently holds every replica's metrics output in memory, a cost that grows
with the mesh, while push spreads the same data over time and connections. This microservice exists for deployments
that nonetheless prefer pull-based Prometheus scraping: it merges every replica's `:888/metrics` output into a single
scrape target. It does nothing unless explicitly added to the app, so its cost and attack surface are opt-in.

### Collection is a single multicast, not a discovery-then-fetch fan-out

`Collect` publishes one multicast `GET https://all:888/metrics` (or to the specific host named by the `service`
query argument) and merges the responses as they arrive. The `:888/metrics` control subscription is registered
`sub.NoQueue()` and mirrored on the `all` hostname, so the single publish reaches every replica and each responds
with its own metrics; the replica-unique `id` attribute keeps the merged series distinct.

Do not discover the microservices with `PingServices` and then fetch each one's metrics in its own
goroutine-per-microservice multicast, serialized onto the response by a mutex. That is two mesh-wide response waves
instead of one - the ping already reaches every replica, it just returns smaller bodies - plus a goroutine, a stagger
delay, and lock traffic that the single channel loop makes unnecessary, for the same peak memory: in both shapes every
replica responds at once and each response is a fully buffered message by the time it is yielded. Capping concurrency
was considered and rejected - a worker pool would serialize the scrape and stretch its wall time past the Prometheus
scrape timeout on large meshes, a worse failure mode than the transient memory of holding the responses.

### The aggregate merges metric families across replicas

The text exposition format allows each metric family one `HELP` line and one `TYPE` line, with all of its samples
in a single group. Every replica exports the same `microbus_*` families, so concatenating their outputs repeats the
metadata and splits each family into one group per replica. A strict parser then rejects a scrape that returned 200.
`Collect` instead decodes each replica's families and emits every family once, sorted by name, holding the series of
all the replicas. The series stay distinct because each carries the replica's `id` label, and `target_info` its
`service_instance_id`.

Replicas are asked for the delimited protobuf format, which decodes into metric families exactly, without parsing
text. In LOCAL they are asked for text instead, for the same reason the LOCAL response is not compressed: protobuf
is binary and would show up as special characters when running NATS in debug mode. The decoder reads either format
from the response's `Content-Type`, so a replica that answers in text is still merged.

Merging means the aggregate is held in memory until the last replica answers, instead of being written out response
by response. Each response was already buffered whole by the time it was yielded, so the difference is that the
decoded families of all replicas coexist rather than passing through one at a time. That is the price of a valid
exposition from a single scrape target, and one more reason OTLP push is the recommended pipeline.

Partial collection is explicit, and comes in two forms:

- A replica that errors, answers with a non-200 status (501 when its Prometheus exporter is disabled), or sends a
  body that fails to decode or holds a family that cannot be rendered as text is left out whole and logged. A family
  can decode and still be unrenderable, for example one declared a gauge that carries a counter, and the text
  encoder would then fail the scrape part way through, losing the healthy replicas too. The scrape still succeeds
  with the other replicas, so one bad replica never blinds the scrape of the whole mesh; its absence shows as missing
  `id` series. A body that fails partway is discarded rather than merged, so a replica's series are either all present
  or all absent.
- A family whose type differs from the family already merged under its name is left out for that replica and
  logged. This can happen during a rolling upgrade that changes a metric's kind. The first type to arrive wins, and
  the help text is taken from the first replica too, since the format allows each only once per family.

### A slow replica costs only its own metrics

The aggregate is written only once the wait for the replicas is over, so a wait that lasted the scraper's whole timeout
would deliver it just as the scraper gives up, and one slow replica would lose the metrics of all. A replica is slow
when one of its metric observers is, since they run during the scrape. `Collect` therefore waits for only a share of
the time available, and leaves out the replicas that have not answered by then.

### A scrape that collected nothing fails

Prometheus sets `up` by the status of the scrape, so an empty `200` would report a healthy target that yields no
metrics. `Collect` answers `503` when no replica returned metrics that decode. A replica that returns a valid but empty
set counts as a success.

No reply at all is a failure too, since a microservice that is down cannot be told from one that was scaled to zero on
purpose. A scrape job that names a microservice with the `service` argument therefore shows `up` as 0 while it is
scaled to zero, which its alerts should allow for. A scrape of the whole mesh is not affected, since this microservice
is itself one of the replicas that answer.

### The secret key prefers the Authorization header over the URL

`Collect` accepts the secret key in an "Authorization: Bearer" header, falling back to the legacy `secretKey`
query argument (and its `secretkey` / `secret_key` spellings). The header is preferred because URLs land verbatim
in access logs, proxy logs, and monitoring UIs, while headers conventionally do not. Prometheus expresses this
natively (`authorization: {type: Bearer, credentials_file: ...}` in the scrape config), as do Grafana Alloy and
compatible scrapers. The query arguments are retained so existing scrape configs keep working; dropping them would
be a silent breakage an operator could not detect until metrics went dark.

### Key comparison is constant-time over digests

A plain string comparison short-circuits at the first differing byte, which turns response timing into a per-byte
oracle on the key. `Collect` instead compares SHA-256 digests of the provided and configured keys with
`subtle.ConstantTimeCompare`. Hashing first also equalizes the two inputs' lengths, so neither the key's content
nor its length influences timing. An incorrect key returns 404 rather than 401, masking the endpoint's existence
from probing.

The key is required except in LOCAL and TESTING deployments, where the friction of provisioning a secret outweighs
the risk on a developer's machine.
