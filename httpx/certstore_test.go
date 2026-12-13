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

package httpx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

// writePEMPair generates a self-signed certificate that is valid for a day and writes it to certPath/keyPath.
func writePEMPair(t *testing.T, certPath, keyPath string, notBefore time.Time, dnsNames ...string) {
	t.Helper()
	writePEMPairUntil(t, certPath, keyPath, notBefore, notBefore.Add(24*time.Hour), dnsNames...)
}

// writePEMPairUntil generates a self-signed certificate and writes it to certPath/keyPath.
func writePEMPairUntil(t *testing.T, certPath, keyPath string, notBefore, notAfter time.Time, dnsNames ...string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	commonName := ""
	if len(dnsNames) > 0 {
		commonName = dnsNames[0]
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(notBefore.UnixNano()),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              dnsNames,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	err = os.WriteFile(certPath, certPEM, 0o600)
	if err != nil {
		t.Fatalf("write cert: %v", err)
	}
	err = os.WriteFile(keyPath, keyPEM, 0o600)
	if err != nil {
		t.Fatalf("write key: %v", err)
	}
}

// writeTokenCert writes a {token}-cert.pem + -key.pem pair into dir.
func writeTokenCert(t *testing.T, dir, token string, notBefore time.Time, dnsNames ...string) {
	t.Helper()
	writePEMPair(t,
		filepath.Join(dir, token+certFileSuffix),
		filepath.Join(dir, token+keyFileSuffix),
		notBefore, dnsNames...)
}

// writeDefaultCert writes the server-wide default pair (no token).
func writeDefaultCert(t *testing.T, dir string, notBefore time.Time, dnsNames ...string) {
	t.Helper()
	writePEMPair(t,
		filepath.Join(dir, serverDefaultCertName),
		filepath.Join(dir, serverDefaultKeyName),
		notBefore, dnsNames...)
}

func TestHttpx_CertStoreExactAndWildcard(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	writeTokenCert(t, dir, "app", now, "app.example.com")
	writeTokenCert(t, dir, "wild", now, "*.wild.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	// Exact SAN match.
	c, err := cs.Get(443, "app.example.com")
	if assert.NoError(err) {
		assert.Equal("app.example.com", c.Leaf.DNSNames[0])
	}

	// Wildcard replaces exactly one label.
	c, err = cs.Get(443, "anything.wild.example.com")
	if assert.NoError(err) {
		assert.Equal("*.wild.example.com", c.Leaf.DNSNames[0])
	}

	// The wildcard does not match the bare parent, and there is no port default.
	_, err = cs.Get(443, "wild.example.com")
	assert.Error(err)

	// Unknown name with no port default fails the handshake.
	_, err = cs.Get(443, "no.match.test")
	assert.Error(err)
}

func TestHttpx_CertStoreExactBeatsWildcard(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	writeTokenCert(t, dir, "wildcard", now, "*.example.com")
	writeTokenCert(t, dir, "exact", now, "api.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	c, err := cs.Get(443, "api.example.com")
	if assert.NoError(err) {
		assert.Equal("api.example.com", c.Leaf.DNSNames[0])
	}

	// A different sub-domain still falls through to the wildcard.
	c, err = cs.Get(443, "other.example.com")
	if assert.NoError(err) {
		assert.Equal("*.example.com", c.Leaf.DNSNames[0])
	}
}

func TestHttpx_CertStorePortDefaultFallback(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	// A purely numeric token registers the per-listener default for that port.
	writeTokenCert(t, dir, "443", now, "default.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	// No SNI match, but the :443 listener has a port-named default.
	c, err := cs.Get(443, "unknown.host")
	if assert.NoError(err) {
		assert.Equal("default.example.com", c.Leaf.DNSNames[0])
	}

	// A different listener port has no default and fails closed.
	_, err = cs.Get(8443, "unknown.host")
	assert.Error(err)

	// The default cert is still reachable by its SAN.
	_, err = cs.Get(8443, "default.example.com")
	assert.NoError(err)
}

func TestHttpx_CertStoreServes(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()

	// A store without certificates serves nothing, loaded or not
	cs := NewCertStore(dir, nil)
	assert.False(cs.ServesPort(443))
	assert.False(cs.ServesNames())
	cs.Load(context.Background())
	assert.False(cs.ServesPort(443))
	assert.False(cs.ServesNames())

	// A certificate matched only by its SAN serves clients that name a host it covers, on no port in particular
	writeTokenCert(t, dir, "mail", time.Now().Add(-time.Hour), "mail.example.com")
	cs.Load(context.Background())
	assert.False(cs.ServesPort(443))
	assert.True(cs.ServesNames())

	// A certificate named for the port serves any client of that port
	writeTokenCert(t, dir, "443", time.Now().Add(-time.Hour), "app.example.com")
	cs.Load(context.Background())
	assert.True(cs.ServesPort(443))
	assert.False(cs.ServesPort(8443))
}

func TestHttpx_CertStoreServerDefaultFallback(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	// The server-wide default has no token in its filename.
	writeDefaultCert(t, dir, now, "server-default.example.com")
	// A port-named cert: takes precedence over the server default for its own port.
	writeTokenCert(t, dir, "443", now, "port-default.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	// Unknown SNI on a listener with a port-named default returns the port default, not the
	// server-wide default.
	c, err := cs.Get(443, "unknown.host")
	if assert.NoError(err) {
		assert.Equal("port-default.example.com", c.Leaf.DNSNames[0])
	}

	// Unknown SNI on a listener without a port-named default falls through to the server-wide
	// default.
	c, err = cs.Get(8443, "unknown.host")
	if assert.NoError(err) {
		assert.Equal("server-default.example.com", c.Leaf.DNSNames[0])
	}

	// The server default's SAN is still reachable by exact match.
	c, err = cs.Get(8443, "server-default.example.com")
	if assert.NoError(err) {
		assert.Equal("server-default.example.com", c.Leaf.DNSNames[0])
	}
}

func TestHttpx_CertStoreNewestNotBeforeWins(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	older := time.Now().Add(-3 * time.Hour)
	newer := time.Now().Add(-1 * time.Hour)
	// Both cover the same name; the one with the later NotBefore must win deterministically,
	// regardless of file name order.
	writeTokenCert(t, dir, "zold", older, "dup.example.com")
	writeTokenCert(t, dir, "anew", newer, "dup.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	c, err := cs.Get(443, "dup.example.com")
	if assert.NoError(err) {
		assert.Equal(newer.Unix(), c.Leaf.NotBefore.Unix())
	}
}

// TestHttpx_CertStorePrefixedTokenBackCompat verifies that legacy filenames like
// "httpingress-443-cert.pem" yield token "443" by extracting the substring after the last "-".
func TestHttpx_CertStorePrefixedTokenBackCompat(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	// Legacy prefixed form. Token = the substring after the last "-", i.e. "443".
	writeTokenCert(t, dir, "httpingress-443", now, "legacy.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	// Port 443 default served on unknown-SNI lookup.
	c, err := cs.Get(443, "unknown.host")
	if assert.NoError(err) {
		assert.Equal("legacy.example.com", c.Leaf.DNSNames[0])
	}
}

// TestHttpx_CertStorePortDefaultTiebreak verifies that two files claiming the same numeric token
// (e.g. "443-cert.pem" and "httpingress-443-cert.pem" coexisting) resolve by newest NotBefore.
func TestHttpx_CertStorePortDefaultTiebreak(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	older := time.Now().Add(-3 * time.Hour)
	newer := time.Now().Add(-1 * time.Hour)
	// Both claim port 443 via the numeric token. Different SANs so we can identify which won.
	writeTokenCert(t, dir, "httpingress-443", older, "legacy.example.com")
	writeTokenCert(t, dir, "443", newer, "new.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	c, err := cs.Get(443, "unknown.host")
	if assert.NoError(err) {
		assert.Equal(newer.Unix(), c.Leaf.NotBefore.Unix())
	}
}

// A certificate that is not valid yet neither replaces nor hides a valid one, and is served from the moment that it is
// valid, with no reload.
func TestHttpx_CertStoreNotYetValid(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		assert := testarossa.For(t)
		dir := t.TempDir()
		log := &certTestLogger{}
		current := time.Now().Add(-time.Hour)
		writeTokenCert(t, dir, "current", current, "same.example.com", "*.example.com")
		writeTokenCert(t, dir, "443", current, "port.test")
		cs := NewCertStore(dir, log)
		cs.Load(t.Context())

		soon := time.Now().Add(time.Hour)
		writeTokenCert(t, dir, "soon", soon, "same.example.com", "exact.example.com", "new.test")
		writeTokenCert(t, dir, "new-443", soon, "port.test")
		writeTokenCert(t, dir, "8443", soon)
		assert.True(cs.ReloadIfChanged(t.Context()))
		assert.True(log.warned("soon-cert.pem"))
		assert.False(log.warned("Shadowed"), log.all())

		serves := func(port int, name string, notBefore time.Time) {
			t.Helper()
			c, err := cs.Get(port, name)
			if assert.NoError(err) {
				assert.Equal(notBefore.Unix(), c.Leaf.NotBefore.Unix())
			}
		}
		time.Sleep(time.Hour - time.Nanosecond)
		serves(443, "same.example.com", current)
		serves(443, "exact.example.com", current) // By the wildcard
		serves(443, "", current)
		assert.False(cs.ServesPort(8443))
		_, err := cs.Get(8443, "new.test")
		assert.Error(err)

		time.Sleep(time.Nanosecond)
		serves(443, "same.example.com", soon)
		serves(443, "exact.example.com", soon)
		serves(443, "", soon)
		assert.True(cs.ServesPort(8443))
		serves(8443, "new.test", soon)
		assert.False(cs.ReloadIfChanged(t.Context()))
	})
}

// A store whose only named certificate is not valid yet serves no names until it is.
func TestHttpx_CertStoreNotYetValidServesNames(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		assert := testarossa.For(t)
		dir := t.TempDir()
		writeTokenCert(t, dir, "app", time.Now().Add(time.Hour), "*.app.test")
		cs := NewCertStore(dir, nil)
		cs.Load(t.Context())
		assert.False(cs.ServesNames())
		time.Sleep(time.Hour)
		assert.True(cs.ServesNames())
	})
}

// An expired certificate gives way to a valid one that matches as well or less closely, with no reload, and is served
// where there is none.
func TestHttpx_CertStoreExpired(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		assert := testarossa.For(t)
		dir := t.TempDir()
		write := func(token string, lifetime time.Duration, notBefore time.Time, dnsNames ...string) {
			writePEMPairUntil(t,
				filepath.Join(dir, token+certFileSuffix),
				filepath.Join(dir, token+keyFileSuffix),
				notBefore, notBefore.Add(lifetime), dnsNames...)
		}
		older := time.Now().Add(-2 * time.Hour)
		newer := time.Now().Add(-time.Hour)
		write("exact", 2*time.Hour, newer, "app.example.com", "same.example.com", "alone.test")
		write("wildcard", 24*time.Hour, older, "*.example.com", "same.example.com")
		write("443", 2*time.Hour, newer)
		write("8443", 2*time.Hour, newer)
		writeDefaultCert(t, dir, older)

		cs := NewCertStore(dir, nil)
		cs.Load(t.Context())
		serves := func(port int, name string, notBefore time.Time) {
			t.Helper()
			c, err := cs.Get(port, name)
			if assert.NoError(err) {
				assert.Equal(notBefore.Unix(), c.Leaf.NotBefore.Unix())
			}
		}
		time.Sleep(time.Hour) // A certificate is valid through its NotAfter
		serves(443, "app.example.com", newer)
		serves(443, "same.example.com", newer)
		serves(443, "", newer)

		time.Sleep(time.Second)
		serves(443, "app.example.com", older)  // By the wildcard
		serves(443, "same.example.com", older) // By the older certificate of the same name
		serves(443, "", older)                 // By the server-wide default
		serves(443, "alone.test", newer)       // Rather than a valid certificate of another name
		assert.True(cs.ServesPort(443))

		// With all of them expired, the closest match is served
		time.Sleep(24 * time.Hour)
		serves(443, "app.example.com", newer)
		serves(8443, "", newer)
		serves(9443, "", older)
		assert.True(cs.ServesPort(9443))
		assert.True(cs.ServesNames())
	})
}

func TestHttpx_CertStoreDynamicReload(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	writeTokenCert(t, dir, "a", now, "a.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	_, err := cs.Get(443, "a.example.com")
	assert.NoError(err)
	_, err = cs.Get(443, "b.example.com")
	assert.Error(err)

	// No change yet.
	assert.False(cs.ReloadIfChanged(context.Background()))

	// Add a new cert and reload picks it up.
	writeTokenCert(t, dir, "b", now, "b.example.com")
	assert.True(cs.ReloadIfChanged(context.Background()))

	_, err = cs.Get(443, "b.example.com")
	assert.NoError(err)
	// The original cert is still served.
	_, err = cs.Get(443, "a.example.com")
	assert.NoError(err)

	// A subsequent reload with no change is a no-op.
	assert.False(cs.ReloadIfChanged(context.Background()))
}

func TestHttpx_CertStoreReloadComparesContent(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeTokenCert(t, dir, "a", time.Now().Add(-time.Hour), "a.example.com")
	certFile := filepath.Join(dir, "a"+certFileSuffix)
	good, err := os.ReadFile(certFile)
	if !assert.NoError(err) {
		return
	}
	stamp := time.Now().Add(-time.Minute).Truncate(time.Second)

	// A writer that sets the file's final size before its content leaves a file of the right size that does not parse
	partial := make([]byte, len(good))
	for i := range partial {
		partial[i] = 'x'
	}
	err = os.WriteFile(certFile, partial, 0o600)
	assert.NoError(err)
	err = os.Chtimes(certFile, stamp, stamp)
	assert.NoError(err)
	cs := NewCertStore(dir, nil)
	cs.Load(ctx)
	_, err = cs.Get(443, "a.example.com")
	assert.Error(err)

	// The content is completed in place, at the same size and within the timestamp's granularity
	err = os.WriteFile(certFile, good, 0o600)
	assert.NoError(err)
	err = os.Chtimes(certFile, stamp, stamp)
	assert.NoError(err)
	assert.True(cs.ReloadIfChanged(ctx))
	_, err = cs.Get(443, "a.example.com")
	assert.NoError(err)

	// Writing the same content again is not a change
	err = os.WriteFile(certFile, good, 0o600)
	assert.NoError(err)
	assert.False(cs.ReloadIfChanged(ctx))
}

// certTestLogger records the warnings that a CertStore logs.
type certTestLogger struct {
	mu     sync.Mutex
	warns  []string
	onWarn func() // Called after each warning is recorded, outside the logger's lock
}

func (l *certTestLogger) LogInfo(context.Context, string, ...any) {}

func (l *certTestLogger) LogWarn(_ context.Context, msg string, args ...any) {
	l.mu.Lock()
	l.warns = append(l.warns, fmt.Sprint(append([]any{msg, " "}, args...)...))
	onWarn := l.onWarn
	l.mu.Unlock()
	if onWarn != nil {
		onWarn()
	}
}

// count returns how many warnings mention s.
func (l *certTestLogger) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, w := range l.warns {
		if strings.Contains(w, s) {
			n++
		}
	}
	return n
}

// warned reports whether a warning mentions s.
func (l *certTestLogger) warned(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range l.warns {
		if strings.Contains(w, s) {
			return true
		}
	}
	return false
}

// all returns the warnings, for a failure message.
func (l *certTestLogger) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.warns, "\n")
}

func TestHttpx_CertStoreWarnsOnUnreadableCert(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeTokenCert(t, dir, "a", time.Now().Add(-time.Hour), "a.example.com")

	log := &certTestLogger{}
	cs := NewCertStore(dir, log)
	cs.Load(ctx)
	_, err := cs.Get(443, "a.example.com")
	assert.NoError(err)

	// A cert that can no longer be read leaves the index with a warning that names it
	certFile := filepath.Join(dir, "a"+certFileSuffix)
	err = os.Remove(certFile)
	assert.NoError(err)
	err = os.Mkdir(certFile, 0o700)
	assert.NoError(err)
	assert.True(cs.ReloadIfChanged(ctx))
	_, err = cs.Get(443, "a.example.com")
	assert.Error(err)
	assert.True(log.warned(certFile), log.all())
}

func TestHttpx_CertStoreNotLoaded(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	cs := NewCertStore(t.TempDir(), nil)
	_, err := cs.Get(443, "any.host")
	assert.Error(err)
}

// TestHttpx_CertStoreWatch verifies the periodic check reloads the index when a new cert
// appears, and that it returns when its context is cancelled.
func TestHttpx_CertStoreWatch(t *testing.T) {
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	writeTokenCert(t, dir, "a", now, "a.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())
	err := cs.SetPollInterval(50 * time.Millisecond)
	assert.NoError(err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- cs.Watch(ctx) }()

	// The new SAN is not resolvable until the watcher reloads.
	_, err = cs.Get(443, "b.example.com")
	assert.Error(err)

	writeTokenCert(t, dir, "b", now, "b.example.com")

	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err = cs.Get(443, "b.example.com")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("watcher did not reload the new certificate within the timeout")
		}
		time.Sleep(50 * time.Millisecond)
	}
	assert.NoError(err)

	cancel()
	select {
	case werr := <-done:
		assert.Error(werr) // returns ctx.Err() on cancel
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not return after context cancellation")
	}
}

// writePairElsewhere writes a pair for the token into a directory of its own and returns its cert and key contents.
func writePairElsewhere(t *testing.T, token string, notBefore time.Time, dnsNames ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	dir := t.TempDir()
	writeTokenCert(t, dir, token, notBefore, dnsNames...)
	certPEM, err := os.ReadFile(filepath.Join(dir, token+certFileSuffix))
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err = os.ReadFile(filepath.Join(dir, token+keyFileSuffix))
	if err != nil {
		t.Fatal(err)
	}
	return certPEM, keyPEM
}

func TestHttpx_CertStoreKeyWithoutCertNotTracked(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeTokenCert(t, dir, "a", time.Now().Add(-time.Hour), "a.example.com")
	orphan := filepath.Join(dir, "orphan"+keyFileSuffix)
	err := os.WriteFile(orphan, []byte("one"), 0o600)
	assert.NoError(err)

	cs := NewCertStore(dir, nil)
	cs.Load(ctx)
	err = os.WriteFile(orphan, []byte("two"), 0o600)
	assert.NoError(err)
	assert.False(cs.ReloadIfChanged(ctx))
}

func TestHttpx_CertStoreWatchSeesSymlinkSwap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot rename a symlink over an existing directory symlink")
	}
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)

	// A Kubernetes Secret volume links each file through ..data to a timestamped directory, and updates by swapping
	// ..data. Both versions exist before the swap, so only the swap changes.
	for _, v := range []struct{ name, dnsName string }{
		{"..2026_11_25_01", "old.example.com"},
		{"..2026_11_25_02", "new.example.com"},
	} {
		err := os.Mkdir(filepath.Join(dir, v.name), 0o700)
		if err != nil {
			t.Fatal(err)
		}
		writeTokenCert(t, filepath.Join(dir, v.name), "web", now, v.dnsName)
	}
	err := os.Symlink("..2026_11_25_01", filepath.Join(dir, "..data"))
	if err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	for _, name := range []string{"web" + certFileSuffix, "web" + keyFileSuffix} {
		err = os.Symlink(filepath.Join("..data", name), filepath.Join(dir, name))
		assert.NoError(err)
	}

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())
	_, err = cs.Get(443, "old.example.com")
	assert.NoError(err)
	err = cs.SetPollInterval(50 * time.Millisecond)
	assert.NoError(err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go cs.Watch(ctx)

	err = os.Symlink("..2026_11_25_02", filepath.Join(dir, "..data_tmp"))
	assert.NoError(err)
	err = os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data"))
	assert.NoError(err)

	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err = cs.Get(443, "new.example.com")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the swap was not picked up within the timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, err = cs.Get(443, "old.example.com")
	assert.Error(err)
}

func TestHttpx_CertStoreRotationGap(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeTokenCert(t, dir, "web", time.Now().Add(-2*time.Hour), "web.example.com")
	cs := NewCertStore(dir, nil)
	cs.Load(ctx)

	// A check between the writes of the new cert and of its key drops the pair, and schedules a quick re-check
	newCert, newKey := writePairElsewhere(t, "web", time.Now().Add(-time.Hour), "web.example.com")
	err := os.WriteFile(filepath.Join(dir, "web"+certFileSuffix), newCert, 0o600)
	assert.NoError(err)
	res := cs.reload(ctx, false, true)
	assert.True(res.published)
	assert.True(res.unsettled)
	_, err = cs.Get(443, "web.example.com")
	assert.Error(err)
	wait, retry := nextCertCheck(time.Minute, 0, res.unsettled, res.renewed)
	assert.Equal(certRetryInterval, wait)

	// Checks that find the same broken pair back off
	res = cs.reload(ctx, false, true)
	assert.False(res.published)
	assert.True(res.unsettled)
	wait, retry = nextCertCheck(time.Minute, retry, res.unsettled, res.renewed)
	assert.Equal(2*certRetryInterval, wait)

	// Once the key follows, however long after, the next check serves the new pair and returns to the full interval
	err = os.WriteFile(filepath.Join(dir, "web"+keyFileSuffix), newKey, 0o600)
	assert.NoError(err)
	res = cs.reload(ctx, false, true)
	assert.True(res.published)
	assert.False(res.unsettled)
	cert, err := cs.Get(443, "web.example.com")
	if assert.NoError(err) {
		assert.True(cert.Leaf.NotBefore.After(time.Now().Add(-90 * time.Minute)))
	}
	wait, _ = nextCertCheck(time.Minute, retry, res.unsettled, res.renewed)
	assert.Equal(time.Minute, wait)
}

func TestHttpx_CertStoreRetrySchedule(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// An unsettled store backs off from the retry interval to the poll interval
	wait, retry := nextCertCheck(time.Minute, 0, true, true)
	assert.Equal(certRetryInterval, wait)
	for range 10 {
		wait, retry = nextCertCheck(time.Minute, retry, true, false)
	}
	assert.Equal(time.Minute, wait)

	// New damage restarts the retry interval, even after backing off
	wait, retry = nextCertCheck(time.Minute, retry, true, true)
	assert.Equal(certRetryInterval, wait)

	// A settled store waits the poll interval and forgets the retry
	wait, retry = nextCertCheck(time.Minute, retry, false, true)
	assert.Equal(time.Minute, wait)
	assert.Equal(time.Duration(0), retry)

	// The retry interval never exceeds a short poll interval
	wait, _ = nextCertCheck(100*time.Millisecond, 0, true, true)
	assert.Equal(100*time.Millisecond, wait)

	// The skipped pair outlives checks that rebuild nothing, whoever published the index
	ctx := context.Background()
	dir := t.TempDir()
	writeTokenCert(t, dir, "web", time.Now().Add(-time.Hour), "web.example.com")
	err := os.WriteFile(filepath.Join(dir, "broken"+certFileSuffix), []byte("not a certificate"), 0o600)
	assert.NoError(err)
	cs := NewCertStore(dir, nil)
	cs.Load(ctx)
	for range 3 {
		res := cs.reload(ctx, false, true)
		assert.False(res.published)
		assert.True(res.unsettled)
	}
	assert.False(cs.ReloadIfChanged(ctx))
	res := cs.reload(ctx, false, true)
	assert.True(res.unsettled)
}

func TestHttpx_CertStoreManualReloadRenewsBackoff(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeTokenCert(t, dir, "web", time.Now().Add(-2*time.Hour), "web.example.com")
	err := os.WriteFile(filepath.Join(dir, "broken"+certFileSuffix), []byte("not a certificate"), 0o600)
	assert.NoError(err)
	cs := NewCertStore(dir, nil)
	cs.Load(ctx)

	// A pair that stays broken backs the poll off to the full interval
	var wait, retry time.Duration
	for range 10 {
		res := cs.reload(ctx, false, true)
		wait, retry = nextCertCheck(time.Minute, retry, res.unsettled, res.renewed)
	}
	assert.Equal(time.Minute, wait)

	// A manual reload between the poll's checks drops a second pair mid-rotation, and the poll's next check finds
	// nothing changed since, but still restarts the quick re-check
	newCert, _ := writePairElsewhere(t, "web", time.Now().Add(-time.Hour), "web.example.com")
	err = os.WriteFile(filepath.Join(dir, "web"+certFileSuffix), newCert, 0o600)
	assert.NoError(err)
	assert.True(cs.ReloadIfChanged(ctx))
	res := cs.reload(ctx, false, true)
	assert.False(res.published)
	assert.True(res.renewed)
	wait, _ = nextCertCheck(time.Minute, retry, res.unsettled, res.renewed)
	assert.Equal(certRetryInterval, wait)
}

func TestHttpx_CertStoreCancelledContext(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	writeTokenCert(t, dir, "web", time.Now().Add(-time.Hour), "web.example.com")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Load and a manual reload run whatever the context
	cs := NewCertStore(dir, nil)
	cs.Load(ctx)
	_, err := cs.Get(443, "web.example.com")
	assert.NoError(err)
	writeTokenCert(t, dir, "api", time.Now().Add(-time.Hour), "api.example.com")
	assert.True(cs.ReloadIfChanged(ctx))

	// The poll does not start a scan once cancelled
	writeTokenCert(t, dir, "www", time.Now().Add(-time.Hour), "www.example.com")
	res := cs.reload(ctx, false, true)
	assert.False(res.published)
	_, err = cs.Get(443, "www.example.com")
	assert.Error(err)
}

func TestHttpx_CertStoreDefaultPairByPath(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	writePEMPair(t, filepath.Join(dir, "CERT.PEM"), filepath.Join(dir, "KEY.PEM"),
		time.Now().Add(-time.Hour), "default.example.com")
	_, err := os.Stat(filepath.Join(dir, serverDefaultCertName))
	if err != nil {
		t.Skip("the filesystem distinguishes case")
	}

	// On a filesystem that ignores case, CERT.PEM is the default pair, as cert.pem
	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())
	cert, err := cs.Get(443, "other.example.com")
	if assert.NoError(err) {
		assert.Equal([]string{"default.example.com"}, cert.Leaf.DNSNames)
	}
}

func TestHttpx_CertStoreDefaultLookupError(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeTokenCert(t, dir, "web", time.Now().Add(-time.Hour), "web.example.com")

	// A lookup of cert.pem that fails for a reason other than absence is the default pair's failure to warn about
	log := &certTestLogger{}
	cs := NewCertStore(dir, log)
	cs.lstat = func(name string) (os.FileInfo, error) {
		if filepath.Base(name) == serverDefaultCertName {
			return nil, fs.ErrPermission
		}
		return os.Lstat(name)
	}
	cs.Load(ctx)
	res := cs.reload(ctx, false, true)
	assert.True(res.unsettled)
	assert.True(log.warned(serverDefaultCertName), log.all())
	_, err := cs.Get(443, "web.example.com")
	assert.NoError(err)

	// Its absence is not
	log = &certTestLogger{}
	cs = NewCertStore(dir, log)
	cs.Load(ctx)
	res = cs.reload(ctx, false, true)
	assert.False(res.unsettled)
	assert.False(log.warned(serverDefaultCertName), log.all())
}

func TestHttpx_CertStoreListingFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	failing := func(string) ([]os.DirEntry, error) {
		return nil, errors.New("permission denied")
	}

	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprint("broken_pair_", broken), func(t *testing.T) {
			assert := testarossa.For(t)
			dir := t.TempDir()
			writeTokenCert(t, dir, "web", time.Now().Add(-time.Hour), "web.example.com")
			if broken {
				err := os.WriteFile(filepath.Join(dir, "broken"+certFileSuffix), []byte("not a certificate"), 0o600)
				assert.NoError(err)
			}
			log := &certTestLogger{}
			cs := NewCertStore(dir, log)
			cs.Load(ctx)

			// A failed listing keeps the current index and warns once
			cs.readDir = failing
			res := cs.reload(ctx, false, true)
			assert.False(res.published)
			assert.True(res.newFailure)
			assert.True(res.unsettled)
			res = cs.reload(ctx, false, true)
			assert.False(res.newFailure)
			assert.True(res.unsettled)
			_, err := cs.Get(443, "web.example.com")
			assert.NoError(err)
			assert.Equal(1, log.count("Cannot list"))

			// Listing the same files again clears the failure without a rebuild
			cs.readDir = os.ReadDir
			res = cs.reload(ctx, false, true)
			assert.False(res.published)
			assert.Equal(broken, res.unsettled)

			// A later failure warns again
			cs.readDir = failing
			res = cs.reload(ctx, false, true)
			assert.True(res.newFailure)
			assert.Equal(2, log.count("Cannot list"))
		})
	}
}

func TestHttpx_CertStoreMissingDirectory(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "certs")
	err := os.Mkdir(dir, 0o700)
	assert.NoError(err)
	writeTokenCert(t, dir, "web", time.Now().Add(-time.Hour), "web.example.com")
	log := &certTestLogger{}
	cs := NewCertStore(dir, log)
	cs.Load(ctx)

	// A missing directory withdraws its certificates, warns once, and stays on the poll interval
	err = os.RemoveAll(dir)
	assert.NoError(err)
	res := cs.reload(ctx, false, true)
	assert.True(res.published)
	assert.False(res.unsettled)
	_, err = cs.Get(443, "web.example.com")
	assert.Error(err)
	for range 3 {
		res = cs.reload(ctx, false, true)
		assert.False(res.published)
		assert.False(res.unsettled)
		wait, _ := nextCertCheck(time.Minute, 0, res.unsettled, res.renewed)
		assert.Equal(time.Minute, wait)
	}
	assert.Equal(1, log.count("Missing TLS certificate directory"))

	// The directory coming back is picked up, and its next disappearance warns again
	err = os.Mkdir(dir, 0o700)
	assert.NoError(err)
	writeTokenCert(t, dir, "web", time.Now().Add(-time.Hour), "web.example.com")
	assert.True(cs.ReloadIfChanged(ctx))
	_, err = cs.Get(443, "web.example.com")
	assert.NoError(err)
	err = os.RemoveAll(dir)
	assert.NoError(err)
	assert.True(cs.ReloadIfChanged(ctx))
	assert.Equal(2, log.count("Missing TLS certificate directory"))
}

func TestHttpx_CertStoreEmptyDirIsWorkingDir(t *testing.T) {
	assert := testarossa.For(t)
	dir := t.TempDir()
	writeTokenCert(t, dir, "web", time.Now().Add(-time.Hour), "web.example.com")
	t.Chdir(dir)

	cs := NewCertStore("", nil)
	cs.Load(context.Background())
	_, err := cs.Get(443, "web.example.com")
	assert.NoError(err)
}

func TestHttpx_CertStoreLoggerCallsBack(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "certs")
	log := &certTestLogger{}
	cs := NewCertStore(dir, log)
	calls := 0
	log.onWarn = func() {
		// A logger that calls back into the store must not deadlock it or repeat the warning
		if calls < 3 {
			calls++
			cs.ReloadIfChanged(ctx)
		}
	}

	done := make(chan struct{})
	go func() {
		cs.Load(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a logger that calls back into the store deadlocked it")
	}
	assert.Equal(1, log.count("Missing TLS certificate directory"))
}

func TestHttpx_CertStoreReloadsSerialize(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeTokenCert(t, dir, "web", time.Now().Add(-time.Hour), "web.example.com")
	cs := NewCertStore(dir, nil)
	cs.Load(ctx)

	// A reload that holds the lock while it lists the directory
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	cs.readDir = func(name string) ([]os.DirEntry, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return os.ReadDir(name)
	}
	first := make(chan struct{})
	go func() {
		cs.reload(ctx, false, true)
		close(first)
	}()
	<-entered

	// A manual reload waits for it, so it cannot publish first and be overwritten by the older snapshot
	writeTokenCert(t, dir, "api", time.Now().Add(-time.Hour), "api.example.com")
	second := make(chan bool, 1)
	go func() {
		second <- cs.ReloadIfChanged(ctx)
	}()
	select {
	case <-second:
		t.Fatal("a reload ran while another held the lock")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-first
	<-second
	_, err := cs.Get(443, "api.example.com")
	assert.NoError(err)
}

// TestHttpx_CertStoreGetCertificate wires through the tls.Config-shaped callback.
func TestHttpx_CertStoreGetCertificate(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	writeTokenCert(t, dir, "app", now, "app.example.com")

	cs := NewCertStore(dir, nil)
	cs.Load(context.Background())

	get := cs.GetCertificate(443)
	c, err := get(&tls.ClientHelloInfo{ServerName: "app.example.com"})
	if assert.NoError(err) {
		assert.Equal("app.example.com", c.Leaf.DNSNames[0])
	}
	_, err = get(&tls.ClientHelloInfo{ServerName: "missing.example.com"})
	assert.Error(err)
}

func TestHttpx_CertStoreWarnsOnUnusedCert(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()

	// A pair named for no port and holding no DNS name is never served
	writeTokenCert(t, dir, "mail", time.Now().Add(-time.Hour))
	log := &certTestLogger{}
	cs := NewCertStore(dir, log)
	cs.Load(context.Background())
	assert.True(log.warned("Unused TLS certificate"))
	assert.False(cs.ServesPort(443))
	assert.False(cs.ServesNames())

	// A pair named for a port is served to its clients whatever names it holds
	writeTokenCert(t, dir, "443", time.Now().Add(-time.Hour))
	log = &certTestLogger{}
	cs = NewCertStore(dir, log)
	cs.Load(context.Background())
	assert.Equal(1, log.count("Unused TLS certificate"))
	assert.True(cs.ServesPort(443))
}

func TestHttpx_CertStoreOnReload(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()

	writeTokenCert(t, dir, "a", time.Now().Add(-time.Hour), "a.example.com")
	cs := NewCertStore(dir, nil)
	served := []bool{}
	cs.OnReload(func(ctx context.Context) {
		// The callback sees the new certificates, and may call the store
		cs.ReloadIfChanged(ctx)
		_, err := cs.Get(443, "b.example.com")
		served = append(served, err == nil)
	})
	cs.Load(t.Context())
	assert.Equal([]bool{false}, served)

	// A check that finds no change does not call it
	cs.ReloadIfChanged(t.Context())
	assert.Equal([]bool{false}, served)

	writeTokenCert(t, dir, "b", time.Now().Add(-time.Hour), "b.example.com")
	cs.ReloadIfChanged(t.Context())
	assert.Equal([]bool{false, true}, served)
}
