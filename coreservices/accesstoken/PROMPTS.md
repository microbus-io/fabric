## Access Token Core Service

Create a core microservice at hostname `access.token.core` that issues short-lived JWTs signed with ephemeral Ed25519 keys for internal actor propagation.

Each replica generates its own ephemeral key pair in memory at startup - keys are never persisted or shared via distributed cache. This avoids a single point of failure and keeps the threat surface small. Each replica holds at most two keys: `currentKey` and `previousKey`, allowing verification of tokens signed just before a rotation. All key field access is protected by a `sync.RWMutex`.

The `keyPair` struct stores `kid` (a random 16-character identifier), the private and public keys, and `createdAt` time.

### Key Rotation

A `RotateKey` ticker fires every 10 minutes and compares `time.Since(currentKey.createdAt)` against `KeyRotationInterval`. If the interval has elapsed, `generateKey` is called, which promotes the current key to `previousKey` and creates a fresh Ed25519 key pair. This allows dynamic config changes without restart.

### Keys of the Peers

At startup and in a `SyncKeys` ticker, every minute, a replica multicasts to `LocalKeys`, with a hash of the sorted IDs of the keys that it holds, and remembers the public keys that the others return. It keeps them in an `lru.Cache` with a max age of 30 minutes and no limit on the weight. A peer that errors is left out with a warning.

A key that a peer returns without an `EXP` is the peer's own. It is stored with an `EXP` of 30 minutes from now, which outlasts the tokens of a replica that shut down. A key with an `EXP` is one that the peer collected, and keeps it. Of the same key from several peers, the one with the latest `EXP` is stored.

### Endpoints

- `Mint` on `:666/mint` - accepts arbitrary claims (typed as `any`), converts them to `jwt.MapClaims` with `utils.NormalizeClaims`, which refuses with a `400` claims that are not an object or that hold a number of magnitude 2^53 or more, saves the original `iss` claim as `idp`, unless it is this microservice, whose token keeps the `idp` it has, and only if it is a string, runs any registered `ClaimsTransformer` functions in order, normalizes the claims again, now with a `500`, then sets non-overridable claims: `idp` (original issuer before transformers), `iss` (`"https://access.token.core"`), `iat` (5 seconds in the past for clock skew), `exp` (lifetime + 5 seconds grace), and a random `jti`. Signs with EdDSA using the current key, or the previous one for the first 2 minutes after a rotation, so that every replica publishes the new key before the first token it signs, and embeds `kid` in the JWT header. Token lifetime is `min(timeBudget, MaxTokenLifetime)`, or `MaxTokenLifetime` when no time budget is set in the request frame, as in a direct call. Lives on `:666` because compromise allows minting tokens with arbitrary claims, defeating every `requiredClaims` gate downstream.
- `JWKS` on `:888/jwks` - returns the keys of `LocalKeys`, with `maxAgeSeconds` from `JWKSMaxAge`. Takes an optional `kid`, the ID of the key that the caller needs. If the replica does not hold it, it runs `SyncKeys` before it responds; otherwise it answers alone.
- `LocalKeys` on `:127/local-keys`, the private port of the replicas (no-queue multicast, so every replica responds) - returns this replica's current and previous public keys, and those that it holds of its peers whose `EXP` did not pass, each key once, as `[]JWK` in standard format (`kty: OKP`, `crv: Ed25519`, `alg: EdDSA`, `use: sig`, `x: base64url`). Only the keys of peers have an `EXP`, in Unix time. Takes an optional `knownHash`: if it is the hash of the IDs of the keys that this replica holds, it returns only the replica's own keys, which renews them at the caller. Lives on `:888` (control plane) because it is read-only key distribution used by the framework's verifiers; it is not state-changing and not a trust root.

The `JWK` type lives in `accesstokenapi/jwks.go`.

### Extension Point

Expose a public `AddClaimsTransformer(ClaimsTransformer)` method on the `Service` struct. `ClaimsTransformer` is `func(ctx context.Context, claims jwt.MapClaims) error`. Transformers must be registered before startup (`IsStarted()` guard). They are called in registration order during `Mint`, after the JSON round-trip and before the non-overridable claims are set.

### Config Properties

- `KeyRotationInterval` - duration between key rotations, default `6h`, minimum `2h`
- `MaxTokenLifetime` - hard cap on token lifetime regardless of request budget, default `15m`, range `[1s, 15m]`
- `JWKSMaxAge` - how long verifiers may trust a key that `JWKS` returns, default `15m`, range `[1m, 24h]`
