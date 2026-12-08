# control.core


## Design Rationale

### Its endpoints are served by every connector

`control.core` declares the `:888` endpoints that the connector serves on behalf of every microservice, so that callers
get a generated client for them. Every connector subscribes to them on the `control.core` hostname, so a request to
`control.core` is answered by connectors, and the `Service` here only completes the declaration. The generated mock
test reaches them over the bus like any other, but cannot tell the mock's answer from a connector's: the tester's own
connector answers too, and `Metrics` answers `501` from a connector without a metrics exporter.
