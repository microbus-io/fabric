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

// Package grant parses the endpoints that a request declares with pub.Grant and pub.GrantURL, and matches a request to
// them. The connector's pub options and cmd/gencreds parse them alike, so that a declaration that the run time refuses
// is refused by --check too.
package grant

import (
	"net/url"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
)

// Endpoint is an endpoint that a request may go to.
type Endpoint struct {
	Text   string // as it was given
	Method string // in upper case, or ANY
	Host   string // in lower case, or *
	Port   string // 0 for any but 127 and 666
	Path   string // the path of a route, which may have path arguments
}

// Parse parses the method and the URL of an endpoint, such as "GET https://orders.example/orders/{id}". The scheme may be
// left out.
func Parse(methodURL string) (Endpoint, error) {
	method, rawURL, ok := strings.Cut(strings.TrimSpace(methodURL), " ")
	rawURL = strings.TrimSpace(rawURL)
	method = strings.ToUpper(method)
	if !ok || rawURL == "" {
		return Endpoint{}, errors.New("grant '%s' is not a method and a URL", methodURL)
	}
	if method != "ANY" && !httpx.IsStandardMethod(method) {
		return Endpoint{}, errors.New("grant '%s' has an invalid method", methodURL)
	}
	if !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	u, err := httpx.ParseURL(rawURL)
	if err != nil {
		return Endpoint{}, errors.New("grant '%s' has an invalid URL: %w", methodURL, err)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil || strings.HasSuffix(rawURL, "?") {
		return Endpoint{}, errors.New("grant '%s' may not have a query, a fragment or a user", methodURL)
	}
	path := u.Path
	if path == "" {
		path = "/"
	}
	// Path arguments as in a route, so that the grant matches what its NATS subject does
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, segment := range segments {
		if !strings.ContainsAny(segment, "{}") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
		isArg := strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") && name != "" && !strings.ContainsAny(name, "{}")
		isGreedy := strings.HasSuffix(name, "...")
		if !isArg || isGreedy && i != len(segments)-1 {
			return Endpoint{}, errors.New("grant '%s' has a path argument that is not a whole segment, or a greedy one that is not last", methodURL)
		}
	}
	return Endpoint{
		Text:   methodURL,
		Method: method,
		Host:   strings.ToLower(u.Hostname()),
		Port:   httpx.EffectivePort(u),
		Path:   path,
	}, nil
}

// Admits reports whether the endpoint admits a request with the method to the URL. The host of the request is compared
// as the connector routes it, without the segments of an instance ID, a locality or an extension in front.
func (e Endpoint) Admits(method string, u *url.URL) bool {
	if e.Method != "ANY" && e.Method != strings.ToUpper(method) {
		return false
	}
	port := httpx.EffectivePort(u)
	if port != e.Port && (e.Port != "0" || !utils.IsOrdinaryPort(port)) {
		return false
	}
	if e.Host != "*" {
		host := strings.ToLower(u.Hostname())
		for {
			segment, rest, ok := strings.Cut(host, ".")
			if !ok || !strings.HasPrefix(segment, "id-") && !strings.HasPrefix(segment, "loc-") && !strings.HasPrefix(segment, "ext-") {
				break
			}
			host = rest
		}
		if host != e.Host {
			return false
		}
	}
	return MatchPath(e.Path, u.Path)
}

// MatchPath reports whether a request to the path reaches a subscription to the route's path.
func MatchPath(routePath string, path string) bool {
	routeParts := strings.Split(strings.TrimPrefix(routePath, "/"), "/")
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, routePart := range routeParts {
		isArg := strings.HasPrefix(routePart, "{") && strings.HasSuffix(routePart, "}")
		if isArg && i == len(routeParts)-1 && strings.HasSuffix(routePart, "...}") {
			// A greedy argument takes one or more segments
			return len(parts) > i
		}
		if i >= len(parts) {
			return false
		}
		if isArg || routePart == "*" {
			continue
		}
		if routePart != parts[i] {
			return false
		}
	}
	return len(parts) == len(routeParts)
}
