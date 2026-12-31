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
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpingress/middleware"
	"github.com/microbus-io/fabric/internal/mem"
)

// The names of the middleware in the default chain of the ingress, in their order. Use them with the methods of the chain
// that [Service.Middleware] returns to place middleware of your own, or to replace or delete one.
//
// Enter and Ready do nothing but mark a position. Middleware that you insert after Enter sees a request whose path and
// host were admitted, before its body is read. Middleware that you insert after Ready sees a request whose body was read,
// whose time budget is running, and whose actor is set if it has one, but no requests to open a WebSocket.
const (
	CharsetUTF8      = "CharsetUTF8"
	ErrorPrinter     = "ErrorPrinter"
	InternalHeaders  = "InternalHeaders"
	ClientIP         = "ClientIP"
	XForwarded       = "XForwarded"
	BlockedPaths     = "BlockedPaths"
	Logger           = "Logger"
	Hosts            = "Hosts"
	Enter            = "Enter"
	SecureRedirect   = "SecureRedirect"
	CORS             = "CORS"
	WebSocketConnect = "WebSocketConnect"
	RootPath         = "RootPath"
	RequestEncoding  = "RequestEncoding"
	RequestBody      = "RequestBody"
	Timeout          = "Timeout"
	Authorization    = "Authorization"
	Ready            = "Ready"
	CacheControl     = "CacheControl"
	Compress         = "Compress"
	DefaultFavIcon   = "DefaultFavIcon"
)

// defaultMiddleware prepares the default middleware of the ingress proxy.
func (svc *Service) defaultMiddleware() *middleware.Chain {
	// Warning: renaming or removing middleware is a breaking change because the names are used as location markers
	m := &middleware.Chain{}
	m.Append(CharsetUTF8, middleware.CharsetUTF8())
	m.Append(ErrorPrinter, middleware.ErrorPrinter(svc.redactErrors))
	m.Append(InternalHeaders, middleware.InternalHeaders())
	m.Append(ClientIP, middleware.ClientIP(svc.trustedProxyPrefixes))
	m.Append(XForwarded, middleware.XForwarded())
	m.Append(BlockedPaths, middleware.BlockedPaths(svc.isPathBlocked))
	m.Append(Logger, middleware.Logger(svc))
	m.Append(Hosts, middleware.Hosts(svc.hostAllowed))
	m.Append(Enter, middleware.NoOp()) // Marker
	m.Append(SecureRedirect, middleware.SecureRedirect(svc.secure443.Load))
	m.Append(CORS, middleware.Cors(svc.corsAllowedOrigin))
	m.Append(WebSocketConnect, middleware.WebSocketConnect(svc.WebSocketsEnabled))
	m.Append(RootPath, middleware.RootPath("/root"))
	m.Append(RequestEncoding, middleware.RequestEncoding())
	m.Append(RequestBody, middleware.RequestBody(func() int64 {
		return mem.BodiesLimit(svc.RequestMemoryLimit())
	}))
	m.Append(Timeout, middleware.Timeout(svc.TimeBudget))
	m.Append(Authorization, middleware.Authorization(svc.exchangeToken))
	m.Append(Ready, middleware.NoOp()) // Marker
	m.Append(CacheControl, middleware.CacheControl("no-cache, no-store, max-age=0"))
	m.Append(Compress, middleware.Compress())
	m.Append(DefaultFavIcon, middleware.DefaultFavIcon())

	return m
}

// redactErrors reports whether printed errors are redacted, which is in every deployed mode.
// Only the developer deployments (LOCAL, TESTING) print full errors.
func (svc *Service) redactErrors() bool {
	d := svc.Deployment()
	return d != connector.LOCAL && d != connector.TESTING
}

// browserOrigin returns an origin as a browser writes it in the Origin header: the scheme and host in lowercase,
// with the scheme's default port omitted.
func browserOrigin(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return origin
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	switch scheme {
	case "https":
		host = strings.TrimSuffix(host, ":443")
	case "http":
		host = strings.TrimSuffix(host, ":80")
	}
	return scheme + "://" + host
}

// originSet returns a set of the origins, as a browser writes them.
func originSet(origins []string) map[string]bool {
	set := map[string]bool{}
	for _, origin := range origins {
		set[browserOrigin(origin)] = true
	}
	return set
}

// corsAllowedOrigin is the callback of the CORS middleware. It admits the origins listed in AllowedCredentialedOrigins
// and AllowedUncredentialedOrigins. It passes a page's own origin through with no CORS headers when an origin list is
// set, and every origin when none is.
func (svc *Service) corsAllowedOrigin(r *http.Request, origin string) (allowed string, credentialed bool, refuse bool) {
	credentialedOrigins := loadSet(&svc.credentialedOrigins)
	uncredentialedOrigins := loadSet(&svc.uncredentialedOrigins)
	normalized := browserOrigin(origin)
	if credentialedOrigins[normalized] {
		return origin, true, false
	}
	if len(credentialedOrigins) == 0 && len(uncredentialedOrigins) == 0 {
		// No origin list: no CORS headers, so browsers allow only same-origin reads
		return "", false, false
	}
	if svc.sameOrigin(r, origin) {
		// A same-origin read needs no CORS headers, and sending none grants nothing if the scheme differs after all.
		// It comes before the uncredentialed origins, whose login does not count, since * names the page's own too.
		return "", false, false
	}
	if uncredentialedOrigins["*"] {
		// The literal * allows any origin without credentials
		return "*", false, false
	}
	if uncredentialedOrigins[normalized] {
		return origin, false, false
	}
	return "", false, true
}

// isPathBlocked reports whether BlockedPaths lists the path, a prefix of it ending in "/*", or its extension.
func (svc *Service) isPathBlocked(path string) bool {
	blockedPaths := loadSet(&svc.blockedPaths)
	if blockedPaths[path] {
		return true
	}
	for p := path; ; {
		if blockedPaths[p+"/*"] { // Just "/*" in the end, which blocks everything
			return true
		}
		slash := strings.LastIndex(p, "/")
		if slash < 0 {
			break
		}
		p = p[:slash]
	}
	dot := strings.LastIndex(path, ".")
	if dot >= 0 && blockedPaths["*"+path[dot:]] {
		return true
	}
	return false
}

// loadSet returns the set an OnChanged callback stored, or nil before it ran.
func loadSet[K comparable](set *atomic.Pointer[map[K]bool]) map[K]bool {
	m := set.Load()
	if m == nil {
		return nil
	}
	return *m
}
