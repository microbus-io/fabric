# access.token.core

## Design Rationale

The access token service exists to replace plain JSON claims in the `Microbus-Actor` header with signed JWTs. Each replica generates its own ephemeral Ed25519 key pair in memory - keys are never persisted or shared via distributed cache. This avoids a single point of failure and keeps the threat surface small.

Key rotation happens on a configurable interval (default 6h, minimum 2h). The ticker fires every 10 minutes and checks elapsed time against the configured interval, allowing dynamic config changes without restart. Each replica keeps at most two keys (current + previous) to allow verification of tokens signed just before rotation.

The JWKS endpoint multicasts to `LocalKeys` on all peers to aggregate public keys. The `LocalKeys` endpoint uses `sub.NoQueue()` so every replica responds to the multicast.

Token expiration is tied to the request's time budget, reinforcing the maximum transaction lifetime set at the HTTP ingress.

### JWKS returns what it gathered, and how long to trust it

The multicast ends on its ack timeout, so a replica that acks late is left out, and `JWKS` cannot tell. It therefore
returns the keys of the replicas that answered and leaves out a replica that errors, rather than failing the whole
call for one replica. Verifiers treat each key separately, renewing the keys a response returns and letting the
others expire, so a response that misses a replica costs nothing as long as a later one includes it. `JWKS` fails only
when no replica returned its keys: no ack at all, or every replica erred. An empty success would tell verifiers the
issuer has no keys, where the truth is that it could not be reached.

Each response carries `maxAgeSeconds`, from the `JWKSMaxAge` config (15m by default): how long a verifier may trust each
key after it requested it. The verifiers' rules, in `internal/keystore`, refresh each key before then, and stop trusting
it 15 minutes after the max age passes without a response that renews it, so that a key outlasts the tokens of a replica
that shut down. A key leaves the set at the rotation after it was replaced, and a verifier trusts it until it expires as
above: a response that omits a key may only have missed its replica, so no response drops one.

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

The verifiers, `frame` and the ingress decode the claims of a token into untyped values, so a number arrives as a
`float64`, and two IDs above 2^53 that are close to each other become the same one. `Mint` refuses such a number
(`utils.NormalizeClaims`), both in the claims of the caller, before a transformer looks up the wrong user, and in what
the transformers add. The second is a `500`, since the mistake is the application's: a `400` would show the name of the
claim to external clients, and fail the step of a workflow for good, where the foreman sends it again after a `500`. Do not
decode the claims with `json.Number` instead: a transformer or a handler that reads
`claims["level"].(float64)` would stop matching, without an error.

### Newly rotated keys are not used for signing immediately

`generateKey` promotes a new key to `currentKey`, but `Mint` keeps signing with `previousKey` until the current key
has existed for `keyActivationDelay` (10s). The new key is published in JWKS (via `LocalKeys`) from the moment it is
generated, so verifiers can fetch it in advance of the first token it signs. This is what makes the JWKS fetch
limit in the connector and the ingress safe: a verifier always has `keyActivationDelay` to pick up a new `kid`
before any token carries it, far longer than the one fetch per second those verifiers allow. At startup there is no
previous key, so the first key signs immediately.
