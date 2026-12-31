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

//go:debug x509usefallbackroots=1

package transport

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// trustedCert returns a certificate for 127.0.0.1 that the system roots of the process verify.
var trustedCert = sync.OnceValues(func() (tls.Certificate, error) {
	cert, leaf, err := selfSignedCert()
	if err != nil {
		return tls.Certificate{}, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	x509.SetFallbackRoots(roots) // Can be called once in a process
	return cert, nil
})

// selfSignedCert returns a new certificate for 127.0.0.1, which nothing trusts.
func selfSignedCert() (cert tls.Certificate, leaf *x509.Certificate, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return cert, nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, priv)
	if err != nil {
		return cert, nil, err
	}
	leaf, err = x509.ParseCertificate(der)
	if err != nil {
		return cert, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, leaf, nil
}

// startNATS starts a NATS server on the port, or on any port if it is -1, which requires TLS if given a certificate. It
// calls auth, if not nil, for each client that presents its credentials.
func startNATS(t *testing.T, port int, cert *tls.Certificate, auth natsserver.Authentication) (srv *natsserver.Server, actualPort int) {
	t.Helper()
	opts := &natsserver.Options{
		Host:   "127.0.0.1",
		Port:   port,
		NoLog:  true,
		NoSigs: true,

		CustomClientAuthentication: auth,
	}
	if cert != nil {
		opts.TLS = true
		opts.TLSTimeout = 5
		opts.TLSConfig = &tls.Config{Certificates: []tls.Certificate{*cert}}
	}
	srv, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(func() { stopNATS(srv) })
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("NATS server did not become ready")
	}
	return srv, srv.Addr().(*net.TCPAddr).Port
}

func stopNATS(srv *natsserver.Server) {
	srv.Shutdown()
	srv.WaitForShutdown()
}

func TestTransport_TLSIsEnforcedOnReconnect(t *testing.T) {
	cert, err := trustedCert()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		requireTLS bool
		scheme     string
		caFile     bool
	}{
		"required": {requireTLS: true, scheme: "nats"},
		"tls url":  {scheme: "tls"},
		"ca.pem":   {scheme: "nats", caFile: true},
	} {
		startPoolTestNATS(t, nil) // For its environment, and its working directory
		secureServer, port := startNATS(t, -1, &cert, nil)
		t.Setenv("MICROBUS_NATS", fmt.Sprintf("%s://127.0.0.1:%d", tc.scheme, port))
		if tc.caFile {
			err = os.WriteFile("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600)
			if err != nil {
				t.Fatal(err)
			}
		}
		conn := &Conn{}
		err = conn.Open(t.Context(), "", tc.requireTLS, nil)
		if err != nil {
			t.Fatal(name, err)
		}
		t.Cleanup(func() { conn.Close() })
		natsConn := conn.natsConn.Load()
		if !conn.Secure() {
			t.Fatal(name, "not secure")
		}

		// A server without TLS takes the place of the first
		stopNATS(secureServer)
		var presented atomic.Int32
		plainServer, _ := startNATS(t, port, nil, poolTestAuth(func() { presented.Add(1) }))
		for range 5 {
			for range 200 { // Skips the wait between attempts
				if natsConn.IsReconnecting() {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			err = natsConn.ForceReconnect()
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond)
			if natsConn.IsConnected() {
				t.Fatalf("%s: connected without TLS", name)
			}
		}
		if presented.Load() != 0 {
			t.Fatal("presented the credentials to the server without TLS")
		}
		if !conn.Secure() {
			t.Fatal("not secure while reconnecting, though it connects only with TLS")
		}

		// The first server is back
		stopNATS(plainServer)
		startNATS(t, port, &cert, nil)
		deadline := time.Now().Add(10 * time.Second)
		for !natsConn.IsConnected() {
			if time.Now().After(deadline) {
				t.Fatal("did not reconnect with TLS")
			}
			_ = natsConn.ForceReconnect()
			time.Sleep(50 * time.Millisecond)
		}
		_, err = natsConn.TLSConnectionState()
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestTransport_RequireTLS(t *testing.T) {
	var presented atomic.Int32
	startPoolTestNATS(t, poolTestAuth(func() { presented.Add(1) }))

	// Without TLS, only a transport that does not require it opens, and the other does not borrow its connection
	conn := openPoolTestTransport(t)
	if conn.Secure() {
		t.Fatal("secure without TLS")
	}
	before := presented.Load()
	required := &Conn{}
	err := required.Open(t.Context(), "", true, nil)
	if err == nil {
		required.Close()
		t.Fatal("opened without TLS")
	}
	if presented.Load() != before {
		t.Fatal("presented the credentials to the server without TLS")
	}

	// A certificate that is not trusted is refused
	untrusted, _, err := selfSignedCert()
	if err != nil {
		t.Fatal(err)
	}
	_, port := startNATS(t, -1, &untrusted, nil)
	t.Setenv("MICROBUS_NATS", fmt.Sprintf("nats://127.0.0.1:%d", port))
	err = required.Open(t.Context(), "", true, nil)
	if err == nil {
		required.Close()
		t.Fatal("opened with a certificate that is not trusted")
	}
}

func TestTransport_PoolKeyOfTLS(t *testing.T) {
	startPoolTestNATS(t, nil)
	t.Setenv("MICROBUS_NATS_TOKEN", "tls") // Must not be taken for the requirement of TLS
	conn := openPoolTestTransport(t)
	t.Setenv("MICROBUS_NATS_TOKEN", "")
	required := &Conn{}
	err := required.Open(t.Context(), "", true, nil)
	if err == nil {
		borrowed := required.natsConn.Load() == conn.natsConn.Load()
		required.Close()
		t.Fatalf("opened without TLS, borrowed=%v", borrowed)
	}
}

func TestTransport_NotSecureIfUpToServer(t *testing.T) {
	cert, err := trustedCert()
	if err != nil {
		t.Fatal(err)
	}
	startPoolTestNATS(t, nil) // For its environment
	_, port := startNATS(t, -1, &cert, nil)
	t.Setenv("MICROBUS_NATS", fmt.Sprintf("nats://127.0.0.1:%d", port))
	conn := openPoolTestTransport(t)
	_, err = conn.natsConn.Load().TLSConnectionState()
	if err != nil {
		t.Fatal(err)
	}
	if conn.Secure() {
		t.Fatal("secure, though it can reconnect without TLS")
	}
}
