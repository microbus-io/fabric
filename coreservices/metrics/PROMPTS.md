## Metrics Core Service

Create a core microservice at hostname `metrics.core` that aggregates Prometheus metrics from all microservices and exposes them for collection by a scraper.

Expose one endpoint:

- `Collect` on `GET /collect` - serves a Prometheus text-format metrics response aggregated from all running microservices, with each metric family emitted once.

### Collect Logic

1. Require authentication: if `SecretKey` is configured (non-empty), require the request to provide it in an `Authorization: Bearer` header (the scheme is not case-sensitive), and nowhere else. Compare SHA-256 digests of the provided and configured keys in constant time and return `401` on mismatch. If `SecretKey` is empty outside the `LOCAL` and `TESTING` deployments, return an error (a scraper must configure a key in production).

2. Accept an optional `service` query argument (defaults to `"all"`) naming the microservice to scrape. Do not validate it as a hostname, because the broadcast hostname `all` is a legitimate value.

3. Use gzip compression on the response when the client sends `Accept-Encoding: gzip`, except in `LOCAL` deployment (to avoid special characters in NATS debug mode).

4. Wait for the replicas for 80% of the time available, so that the aggregate reaches the scraper before it gives up. The time available is the timeout in the `X-Prometheus-Scrape-Timeout-Seconds` header, a decimal, or the request's time budget, whichever is shorter. Ignore a header that does not parse or is not positive.

5. Publish a single multicast `GET https://<service>:888/metrics` with the multicast client of `controlapi`, which reaches every replica. Ask for the delimited protobuf format in the `Accept` header (the text format in `LOCAL`), and for gzip. Decompress each response if needed and decode its metric families with `expfmt.NewDecoder`, using the format from `expfmt.ResponseFormat`. Log a warning and leave the replica out on a fetch error, a non-200 status (501 means the replica's Prometheus exporter is disabled), or a decoding error. Give the host and the ID of the replica in each warning, by the frame of its response, which a fetch error has too.

6. Merge the families by name, appending each replica's series to the family. Leave out and log a family whose type conflicts with the one already merged under its name. Keep the first help text.

7. If no replica returned metrics that decode, fail with a `503`. An empty set of metrics that decodes is valid.

8. Write the merged families sorted by name with `expfmt.NewEncoder` in the text format, setting `Content-Type` to `expfmt.FmtText`, then close the gzip writer if used.

Config:

- `SecretKey` - secret string required to collect metrics. Required in non-local/test deployments. Marked `secret: true`.
