## Bearer Token Core Service

Create a core microservice at hostname `bearer.token.core` that issues long-lived JWTs signed with Ed25519 keys for external actor authentication.

The service holds up to two key entries (primary and alternative) to support graceful key rotation. Each key entry stores the parsed Ed25519 private/public key pair and a `kid` derived from the first 8 bytes of the SHA-256 hash of the public key. Keys are loaded from `PrivateKey` and `AltPrivateKey` secret config properties, which accept either full PEM format or raw base64-encoded DER. Both configs have `OnChanged` callbacks that reload the respective key entry without restart. When `PrivateKey` changes, record the time with the new key under one lock; for 10 seconds after it, `Mint` signs with the alternative key if there is one, so that verifiers can fetch the new key before the first token it signs. In `LOCAL` and `TESTING` deployments, if no primary key is configured, an ephemeral key is auto-generated at startup.

Replicas can hold different keys while a change rolls out, so each publishes the keys of the others too. At startup and in a `SyncKeys` ticker, every minute, it multicasts to `LocalKeys` and remembers the public keys of the other replicas, each for 30 minutes after it was last returned, in an `lru.Cache` with that max age and no limit on the weight. A peer that errors is left out with a warning.

The secret config `CompromisedPrivateKey` holds a key whose tokens must be refused. `LocalKeys` returns it as a `JWK` with `Compromised` set and without its public key, and leaves out an unmarked entry of the same key. Whoever collects a marked key keeps it over an unmarked one, returns it in `JWKS` in place of the replica's own key, and does not return it in `LocalKeys`. `Mint` returns `503` rather than sign with a key that is marked by the config of any replica, and chooses its key after the claims transformers ran. `JWKS` reads the replica's own keys and those it collected under one lock, so that it never returns a new key together with the one it replaces unmarked.

Expose three endpoints:

- `Mint` on `:666/mint` - accepts arbitrary claims (`any`), converts them to `jwt.MapClaims` with `utils.NormalizeClaims`, which refuses with a `400` claims that are not an object or that hold a number of magnitude 2^53 or more, runs any registered `ClaimsTransformer` functions in order, normalizes the claims again, now with a `500`, then sets the following non-overridable claims: `iss` (the service hostname as an HTTPS URL), `iat` (5 minutes in the past to handle clock skew), `exp` (TTL + 5 minutes of grace), and a random `jti`. Signs with EdDSA using the primary key and embeds `kid` in the JWT header. Returns `503` if no primary key is configured. Lives on `:666` because compromise allows minting tokens with arbitrary claims, defeating every `requiredClaims` gate downstream.
- `JWKS` on `:888/jwks` - returns the keys of `LocalKeys` and those that the replica holds of its peers, each key once, never nil, so the `keys` member is always present, and `maxAgeSeconds` from `JWKSMaxAge`. Takes an optional `kid`, the ID of the key that the caller needs. If the replica does not hold it, it runs `SyncKeys` before it responds; otherwise it answers alone.
- `LocalKeys` on `:888/local-keys` (no-queue multicast, so every replica responds) - returns the public keys for both primary and alternative entries (whichever are non-nil) as a `[]JWK` slice in standard JWKS format (`kty: OKP`, `crv: Ed25519`, `alg: EdDSA`, `use: sig`).

Expose a public `AddClaimsTransformer(ClaimsTransformer)` method on the `Service` struct that allows callers to register claim mutation hooks before the service starts. Return an error if called after startup.

Config properties: `AuthTokenTTL` (duration, default `720h`, minimum `1m`), `PrivateKey` (secret, callback), `AltPrivateKey` (secret, callback), `CompromisedPrivateKey` (secret), `JWKSMaxAge` (duration, default `15m`, range `[1m,24h]`, how long verifiers may trust a published key).

Use a `sync.RWMutex` to protect the two key entry fields against concurrent reads during `Mint`/`JWKS` and writes during key reload.
