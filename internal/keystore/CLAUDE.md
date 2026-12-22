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

### A response that omits a key does not withdraw it

A response renews the keys that it returns and leaves the others to expire on their own. Do not drop a key because a
response omits it: any replica of a token service answers for the keys of all, and one that did not collect a key yet
omits it while the key signs tokens. A refresh that happens to reach such a replica would refuse those tokens, and sign
out their users where the key is one of `bearer.token.core`. A key that is really withdrawn stays trusted no longer than
it would if no lookup had started a refresh, which is the max age.

An ephemeral key, which is one of `access.token.core`, is also trusted for `MaxTokenLifetime`, the 15 minutes that a
token can live, past its max age. When the replica that holds a key shuts down before another one collected it, as the
only replica does, no response renews the key, while its tokens go on for up to 15 minutes. The max age runs from the
fetch and a token's life from when it was minted, so the key could expire first, and a long task's late call fail with a
`401`. The refresh point stays within the max age, so at a verifier in steady use the last fetch before the replica shut
down is at most the max age old, and the extra 15 minutes cover its last token, whatever the max age. Adding them to the
max age that the issuer declares would move the refresh point too, and not cover it. Only a lookup starts a refresh, so
a verifier that was idle can hold an older fetch, and drop the key while its last tokens are valid. Such a verifier
refuses them, like one that never fetched the key.

A response can also report a key as compromised, which the fetcher returns as a nil key. The store then refuses the key at
once, and for the max age of the latest report, also if another response returns the key: the replica that sent it may not know
of the report yet (`TestKeystore_CompromisedKey`). A lookup of the key past the refresh point starts a fetch, as for any
other key, which renews the report. If that fetch returns the key instead, it counts as one that did not find its key, so
that the pause applies: the report stays past its refresh point, and each lookup would otherwise start another fetch.

A key of `bearer.token.core` is not ephemeral. It comes from the configs of the replicas, and stops being published because
an operator withdrew it, so it gets no time past its max age.

### A lookup waits only when it has no valid key

A lookup of a valid key returns at once. Once the key is past its refresh point, the lookup also starts a fetch in
the background, so the key is renewed before it expires. A lookup with no valid key, because the kid is unknown or
expired, waits for a fetch, and no longer than its own context allows. The refresh point is a random time between
half and three quarters of the max age, drawn once per fetch. Verifiers that fetched together, after a key rotation or
a fleet restart, would otherwise refresh together on every cycle. The cost is outage grace: when its refresh falls due,
a key has between a quarter and a half of its max age left, which is how long an issuer outage can last before that
verifier fails tokens.

### A fetch names the key whose lookup started it

An issuer's replicas each hold keys of their own, and the one that answers may not know a key that another just created.
Given the ID of the key, it looks for it among the others before it responds. A lookup of another key joins the fetch in
flight, whose request is on its way without that key's ID. If the response misses the key, the lookup starts a fetch of
its own (`TestKeystore_FetchThatMissesAnotherKey`).

### One fetch per issuer at a time, and a pause after one that did not find its key

A fetch starts only if none is in flight for the issuer, and not within a second of the end of one that failed or did
not return the key that it named. That bounds the load that a verifier puts on an issuer with a flood of made-up kids,
or in an outage, to one fetch a second. During the pause, a lookup with no valid key fails with the latest fetch's
error, or with `ErrUnknownKey` if that fetch succeeded. The price is that after a failed fetch, such lookups keep
failing for the rest of the second even if the issuer has recovered.

A fetch that found its key needs no pause: the key is then cached, so there are no more such fetches than there are
keys. Do not pause after it. The replica that answered may not have looked for any other key, so a key that is rolling
out would be refused for a second after a fetch of the outgoing one, and the user signed out. After a fetch that did not
find its key, the replica looked among all the others, so its response has every key that they hold.

Do not measure the second from the start of the fetch. The pause is also what ends a lookup whose key does not exist,
and with an issuer that takes longer than a second to respond, the lookup would fetch again and again until its context
ends (`TestKeystore_SlowIssuer`).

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
