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
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"

	"github.com/microbus-io/errors"
)

// PrivateKeyStr is an Ed25519 private key in PKCS #8 format, either as PEM or as the base64 of the PEM without its header and
// footer. It is the value of the PrivateKey, AltPrivateKey and CompromisedPrivateKey configs. An empty value stands for no key.
type PrivateKeyStr string

// String returns the value as a plain string, which holds the private key: do not log it.
func (k PrivateKeyStr) String() string {
	return string(k)
}

// Key decodes the private key. It returns nil without an error if the value is empty.
func (k PrivateKeyStr) Key() (key ed25519.PrivateKey, err error) {
	return decodeEd25519Key(string(k))
}

// Validate returns an error if the value is not empty and does not decode to an Ed25519 private key.
func (k PrivateKeyStr) Validate() error {
	_, err := k.Key()
	return err // No trace
}

// decodeEd25519Key decodes an Ed25519 private key, given in full PEM format or as a raw base64-encoded DER block
// without the PEM header and footer. It returns nil if the value is empty.
func decodeEd25519Key(value string) (key ed25519.PrivateKey, err error) {
	if value == "" {
		return nil, nil
	}
	var derBytes []byte
	block, _ := pem.Decode([]byte(value))
	if block != nil {
		derBytes = block.Bytes
	} else {
		// Try to decode as raw base64 DER without PEM decorators
		derBytes, err = base64.StdEncoding.DecodeString(strings.TrimSpace(value))
		if err != nil {
			return nil, errors.New("failed to decode PEM block or base64 key data")
		}
	}
	parsed, err := x509.ParsePKCS8PrivateKey(derBytes)
	if err != nil {
		return nil, errors.Trace(err)
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("key is not Ed25519")
	}
	return key, nil
}
