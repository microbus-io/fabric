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
const Version = 11

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `AccessToken generates short-lived JWTs signed with ephemeral Ed25519 keys for internal actor propagation.`

// KeyRotationInterval is the duration between Ed25519 key rotations.
var KeyRotationInterval = define.Config{ // MARKER: KeyRotationInterval
	Name:       "KeyRotationInterval",
	Value:      time.Duration(0),
	Default:    "6h",
	Validation: "dur [2h,]",
}

// MaxTokenLifetime is the maximum token lifetime regardless of the request's time budget.
var MaxTokenLifetime = define.Config{ // MARKER: MaxTokenLifetime
	Name:       "MaxTokenLifetime",
	Value:      time.Duration(0),
	Default:    "15m",
	Validation: "dur [1s,15m]",
}

// JWKSMaxAge is how long a caller may trust a key that JWKS returns before it must fetch the keys again.
var JWKSMaxAge = define.Config{ // MARKER: JWKSMaxAge
	Name:       "JWKSMaxAge",
	Value:      time.Duration(0),
	Default:    "15m",
	Validation: "dur [1m,24h]",
}

/*
Mint signs a JWT with the given claims. The token's lifetime is the request's time budget, capped at MaxTokenLifetime.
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
JWKS returns the public keys of all replicas in JWKS format, along with the number of seconds a caller may trust them.
A replica returns its own keys and those that it last collected from the others, which can miss a key that is new. If
the caller names the key that it needs, and the replica does not hold it, the replica collects the keys again before it
responds. A caller refreshes each key within the returned max age after it sent the request. It may trust a key that no
later response renews for another 15 minutes, the longest that a token can live, since the replica that signed it may
have shut down, and no longer.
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
LocalKeys returns the public keys that this replica holds, in JWKS format: its own, and those that it collected from the
others, each with the time that it expires. It returns only its own if the caller already holds the same keys.
*/
var LocalKeys = define.Function{ // MARKER: LocalKeys
	Name: "LocalKeys",
	Host: Hostname, Method: "ANY", Route: ":888/local-keys",
	LoadBalancing: define.None,
	In:            LocalKeysIn{}, Out: LocalKeysOut{},
}

// LocalKeysIn are the input arguments of LocalKeys.
type LocalKeysIn struct { // MARKER: LocalKeys
	KnownHash string `json:"knownHash,omitzero" jsonschema_description:"KnownHash is the hash of the IDs of the keys that the caller holds, if any"`
}

// LocalKeysOut are the output arguments of LocalKeys.
type LocalKeysOut struct { // MARKER: LocalKeys
	Keys []JWK `json:"keys,omitzero"`
}

// RotateKey checks if the current key has exceeded the rotation interval and generates a new key pair if so.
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
