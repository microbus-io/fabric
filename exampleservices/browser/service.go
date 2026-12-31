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

package browser

import (
	"context"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpegress/httpegressapi"
	"github.com/microbus-io/fabric/pub"

	"github.com/microbus-io/fabric/exampleservices/browser/browserapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ browserapi.Client
)

/*
Service implements the browser.example microservice.

The Browser microservice shows the source code of web pages, which it fetches through the HTTP egress proxy.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("this example runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

/*
Browse shows an address bar and, if the query argument url is set, the source code of the page at that URL. A URL without
a scheme, such as example.com, is fetched over https.
*/
func (svc *Service) Browse(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Browse
	ctx := r.Context()
	u := r.URL.Query().Get("url")
	if u != "" && !strings.Contains(u, "://") {
		u = "https://" + u
	}

	var page strings.Builder
	page.WriteString("<html><head>")
	page.WriteString("</head><body>")

	// Address bar and button
	page.WriteString(`<form method=GET action=browse>`)
	page.WriteString(`<input type=text name=url size=80 placeholder="Enter a URL" value="`)
	page.WriteString(html.EscapeString(u))
	page.WriteString(`">`)
	page.WriteString(`<input type=submit value="View Source">`)
	page.WriteString(`</form>`)

	// Source code
	if u != "" {
		// The user chose the URL, so do not trust the site to keep its response small
		maxSize := pub.Header("Max-Response-Size", strconv.Itoa(1<<20)) // 1MB
		resp, err := httpegressapi.NewClient(svc).WithOptions(maxSize).Get(ctx, u)
		if err != nil {
			return errors.Trace(err)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return errors.Trace(err)
		}
		page.WriteString(`<pre style="white-space:pre-wrap">`)
		page.WriteString(html.EscapeString(string(body)))
		page.WriteString("</pre>")
	}

	page.WriteString("</body></html>")

	w.Header().Set("Content-Type", "text/html")
	w.Write([]byte(page.String()))
	return nil
}
