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

package httpingress

import (
	"testing"

	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/testarossa"
)

func TestHttpingress_PortsEntries(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	entries, err := httpingressapi.PortsStr(" , 80 , 443  TLS , 8080 ,").Entries()
	if assert.NoError(err) {
		assert.Equal([]httpingressapi.PortEntry{{Port: 80}, {Port: 443, TLS: true}, {Port: 8080}}, entries)
	}

	for _, value := range []httpingressapi.PortsStr{
		"80 tls",        // Port 80 cannot be TLS
		"443 ssl",       // Unknown marker
		"443 tsl",       // A typo of the marker
		"443 tls extra", // Anything after the marker
		"abc",           // Not a number
		"70000",         // Out of range
		"0",             // Out of range
		"08443",         // Not written plainly
		"8443.0",        // Not written plainly
		"+8443",         // Not written plainly
		"443, 443 tls",  // Listed twice
	} {
		_, err = value.Entries()
		assert.Error(err, string(value))
	}
}

func TestHttpingress_ParseAllowedInternalPorts(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Empty string yields an empty set, not an error.
	set, err := allowedInternalPorts("")
	if assert.NoError(err) {
		assert.Equal(0, len(set))
	}

	// Single port and a range; whitespace tolerated.
	set, err = allowedInternalPorts(" 1234 , 10000-10002 ")
	if assert.NoError(err) {
		assert.Equal(4, len(set))
		assert.True(set[1234])
		assert.True(set[10000])
		assert.True(set[10001])
		assert.True(set[10002])
	}

	// Range bounds at the edges of the allowed window.
	set, err = allowedInternalPorts("1024, 65535")
	if assert.NoError(err) {
		assert.True(set[1024])
		assert.True(set[65535])
	}

	// Errors: below the floor, above the ceiling, inverted range, non-numeric.
	for _, bad := range []string{"1023", "65536", "999-1100", "5000-4000", "abc", "100-200"} {
		_, err = allowedInternalPorts(bad)
		assert.Error(err)
	}
}

// allowedInternalPorts parses the AllowedInternalPorts config.
func allowedInternalPorts(value string) (map[int]bool, error) {
	return httpingressapi.AllowedInternalPortsStr(value).Ports()
}
