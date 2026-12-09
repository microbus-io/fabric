## Design Rationale

BearerToken is the external token issuer that signs long-lived JWTs for end users using Ed25519 (EdDSA).
It is separate from the access token service (`accesstoken`) which uses ephemeral in-memory keys.
The external issuer uses PEM-configured private keys that are manually rotated, with an alternative key
for graceful rotation.

Key design decisions:
- Ed25519 private keys are configured via `PrivateKey` and `AltPrivateKey` configs (PEM or raw base64 format, secret).
  Their types, `PrivateKeyStr` and `AltPrivateKeyStr`, decode the key in their `Validate` method, so a key that does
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

When `PrivateKey` changes to a different key at runtime, `OnChangedPrivateKey` records the rotation time, and `Mint`
keeps signing with the alternate key (`AltPrivateKey`) for `keyActivationDelay` (10s) before switching to the new
primary. The new primary is published in JWKS immediately, so verifiers fetch it in advance of the first token it
signs. This mirrors the access token service's delayed activation and is what keeps the ingress's JWKS fetch limit
safe (the coupling is documented in `internal/keystore`, under "One fetch per issuer, at most one a second").

The rotation procedure follows from this: set `AltPrivateKey` to the outgoing key, then set `PrivateKey` to the
incoming key. The alternate must hold the *outgoing* key for the delay to help; if the alternate is set to the
incoming key instead, the delay signs with a key verifiers may not yet have, which is the opposite of the intent. If
no alternate is configured, the new primary signs immediately with no overlap. The delay triggers only on a runtime
change between two distinct keys, never at startup.

### JWKS is the replica's complete key set, with a max age

`JWKS` returns the keys of the replica's own config, primary and alternate, and nothing else, so verifiers treat a
response as complete and drop at once any key it omits. That is what ends trust in a withdrawn key: bearer tokens live
for weeks and keep presenting the withdrawn key's `kid`, so no new `kid` prompts verifiers to fetch. Each response
also carries `maxAgeSeconds`, from the `JWKSMaxAge` config (15m by default), and verifiers refresh each key before
that much time has passed since they requested it. A withdrawn key therefore stops verifying within the max age of
the last replica applying the config. Until every replica has applied it, a verifier may fetch from one that has not,
and trust the key again for another max age.
