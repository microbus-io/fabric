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
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microbus-io/errors"
)

// CertStore file-naming conventions:
//   - {token}-cert.pem + {token}-key.pem -- a cert/key pair. The two files must share the full
//     prefix portion (everything before -cert.pem / -key.pem) so they pair up.
//   - {token} is the substring after the last "-" in the prefix portion. So both
//     "443-cert.pem" and "httpingress-443-cert.pem" yield token "443". Existing deployments
//     that use a service-name prefix continue to work without renaming files.
//   - When token parses as a port number (1-65535), the cert is also registered as that
//     listener's default for unmatched SNI.
//   - cert.pem + key.pem (no token, no prefix) -- the server-wide default served on any listener
//     as a last-resort fallback when no SAN, wildcard, or port-named cert matches.
const (
	certFileSuffix        = "-cert.pem"
	keyFileSuffix         = "-key.pem"
	serverDefaultCertName = "cert.pem"
	serverDefaultKeyName  = "key.pem"
)

// Polling intervals of CertStore.Watch
const (
	defaultCertPollInterval = time.Minute
	certRetryInterval       = 2 * time.Second
)

// CertLogger is the logger of a [CertStore]. A microservice implements it, so you can pass the microservice itself.
type CertLogger interface {
	LogInfo(ctx context.Context, msg string, args ...any)
	LogWarn(ctx context.Context, msg string, args ...any)
}

// nopCertLogger discards all log records.
type nopCertLogger struct{}

func (nopCertLogger) LogInfo(context.Context, string, ...any) {}
func (nopCertLogger) LogWarn(context.Context, string, ...any) {}

// loadedCert is a parsed certificate together with the file it was loaded from.
type loadedCert struct {
	cert *tls.Certificate
	file string
}

// certIndex is an immutable snapshot of the loaded certificates, indexed for SNI resolution. The certificates under one
// key are in order of preference, the latest NotBefore first, and pickCert picks among them by their dates.
type certIndex struct {
	exact         map[string][]*loadedCert // lowercased SAN DNS name -> certs
	wildcard      map[string][]*loadedCert // parent domain of a "*.parent" SAN -> certs
	byPort        map[int][]*loadedCert    // numeric-token certs -> that listener's default
	serverDefault []*loadedCert            // cert.pem -> server-wide fallback
	fp            string                   // fingerprint of the source files' contents, for change detection
	skipped       bool                     // whether a pair among the source files could not be loaded
}

// pickCert returns the first of the certificates that is valid now, or else the first that has expired, or nil. One
// that is not valid yet is never picked.
func pickCert(preferences ...[]*loadedCert) *loadedCert {
	now := time.Now()
	var expired *loadedCert
	for _, certs := range preferences {
		for _, lc := range certs {
			if now.Before(lc.cert.Leaf.NotBefore) {
				continue
			}
			if !now.After(lc.cert.Leaf.NotAfter) {
				return lc
			}
			if expired == nil {
				expired = lc
			}
		}
	}
	return expired
}

/*
CertStore serves the TLS certificates in a directory, choosing one for each handshake by the server name that the client
asks for (SNI). It is safe for concurrent use, once it is set up.

A certificate is a pair of PEM files that share a prefix: my-cert.pem holds the certificate and my-key.pem its key. If
the prefix is a port number, or ends in a hyphen and a port number, the certificate is also the default of the listener
on that port, as 443-cert.pem and httpingress-443-cert.pem are for port 443. The pair cert.pem and key.pem is the
default of all listeners. Server names are matched with the DNS names in the certificate (SAN) and not with the name of
the file, so a misnamed file cannot cause the wrong certificate to be served.

The certificate of a handshake is the first of these:

 1. One with the exact server name.
 2. One with a wildcard that matches the server name.
 3. The default of the listener's port.
 4. The default of all listeners.

If there is none, the handshake fails. If several certificates match equally, the one whose validity started last is
served.

Dates are checked on every handshake. A certificate is not served before it is valid, so you can install the next one
ahead of time, under file names of its own. If you write it over the files of the current one, the store has neither
until the next one is valid. An expired exact match gives way to a valid wildcard match, and an expired default of the
port to a valid default of all listeners. If all the certificates that match the server name have expired, an expired
one is served, rather than a default.

[CertStore.Watch] checks the directory periodically, once a minute by default, and reloads it when the contents of the
files changed. This picks up any kind of rotation: a rewritten file, a new file renamed over an old one, or a swap of a
directory that the files link through, as a Kubernetes Secret volume does. A pair that cannot be loaded, such as one
whose key does not match, is skipped with a warning in the log, even if an earlier version of it was served.
*/
type CertStore struct {
	dir          string
	log          CertLogger
	idx          atomic.Pointer[certIndex]
	pollInterval time.Duration
	onReload     func(ctx context.Context)
	readDir      func(name string) ([]os.DirEntry, error)
	lstat        func(name string) (os.FileInfo, error)

	mu         sync.Mutex // Serializes reloads, from listing the directory through publishing the index
	listFailed bool       // Whether the latest listing failed for a reason other than a missing directory
	missing    bool       // Whether the latest listing found the directory missing
	renewed    bool       // Whether a reload published an index or newly failed a listing since the poll's last check
}

// certLog is a log record collected during a reload, to be logged after the reload releases its lock.
type certLog struct {
	warn bool
	msg  string
	args []any
}

// certReload is the outcome of one reload.
type certReload struct {
	published  bool // A new index was published
	newFailure bool // The listing failed where the previous one had not
	unsettled  bool // The published index skipped a pair, or the listing failed
	renewed    bool // For the poll: an index was published or a listing newly failed since its previous check
}

// NewCertStore creates a store of the certificates in the directory, or in the working directory if dir is empty. Call
// [CertStore.Load] to load them. With a nil log, the store logs nothing.
func NewCertStore(dir string, log CertLogger) *CertStore {
	if log == nil {
		log = nopCertLogger{}
	}
	if dir == "" {
		dir = "."
	}
	return &CertStore{
		dir:          dir,
		log:          log,
		pollInterval: defaultCertPollInterval,
		readDir:      os.ReadDir,
		lstat:        os.Lstat,
	}
}

// SetPollInterval sets how often [CertStore.Watch] checks the directory for changes, which is once a minute by default.
// Call it before Watch. An interval that is not positive is an error.
func (cs *CertStore) SetPollInterval(interval time.Duration) error {
	if interval <= 0 {
		return errors.New("non-positive interval")
	}
	cs.pollInterval = interval
	return nil
}

// OnReload sets a function to call each time that the store has loaded the certificates, at first and when their files
// changed. The function may call the store. Call OnReload before [CertStore.Load].
func (cs *CertStore) OnReload(callback func(ctx context.Context)) {
	cs.onReload = callback
}

// Get returns the certificate to serve to a client that asks for the server name on the port: one that matches the name,
// exactly or by a wildcard, else the default of the port, else the default of all listeners. With an empty server name,
// only the defaults are considered. Get returns an error if there is no such certificate, or if the store is not loaded.
func (cs *CertStore) Get(port int, serverName string) (*tls.Certificate, error) {
	idx := cs.idx.Load()
	if idx == nil {
		return nil, errors.New("certificate store not loaded")
	}
	name := strings.ToLower(strings.TrimSuffix(serverName, "."))
	if name != "" {
		_, parent, _ := strings.Cut(name, ".")
		if c := pickCert(idx.exact[name], idx.wildcard[parent]); c != nil {
			return c.cert, nil
		}
	}
	if c := pickCert(idx.byPort[port], idx.serverDefault); c != nil {
		return c.cert, nil
	}
	return nil, errors.New("no certificate for server name '%s'", serverName)
}

// ServesPort reports whether the store has a default certificate for the port, one named for the port or the default of all
// listeners, which is served to any client, whether or not it names a host. A certificate that is not valid yet does not
// count, but an expired one does.
func (cs *CertStore) ServesPort(port int) bool {
	idx := cs.idx.Load()
	return idx != nil && pickCert(idx.byPort[port], idx.serverDefault) != nil
}

// ServesNames reports whether the store has a certificate with a DNS name, which is served on any port to a client that
// asks for a name that it covers. A certificate that is not valid yet does not count, but an expired one does.
func (cs *CertStore) ServesNames() bool {
	idx := cs.idx.Load()
	if idx == nil {
		return false
	}
	for _, byName := range []map[string][]*loadedCert{idx.exact, idx.wildcard} {
		for _, certs := range byName {
			if pickCert(certs) != nil {
				return true
			}
		}
	}
	return false
}

// GetCertificate returns a function to set as the GetCertificate of the [tls.Config] of the listener on the port. The
// function chooses the certificate of each handshake, as [CertStore.Get] does.
func (cs *CertStore) GetCertificate(listenPort int) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		return cs.Get(listenPort, hello.ServerName)
	}
}

// Load loads the certificates in the directory. Call it before the first handshake, since handshakes fail until then. Load
// returns no error: it logs a warning if the directory is missing or cannot be listed, and for each pair that it skips.
func (cs *CertStore) Load(ctx context.Context) {
	cs.reload(ctx, true, false)
}

// ReloadIfChanged reloads the certificates at once if the contents of their files changed since they were last loaded, and
// reports whether it did.
func (cs *CertStore) ReloadIfChanged(ctx context.Context) bool {
	return cs.reload(ctx, false, false).published
}

// Watch checks the directory periodically, and reloads the certificates when the contents of their files changed. While a
// pair cannot be loaded or the directory cannot be listed, it checks sooner, first after two seconds and then less and
// less often, until it is back at the regular interval. Watch returns only once ctx is cancelled, with the error of ctx,
// so call it on a goroutine of its own.
func (cs *CertStore) Watch(ctx context.Context) (err error) {
	interval := cs.pollInterval
	var retry time.Duration
	for {
		res := cs.reload(ctx, false, true)
		if ctx.Err() != nil {
			return errors.Trace(ctx.Err())
		}
		var wait time.Duration
		wait, retry = nextCertCheck(interval, retry, res.unsettled, res.renewed)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Trace(ctx.Err())
		case <-timer.C:
		}
	}
}

// nextCertCheck returns how long the poll waits before its next check, and the retry interval to carry to the check
// after it. An unsettled store is checked after the retry interval, which starts short, doubles on each check that
// changes nothing, and starts short again when a check renews the damage by publishing an index or failing a fresh
// listing.
func nextCertCheck(interval, retry time.Duration, unsettled, renewed bool) (wait, nextRetry time.Duration) {
	if !unsettled {
		return interval, 0
	}
	if renewed || retry == 0 {
		retry = min(certRetryInterval, interval)
	} else {
		retry = min(retry*2, interval)
	}
	return retry, retry
}

// reload lists the directory, reads the pairs in it and publishes a new index when their contents changed, or
// always when forced. The poll's reload skips a cancelled context and reports whether any reload renewed the damage
// since its previous one. Records it collects are logged, and the OnReload function is called, after the lock is
// released, so that either can call back into the store without a deadlock.
func (cs *CertStore) reload(ctx context.Context, force bool, poll bool) certReload {
	var logs []certLog
	var res certReload
	cs.mu.Lock()
	if !poll || ctx.Err() == nil {
		res = cs.reloadLocked(force, &logs)
		if res.published || res.newFailure {
			cs.renewed = true
		}
		if poll {
			res.renewed = cs.renewed
			cs.renewed = false
		}
	}
	cs.mu.Unlock()
	for _, l := range logs {
		if l.warn {
			cs.log.LogWarn(ctx, l.msg, l.args...)
		} else {
			cs.log.LogInfo(ctx, l.msg, l.args...)
		}
	}
	if res.published && cs.onReload != nil {
		cs.onReload(ctx)
	}
	return res
}

// reloadLocked does the work of reload while holding its lock.
func (cs *CertStore) reloadLocked(force bool, logs *[]certLog) certReload {
	entries, err := cs.readDir(cs.dir)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		// A failed listing says nothing about what the directory holds, so the current index stays
		res := certReload{newFailure: !cs.listFailed, unsettled: true}
		if res.newFailure {
			cs.listFailed = true
			*logs = append(*logs, certLog{warn: true, msg: "Cannot list TLS certificate directory",
				args: []any{"dir", cs.dir, "error", err}})
		}
		if cs.idx.Load() == nil {
			cs.idx.Store(cs.build(nil, logs))
			res.published = true
		}
		return res
	}
	cs.listFailed = false
	if missing != cs.missing {
		cs.missing = missing
		if missing {
			*logs = append(*logs, certLog{warn: true, msg: "Missing TLS certificate directory", args: []any{"dir", cs.dir}})
		}
	}
	files := cs.readFiles(entries)
	cur := cs.idx.Load()
	if !force && cur != nil && cur.fp == fingerprint(files) {
		return certReload{unsettled: cur.skipped}
	}
	idx := cs.build(files, logs)
	cs.idx.Store(idx)
	if !force {
		*logs = append(*logs, certLog{msg: "Reloaded TLS certificates"})
	}
	return certReload{published: true, unsettled: idx.skipped}
}

// certSource is a file the store read, with its contents or the error that kept it from being read.
type certSource struct {
	data []byte
	err  error
}

// pairKeyFile returns the key file that pairs with a cert file, and false for a file that is not a named cert.
func pairKeyFile(certFile string) (string, bool) {
	base := filepath.Base(certFile)
	fullPrefix, ok := strings.CutSuffix(base, certFileSuffix)
	if !ok || fullPrefix == "" {
		return "", false
	}
	return filepath.Join(filepath.Dir(certFile), fullPrefix+keyFileSuffix), true
}

// readFiles reads the cert files among the directory entries and the key file that pairs with each, by path. A key
// without a cert is not read.
func (cs *CertStore) readFiles(entries []os.DirEntry) map[string]certSource {
	files := map[string]certSource{}
	read := func(certFile, keyFile string) {
		data, err := readRegularFile(certFile)
		files[certFile] = certSource{data: data, err: err}
		data, err = readRegularFile(keyFile)
		files[keyFile] = certSource{data: data, err: err}
	}
	for _, entry := range entries {
		certFile := filepath.Join(cs.dir, entry.Name())
		keyFile, ok := pairKeyFile(certFile)
		if ok {
			read(certFile, keyFile)
		}
	}
	// The default pair is found by its path rather than among the entries, so a filesystem that ignores case finds
	// CERT.PEM as cert.pem. Only a missing file is absent: any other lookup error is the pair's, to warn about.
	defaultCertFile := filepath.Join(cs.dir, serverDefaultCertName)
	_, err := cs.lstat(defaultCertFile)
	if !errors.Is(err, fs.ErrNotExist) {
		read(defaultCertFile, filepath.Join(cs.dir, serverDefaultKeyName))
	}
	return files
}

// readRegularFile reads a file, following symlinks, and refuses anything but a regular file, such as a named pipe
// that would block the read.
func readRegularFile(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("'%s' is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	return data, errors.Trace(err)
}

// fingerprint hashes the paths of the files and their contents, or the errors that kept them from being read.
func fingerprint(files map[string]certSource) string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		src := files[p]
		h.Write([]byte(p))
		h.Write([]byte{0})
		if src.err != nil {
			h.Write([]byte("error:" + src.err.Error()))
		} else {
			h.Write([]byte(strconv.Itoa(len(src.data))))
			h.Write([]byte{0})
			h.Write(src.data)
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// build indexes the cert/key pairs among the files and returns a fresh SNI index, fingerprinted by the same
// contents it parsed. A pair that cannot be read or parsed is skipped with a warning and never aborts the build.
func (cs *CertStore) build(files map[string]certSource, logs *[]certLog) *certIndex {
	idx := &certIndex{
		exact:    map[string][]*loadedCert{},
		wildcard: map[string][]*loadedCert{},
		byPort:   map[int][]*loadedCert{},
		fp:       fingerprint(files),
	}
	var certFiles []string
	for p := range files {
		if _, ok := pairKeyFile(p); ok {
			certFiles = append(certFiles, p)
		}
	}
	sort.Strings(certFiles)
	for _, certFile := range certFiles {
		// The matching key file shares the full prefix before "-cert.pem", so two services' files don't
		// accidentally cross-pair.
		keyFile, _ := pairKeyFile(certFile)
		lc := loadPair(files, certFile, keyFile, logs)
		if lc == nil {
			idx.skipped = true
			continue
		}
		// Token is the substring after the last "-", or the whole prefix if no "-". This is what
		// covers backward-compat: "httpingress-443-cert.pem" and "443-cert.pem" both yield "443".
		token := strings.TrimSuffix(filepath.Base(certFile), certFileSuffix)
		if i := strings.LastIndexByte(token, '-'); i >= 0 {
			token = token[i+1:]
		}
		// A token that is purely a port number marks that listener's default cert.
		port, err := strconv.Atoi(token)
		forPort := err == nil && port >= 1 && port <= 65535
		if forPort {
			put(idx.byPort, port, lc, "Shadowed TLS port-default certificate", "port", logs)
		}
		named := indexSANs(idx, lc, logs)
		if !forPort && !named {
			*logs = append(*logs, certLog{warn: true, msg: "Unused TLS certificate, named for no port and holding no DNS name",
				args: []any{"file", certFile}})
		}
	}
	// Server-wide default: cert.pem + key.pem (no token).
	defaultCertFile := filepath.Join(cs.dir, serverDefaultCertName)
	if _, ok := files[defaultCertFile]; ok {
		defaultKeyFile := filepath.Join(cs.dir, serverDefaultKeyName)
		lc := loadPair(files, defaultCertFile, defaultKeyFile, logs)
		if lc == nil {
			idx.skipped = true
		} else {
			idx.serverDefault = []*loadedCert{lc}
			indexSANs(idx, lc, logs)
		}
	}
	return idx
}

// loadPair parses one cert/key pair from the files, returning nil with a warning on any failure, including a file
// that could not be read, so the surrounding build continues with the remaining certificates.
func loadPair(files map[string]certSource, certFile, keyFile string, logs *[]certLog) *loadedCert {
	certSrc, keySrc := files[certFile], files[keyFile]
	err := certSrc.err
	if err == nil {
		err = keySrc.err
	}
	var pair tls.Certificate
	if err == nil {
		pair, err = tls.X509KeyPair(certSrc.data, keySrc.data)
	}
	if err == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
	}
	if err != nil {
		*logs = append(*logs, certLog{warn: true, msg: "Skipping TLS certificate",
			args: []any{"file", certFile, "error", err}})
		return nil
	}
	if pair.Leaf.NotBefore.After(time.Now()) {
		*logs = append(*logs, certLog{warn: true, msg: "TLS certificate is not valid yet",
			args: []any{"file", certFile, "notBefore", pair.Leaf.NotBefore}})
	}
	return &loadedCert{cert: &pair, file: certFile}
}

// indexSANs registers lc under its parsed DNS names, splitting exact and wildcard SANs, and reports whether it
// registered any.
func indexSANs(idx *certIndex, lc *loadedCert, logs *[]certLog) (indexed bool) {
	for _, name := range lc.cert.Leaf.DNSNames {
		// SNI and SAN DNS names are ASCII A-labels; only case needs normalizing.
		name = strings.ToLower(strings.TrimSuffix(name, "."))
		if name == "" {
			continue
		}
		if parent, ok := strings.CutPrefix(name, "*."); ok {
			put(idx.wildcard, parent, lc, "Shadowed TLS certificate", "name", logs)
		} else {
			put(idx.exact, name, lc, "Shadowed TLS certificate", "name", logs)
		}
		indexed = true
	}
	return indexed
}

// put inserts lc under key in order of preference, the later NotBefore first. Unless one of the two is not valid yet,
// it logs which file now shadows the other.
func put[K comparable](m map[K][]*loadedCert, key K, lc *loadedCert, msg string, keyLabel string, logs *[]certLog) {
	before := pickCert(m[key])
	at := 0
	for at < len(m[key]) && m[key][at].cert.Leaf.NotBefore.After(lc.cert.Leaf.NotBefore) {
		at++
	}
	m[key] = slices.Insert(m[key], at, lc)
	if before == nil || lc.cert.Leaf.NotBefore.After(time.Now()) {
		return
	}
	keep, drop := pickCert(m[key]), lc
	if keep == lc {
		drop = before
	}
	*logs = append(*logs, certLog{warn: true, msg: msg,
		args: []any{keyLabel, key, "kept", keep.file, "shadowed", drop.file}})
}
