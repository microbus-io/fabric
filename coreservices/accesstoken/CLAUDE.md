# access.token.core

## Design Rationale

The access token service signs the claims of the `Microbus-Actor` header, so that a microservice can trust them. Each
replica generates its own ephemeral Ed25519 key pair in memory. Private keys are never persisted, nor shared with another
replica, which avoids a single point of failure and keeps the threat surface small.

Key rotation happens on a configurable interval (default 6h, minimum 2h). The ticker fires every 10 minutes and checks
elapsed time against the configured interval, allowing dynamic config changes without restart. Each replica keeps at most
two keys (current + previous) to allow verification of tokens signed just before rotation.

Token expiration is tied to the request's time budget, reinforcing the maximum transaction lifetime set at the HTTP
ingress.

### Any replica answers for the keys of all

A verifier asks one replica for the keys, by unicast, so that a replica in its own process can answer without a trip over
NATS. Each replica therefore holds the public keys of the others beside its own. `SyncKeys` collects them with a multicast
to `LocalKeys`, at startup and once a minute. Do not have `JWKS` multicast for each call instead: a multicast goes over
NATS whenever it is connected, also to the replicas of its own process, and every verifier would cost an answer of every
replica at each refresh.

Between two collections a replica can miss a key that another just created. A verifier names the key that it needs, and a
replica that does not hold it collects the keys at once, before it responds. Only a new key costs a multicast this way,
and only at the replicas that did not collect it yet. A key ID that no replica holds, such as a made-up one, costs one at
each fetch, after which a verifier pauses for a second.

Do not keep the keys in a distributed cache in place of `SyncKeys`. It drops values when a replica joins or leaves, which
is when the key of another replica is needed: with each replica storing its key once, at startup, about half of the keys
of 3 running replicas were missing after a rolling restart. The keys would have to be stored again on a schedule, and a
miss would still take a multicast.

`SyncKeys` needs no timeout of its own. `LocalKeys` only reads memory, so a replica that is running answers at once, and one
that goes silent after its ack is given up on after 20 seconds, when its heartbeats stop.

A replica collects keys by asking for them. Do not add an endpoint to which a replica announces its keys, at its start or
its shutdown: it would accept keys to trust, so any caller that reaches it could add a key of its own and forge tokens.

A key is published for 30 minutes (`peerKeyRetention`) after its replica last returned it, which is twice the longest
that a token can live. The replica may have shut down, and its last tokens live for up to 15 minutes more. The rest
makes up for the time between two collections, and for those that miss the replica. The keys are held in an `lru.Cache`
without a limit on their weight, so only their age removes them.

A replica that shut down no longer returns its key, so the others return it in its place: `LocalKeys` returns the keys that
a replica collected as well as its own. In a rolling restart, that is what carries the keys of the replicas that are gone
over to those that verifiers can still ask (`TestAccessToken_KeysOfReplicaThatShutDown`). A key that is passed on carries
the time that its 30 minutes end (`EXP`), and whoever collects it keeps that time. Do not have a replica set a time of its
own for such a key: the replicas would pass it to each other forever. Only a key without the time, which is one of the
replica that returned it, gets 30 minutes from now. A replica collects the same key from several others, in any order, and
keeps the latest time. When every replica stops before another starts, their keys are lost.

A replica that collects sends a hash of the IDs of the keys that it holds. One that holds the same keys returns only its
own, or N replicas would send N cubed keys to each other every minute, although almost all of these collections bring
nothing new. Do not have it return nothing, or only a flag: the replica that collects could not tell which keys are of
running replicas, so it would let these expire, or renew that of one that shut down (`TestAccessToken_SyncOfSameKeys`). The
hash leaves out the times that the keys expire, which differ between replicas. One that drops a key sooner than
others no longer has the same hash, and gets the key from them again until the latest of their times.

A response can still miss a key, so it does not tell verifiers that a key was withdrawn. They renew the keys that a
response returns and let the others expire. Each response carries `maxAgeSeconds`, from the `JWKSMaxAge` config (15m by
default): how long a verifier may trust each key after it requested it. The verifiers' rules are in `internal/keystore`.

### Mint is a trust root

`Mint` runs on `:666` and signs arbitrary caller-supplied claims by design (only the critical claims `iss`, `idp`,
`iat`, `exp`, `jti` are stamped), which is what enables claims enrichment and impersonation. It therefore cannot be
secured with `requiredClaims` or an in-handler authorization check - that is circular, since minting is how a caller
obtains a verified claim in the first place. The only technical control is the `:666` `PUB` ACL; isolation and a CI
allow-list (in the production deployment guide's trust-root hardening section) are the operational controls.

### A token that is minted again keeps its identity provider

A microservice impersonates its actor by minting a token from the claims of the actor, whose `iss` is this microservice.
`Mint` then leaves `idp` as it is, or the name of the original identity provider would be lost. It takes only a string for
one, since a transformer could modify an object after it was saved, and `idp` is stamped after the claims are checked.

### A number that would be rounded is refused

Every reader of a token decodes its claims into untyped values, as the jwt library does by default: `Mint`, its
transformers, the ingress's token exchange, the verifiers of the connector and `frame`. A number arrives as a `float64`,
and two IDs above 2^53 that are close to each other become the same one. `Mint` refuses such a number
(`utils.NormalizeClaims`), both in the claims of the caller, before a transformer looks up the wrong user, and in what
the transformers add. The second is a `500`, since the mistake is the application's: a `400` would show the name of the
claim to external clients, and fail the step of a workflow for good, where the foreman sends it again after a `500`.
`pub.Actor` refuses the same claims, so that a test cannot make an actor that no token could carry.

This is the framework's rule for any number that passes through an untyped value: it is exact up to 2^53, and an ID that
can be larger is a string. Do not have the readers parse the claims exactly instead, with `jwt.WithJSONNumber()`: every
reader would have to, browsers and other languages round them anyway, and `Mint`'s refusal keeps any such claim out of a
token.

### Newly rotated keys are not used for signing immediately

`generateKey` promotes a new key to `currentKey`, but `Mint` keeps signing with `previousKey` until the current key has
existed for `keyActivationDelay` (2 minutes). `LocalKeys` returns the new key from the moment it is generated, and the
delay is longer than the minute between two collections, so every replica normally publishes it before any token carries
it. A verifier that meets the key then gets it from whichever replica it asks, without a multicast. At startup there is no
previous key, so the first key signs immediately, and verifiers get it by naming it.
