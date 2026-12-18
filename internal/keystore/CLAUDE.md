## Design Rationale

The store holds the Ed25519 public keys that the token services publish at `:888/jwks`, for the two verifiers that
need them: the connector, which verifies actor tokens on every inbound request, and the HTTP ingress, which verifies
external bearer tokens before exchanging them. Its job is to bound how long a withdrawn key stays trusted, without
making verification depend on the issuer being reachable at every moment.

### Every key expires, even while it is in use

Do not fetch an issuer's keys only when a token carries a kid the verifier does not hold. A key it holds would then
stay trusted for the life of the process, however long ago the issuer withdrew it, as long as no other kid forced a
fetch: withdrawing a compromised bearer key creates no new kid, and 30-day bearer tokens keep presenting the old one,
so the ingress would keep accepting them and exchanging them for valid access tokens.

Each issuer declares a max age in its `JWKS` response (`maxAgeSeconds`, from its `JWKSMaxAge` config, 15m by default).
Each key is trusted until that max age after the request of the latest fetch that returned it, and never longer, other
than a key of `access.token.core`, below. The clock starts when the request is sent, not when the response arrives, so a
slow response cannot extend a key past what the issuer published at the time. A missing, zero or negative max age means
15m, and one outside `[1m,24h]` is clamped, so no response, including one from a token service of an older release, can
disable expiry.

### A key expires on its own, unless the response is complete

`access.token.core` serves the keys of all its replicas, merged from a `LocalKeys` multicast, which ends on its ack
timeout. A replica that acks late is left out, and the issuer cannot tell. Replacing a verifier's whole key set with
each response would then evict the keys of a healthy replica every time the multicast missed it. So a response renews
the keys it returns and leaves the others to expire on their own.

Such a key is also trusted for `MaxTokenLifetime`, the 15 minutes that a token can live, past its max age. Only the
replica that holds a key publishes it, so once the replica shuts down, no response renews the key, while its tokens go
on for up to 15 minutes. The max age runs from the fetch and a token's life from when it was minted, so the key could
expire first, and a long task's late call fail with a `401`. The refresh point stays within the max age, so at a
verifier in steady use the last fetch before the replica shut down is at most the max age old, and the extra 15 minutes
cover its last token, whatever the max age. Adding them to the max age that the issuer declares would move the refresh
point too, and not cover it. Only a lookup starts a refresh, so a verifier that was idle can hold an older fetch, and
drop the key while its last tokens are valid. Such a verifier refuses them, like one that never fetched the key.

A `bearer.token.core` response is different: a replica returns the complete key set of its own config. Its omissions are
deliberate withdrawals, so a fetcher that reports its result as complete has the store drop the keys it omits at once,
and trust none past its max age, so that a verifier that did not use a withdrawn key for a while does not accept it once
more. During a config rollout, a replica that has not applied the change yet still serves the old set, so verifiers can
alternate between the two sets until every replica has the config.

### A lookup waits only when it has no valid key

A lookup of a valid key returns at once. Once the key is past its refresh point, the lookup also starts a fetch in
the background, so the key is renewed before it expires. A lookup with no valid key, because the kid is unknown or
expired, waits for a fetch, and no longer than its own context allows. The refresh point is a random time between
half and three quarters of the max age, drawn once per fetch. Verifiers that fetched together, after a key rotation or
a fleet restart, would otherwise refresh together on every cycle. The cost is outage grace: when its refresh falls due,
a key has between a quarter and a half of its max age left, which is how long an issuer outage can last before that
verifier fails tokens.

### One fetch per issuer, at most one a second

A fetch starts only if none is in flight for the issuer and none started in the last second, whatever that one's
outcome. This one rule bounds the load a verifier puts on an issuer in every situation: steady refreshes, a rotation,
a flood of tokens with made-up kids, or an outage. Within the second, a lookup with no valid key fails with the latest
fetch's error, or with `ErrUnknownKey` if that fetch succeeded. The price is that after a failed fetch, such lookups
keep failing for the rest of the second even if the issuer has recovered.

The limit does not delay new keys in a planned rotation, because both issuers publish a new key before signing with it,
the access token service 10 seconds before and the bearer token service 5 minutes, so any fetch less than a second old
already holds it, unless it missed the replica that rotated. Tokens with that key then fail for what is left of the
second, which is accepted: it takes a missed replica in the very second that the key is first seen. A key that signs
immediately, such as an access-token replica's first key at startup, can fail its tokens for up to a second at a
verifier that fetched just before.

### A fetch belongs to no request

The fetch runs on a goroutine from the caller's `Launcher`: the connector's `goLifetime`, which counts it in the
lifetime drain, parents it on the connector's lifetime and keeps the trace of the request that started it, or the HTTP
ingress's `Go`. It has its own timeout, from the `FetchTimeout` option, and the starting request's context loses its
cancellation and deadline. Every request, including the one that started the fetch, waits on it through a channel until
the fetch ends or its own context does. So no request's deadline or cancellation can shorten or end a fetch that other
requests wait on, and none waits past its own deadline. When the fetch completes just as a request's context ends, the
context wins and the lookup fails with the context's error, so a request whose context is done does not go on to run its
handler with a fresh key. A deadline that passed is a 408 marked `time_budget`, and a cancellation, such as a
shutdown's, is returned as it is. Do not run the fetch on the context of the first caller, as `singleflight` would:
every waiter would share that caller's deadline.

The fetch's context also gets an empty frame. In the connector, the request's frame carries the actor token being
verified. A JWKS request carrying it would make the token service's connector verify that token too, and, lacking the
kid, fetch its own JWKS with the same token, looping until the call-depth limit.

The fetch's in-flight state is released on every exit: when it completes, when the fetcher panics (the panic is
recovered and recorded as the fetch's error), and when the launcher refuses to start it, as the connector's
`goLifetime` does once the lifetime context is cancelled.
