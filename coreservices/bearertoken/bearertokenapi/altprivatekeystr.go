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
	"crypto/ed25519"
)

// AltPrivateKeyStr is the value of the AltPrivateKey config: an Ed25519 private key in PEM or raw base64 format.
type AltPrivateKeyStr string

// String returns the value as a plain string.
func (k AltPrivateKeyStr) String() string {
	return string(k)
}

// Key decodes the key. It returns nil if the value is empty.
func (k AltPrivateKeyStr) Key() (key ed25519.PrivateKey, err error) {
	return decodeEd25519Key(string(k))
}

// Validate returns an error if the key does not decode.
func (k AltPrivateKeyStr) Validate() error {
	_, err := k.Key()
	return err // No trace
}
