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

// CertLogger is the minimal logger CertStore needs. It matches the Microbus connector's LogInfo
// and LogWarn so a microservice can be passed directly. A nil logger is silent.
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

// certIndex is an immutable snapshot of the loaded certificates, indexed for SNI resolution.
type certIndex struct {
	exact         map[string]*loadedCert // lowercased SAN DNS name -> cert
	wildcard      map[string]*loadedCert // parent domain of a "*.parent" SAN -> cert
	byPort        map[int]*loadedCert    // numeric-token cert -> that listener's default
	serverDefault *loadedCert            // cert.pem -> server-wide fallback
	fp            string                 // fingerprint of the source files' contents, for change detection
	skipped       bool                   // whether a pair among the source files could not be loaded
	nextValid     time.Time              // when the earliest of the certs that are not valid yet becomes valid, or zero
}

/*
CertStore discovers TLS cert/key file pairs in a directory and serves them by SNI. The file-naming
convention ties a cert to its key by a shared filename prefix and
optionally marks a per-port default or the server-wide default. Certificate matching is on the
parsed SAN DNS names of each certificate, not on the file name, so a misnamed file cannot cause a
wrong-certificate mis-serve.

Resolution order on every TLS handshake:

 1. Exact SAN match against the SNI.
 2. Wildcard SAN match.
 3. The listener's port-named default (a cert whose token parses as the listener's port).
 4. The server-wide default (cert.pem / key.pem).
 5. With no match, the handshake fails rather than serve an arbitrary default.

A certificate that is not valid yet is skipped with a warning until it is, so that one installed ahead of time does not
take the place of the current one. Install it under file names of its own: written over the files of the current one, it
leaves the store with neither until it is valid.

The active index is swapped atomically so resolution stays lock-free on the handshake path. Watch
checks the directory periodically, once a minute by default, and reloads it when the contents of
the files changed, which picks up any kind of rotation: a rewritten file, a new file renamed over
an old one, or a swap of a directory the files link through, as a Kubernetes Secret volume does. It
also reloads when a certificate that it skipped becomes valid.
*/
type CertStore struct {
	dir          string
	log          CertLogger
	idx          atomic.Pointer[certIndex]
	pollInterval time.Duration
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
	published  bool      // A new index was published
	newFailure bool      // The listing failed where the previous one had not
	unsettled  bool      // The published index skipped a pair, or the listing failed
	renewed    bool      // For the poll: an index was published or a listing newly failed since its previous check
	nextValid  time.Time // When the index is next due for a rebuild, or zero, also when the listing failed
}

// NewCertStore creates a store scanning dir (empty means the working directory). A nil log is
// treated as silent.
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

// SetPollInterval sets how often Watch checks the directory for changes. It is one minute by default.
// Call it before Watch.
func (cs *CertStore) SetPollInterval(interval time.Duration) error {
	if interval <= 0 {
		return errors.New("non-positive interval")
	}
	cs.pollInterval = interval
	return nil
}

// Get resolves a certificate for the given SNI name on the given listener port, in the order
// documented on CertStore. It returns an error rather than serving a wrong certificate.
func (cs *CertStore) Get(port int, serverName string) (*tls.Certificate, error) {
	idx := cs.idx.Load()
	if idx == nil {
		return nil, errors.New("certificate store not loaded")
	}
	name := strings.ToLower(strings.TrimSuffix(serverName, "."))
	if name != "" {
		if c := idx.exact[name]; c != nil {
			return c.cert, nil
		}
		if _, parent, ok := strings.Cut(name, "."); ok {
			if c := idx.wildcard[parent]; c != nil {
				return c.cert, nil
			}
		}
	}
	if c := idx.byPort[port]; c != nil {
		return c.cert, nil
	}
	if idx.serverDefault != nil {
		return idx.serverDefault.cert, nil
	}
	return nil, errors.New("no certificate for server name '%s'", serverName)
}

// ServesPort reports whether the store holds a certificate that any client of the listener port is served, whether
// or not it names a host: one named for the port, or the server-wide default.
func (cs *CertStore) ServesPort(port int) bool {
	idx := cs.idx.Load()
	return idx != nil && (idx.byPort[port] != nil || idx.serverDefault != nil)
}

// ServesNames reports whether the store holds a certificate matched by its SAN, which a client that names a host it
// covers is served, on any port.
func (cs *CertStore) ServesNames() bool {
	idx := cs.idx.Load()
	return idx != nil && (len(idx.exact) > 0 || len(idx.wildcard) > 0)
}

// GetCertificate returns a callback bound to a listener port, suitable for tls.Config.GetCertificate.
// It saves the caller from writing the closure manually.
func (cs *CertStore) GetCertificate(listenPort int) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		return cs.Get(listenPort, hello.ServerName)
	}
}

// Load builds the index and stores it atomically. Call once before the first handshake.
func (cs *CertStore) Load(ctx context.Context) {
	cs.reload(ctx, true, false)
}

// ReloadIfChanged rebuilds and atomically swaps the index when the contents of the source files have
// changed since the last load, or a certificate that was not valid yet has become valid, logging an info
// record when it does. It returns true if a reload occurred.
func (cs *CertStore) ReloadIfChanged(ctx context.Context) bool {
	return cs.reload(ctx, false, false).published
}

// Watch checks the certificate directory periodically and reloads the index when the contents of the
// cert/key files change, and as soon as a certificate that was not valid yet becomes valid. While a pair
// cannot be loaded or the directory cannot be listed, it checks again sooner, from every two seconds
// backing off to the poll interval. Watch runs until ctx is cancelled.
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
		if !res.nextValid.IsZero() {
			wait = min(wait, max(0, time.Until(res.nextValid)))
		}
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

// reload lists the directory, reads the pairs in it and publishes a new index when their contents changed or a skipped
// certificate became valid, or always when forced. The poll's reload skips a cancelled context and reports whether any
// reload renewed the damage since its previous one. Records it collects are logged after the lock is released, so a
// logger that calls back into the store cannot deadlock it.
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
	if !force && cur != nil && cur.fp == fingerprint(files) && !cur.due() {
		return certReload{unsettled: cur.skipped, nextValid: cur.nextValid}
	}
	idx := cs.build(files, logs)
	cs.idx.Store(idx)
	if !force {
		*logs = append(*logs, certLog{msg: "Reloaded TLS certificates"})
	}
	return certReload{published: true, unsettled: idx.skipped, nextValid: idx.nextValid}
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
		exact:    map[string]*loadedCert{},
		wildcard: map[string]*loadedCert{},
		byPort:   map[int]*loadedCert{},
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
		if skipNotYetValid(idx, lc, logs) {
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
			putByPort(idx, port, lc, logs)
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
		} else if !skipNotYetValid(idx, lc, logs) {
			idx.serverDefault = lc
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
	return &loadedCert{cert: &pair, file: certFile}
}

// skipNotYetValid reports whether lc is not valid yet, in which case it logs a warning and has the index rebuilt once
// it is.
func skipNotYetValid(idx *certIndex, lc *loadedCert, logs *[]certLog) bool {
	notBefore := lc.cert.Leaf.NotBefore
	if !notBefore.After(time.Now()) {
		return false
	}
	if idx.nextValid.IsZero() || notBefore.Before(idx.nextValid) {
		idx.nextValid = notBefore
	}
	*logs = append(*logs, certLog{warn: true, msg: "Skipping TLS certificate that is not valid yet",
		args: []any{"file", lc.file, "notBefore", notBefore}})
	return true
}

// due reports whether a certificate that the index skipped as not valid yet has become valid.
func (idx *certIndex) due() bool {
	return !idx.nextValid.IsZero() && !idx.nextValid.After(time.Now())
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
			put(idx.wildcard, parent, lc, logs)
		} else {
			put(idx.exact, name, lc, logs)
		}
		indexed = true
	}
	return indexed
}

// put inserts lc under key in a SAN map, resolving a collision deterministically: the certificate
// with the later NotBefore wins and the shadowed file is logged.
func put(m map[string]*loadedCert, key string, lc *loadedCert, logs *[]certLog) {
	cur, ok := m[key]
	if !ok {
		m[key] = lc
		return
	}
	keep, drop := lc, cur
	if cur.cert.Leaf.NotBefore.After(lc.cert.Leaf.NotBefore) {
		keep, drop = cur, lc
	}
	m[key] = keep
	*logs = append(*logs, certLog{warn: true, msg: "Shadowed TLS certificate",
		args: []any{"name", key, "kept", keep.file, "shadowed", drop.file}})
}

// putByPort inserts lc as the per-port default for port, mirroring put's newest-NotBefore tiebreak.
// This matters when both "443-cert.pem" and a prefixed "httpingress-443-cert.pem" coexist; the
// shared token would otherwise race silently.
func putByPort(idx *certIndex, port int, lc *loadedCert, logs *[]certLog) {
	cur, ok := idx.byPort[port]
	if !ok {
		idx.byPort[port] = lc
		return
	}
	keep, drop := lc, cur
	if cur.cert.Leaf.NotBefore.After(lc.cert.Leaf.NotBefore) {
		keep, drop = cur, lc
	}
	idx.byPort[port] = keep
	*logs = append(*logs, certLog{warn: true, msg: "Shadowed TLS port-default certificate",
		args: []any{"port", port, "kept", keep.file, "shadowed", drop.file}})
}
