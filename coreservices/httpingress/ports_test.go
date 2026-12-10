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
	"os"
	"path/filepath"
	"testing"

	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/testarossa"
)

func TestHttpingress_ParsePorts(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// No legacy cert files in the test working directory, so bare ports are plaintext.
	specs, err := parsePorts("8080")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{8080, false}}, specs)
	}

	// Explicit marker, whitespace, case-insensitive, and skipped empties.
	specs, err = parsePorts(" , 80 , 443  TLS , 8080 ,")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{80, false}, {443, true}, {8080, false}}, specs)
	}

	// Explicit "80 tls" is a startup error.
	_, err = parsePorts("80 tls")
	assert.Error(err)

	// A marker other than "tls", such as a typo, is an error rather than a port served in plain HTTP
	_, err = parsePorts("443 ssl")
	assert.Error(err)
	_, err = parsePorts("443 tsl")
	assert.Error(err)
	_, err = parsePorts("443 tls extra")
	assert.Error(err)
	specs, err = parsePorts("443 TLS")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{443, true}}, specs)
	}

	// Non-numeric and out-of-range ports.
	_, err = parsePorts("abc")
	assert.Error(err)
	_, err = parsePorts("70000")
	assert.Error(err)

	// A port listed more than once is one listener, TLS if any entry asks for it.
	specs, err = parsePorts("443, 8080, 443 tls, 8080")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{443, true}, {8080, false}}, specs)
	}
}

// TestHttpingress_ParsePortsLegacyCert exercises the bare-port TLS auto-detection, which os.Stats
// httpingress-{port}-cert.pem / -key.pem in the working directory.
func TestHttpingress_ParsePortsLegacyCert(t *testing.T) {
	// No parallel - changes CWD
	assert := testarossa.For(t)
	tmp := t.TempDir()
	// parsePorts only checks file existence; the content does not need to be a real certificate.
	err := os.WriteFile(filepath.Join(tmp, "httpingress-8443-cert.pem"), nil, 0o600)
	if err != nil {
		t.Fatalf("write cert placeholder: %v", err)
	}
	err = os.WriteFile(filepath.Join(tmp, "httpingress-8443-key.pem"), nil, 0o600)
	if err != nil {
		t.Fatalf("write key placeholder: %v", err)
	}
	err = os.WriteFile(filepath.Join(tmp, "httpingress-80-cert.pem"), nil, 0o600)
	if err != nil {
		t.Fatalf("write port-80 cert placeholder: %v", err)
	}
	err = os.WriteFile(filepath.Join(tmp, "httpingress-80-key.pem"), nil, 0o600)
	if err != nil {
		t.Fatalf("write port-80 key placeholder: %v", err)
	}

	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
	err = os.Chdir(tmp)
	if err != nil {
		t.Fatalf("chdir: %v", err)
	}

	// A bare port enables TLS when its legacy port-named cert/key files are present.
	specs, err := parsePorts("8443")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{8443, true}}, specs)
	}

	// Port 80 stays plaintext even though httpingress-80-*.pem exist.
	specs, err = parsePorts("80")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{80, false}}, specs)
	}

	// A bare port without legacy files stays plaintext.
	specs, err = parsePorts("9999")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{9999, false}}, specs)
	}

	// The files are named after the port as written, leading zeros included.
	for _, suffix := range []string{"cert.pem", "key.pem"} {
		err = os.WriteFile(filepath.Join(tmp, "httpingress-08444-"+suffix), nil, 0o600)
		if err != nil {
			t.Fatalf("write placeholder: %v", err)
		}
	}
	specs, err = parsePorts("08444")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{8444, true}}, specs)
	}
	specs, err = parsePorts("8444, 08444")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{8444, true}}, specs)
	}
	specs, err = parsePorts("8444")
	if assert.NoError(err) {
		assert.Equal([]portSpec{{8444, false}}, specs)
	}

	// A pair that cannot be checked counts as present, rather than a plaintext port. Root reads past permissions
	if os.Geteuid() != 0 {
		locked := filepath.Join(tmp, "locked")
		err = os.Mkdir(locked, 0o700)
		if err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		err = os.Symlink(filepath.Join(locked, "cert.pem"), filepath.Join(tmp, "9443-cert.pem"))
		if err != nil {
			t.Fatalf("symlink: %v", err)
		}
		err = os.Symlink(filepath.Join(locked, "key.pem"), filepath.Join(tmp, "9443-key.pem"))
		if err != nil {
			t.Fatalf("symlink: %v", err)
		}
		err = os.Chmod(locked, 0)
		if err != nil {
			t.Fatalf("chmod: %v", err)
		}
		defer os.Chmod(locked, 0o700)
		specs, err = parsePorts("9443")
		if assert.NoError(err) {
			assert.Equal([]portSpec{{9443, true}}, specs)
		}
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
