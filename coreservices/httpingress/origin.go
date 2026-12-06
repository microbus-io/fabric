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
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/microbus-io/fabric/connector"
)

/*
sameOrigin reports whether a request presenting the Origin is a page's request to its own origin.

With a Sec-Fetch-Site header, the browser compared the origins itself, and the request is same-origin when it says
same-origin. Without it, the origin is compared with the host the request addressed, admitting only what rules out a
page of the other scheme on the same host: an https origin, or, in the LOCAL deployment, an http origin naming a
loopback host on a plain HTTP request from a loopback address.
*/
func (svc *Service) sameOrigin(r *http.Request, origin string) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return browserOrigin(origin) == browserOrigin("https://"+r.Host)
	case "http":
		return svc.Deployment() == connector.LOCAL &&
			r.TLS == nil &&
			isLoopbackAddress(r.RemoteAddr) &&
			isLoopbackHost(r.Host) &&
			browserOrigin(origin) == browserOrigin("http://"+r.Host)
	}
	return false
}

// isLoopbackHost reports whether the host a request addresses is a loopback name or address: localhost, a name under
// .localhost, 127.0.0.0/8 or ::1.
func isLoopbackHost(host string) bool {
	hostname := bareHostname(host)
	if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(hostname)
	return err == nil && addr.Unmap().IsLoopback()
}

// isLoopbackAddress reports whether the network address, such as the request's RemoteAddr, is a loopback address.
func isLoopbackAddress(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	return err == nil && addr.Unmap().IsLoopback()
}
