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
	"bufio"
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpegress"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/exampleservices/browser/browserapi"
)

var (
	_ context.Context
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ pub.Option
	_ testarossa.Asserter
	_ browserapi.Client
)

// MARKER: Browse

func TestBrowser_Browse(t *testing.T) { // MARKER: Browse
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := browserapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		httpegress.NewMock().
			MockMakeRequest(func(w http.ResponseWriter, r *http.Request) (err error) {
				if r.Header.Get("Max-Response-Size") != "1048576" {
					return errors.New("the size of the response is not limited")
				}
				req, _ := http.ReadRequest(bufio.NewReader(r.Body))
				if req.Method == "GET" && req.URL.String() == "https://script.ipsum/" {
					w.Write([]byte(`</pre><script>alert(1)</script>`))
				} else if req.Method == "GET" && req.URL.String() == "https://lorem.ipsum/" {
					w.Header().Set("Content-Type", "text/html")
					w.Write([]byte(`<html><body>Lorem Ipsum<body></html>`))
				} else {
					w.WriteHeader(http.StatusNotFound)
				}
				return nil
			}),
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("empty_initial_load", func(t *testing.T) {
		assert := testarossa.For(t)

		// Load the browser without a URL
		res, err := client.Browse(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				// Check basic HTML structure
				assert.HTMLMatch(body, "HTML", "")
				assert.HTMLMatch(body, "HEAD", "")
				assert.HTMLMatch(body, "BODY", "")

				// Check form structure
				assert.HTMLMatch(body, "FORM", "")
				assert.HTMLMatch(body, `FORM[method="GET"]`, "")
				assert.HTMLMatch(body, `FORM[action="browse"]`, "")

				// Check input elements
				assert.HTMLMatch(body, `INPUT[type="text"][name="url"]`, "")
				assert.HTMLMatch(body, `INPUT[type="submit"]`, "")

				// Verify no PRE element (no content fetched yet)
				assert.HTMLNotMatch(body, "PRE", "")
			}
		}
	})

	t.Run("fetch_url_with_content", func(t *testing.T) {
		assert := testarossa.For(t)

		// Load the browser with a URL
		res, err := client.Browse(ctx, "GET", "?url=https://lorem.ipsum/", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				// Check basic HTML structure
				assert.HTMLMatch(body, "HTML", "")
				assert.HTMLMatch(body, "BODY", "")

				// Check form with populated URL
				assert.HTMLMatch(body, "FORM", "")
				assert.HTMLMatch(body, `INPUT[type="text"][name="url"]`, "")

				// Check that the source code is displayed in a PRE element
				assert.HTMLMatch(body, "PRE", "")
				assert.HTMLMatch(body, `PRE`, `<html>`)
				assert.HTMLMatch(body, `PRE`, `Lorem Ipsum`)
				assert.HTMLMatch(body, `PRE`, `</html>`)

				// Verify the entire expected content appears
				expectedContent := `<html><body>Lorem Ipsum<body></html>`
				assert.HTMLMatch(body, `PRE`, "^"+regexp.QuoteMeta(expectedContent)+"$")
			}
		}
	})

	t.Run("markup_is_escaped", func(t *testing.T) {
		assert := testarossa.For(t)

		// Neither the URL nor the content of the site is to become part of the page
		res, err := client.Browse(ctx, "GET", "?url="+url.QueryEscape(`https://script.ipsum/#"><script>`), nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.HTMLNotMatch(body, "SCRIPT", "")
				assert.HTMLMatch(body, "PRE", "^"+regexp.QuoteMeta(`</pre><script>alert(1)</script>`)+"$")
			}
		}
	})

	t.Run("invalid_url", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.Browse(ctx, "GET", "?url="+url.QueryEscape("https://lorem.ipsum:port/"), nil)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})

	t.Run("url_without_scheme", func(t *testing.T) {
		assert := testarossa.For(t)

		// Load the browser with a URL without scheme (should be prefixed with https://)
		res, err := client.Browse(ctx, "GET", "?url=lorem.ipsum", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				// Check that the form shows the input value
				assert.HTMLMatch(body, `INPUT[type="text"][name="url"]`, "")

				// Check that content was fetched and displayed
				assert.HTMLMatch(body, "PRE", "")
				assert.HTMLMatch(body, `PRE`, `Lorem Ipsum`)
			}
		}
	})
}
