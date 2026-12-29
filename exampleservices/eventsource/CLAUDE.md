# eventsource.example

## Design Rationale

This microservice demonstrates the two ways to fire an event, both in `Register`. `eventsink.example` handles both events.

`OnAllowRegister` is synchronous: `Register` ranges over the responses, and any sink can block the registration. An error of a sink fails the registration rather than counts as consent. The absence of a sink does not: with none on the bus there are no responses, and the registration is allowed. A check that must not be skipped is therefore a call to a specific microservice, not an event.

`OnRegistered` is fired and forgotten: its responses are not ranged over, and nothing waits for the sinks. It is fired in `svc.Go`, whose context outlives the request. The `ctx` of the handler ends when `Register` returns, and an event fired on it can be cut off.
