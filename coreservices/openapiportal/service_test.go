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
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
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

func TestOpenAPIPortal_Document(t *testing.T) { // MARKER: Document
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := openapiportalapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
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
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := openapiportalapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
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
			sub.RequiredClaims("roles.admin"),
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
