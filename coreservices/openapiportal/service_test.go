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

package openapiportal

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"html"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/openapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/openapiportal/openapiportalapi"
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
	_ openapiportalapi.Client
)

// MARKER: Document

// MARKER: Explorer

type storeAddress struct {
	City string `json:"city"`
}

type storePerson struct {
	Name    string       `json:"name"`
	Born    time.Time    `json:"born"`
	Address storeAddress `json:"address"`
}

type storeIn struct {
	Person storePerson            `json:"person"`
	ByName map[string]storePerson `json:"byName"`
	ByID   map[int]storeAddress   `json:"byID"`
}

type auditDetails struct {
	Reason string `json:"reason"`
}

type auditIn struct {
	Details auditDetails `json:"details"`
}

// newStore creates a microservice with endpoints of each type, on several ports.
func newStore() *connector.Connector {
	handler := func(w http.ResponseWriter, r *http.Request) error { return nil }
	c := connector.New("store.example")
	c.SetDescription("Keeps persons")
	c.Subscribe("Save", handler, sub.At("POST", ":443/save"), sub.Function(storeIn{}, struct{}{}))
	c.Subscribe("Internal", handler, sub.At("POST", ":444/internal"), sub.Function(struct{}{}, struct{}{}))
	c.Subscribe("AnyPort", handler, sub.At("GET", ":0/any-port"), sub.Web())
	c.Subscribe("Process", handler, sub.At("GET", ":443/process"), sub.Workflow(struct{}{}, struct{}{}))
	c.Subscribe("Audit", handler, sub.At("POST", ":443/audit"), sub.Task(auditIn{}, struct{}{}))
	return c
}

// newBackOffice creates a microservice with an endpoint on port 444 only.
func newBackOffice() *connector.Connector {
	c := connector.New("backoffice.example")
	c.Subscribe("Close", func(w http.ResponseWriter, r *http.Request) error { return nil }, sub.At("POST", ":444/close"), sub.Function(struct{}{}, struct{}{}))
	return c
}

// get returns the status code and the body of a request, or the status code of its error.
func get(t *testing.T, tester *connector.Connector, url string) (statusCode int, body string) {
	res, err := tester.Request(t.Context(), pub.GET(url))
	if err != nil {
		return errors.StatusCode(err), ""
	}
	testarossa.Equal(t, "private, no-store", res.Header.Get("Cache-Control"))
	b, err := io.ReadAll(res.Body)
	testarossa.NoError(t, err)
	return res.StatusCode, string(b)
}

// assertNoSuchMicroservice checks that a hostname that the client got wrong is an error of the client.
func assertNoSuchMicroservice(t *testing.T, tester *connector.Connector, page string) {
	assert := testarossa.For(t)
	statusCode, _ := get(t, tester, page+"?hostname=nosuch.example")
	assert.Equal(http.StatusNotFound, statusCode)
	for _, hostname := range []string{"store example", "store.example:444", "store.example/x?y", "%", "store..example", "all", "id-1.store.example"} {
		statusCode, _ := get(t, tester, page+"?hostname="+url.QueryEscape(hostname))
		assert.Equal(http.StatusBadRequest, statusCode, "%s", hostname)
	}
}

func TestOpenAPIPortal_Document(t *testing.T) { // MARKER: Document
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
		newStore(),
		newBackOffice(),
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.Document(ctx, "")
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/

	document := func(t *testing.T, url string) *openapi.Document {
		statusCode, body := get(t, tester, url)
		testarossa.Equal(t, http.StatusOK, statusCode)
		var doc openapi.Document
		err := json.Unmarshal([]byte(body), &doc)
		testarossa.NoError(t, err)
		return &doc
	}
	schemasOfStore := []string{
		"store_example__Process_OUT",
		"store_example__Save_IN",
		"store_example__Save_IN_storeAddress",
		"store_example__Save_IN_storeIn",
		"store_example__Save_IN_storePerson",
		"store_example__Save_OUT",
	}
	storeSchemas := func(doc *openapi.Document) (keys []string) {
		for key := range doc.Components.Schemas {
			if strings.HasPrefix(key, "store_example__") {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		return keys
	}

	t.Run("aggregate_lists_the_port_of_the_request", func(t *testing.T) {
		assert := testarossa.For(t)

		doc := document(t, "https://openapi.json/")
		assert.Equal([]string{
			"/openapi.json:0/",
			"/openapi:0/",
			"/store.example:0/any-port",
			"/store.example:443/process",
			"/store.example:443/save",
		}, slices.Sorted(maps.Keys(doc.Paths)))
		assert.Equal([]string{"store.example"}, doc.Paths["/store.example:443/save"]["post"].Tags)
		assert.Equal(schemasOfStore, storeSchemas(doc))

		doc = document(t, "https://openapi.json:444/")
		assert.Equal([]string{
			"/backoffice.example:444/close",
			"/openapi.json:0/",
			"/openapi:0/",
			"/store.example:0/any-port",
			"/store.example:444/internal",
		}, slices.Sorted(maps.Keys(doc.Paths)))
	})

	t.Run("aggregate_tags_the_microservices_it_lists", func(t *testing.T) {
		assert := testarossa.For(t)

		tags := map[string]string{}
		for _, tag := range document(t, "https://openapi.json/").Tags {
			tags[tag.Name] = tag.Description
		}
		assert.Equal([]string{"openapi.core", "store.example"}, slices.Sorted(maps.Keys(tags)))
		assert.Equal("Keeps persons", tags["store.example"])
	})

	t.Run("one_microservice", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, hostname := range []string{"store.example", "Store.Example"} {
			doc := document(t, "https://openapi.json/?hostname="+hostname)
			assert.Equal("store.example", doc.Info.Title)
			// Neither the other ports, nor the task and the types that only it uses
			assert.Equal([]string{
				"/store.example:0/any-port",
				"/store.example:443/process",
				"/store.example:443/save",
			}, slices.Sorted(maps.Keys(doc.Paths)))
			assert.Equal(schemasOfStore, storeSchemas(doc))
		}

		doc := document(t, "https://openapi.json:444/?hostname=store.example")
		assert.Equal([]string{
			"/store.example:0/any-port",
			"/store.example:444/internal",
		}, slices.Sorted(maps.Keys(doc.Paths)))
	})

	t.Run("no_such_microservice", func(t *testing.T) {
		assertNoSuchMicroservice(t, tester, "https://openapi.json/")
	})
}

// TestOpenAPIPortal_DocumentFollowsMicroservices checks that the document picks up a microservice that starts, also
// when it is requested all the time, which keeps it in use in the cache.
func TestOpenAPIPortal_DocumentFollowsMicroservices(t *testing.T) { // MARKER: Document
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	newMicroservice := func(hostname string) *connector.Connector {
		return connector.New(hostname).Init(func(c *connector.Connector) (err error) {
			return c.Subscribe("Page",
				func(w http.ResponseWriter, r *http.Request) error { return nil },
				sub.At("GET", "/page"),
				sub.Web(),
			)
		})
	}
	app := application.New()
	app.Add(svc, tester, newMicroservice("early.example"))
	app.RunInTest(t)
	svc.cache.SetMaxAge(500 * time.Millisecond)

	lists := func(hostname string) bool {
		// On the port of the endpoints it is to list
		res, err := tester.Request(ctx, pub.GET("https://openapi.json/"))
		if !assert.NoError(err) {
			return false
		}
		body, err := io.ReadAll(res.Body)
		assert.NoError(err)
		return strings.Contains(string(body), hostname)
	}
	assert.True(lists("early.example"))
	assert.False(lists("late.example"))

	app.Add(newMicroservice("late.example"))
	err := app.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	deadline := time.Now().Add(4 * time.Second)
	for !lists("late.example") {
		if time.Now().After(deadline) {
			t.Fatal("the document does not list a microservice that started")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOpenAPIPortal_Explorer(t *testing.T) { // MARKER: Explorer
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
		newStore(),
		newBackOffice(),
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.Explorer(ctx, "")
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/

	t.Run("list", func(t *testing.T) {
		assert := testarossa.For(t)

		statusCode, body := get(t, tester, "https://openapi/")
		assert.Equal(http.StatusOK, statusCode)
		assert.HTMLMatch([]byte(body), `DIV.service-name A[href="?hostname=store.example"]`, "^store.example$")
		assert.HTMLMatch([]byte(body), "DIV.service-desc", "^Keeps persons$")
		assert.HTMLMatch([]byte(body), "DIV.service-meta", "^3 endpoints$")
		assert.NotContains(body, "backoffice.example")

		_, body = get(t, tester, "https://openapi:444/")
		assert.Contains(body, "backoffice.example")
		assert.True(strings.Index(body, "backoffice.example") < strings.Index(body, "store.example"))
	})

	t.Run("one_microservice", func(t *testing.T) {
		assert := testarossa.For(t)

		statusCode, body := get(t, tester, "https://openapi/?hostname=Store.Example")
		assert.Equal(http.StatusOK, statusCode)
		assert.HTMLMatch([]byte(body), "H1", "^store.example$")
		assert.HTMLMatch([]byte(body), `DIV.back A[href="?"]`, "All services")
		assert.HTMLMatch([]byte(body), "SPAN.path", "^/store.example:443/save$")
		assert.HTMLMatch([]byte(body), "SPAN.path", "^/store.example:0/any-port$")
		assert.HTMLNotMatch([]byte(body), "SPAN.path", "internal|audit")
		assert.HTMLMatch([]byte(body), "SPAN.resp-code", "^4XX, 5XX$")

		_, body = get(t, tester, "https://openapi:444/?hostname=store.example")
		assert.HTMLMatch([]byte(body), "SPAN.path", "^/store.example:444/internal$")
		assert.HTMLNotMatch([]byte(body), "SPAN.path", "save")
	})

	t.Run("list_shares_the_cached_document", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.cache.Clear(t.Context())
		assert.NoError(err)
		get(t, tester, "https://openapi/")
		n, err := svc.cache.Len(t.Context())
		assert.Expect(n, 1, err, nil)
		hits := svc.cache.Hits()
		get(t, tester, "https://openapi.json/")
		assert.Equal(hits+1, svc.cache.Hits())
	})

	t.Run("sample_of_the_input", func(t *testing.T) {
		assert := testarossa.For(t)

		_, body := get(t, tester, "https://openapi/?hostname=store.example")
		_, body, _ = strings.Cut(body, "Request body")
		_, body, _ = strings.Cut(body, "<pre>")
		sample, _, _ := strings.Cut(body, "</pre>")
		sample = html.UnescapeString(sample)
		person := `{"name":"string","born":"2006-01-02T15:04:05Z","address":{"city":"string"}}`
		compact := jsontext.Value(sample)
		err := compact.Compact()
		assert.NoError(err)
		assert.Equal(`{"person":`+person+`,"byName":{"key":`+person+`},"byID":{"0":{"city":"string"}}}`, string(compact))
	})

	t.Run("no_such_microservice", func(t *testing.T) {
		assertNoSuchMicroservice(t, tester, "https://openapi/")
	})
}

// TestOpenAPIPortal_DocumentCachedByClaims checks that the requests of a caller share a cached document, though each
// has a token of its own, and that a caller with other claims gets another.
func TestOpenAPIPortal_DocumentCachedByClaims(t *testing.T) { // MARKER: Document
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	guarded := connector.New("guarded.example").Init(func(c *connector.Connector) (err error) {
		return c.Subscribe("AdminPage",
			func(w http.ResponseWriter, r *http.Request) error { return nil },
			sub.At("GET", "/admin-page"),
			sub.Web(),
			sub.RequiredClaims("roles->'admin'"),
		)
	})
	app := application.New()
	app.Add(svc, tester, guarded)
	app.RunInTest(t)

	now := time.Now()
	request := func(n int, claims jwt.MapClaims) (listsAdminPage bool) {
		claims["jti"] = "token" + strconv.Itoa(n)
		claims["iat"] = now.Unix() - int64(n)
		claims["nbf"] = now.Unix() - int64(n)
		claims["exp"] = now.Add(time.Hour).Unix() + int64(n)
		res, err := tester.Request(ctx, pub.GET("https://openapi.json/"), pub.Actor(claims))
		if !assert.NoError(err) {
			return false
		}
		body, err := io.ReadAll(res.Body)
		assert.NoError(err)
		return strings.Contains(string(body), "admin-page")
	}
	cached := func() int {
		n, err := svc.cache.Len(ctx)
		assert.NoError(err)
		return n
	}
	for n := range 3 {
		assert.True(request(n, jwt.MapClaims{"sub": "alice", "roles": []string{"admin"}}))
	}
	assert.Equal(1, cached())
	for n := range 3 {
		assert.False(request(n, jwt.MapClaims{"sub": "alice", "roles": []string{"user"}}))
	}
	assert.Equal(2, cached())
	// Numbers that are the same as a float64
	request(1, jwt.MapClaims{"tid": int64(9007199254740992)})
	request(2, jwt.MapClaims{"tid": int64(9007199254740993)})
	assert.Equal(4, cached())
}

func TestOpenAPIPortal_FailingMicroservice(t *testing.T) { // MARKER: Document
	t.Parallel()

	svc := NewService()
	tester := connector.New("tester.client")
	failing := connector.New("failing.example")

	app := application.New()
	app.Add(
		svc,
		tester,
		newStore(),
		failing,
	)
	app.RunInTest(t)

	// Replace the endpoint of the connector with one that fails
	err := failing.Unsubscribe("Ctrl888OpenAPIAll")
	testarossa.NoError(t, err)
	err = failing.Subscribe("OpenAPI", func(w http.ResponseWriter, r *http.Request) error {
		return errors.New("failing", http.StatusServiceUnavailable)
	}, sub.At("GET", "//all:888/openapi.json"), sub.Web())
	testarossa.NoError(t, err)

	// A document that leaves out the microservice would pass for complete
	for _, page := range []string{"https://openapi.json/", "https://openapi/"} {
		statusCode, _ := get(t, tester, page)
		testarossa.Equal(t, http.StatusServiceUnavailable, statusCode, "%s", page)
	}
	// The pages of the other microservices are not affected
	statusCode, _ := get(t, tester, "https://openapi/?hostname=store.example")
	testarossa.Equal(t, http.StatusOK, statusCode)
}

// TestOpenAPIPortal_LastingClaimsInFixedOrder checks that tokens with the same claims in another order, and with IDs and
// times of their own, have the same lasting claims.
func TestOpenAPIPortal_LastingClaimsInFixedOrder(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	token := func(payload string) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
	}
	first, err := lastingClaims(token(`{"a":1,"b":"x","c":[1,2],"d":{"e":true},"id":856049323422744577,"jti":"1","iat":5}`))
	assert.NoError(err)
	assert.Equal(`{"a":1,"b":"x","c":[1,2],"d":{"e":true},"id":856049323422744577}`, string(first))
	for range 16 {
		other, err := lastingClaims(token(`{"jti":"2","id":856049323422744577,"d":{"e":true},"c":[1,2],"b":"x","exp":9,"a":1}`))
		assert.NoError(err)
		assert.Equal(string(first), string(other))
	}
}
