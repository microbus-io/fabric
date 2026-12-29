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

package messaging

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/exampleservices/messaging/messagingapi"
)

var (
	_ context.Context
	_ *testing.T
	_ *application.Application
	_ *connector.Connector
	_ pub.Option
	_ testarossa.TestingT
	_ messagingapi.Client
)

// MARKER: Home

// MARKER: NoQueue

// MARKER: DefaultQueue

// MARKER: CacheLoad

// MARKER: CacheStore

func TestMessaging_Home(t *testing.T) { // MARKER: Home
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc1 := NewService()
	svc2 := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := messagingapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc1,
		svc2,
		tester,
	)
	app.RunInTest(t)

	t.Run("both_replicas_found", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.Home(ctx, "")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, svc1.ID())
				assert.Contains(body, svc2.ID())
			}
		}
	})
}

func TestMessaging_NoQueue(t *testing.T) { // MARKER: NoQueue
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc1 := NewService()
	svc2 := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := messagingapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc1,
		svc2,
		tester,
	)
	app.RunInTest(t)

	t.Run("no_queue", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.NoQueue(ctx, "")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "NoQueue")
				assert.True(bytes.Contains(body, []byte(svc1.ID())) || bytes.Contains(body, []byte(svc2.ID())))
			}
		}
	})

	t.Run("all_replicas_respond_to_multicast", func(t *testing.T) {
		assert := testarossa.For(t)

		var got []string
		for r := range messagingapi.NewMulticastClient(tester).NoQueue(ctx, "") {
			res, err := r.Get()
			if assert.NoError(err) {
				body, err := io.ReadAll(res.Body)
				assert.NoError(err)
				got = append(got, string(body))
			}
		}
		want := []string{"NoQueue " + svc1.ID(), "NoQueue " + svc2.ID()}
		slices.Sort(got)
		slices.Sort(want)
		assert.Equal(want, got)
	})
}

func TestMessaging_DefaultQueue(t *testing.T) { // MARKER: DefaultQueue
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc1 := NewService()
	svc2 := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := messagingapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc1,
		svc2,
		tester,
	)
	app.RunInTest(t)

	t.Run("default_queue", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.DefaultQueue(ctx, "")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "DefaultQueue")
				assert.True(bytes.Contains(body, []byte(svc1.ID())) || bytes.Contains(body, []byte(svc2.ID())))
			}
		}
	})

	t.Run("one_replica_responds_to_multicast", func(t *testing.T) {
		assert := testarossa.For(t)

		count := 0
		for r := range messagingapi.NewMulticastClient(tester).DefaultQueue(ctx, "") {
			_, err := r.Get()
			assert.NoError(err)
			count++
		}
		assert.Equal(1, count)
	})
}

func TestMessaging_CacheLoad(t *testing.T) { // MARKER: CacheLoad
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc1 := NewService()
	svc2 := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := messagingapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc1,
		svc2,
		tester,
	)
	app.RunInTest(t)

	t.Run("store_and_load", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.CacheLoad(ctx, "?key=key1")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "key: key1")
				assert.Contains(body, "found: no")
			}
		}

		_, err = client.CacheStore(ctx, "?key=key1&value=value1")
		assert.NoError(err)

		res, err = client.CacheLoad(ctx, "?key=key1")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "key: key1")
				assert.Contains(body, "found: yes")
				assert.Contains(body, "value: value1")
			}
		}
	})

	t.Run("missing_key", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.CacheLoad(ctx, "")
		assert.Contains(err, "missing")
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})
}

func TestMessaging_CacheStore(t *testing.T) { // MARKER: CacheStore
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc1 := NewService()
	svc2 := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := messagingapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc1,
		svc2,
		tester,
	)
	app.RunInTest(t)

	t.Run("store_and_get", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.CacheStore(ctx, "?key=aaa&value=111")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "key: aaa")
				assert.Contains(body, "value: 111")
			}
		}
		res, err = client.CacheStore(ctx, "?key=bbb&value=222")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "key: bbb")
				assert.Contains(body, "value: 222")
			}
		}

		res, err = client.CacheLoad(ctx, "?key=aaa")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "found: yes")
			}
		}
		res, err = client.CacheLoad(ctx, "?key=bbb")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "found: yes")
			}
		}
		res, err = client.CacheLoad(ctx, "?key=ccc")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "found: no")
			}
		}
	})

	t.Run("missing_key", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.CacheStore(ctx, "")
		assert.Contains(err, "missing")
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))

		_, err = client.CacheStore(ctx, "?value=nokey")
		assert.Contains(err, "missing")
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})

	t.Run("missing_value", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.CacheStore(ctx, "?key=novalue")
		assert.Contains(err, "missing")
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))

		res, err := client.CacheLoad(ctx, "?key=novalue")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Contains(body, "found: no")
			}
		}
	})
}
