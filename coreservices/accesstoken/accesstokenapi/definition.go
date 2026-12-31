/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package accesstokenapi

import (
	"time"

	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "access.token.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "AccessToken"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 13

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `AccessToken issues the short-lived JWTs that carry the actor of a request between microservices, signed with ephemeral Ed25519 keys.`

/*
KeyRotationInterval is how long a replica signs tokens with a key before it generates another. Each replica has a key of
its own, which it keeps only in memory, and checks every 10 minutes whether the key is due. The tokens that the previous
key signed stay valid until they expire.
*/
var KeyRotationInterval = define.Config{ // MARKER: KeyRotationInterval
	Name:       "KeyRotationInterval",
	Value:      time.Duration(0),
	Default:    "6h",
	Validation: "dur [2h,]",
}

/*
MaxTokenLifetime is the most time that a token is valid for, even if the time budget of the call to Mint is longer. A
request that goes on for longer than its token is valid fails with a 401 when it calls another microservice.
*/
var MaxTokenLifetime = define.Config{ // MARKER: MaxTokenLifetime
	Name:       "MaxTokenLifetime",
	Value:      time.Duration(0),
	Default:    "15m",
	Validation: "dur [1s,15m]",
}

/*
JWKSMaxAge is how long a caller may trust a key that JWKS returns, unless a later response returns the key again. The
caller adds 15 minutes for the last tokens of a replica that shut down.
*/
var JWKSMaxAge = define.Config{ // MARKER: JWKSMaxAge
	Name:       "JWKSMaxAge",
	Value:      time.Duration(0),
	Default:    "15m",
	Validation: "dur [1m,24h]",
}

/*
Mint signs an access token, a short-lived JWT that carries the actor of a request between microservices, with the claims
that the caller gives it. The HTTP ingress mints one for a request that arrives with a valid bearer token, and the token
follows the request from there. So call Mint only to call a microservice as another actor or with other claims, and mint
a token for each request rather than keep one.

Mint does not check who the caller is or whether the claims are true: any microservice that can reach it on port :666
can take on any identity and role. The claims transformers of the application can change the claims before they are
signed. Mint then sets iss, idp, iat, exp and jti, whatever the caller or a transformer set them to. The idp is the iss
of the claims that the caller gave, or their idp if they come from an access token, so that a token minted from the
claims of the current actor keeps its identity provider.

The token is valid for the time budget of the call to Mint, up to MaxTokenLifetime, and for 5 more seconds to allow for
clock skew. The time budget is the time left until the deadline of the caller's context, or 15 minutes if it has none.

Claims that are not a JSON object are refused with a 400, and so is a claim that holds a number of magnitude 2^53 or
more, which a reader of the token would round. Write such a number as a string.
*/
var Mint = define.Function{ // MARKER: Mint
	Name: "Mint",
	Host: Hostname, Method: "ANY", Route: ":666/mint",
	In: MintIn{}, Out: MintOut{},
}

// MintIn are the input arguments of Mint.
type MintIn struct { // MARKER: Mint
	Claims any `json:"claims,omitzero" jsonschema_description:"Claims are the claims of the token, a JSON object"`
}

// MintOut are the output arguments of Mint.
type MintOut struct { // MARKER: Mint
	Token string `json:"token"`
}

/*
JWKS returns the public keys that access tokens are signed with, in JWKS format, and the number of seconds that a caller
may trust them. Microbus verifies the actor of each request by itself, so call JWKS only to verify a token in your own
code.

Each replica signs with a key of its own. The replica that responds returns its own keys and those that it last
collected from the others, which can miss a new key. Name the key that you need, from the kid header of the token, and
the replica collects the keys again before it responds if it does not hold that one.

You may trust a key for the returned max age, counted from when you sent the request. Fetch the keys again within that
time. If no later response returns the key, you may trust it for another 15 minutes and no longer, since the replica
that signed with it may have shut down while its last tokens are still in use.
*/
var JWKS = define.Function{ // MARKER: JWKS
	Name: "JWKS",
	Host: Hostname, Method: "ANY", Route: ":888/jwks",
	In: JWKSIn{}, Out: JWKSOut{},
}

// JWKSIn are the input arguments of JWKS.
type JWKSIn struct { // MARKER: JWKS
	KID string `json:"kid,omitzero" jsonschema_description:"KID is the ID of the key that the caller needs, if any"`
}

// JWKSOut are the output arguments of JWKS.
type JWKSOut struct { // MARKER: JWKS
	Keys          []JWK `json:"keys"`
	MaxAgeSeconds int   `json:"maxAgeSeconds"`
}

/*
LocalKeys returns the public keys that this replica holds, in JWKS format: its own, and those that it collected from the
others, each with the time that it expires. It returns only its own if the caller already holds the same keys. The
replicas call it to share their keys, and no other microservice can: call JWKS instead.
*/
var LocalKeys = define.Function{ // MARKER: LocalKeys
	Name: "LocalKeys",
	Host: Hostname, Method: "ANY", Route: ":127/local-keys",
	LoadBalancing: define.None,
	In:            LocalKeysIn{}, Out: LocalKeysOut{},
}

// LocalKeysIn are the input arguments of LocalKeys.
type LocalKeysIn struct { // MARKER: LocalKeys
	KnownHash string `json:"knownHash,omitzero" jsonschema_description:"KnownHash is the hash of the IDs of the keys that the caller holds, if any"`
}

// LocalKeysOut are the output arguments of LocalKeys.
type LocalKeysOut struct { // MARKER: LocalKeys
	Keys []JWK `json:"keys"`
}

/*
RotateKey generates a new signing key for this replica once the current one is older than KeyRotationInterval. The
previous key goes on signing for 2 more minutes, in which the other replicas collect the new one.
*/
var RotateKey = define.Ticker{ // MARKER: RotateKey
	Name:     "RotateKey",
	Interval: "10m",
}

/*
SyncKeys collects the public keys that the other replicas hold, for JWKS to return along with the replica's own.
*/
var SyncKeys = define.Ticker{ // MARKER: SyncKeys
	Name:     "SyncKeys",
	Interval: "1m",
}
