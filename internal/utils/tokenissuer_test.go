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

package utils

import (
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/testarossa"
)

func TestUtils_TokenIssuer(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	newSignedToken := func(claims jwt.MapClaims) string {
		signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("some-key"))
		assert.NoError(err)
		return signed
	}
	assert.Equal("some.issuer", TokenIssuer(newSignedToken(jwt.MapClaims{"iss": "https://some.issuer"})))
	assert.Equal("some.issuer", TokenIssuer(newSignedToken(jwt.MapClaims{"iss": "some.issuer"})))
	assert.Equal("some.issuer", TokenIssuer(newSignedToken(jwt.MapClaims{"iss": "https://some.issuer", "exp": 1}))) // Expired
	assert.Equal("", TokenIssuer(newSignedToken(jwt.MapClaims{"iss": 5})))
	assert.Equal("", TokenIssuer(newSignedToken(nil)))
	assert.Equal("", TokenIssuer("secret"))
	assert.Equal("", TokenIssuer(""))
}
