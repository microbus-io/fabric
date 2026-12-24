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
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/internal/utils"
)

// JoinHostAndPath combines the route with a hostname, which may include a port.
// A port or host in the route overrides that of the hostname, other than the host `*` of a route on every host, such as
// `//*:435/path`, which stands for the hostname.
func JoinHostAndPath(host string, route string) string {
	rest, everyHost := strings.CutPrefix(route, "//*")
	everyHost = everyHost && (rest == "" || rest[0] == ':' || rest[0] == '/')
	if everyHost {
		// //*:1080/path
		route = rest
	}
	if route == "" {
		// (empty)
		return "https://" + host
	}
	if strings.HasPrefix(route, ":") {
		// :1080/path
		if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
			host = host[:i]
		}
		return "https://" + host + route
	}
	if strings.HasPrefix(route, "//") && !everyHost {
		// //host.name/path/with/slash
		return "https:" + route
	}
	if strings.HasPrefix(route, "/") {
		// /path/with/slash
		return "https://" + host + route
	}
	if !strings.Contains(route, "://") {
		// path/with/no/slash
		return "https://" + host + "/" + route
	}
	return route
}

// ResolveURL resolves a URL in relation to the endpoint's base path.
func ResolveURL(base string, relative string) (resolved string, err error) {
	if relative == "" {
		return base, nil
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", errors.Trace(err)
	}
	relativeURL, err := url.Parse(relative)
	if err != nil {
		return "", errors.Trace(err)
	}
	resolvedURL := baseURL.ResolveReference(relativeURL)
	return utils.UnescapeBraces(resolvedURL.String()), nil
}

// ParseURL returns a canonical version of the parsed URL, with the scheme filled in if omitted and the scheme's
// default port left out, as HTTP does: https://example.com:443/path becomes https://example.com/path.
// Use [EffectivePort] to read the port of the canonical URL.
// It performs syntactic checks only - rejecting backticks, malformed URL strings, and URLs that lack
// a hostname - but does not enforce the Microbus identity rules. Callers that need an identity check
// must call ValidateHostname (or the route equivalent) explicitly.
func ParseURL(rawURL string) (canonical *url.URL, err error) {
	if strings.Contains(rawURL, "`") {
		return nil, errors.New("backtick not allowed in URL '%s'", rawURL)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if parsed.Hostname() == "" {
		return nil, errors.New("missing hostname in URL '%s'", rawURL)
	}
	if parsed.Scheme == "" {
		parsed.Scheme = "https"
	}
	if port := parsed.Port(); port == "" || port == defaultPort(parsed.Scheme) {
		// An empty port, as in example.com:, is the default port too
		parsed.Host = strings.TrimSuffix(parsed.Host, ":"+port)
	}
	return parsed, nil
}

// EffectivePort returns the port of the URL, or the default port of its scheme if the URL names none:
// 80 for http and 443 otherwise.
func EffectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	return defaultPort(u.Scheme)
}

// defaultPort returns the default port of the scheme: 80 for http and 443 otherwise.
func defaultPort(scheme string) string {
	if strings.EqualFold(scheme, "http") {
		return "80"
	}
	return "443"
}

// pathArgument parses a segment of a route that is a path argument, such as {name} or {name...}, and returns false for
// any other segment.
func pathArgument(segment string) (name string, greedy bool, ok bool) {
	if !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
		return "", false, false
	}
	name = strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
	name, greedy = strings.CutSuffix(name, "...")
	name = strings.TrimSpace(name)
	return name, greedy, name != ""
}

// FillPathArguments transfers query arguments into the path arguments of the URL, such as {name}, and empties those that
// have none. A URL without path arguments is returned as it is.
// A query that cannot be parsed is an error with status 400.
func FillPathArguments(u string) (resolved string, err error) {
	path, q, _ := strings.Cut(u, "?")
	if !strings.Contains(path, "{") {
		return u, nil
	}
	parts := strings.Split(path, "/")
	hasArguments := slices.ContainsFunc(parts, func(part string) bool {
		_, _, ok := pathArgument(part)
		return ok
	})
	if !hasArguments {
		return u, nil
	}
	query, err := url.ParseQuery(q)
	if err != nil {
		return "", errors.Trace(err, http.StatusBadRequest)
	}
	for i := range parts {
		name, greedy, ok := pathArgument(parts[i])
		if !ok {
			continue
		}
		if vv, ok := query[name]; ok && len(vv) > 0 {
			delete(query, name)
			v := vv[len(vv)-1]
			parts[i] = url.PathEscape(utils.AnyToString(v))
			if greedy {
				// Allow slashes in greedy arguments
				parts[i] = strings.ReplaceAll(parts[i], "%2F", "/")
			}
		} else {
			parts[i] = ""
		}
	}
	u = strings.Join(parts, "/")
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u, nil
}

// SetPathValues compares the request's actual path against a parameterized route path such as /obj/{id}/{path...},
// and sets the path values of the request appropriately.
func SetPathValues(r *http.Request, routePath string) error {
	if !strings.Contains(routePath, "{") {
		return nil
	}
	actualParts := strings.Split(r.URL.Path, "/")
	for i, segment := range strings.Split(routePath, "/") {
		if i >= len(actualParts) {
			break
		}
		name, greedy, ok := pathArgument(segment)
		if !ok {
			continue
		}
		if greedy {
			r.SetPathValue(name, strings.Join(actualParts[i:], "/"))
		} else {
			r.SetPathValue(name, actualParts[i])
		}
	}
	return nil
}

// PathValues pulls the path values from the request given a parameterized route path such as /obj/{id}/{path...}.
// The path values should have been previously set on the request with SetPathValue.
func PathValues(r *http.Request, routePath string) (result url.Values, err error) {
	if !strings.Contains(routePath, "{") {
		return nil, nil
	}
	for segment := range strings.SplitSeq(routePath, "/") {
		name, _, ok := pathArgument(segment)
		if !ok {
			continue
		}
		val := r.PathValue(name)
		if val != "" {
			if result == nil {
				result = url.Values{}
			}
			result[name] = []string{val}
		}
	}
	return result, nil
}
