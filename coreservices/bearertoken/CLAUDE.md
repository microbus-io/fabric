## Design Rationale

BearerToken is the external token issuer that signs long-lived JWTs for end users using Ed25519 (EdDSA).
It is separate from the access token service (`accesstoken`) which uses ephemeral in-memory keys.
The external issuer uses PEM-configured private keys that are manually rotated, with an alternative key
for graceful rotation.

Key design decisions:
- Ed25519 private keys are configured via `PrivateKey` and `AltPrivateKey` configs (PEM or raw base64 format, secret).
  Their type, `PrivateKeyStr`, decodes the key in its `Validate` method, so a key that does
  not decode refuses startup, or the refresh that brings it, before the value is committed
- The JWKS endpoint exposes corresponding public keys for external verification
- Token TTL is configurable (default 720h) for long-lived end-user tokens
- Two keys can be active simultaneously during rotation: current + alternative
- The `kid` header in issued JWTs identifies which key was used for signing

### Mint is a trust root

`Mint` runs on `:666` and signs whatever claims the authenticator supplies; it is the external identity root of the
deployment. It cannot be secured with `requiredClaims` or an in-handler claim check - that is circular, since minting
is how a caller obtains a verified claim in the first place. The only technical control is the `:666` `PUB` ACL;
isolation and a CI allow-list (in the production deployment guide's trust-root hardening section) are the operational
controls.

### Rotation delays activating the new primary key

When `PrivateKey` changes at runtime, `OnChangedPrivateKey` records the time, and for `keyActivationDelay` (5 minutes)
after it `Mint` signs with `AltPrivateKey`, if there is one, rather than with the new primary. JWKS publishes the new
primary at once. Replicas apply a change at different times: the configurator asks every microservice to fetch its
values when it starts and every 5 minutes, and a fetch can reach a configurator replica that does not have the change
yet. A verifier asks one replica for the keys and takes its response as the complete key set, so it refuses a token
signed with a key that the replica it asked does not publish yet. The delay gives the change time to reach every replica
before any signs with the new key, unless the configurator's own deployment takes longer. `Mint` reads `AltPrivateKey`
when it signs, so the delay does not depend on which of the two configs changes first. Without an alternate key the new
primary signs at once, as when a compromised key is replaced.

Rotate keys in one config change: `PrivateKey` to the incoming key and `AltPrivateKey` to the outgoing one. Remove
`AltPrivateKey` once the tokens that the outgoing key signed have expired, `AuthTokenTTL` after the change. Removing it
sooner signs out the users that hold them, so rotate keys no more often than `AuthTokenTTL`, or accept the sign-outs.

The delay does not apply at startup: a replica that starts cannot tell a rotation from a restart, and delaying every
startup would sign with the outgoing key for as long as `AltPrivateKey` is set. A replica that starts during the change,
such as in a deployment of its bundle, signs with the incoming key at once, and a verifier that asks a replica still on
the outgoing config refuses its tokens. When that can happen, rotate in two changes: first set `AltPrivateKey` to the
incoming key, so that every replica publishes it, then swap the two.

Do not have verifiers multicast to every replica for its keys instead: a multicast goes over NATS whenever it is
connected, so an ingress bundled with the bearer token service could no longer reach it in process.

The delay also keeps the verifiers' JWKS fetch limit safe (`internal/keystore`, under "One fetch per issuer, at most one
a second").

### JWKS is the replica's complete key set, with a max age

`JWKS` returns the keys of the replica's own config, primary and alternate, and nothing else, so verifiers treat a
response as complete and drop at once any key it omits. That is what ends trust in a withdrawn key: bearer tokens live
for weeks and keep presenting the withdrawn key's `kid`, so no new `kid` prompts verifiers to fetch. Each response
also carries `maxAgeSeconds`, from the `JWKSMaxAge` config (15m by default), and verifiers refresh each key before
that much time has passed since they requested it. A withdrawn key therefore stops verifying within the max age of
the last replica applying the config. Until every replica has applied it, a verifier may fetch from one that has not,
and trust the key again for another max age.
