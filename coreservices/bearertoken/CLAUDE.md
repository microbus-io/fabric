# bearer.token.core

## Design Rationale

BearerToken is the external token issuer that signs long-lived JWTs for end users using Ed25519 (EdDSA).
It is separate from the access token service (`accesstoken`) which uses ephemeral in-memory keys.
The external issuer uses PEM-configured private keys that are manually rotated, with an alternative key
for graceful rotation.

Key design decisions:
- Ed25519 private keys are configured via `PrivateKey` and `AltPrivateKey` configs (PEM or raw base64 format, secret).
  Their type, `PrivateKeyStr`, decodes the key in its `Validate` method, so a key that does
  not decode refuses startup, or the refresh that brings it, before the value is committed
- The JWKS endpoint exposes the corresponding public keys, of every replica, for external verification
- Token TTL is configurable (default 720h) for long-lived end-user tokens
- Two keys can be active simultaneously during rotation: current + alternative
- The `kid` header in issued JWTs identifies which key was used for signing
- `Mint` refuses a number of 2^53 or more in the claims, for the reason that the notes of `accesstoken` give

### Mint is a trust root

`Mint` runs on `:666` and signs whatever claims the authenticator supplies; it is the external identity root of the
deployment. It cannot be secured with `requiredClaims` or an in-handler claim check - that is circular, since minting
is how a caller obtains a verified claim in the first place. The only technical control is the `:666` `PUB` ACL;
isolation and a CI allow-list (in the production deployment guide's trust-root hardening section) are the operational
controls.

### Rotation delays activating the new primary key

When `PrivateKey` changes at runtime, `OnChangedPrivateKey` records the time, and for `keyActivationDelay` (10s) after
it `Mint` signs with `AltPrivateKey`, if there is one, rather than with the new primary. The replica publishes the new
primary at once, so verifiers that ask it can fetch the key before the first token it signs. `Mint` reads
`AltPrivateKey` when it signs, so the delay does not depend on which of the two configs changes first. Without an
alternate key the new primary signs at once, as when a compromised key is replaced. The delay does not apply at startup,
since a replica that starts cannot tell a rotation from a restart.

A rotation takes two steps:

1. Set `PrivateKey` to the incoming key and `AltPrivateKey` to the outgoing one. While the change rolls out, replicas sign
   with either key, and each publishes both, as the next section describes.
2. Remove `AltPrivateKey` once the tokens that the outgoing key signed have expired, which is `AuthTokenTTL` and 10 minutes
   after the last replica applied step 1. That replica signs with the outgoing key for 10 seconds more, and a token lives
   for 5 minutes past `AuthTokenTTL`, to allow for clock skew. Removing the key sooner, as for a compromised key, signs out
   the users that hold its tokens. So rotate keys no more often than that, or accept the sign-outs.

### Any replica answers for the keys of all

Replicas apply a change of the keys at different times, through a deployment or a refresh of the configs, while a verifier
asks one of them for the keys. If that one published only its own, a token that another replica signed with the incoming
key would be refused, and its user signed out. So each replica holds the public keys of the others too. `SyncKeys` collects
them at startup and once a minute, with a multicast to `LocalKeys`, and `JWKS` collects them at once when a verifier names
a key that the replica does not hold. The notes of `accesstoken` give the reasons for this design, and for not having
`JWKS` multicast at each call or replicas announce their keys.

A verifier names the key of the token at hand, so a user whose token was signed with a withdrawn key costs a multicast at
each fetch, as does a made-up key ID. The second that a verifier pauses after such a fetch bounds both.

### A withdrawn key goes by age

A replica drops a key of its own as soon as its config does, and one of another replica 30 minutes (`peerKeyRetention`)
after it last collected it, so that collections that miss a replica do not withdraw its key. The keys of others are held
in an `lru.Cache` without a limit on their weight, so only their age removes them.

Nor do verifiers take a response that omits a key for its withdrawal, since the replica that answered may not have
collected the key yet. They trust a key until its max age, `maxAgeSeconds` in the response, from the `JWKSMaxAge` config
(15m by default), counted from when they requested it. That is what ends trust in a withdrawn key, as bearer tokens live
for weeks and keep presenting its `kid`. So a withdrawn key stops verifying within the max age and 30 minutes of the
last replica applying the config, 45 minutes by default. To withdraw a compromised key sooner, restart the replicas once
all of them have the new config, since a replica that starts collects only the keys that the others hold in their own
configs. That leaves the max age.

Do not have a replica pass on the keys of others: a withdrawn key could then outlive the last replica that holds it, by
going from one to another.
