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

// JoinHostAndPath returns the URL of a route on a host, such as https://my.example/path for the route /path. The host may
// include a port. A port in the route, as in :444/path, replaces that of the host, and a host in the route, as in
// //other.example/path, replaces the host along with its port. The exception is the host * of a route on every host, as in
// //*:435/path, which stands for the given host. A route that is a full URL is returned as it is.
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

// ResolveURL resolves a URL against a base URL, as a browser resolves a link. The braces of path arguments, such as {id},
// are kept as they are. An empty relative URL returns the base.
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

/*
ParseURL parses a URL and returns it in its canonical form. The scheme is https if the URL has none, as in
//example.com/path, and the scheme's default port is left out: https://example.com:443/path becomes
https://example.com/path. Use [EffectivePort] to read the port of the canonical URL.

A URL that is malformed, has no hostname or includes a backtick is an error. ParseURL does not check that the hostname
is one that a microservice can have, which [ValidateHostname] does.
*/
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

// FillPathArguments fills the path arguments of a URL, such as {name}, with the values of the query arguments of the same
// names, which it takes out of the query. The last value is used if there are several. A path argument is left empty if
// there is no such query argument. Slashes in a value are escaped, unless the path argument is a greedy one, such as
// {name...}. A URL without path arguments is returned as it is. If the URL has path arguments, a query that cannot be
// parsed is an error with status 400.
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

// SetPathValues matches the path of the request against the path of a route, such as /obj/{id}/{path...}, and sets the
// path values of the request accordingly. The framework calls it before it calls a handler, which can then read the values
// with the PathValue method of the request.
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

// PathValues returns the path values of the request for the arguments of a route, such as /obj/{id}/{path...}, without
// those that are empty. The path values must have been set on the request, as the framework does before it calls a handler.
// A web handler has no need for PathValues, since it can read each value with the PathValue method of the request.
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
