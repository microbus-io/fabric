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

package middleware

import (
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/httpx"
)

/*
ErrorPageRedirect returns a middleware that redirects a browser to an error page, such as a login page, when a request
ends with the status code. The path of the error page is the external one, such as /login.example/login.

Only the requests of a browser that navigates to a document are redirected, as indicated by Sec-Fetch-Mode: navigate and
Sec-Fetch-Dest: document. A browser sends these headers only to an origin that it trusts, such as over HTTPS or on
localhost, so a browser's request without them is taken for such a navigation.

The path and query of the original page are passed in the "src" parameter to the error page, which the browser requests
with a GET, even if the original request had a body. An error of the error page itself is not redirected.
*/
func ErrorPageRedirect(statusCode int, errorPagePath string) Middleware {
	return func(next connector.HTTPHandler) connector.HTTPHandler {
		errorPagePath = "/" + strings.TrimLeft(errorPagePath, "/")
		isErrorPage := matchErrorPage(errorPagePath)
		location, fragment, hasFragment := strings.Cut(errorPagePath, "#")
		separator := "?"
		if strings.Contains(location, "?") {
			separator = "&"
		}
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			// Ignore requests not coming from a browser for a top-level document, and those for the error page
			browser := strings.HasPrefix(r.Header.Get("User-Agent"), "Mozilla/")
			mode := r.Header.Get("Sec-Fetch-Mode")
			if mode == "" {
				mode = "navigate"
			}
			dest := r.Header.Get("Sec-Fetch-Dest")
			if dest == "" {
				dest = "document"
			}
			if !browser || mode != "navigate" || dest != "document" || isErrorPage(r) {
				return next(w, r) // No trace
			}
			// Delegate the request downstream
			ww := httpx.NewResponseRecorder()
			err = next(ww, r)
			res := ww.Result()
			if res.StatusCode == statusCode || errors.StatusCode(err) == statusCode {
				parts := strings.Split(r.URL.String(), "/")
				target := location
				if len(parts) > 3 {
					target += separator + "src=" + url.QueryEscape("/"+strings.Join(parts[3:], "/"))
				}
				if hasFragment {
					target += "#" + fragment
				}
				redirectCode := http.StatusTemporaryRedirect
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					redirectCode = http.StatusSeeOther // On a 307, the browser would send the body to the error page
				}
				http.Redirect(w, r, target, redirectCode)
				return nil
			}
			if err != nil {
				addHeaders(w, ww.Header())
				return err // No trace
			}
			err = httpx.Copy(w, res)
			return errors.Trace(err)
		}
	}
}

// matchErrorPage returns a function that reports whether a request is the one that a browser makes when it is redirected to
// the error page.
func matchErrorPage(errorPagePath string) func(r *http.Request) bool {
	page, err := url.Parse(errorPagePath)
	if err != nil {
		return func(r *http.Request) bool { return false }
	}
	pagePath := path.Clean(page.Path) // As http.Redirect does
	matches := func(u *url.URL) bool {
		return path.Clean(u.Path) == pagePath && strings.HasPrefix(u.RawQuery, page.RawQuery)
	}
	return func(r *http.Request) bool {
		if matches(r.URL) {
			return true
		}
		// Other middleware can rewrite the path, such as RootPath, so look at the one that the browser asked for too
		original, err := url.ParseRequestURI(r.RequestURI)
		return err == nil && matches(original)
	}
}
