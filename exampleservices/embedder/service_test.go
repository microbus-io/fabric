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

package embedder

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/exampleservices/embedder/embedderapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/pyvenv"
	"github.com/microbus-io/testarossa"
)

// TestEmbedder_PythonSubscriptionsManual guards the manual-subscription wiring. The Python-backed
// endpoints must be registered with sub.Manual() and sub.Tag("python") so they stay off the bus
// until the venv liveness callback activates the python-tagged group; the untagged web endpoints are
// not gated. The test fails if the Manual/Tag wiring is ever dropped (as a codegen regression once did).
func TestEmbedder_PythonSubscriptionsManual(t *testing.T) {
	t.Parallel()
	tt := testarossa.For(t)

	svc := NewService()
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	subs := map[string]connector.SubscriptionInfo{}
	for _, s := range svc.Subscriptions() {
		subs[s.Name] = s
	}

	for _, name := range []string{"Embed", "Similarity"} {
		s, ok := subs[name]
		if tt.True(ok, "subscription %s not found", name) {
			tt.True(s.Manual, "%s must be a manual subscription", name)
			tt.True(slices.Contains(s.Tags, "python"), "%s must be tagged python", name)
			tt.False(s.Active, "%s must stay off the bus until the venv is ready", name)
		}
	}

	// The demo web endpoint is not python-gated.
	demo, ok := subs["Demo"]
	if tt.True(ok, "subscription Demo not found") {
		tt.False(demo.Manual, "Demo must not be a manual subscription")
		tt.True(demo.Active, "Demo must be on the bus")
	}
}

func TestEmbedder_MockOverBus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// The mock puts its manual endpoints on the bus, having no venv to wait for
	mock := NewMock()
	mock.MockEmbed(func(ctx context.Context, text string) (vector []float64, err error) {
		return []float64{float64(len(text))}, nil
	})
	tester := connector.New("tester.client")
	client := embedderapi.NewClient(tester)
	app := application.New()
	app.Add(mock, tester)
	app.RunInTest(t)

	vector, err := client.Embed(ctx, "hello")
	assert.Expect(
		vector, []float64{5},
		err, nil,
	)
}

func TestEmbedder_Embed(t *testing.T) { // MARKER: Embed
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := embedderapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	// Off the bus until the venv is ready
	_, err := client.Embed(ctx, "hello")
	assert.Equal("undelivered", errors.FaultCode(err))
	_, err = svc.Embed(ctx, "hello")
	assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
}

func TestEmbedder_Similarity(t *testing.T) { // MARKER: Similarity
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := embedderapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	// Off the bus until the venv is ready
	_, err := client.Similarity(ctx, "a", "b")
	assert.Equal("undelivered", errors.FaultCode(err))
	_, err = svc.Similarity(ctx, "a", "b")
	assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
}

func TestEmbedder_Demo(t *testing.T) { // MARKER: Demo
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	svc := NewService()
	tester := connector.New("tester.client")
	client := embedderapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	res, err := client.Demo(ctx, "GET", "", nil)
	if assert.NoError(err) {
		body, err := io.ReadAll(res.Body)
		if assert.NoError(err) {
			assert.HTMLMatch(body, "H1", "Embedder Demo")
		}
	}
}

// demoStatus is the body of a response of DemoStatus.
type demoStatus struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Logs    string `json:"logs"`
}

// readDemoStatus returns the current status, without waiting for it to change.
func readDemoStatus(t *testing.T, client embedderapi.Client) (st demoStatus) {
	assert := testarossa.For(t)
	res, err := client.DemoStatus(t.Context(), "")
	if assert.NoError(err) {
		err = json.UnmarshalRead(res.Body, &st)
		assert.NoError(err)
	}
	return st
}

// waitForDemoStatus waits for the status to become the wanted one.
func waitForDemoStatus(t *testing.T, client embedderapi.Client, status string) (st demoStatus) {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		st = readDemoStatus(t, client)
		if st.Status == status {
			return st
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("status is %q rather than %q: %s", st.Status, status, st.Message)
	return st
}

func TestEmbedder_DemoInit(t *testing.T) { // MARKER: DemoInit
	t.Parallel()

	t.Run("runs_python_and_recovers", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		assert := testarossa.For(t)

		err := exec.Command("python3", "-I", "-c", "import ensurepip, venv").Run()
		if err != nil {
			t.Skip("requires python3 with its venv module")
		}

		svc := NewService()
		tester := connector.New("tester.client")
		client := embedderapi.NewClient(tester)
		app := application.New()
		app.Add(svc, tester)
		app.RunInTest(t)

		// Stand-ins for the functions of service.py, that need no packages and no model
		svc.venv, err = pyvenv.New(pyvenv.Config{
			Sources: []string{`
import os

def embed(args):
    return {"vector": [len(args["text"])]}

def similarity(args):
    if args["a"] == "crash":
        os._exit(1)
    return {"score": 0.5}
`},
			BaseDir:          t.TempDir(),
			Logger:           svc,
			LivenessCallback: svc.onVenvLiveness,
		})
		if !assert.NoError(err) {
			return
		}

		_, err = client.DemoInit(ctx, "", nil)
		assert.NoError(err)
		waitForDemoStatus(t, client, "ready")
		vector, err := client.Embed(ctx, "hello")
		assert.Expect(
			vector, []float64{5},
			err, nil,
		)
		score, err := client.Similarity(ctx, "a", "b")
		assert.Expect(
			score, 0.5,
			err, nil,
		)

		// The crash of the Python process fails the call, and then the microservice restarts it
		_, err = client.Similarity(ctx, "crash", "")
		assert.Error(err)
		deadline := time.Now().Add(30 * time.Second)
		for {
			vector, err = client.Embed(ctx, "again")
			if err == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		assert.Expect(
			vector, []float64{5},
			err, nil,
		)
		waitForDemoStatus(t, client, "ready")
	})

	t.Run("failure_can_be_retried", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		assert := testarossa.For(t)

		svc := NewService()
		tester := connector.New("tester.client")
		client := embedderapi.NewClient(tester)
		app := application.New()
		app.Add(svc, tester)
		app.RunInTest(t)

		var err error
		svc.venv, err = pyvenv.New(pyvenv.Config{
			PythonInterpreter: "no-such-python",
			BaseDir:           t.TempDir(),
			Logger:            svc,
			LivenessCallback:  svc.onVenvLiveness,
		})
		if !assert.NoError(err) {
			return
		}

		for range 2 {
			res, err := client.DemoInit(ctx, "", nil)
			if assert.NoError(err) {
				var st demoStatus
				err = json.UnmarshalRead(res.Body, &st)
				assert.Expect(
					st.Status, "pending",
					err, nil,
				)
			}
			assert.Contains(waitForDemoStatus(t, client, "error").Message, "no-such-python")
		}
	})
}

func TestEmbedder_DemoStatus(t *testing.T) { // MARKER: DemoStatus
	t.Parallel()
	ctx := t.Context()

	svc := NewService()
	tester := connector.New("tester.client")
	client := embedderapi.NewClient(tester)
	app := application.New()
	app.Add(svc, tester)
	app.RunInTest(t)

	assert := testarossa.For(t)
	res, err := client.DemoStatus(ctx, "")
	if !assert.NoError(err) {
		return
	}
	eTag := res.Header.Get("ETag")
	var st demoStatus
	err = json.UnmarshalRead(res.Body, &st)
	assert.Expect(
		st.Status, "not_started",
		err, nil,
	)
	pollClient := client.WithOptions(pub.Header("If-None-Match", eTag))

	t.Run("no_content_when_unchanged", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := pollClient.WithOptions(pub.Timeout(2*time.Second)).DemoStatus(ctx, "")
		if assert.NoError(err) {
			assert.Expect(
				res.StatusCode, http.StatusNoContent,
				res.Header.Get("ETag"), eTag,
			)
		}
	})

	t.Run("error_when_cancelled", func(t *testing.T) {
		assert := testarossa.For(t)

		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		r := httptest.NewRequestWithContext(cancelled, "GET", "/demo/status", nil)
		r.Header.Set("If-None-Match", eTag)
		err := svc.DemoStatus(httptest.NewRecorder(), r)
		assert.True(errors.Is(err, context.Canceled))
	})

	t.Run("returns_when_changed", func(t *testing.T) {
		assert := testarossa.For(t)

		time.AfterFunc(100*time.Millisecond, func() {
			svc.setInitStatus("error", "boom")
		})
		res, err := pollClient.DemoStatus(ctx, "")
		if assert.NoError(err) {
			var st demoStatus
			err = json.UnmarshalRead(res.Body, &st)
			assert.Expect(
				st.Status, "error",
				st.Message, "boom",
				err, nil,
			)
			assert.NotEqual(eTag, res.Header.Get("ETag"))
		}
	})
}
