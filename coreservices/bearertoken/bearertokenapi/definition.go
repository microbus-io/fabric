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

package bearertokenapi

import (
	"time"

	"github.com/microbus-io/fabric/define"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "bearer.token.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "BearerToken"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 15

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `BearerToken issues the long-lived JWTs with which users and other external actors authenticate to the application, signed with Ed25519 keys.`

/*
AuthTokenTTL is how long a token is valid after it is minted. A change applies only to tokens that are minted after it.
*/
var AuthTokenTTL = define.Config{ // MARKER: AuthTokenTTL
	Name:       "AuthTokenTTL",
	Value:      time.Duration(0),
	Default:    "720h",
	Validation: "dur [1m,]",
}

/*
PrivateKey is the Ed25519 private key that signs the tokens, in PKCS #8 format, either as PEM or as the base64 of the PEM
without its header and footer. If it is not set at startup, each replica generates a key of its own in the LOCAL and
TESTING deployments, and the tokens that it signed are no longer accepted after a restart. In other deployments, Mint
fails with a 503 without a key.
*/
var PrivateKey = define.Config{ // MARKER: PrivateKey
	Name:     "PrivateKey",
	Value:    PrivateKeyStr(""),
	Secret:   true,
	Callback: true,
}

/*
AltPrivateKey is another Ed25519 private key whose tokens are accepted, in the same format as PrivateKey. It is used to
rotate keys without signing out users. Set PrivateKey to the new key and AltPrivateKey to the old key together. A
running replica goes on signing with the old key for 10 seconds after it applies the change. Remove the old key once its
tokens expire, which is AuthTokenTTL and 10 minutes after the last replica applied the change.
*/
var AltPrivateKey = define.Config{ // MARKER: AltPrivateKey
	Name:     "AltPrivateKey",
	Value:    PrivateKeyStr(""),
	Secret:   true,
	Callback: true,
}

/*
CompromisedPrivateKey is an Ed25519 private key whose tokens must be refused, in the same format as PrivateKey. To replace
a compromised key, move it here from PrivateKey or AltPrivateKey and set PrivateKey to a new key, together, which signs out
the users that hold its tokens, within JWKSMaxAge after the last replica applied the change. Leave it here for 30 minutes
after that replica applied the change, or for JWKSMaxAge if that is longer.
*/
var CompromisedPrivateKey = define.Config{ // MARKER: CompromisedPrivateKey
	Name:   "CompromisedPrivateKey",
	Value:  PrivateKeyStr(""),
	Secret: true,
}

/*
JWKSMaxAge is how long a caller may trust a key that JWKS returns, unless a later response returns the key again. It
bounds how long the tokens of a compromised key are still accepted.
*/
var JWKSMaxAge = define.Config{ // MARKER: JWKSMaxAge
	Name:       "JWKSMaxAge",
	Value:      time.Duration(0),
	Default:    "15m",
	Validation: "dur [1m,24h]",
}

/*
Mint signs a bearer token, a long-lived JWT with which a user or another external actor authenticates to the application,
with the claims that the caller gives it. Call it from the microservice that signs users in, once it has validated their
credentials, and return the token to the client. The client sends the token to the HTTP ingress in the header
Authorization: Bearer, or in a cookie named Authorization.

Mint does not check who the caller is or whether the claims are true: any microservice that can reach it on port :666
can sign in as any user with any role. The claims transformers of the application can change the claims before they are
signed. Mint then sets iss, iat, exp and jti, whatever the caller or a transformer set them to. The token is valid for
AuthTokenTTL, 30 days by default, and for 5 more minutes to allow for clock skew.

Claims that are not a JSON object are refused with a 400, and so is a claim that holds a number of magnitude 2^53 or
more, which a reader of the token would round. Write such a number as a string. Mint fails with a 503 if PrivateKey is
not set, or if it is known to be compromised.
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
JWKS returns the public keys that bearer tokens are signed with, in JWKS format, and the number of seconds that a caller
may trust them. The HTTP ingress verifies the bearer tokens of requests by itself, so call JWKS only to verify a token in
your own code.

The replica that responds returns its own keys and those that it last collected from the others, which differ only while
a change of the keys rolls out. Name the key that you need, from the kid header of the token, and the replica collects
the keys again before it responds if it does not hold that one.

You may trust a key for the returned max age, counted from when you sent the request, and no longer unless a later
response returns the key again. Refuse a key that is marked as compromised at once and for that long, even if another
response returns the key without the mark.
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
LocalKeys returns the public keys of this replica alone, in JWKS format, and the key that its config declares compromised.
The replicas call it to share their keys, and no other microservice can: call JWKS instead.
*/
var LocalKeys = define.Function{ // MARKER: LocalKeys
	Name: "LocalKeys",
	Host: Hostname, Method: "ANY", Route: ":127/local-keys",
	LoadBalancing: define.None,
	In:            LocalKeysIn{}, Out: LocalKeysOut{},
}

// LocalKeysIn are the input arguments of LocalKeys.
type LocalKeysIn struct { // MARKER: LocalKeys
}

// LocalKeysOut are the output arguments of LocalKeys.
type LocalKeysOut struct { // MARKER: LocalKeys
	Keys []JWK `json:"keys"`
}

/*
SyncKeys collects the public keys of the other replicas, for JWKS to return along with the replica's own.
*/
var SyncKeys = define.Ticker{ // MARKER: SyncKeys
	Name:     "SyncKeys",
	Interval: "1m",
}
