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

	"github.com/microbus-io/testarossa"
)

func TestUtils_TrustOfPort(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for port, trust := range map[string]string{"127": "private", "666": "danger", "443": "safe", "888": "safe", "0": "safe", "1270": "safe"} {
		assert.Equal(trust, TrustOfPort(port), port)
		assert.Equal(trust == "safe", IsOrdinaryPort(port), port)
	}
}
