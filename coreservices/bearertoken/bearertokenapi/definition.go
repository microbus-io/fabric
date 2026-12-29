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
const Version = 14

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `BearerToken signs long-lived JWTs with Ed25519 keys for external actor authentication.`

// AuthTokenTTL sets the TTL of the JWT.
var AuthTokenTTL = define.Config{ // MARKER: AuthTokenTTL
	Name:       "AuthTokenTTL",
	Value:      time.Duration(0),
	Default:    "720h",
	Validation: "dur [1m,]",
}

// PrivateKey is the Ed25519 private key used to sign JWTs, in PEM or raw base64 format.
var PrivateKey = define.Config{ // MARKER: PrivateKey
	Name:     "PrivateKey",
	Value:    PrivateKeyStr(""),
	Secret:   true,
	Callback: true,
}

/*
AltPrivateKey is an alternative Ed25519 private key used during key rotation, in PEM or raw base64 format.
JWKS publishes it beside PrivateKey. To rotate keys, set PrivateKey to the new key and this one to the old key
together, then remove the old key once its tokens expire.
*/
var AltPrivateKey = define.Config{ // MARKER: AltPrivateKey
	Name:     "AltPrivateKey",
	Value:    PrivateKeyStr(""),
	Secret:   true,
	Callback: true,
}

/*
CompromisedPrivateKey is an Ed25519 private key whose tokens must be refused, in PEM or raw base64 format. To replace a
compromised key, move it here from PrivateKey or AltPrivateKey and set PrivateKey to a new key, together, which signs out
the users that hold its tokens. Leave it here for 30 minutes after the last replica applied the change, or for JWKSMaxAge
if that is longer.
*/
var CompromisedPrivateKey = define.Config{ // MARKER: CompromisedPrivateKey
	Name:   "CompromisedPrivateKey",
	Value:  PrivateKeyStr(""),
	Secret: true,
}

// JWKSMaxAge is how long a caller may trust a key that JWKS returns before it must fetch the keys again.
var JWKSMaxAge = define.Config{ // MARKER: JWKSMaxAge
	Name:       "JWKSMaxAge",
	Value:      time.Duration(0),
	Default:    "15m",
	Validation: "dur [1m,24h]",
}

/*
Mint signs a JWT with the given claims.
Claims with a number of magnitude 2^53 or more are refused with a 400, since a reader of the token would round it: use a string.
*/
var Mint = define.Function{ // MARKER: Mint
	Name: "Mint",
	Host: Hostname, Method: "ANY", Route: ":666/mint",
	In: MintIn{}, Out: MintOut{},
}

// MintIn are the input arguments of Mint.
type MintIn struct { // MARKER: Mint
	Claims any `json:"claims,omitzero"`
}

// MintOut are the output arguments of Mint.
type MintOut struct { // MARKER: Mint
	Token string `json:"token,omitzero"`
}

/*
JWKS returns the public keys of the token issuer in JWKS format, and the number of seconds a caller may trust them.
A replica returns its own keys and those that it last collected from the others, which differ only while a change of
the keys rolls out. If the caller names the key that it needs, and the replica does not hold it, the replica collects
the keys again before it responds. A caller may trust each key for the returned max age after it sent the request, and
must not trust it longer unless a later response renews it. It must refuse a key that is marked as compromised at once and
for that long, also if another replica returns the key without the mark.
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
	MaxAgeSeconds int   `json:"maxAgeSeconds,omitzero"`
}

/*
LocalKeys returns the public keys of this replica alone, in JWKS format, and the key that its config declares compromised.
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
	Keys []JWK `json:"keys,omitzero"`
}

/*
SyncKeys collects the public keys of the other replicas, for JWKS to return along with the replica's own.
*/
var SyncKeys = define.Ticker{ // MARKER: SyncKeys
	Name:     "SyncKeys",
	Interval: "1m",
}
