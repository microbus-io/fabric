package foreman

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/engine"
	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/accesstoken"
	"github.com/microbus-io/fabric/coreservices/accesstoken/accesstokenapi"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
)

var (
	_ context.Context
	_ io.Reader
	_ *http.Request
	_ *regexp.Regexp
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ httpx.BodyReader
	_ pub.Option
	_ sub.Option
	_ *errors.TracedError
	_ *workflow.Flow
	_ testarossa.Asserter
	_ foremanapi.Client
)

// TestForeman_StartsEngine confirms the service builds and starts the embedded dwarf engine under the
// TESTING deployment (a testing database keyed by the plane + the Startup path), and that Shutdown drains it cleanly.
func TestForeman_StartsEngine(t *testing.T) {
	assert := testarossa.For(t)

	svc := NewService()
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	// If OnStartup's engine wiring (build + Startup) failed, RunInTest would have failed the test.
	assert.NotNil(svc.engine)
}

func TestForeman_Create(t *testing.T) { // MARKER: Create
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			flowKey, err := client.Create(ctx, workflowURL, initialState, opts)
			assert.Expect(
				flowKey, expectedFlowKey,
				err, nil,
			)
		})
	*/
}

func TestForeman_Snapshot(t *testing.T) { // MARKER: Snapshot
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			outcome, err := client.Snapshot(ctx, flowKey)
			assert.Expect(
				outcome, expectedOutcome,
				err, nil,
			)
		})
	*/
}

func TestForeman_Fingerprint(t *testing.T) { // MARKER: Fingerprint
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			fingerprint, status, err := client.Fingerprint(ctx, flowKey)
			assert.Expect(
				fingerprint, expectedFingerprint,
				status, expectedStatus,
				err, nil,
			)
		})
	*/
}

func TestForeman_Resume(t *testing.T) { // MARKER: Resume
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			err := client.Resume(ctx, flowKey, interruptName, resumeData)
			assert.NoError(err)
		})
	*/
}

func TestForeman_Cancel(t *testing.T) { // MARKER: Cancel
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			err := client.Cancel(ctx, flowKey, reason)
			assert.NoError(err)
		})
	*/
}

func TestForeman_Fork(t *testing.T) { // MARKER: Fork
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			newFlowKey, err := client.Fork(ctx, stepKey, stateOverrides, opts)
			assert.Expect(
				newFlowKey, expectedNewFlowKey,
				err, nil,
			)
		})
	*/
}

func TestForeman_History(t *testing.T) { // MARKER: History
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			steps, err := client.History(ctx, flowKey)
			assert.Expect(
				steps, expectedSteps,
				err, nil,
			)
		})
	*/
}

func TestForeman_Step(t *testing.T) { // MARKER: Step
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			step, err := client.Step(ctx, stepKey)
			assert.Expect(
				step, expectedStep,
				err, nil,
			)
		})
	*/
}

func TestForeman_Delete(t *testing.T) { // MARKER: Delete
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			err := client.Delete(ctx, flowKey)
			assert.NoError(err)
		})
	*/
}

func TestForeman_Purge(t *testing.T) { // MARKER: Purge
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			removed, done, err := client.Purge(ctx, query)
			assert.Expect(
				removed, expectedRemoved,
				done, expectedDone,
				err, nil,
			)
		})
	*/
}

func TestForeman_ShardInfo(t *testing.T) { // MARKER: ShardInfo
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			shards, err := client.ShardInfo(ctx)
			assert.Expect(
				shards, expectedShards,
				err, nil,
			)
		})
	*/
}

func TestForeman_Await(t *testing.T) { // MARKER: Await
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			outcome, err := client.Await(ctx, flowKey)
			assert.Expect(
				outcome, expectedOutcome,
				err, nil,
			)
		})
	*/
}

func TestForeman_Poll(t *testing.T) { // MARKER: Poll
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)

	// Run the testing app
	const host = "poll.test"
	release := make(chan struct{})
	wf := connector.New(host)
	subscribeGraph(wf, "Graph", ":428/graph", func() *workflow.Graph {
		g := workflow.NewGraph("Poll")
		g.SetURL("W", host+":428/w")
		g.AddTransition("W", workflow.End)
		return g
	})
	subscribeTask(wf, "W", ":428/w", func(f *workflow.Flow) error {
		<-release
		f.SetBool("done", true)
		return nil
	})
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		wf,
		tester,
	)
	app.RunInTest(t)

	flowKey, err := client.Create(ctx, host+":428/graph", nil, nil)
	testarossa.For(t).MustNoError(err)

	t.Run("still_running", func(t *testing.T) {
		assert := testarossa.For(t)

		// Returns ahead of the caller's deadline, with time left for the response to reach the caller
		t0 := time.Now()
		outcome, err := client.WithOptions(pub.Timeout(3*time.Second)).Poll(ctx, flowKey)
		if assert.NoError(err) {
			assert.True(time.Since(t0) < 2800*time.Millisecond, "returned after %v", time.Since(t0))
			assert.Equal(workflow.StatusRunning, outcome.Status)
			assert.False(outcome.Stopped())
		}
	})

	close(release)

	t.Run("stopped", func(t *testing.T) {
		assert := testarossa.For(t)

		outcome, err := client.Poll(ctx, flowKey)
		if assert.NoError(err) {
			assert.Equal(workflow.StatusCompleted, outcome.Status)
			assert.True(outcome.State.GetBool("done"))
		}
	})
}

func TestForeman_Run(t *testing.T) { // MARKER: Run
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			outcome, err := client.Run(ctx, workflowURL, initialState, opts)
			assert.Expect(
				outcome, expectedOutcome,
				err, nil,
			)
		})
	*/
}

func TestForeman_Continue(t *testing.T) { // MARKER: Continue
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			newFlowKey, err := client.Continue(ctx, flowKey, additionalState, opts)
			assert.Expect(
				newFlowKey, expectedNewFlowKey,
				err, nil,
			)
		})
	*/
}

func TestForeman_Terminate(t *testing.T) { // MARKER: Terminate
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			err := client.Terminate(ctx, flowKey, reason)
			assert.NoError(err)
		})
	*/
}

func TestForeman_ListOpen(t *testing.T) { // MARKER: ListOpen
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			flows, err := client.ListOpen(ctx, query)
			assert.Expect(
				flows, expectedFlows,
				err, nil,
			)
		})
	*/
}

func TestForeman_ListClosed(t *testing.T) { // MARKER: ListClosed
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			flows, err := client.ListClosed(ctx, query)
			assert.Expect(
				flows, expectedFlows,
				err, nil,
			)
		})
	*/
}

func TestForeman_PurgeBefore(t *testing.T) { // MARKER: PurgeBefore
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			err := client.PurgeBefore(ctx, before)
			assert.NoError(err)
		})
	*/
}

func TestForeman_ListRecentlyClosed(t *testing.T) { // MARKER: ListRecentlyClosed
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			flows, err := client.ListRecentlyClosed(ctx, query)
			assert.Expect(
				flows, expectedFlows,
				err, nil,
			)
		})
	*/
}

func TestForeman_Summary(t *testing.T) { // MARKER: Summary
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			summary, err := client.Summary(ctx, flowKey)
			assert.Expect(
				summary, expectedSummary,
				err, nil,
			)
		})
	*/
}

// TestForeman_WorkersLimit checks that a count of workers that the engine cannot take is refused rather than ignored, and
// that the largest that it takes is only a maximum, not a count of goroutines to start.
func TestForeman_WorkersLimit(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	start := func(workers int) error {
		svc := NewService()
		svc.SetDeployment(connector.TESTING)
		svc.SetPlane(rand.Text())
		err := svc.SetWorkers(workers)
		if err != nil {
			return err
		}
		defer svc.Shutdown(t.Context())
		return svc.Startup(t.Context())
	}
	assert.NoError(start(1))
	assert.NoError(start(math.MaxInt32))
	assert.Error(start(math.MaxInt32 + 1))
	assert.Error(engine.NewEngine().SetMaxWorkers(math.MaxInt32 + 1))
}

// TestForeman_ClaimsOfEachStep checks that each step runs with the claims that the transformers of the access token give
// its actor at the time, and that a claim which they leave alone stays as it was when the flow was created.
func TestForeman_ClaimsOfEachStep(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	role := "manager"
	tokens := accesstoken.NewService().Init(func(svc *accesstoken.Service) error {
		return svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
			claims["role"] = role
			if role == "manager" {
				claims["added"] = true
			}
			return nil
		})
	})
	var seen []map[string]any
	step := func(w http.ResponseWriter, r *http.Request) error {
		var flow workflow.Flow
		err := json.UnmarshalRead(r.Body, workflow.RequestCarrier(&flow))
		if err != nil {
			return errors.Trace(err)
		}
		var claims map[string]any
		_, err = frame.Of(r).ParseActor(&claims)
		if err != nil {
			return errors.Trace(err)
		}
		seen = append(seen, map[string]any{"sub": claims["sub"], "role": claims["role"], "added": claims["added"]})
		role = "user"
		return json.MarshalWrite(w, workflow.ResultCarrier(&flow))
	}
	steps := connector.New("claims.steps.test")
	err := steps.Subscribe("Steps", func(w http.ResponseWriter, r *http.Request) error {
		graph := workflow.NewGraph("Steps")
		graph.SetURL("A", "https://claims.steps.test:428/step")
		graph.SetURL("B", "https://claims.steps.test:428/step")
		graph.AddTransition("A", "B")
		graph.AddTransition("B", workflow.End)
		return json.MarshalWrite(w, map[string]any{"graph": graph})
	}, sub.At("GET", ":428/steps"), sub.Workflow(struct{}{}, struct{}{}))
	assert.NoError(err)
	err = steps.Subscribe("Step", step, sub.At("POST", ":428/step"), sub.Task(struct{}{}, struct{}{}))
	assert.NoError(err)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(tokens, NewService(), steps, tester)
	app.RunInTest(t)

	token, err := accesstokenapi.NewClient(tester).Mint(t.Context(), map[string]any{"iss": "bearer.token.core", "sub": "someone"})
	assert.NoError(err)
	outcome, err := foremanapi.NewClient(tester).
		WithOptions(pub.Token(token)).
		Run(t.Context(), "https://claims.steps.test:428/steps", nil, nil)
	if assert.NoError(err) {
		assert.Equal(workflow.StatusCompleted, outcome.Status)
	}
	assert.Equal([]map[string]any{
		{"sub": "someone", "role": "manager", "added": true},
		{"sub": "someone", "role": "user", "added": true},
	}, seen)
}

// TestForeman_TransformerErrors checks that a step waits out a temporary error of a claims transformer, runs without an
// actor when the transformer refuses its actor, and fails on any other error.
func TestForeman_TransformerErrors(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err    error
		times  int
		status string
		sub    any
	}{
		"no_status":    {errors.New("database is down"), 1, workflow.StatusCompleted, "someone"},
		"unavailable":  {errors.New("database is down", http.StatusServiceUnavailable), 1, workflow.StatusCompleted, "someone"},
		"timeout":      {errors.New("too slow", http.StatusRequestTimeout), 1, workflow.StatusCompleted, "someone"},
		"rate_limit":   {errors.New("slow down", http.StatusTooManyRequests), 1, workflow.StatusCompleted, "someone"},
		"unauthorized": {errors.New("user is deleted", http.StatusUnauthorized), 100, workflow.StatusCompleted, nil},
		"forbidden":    {errors.New("user is deleted", http.StatusForbidden), 100, workflow.StatusCompleted, nil},
		"bad_request":  {errors.New("no such claim", http.StatusBadRequest), 100, workflow.StatusFailed, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)

			var mints atomic.Int32
			tokens := accesstoken.NewService().Init(func(svc *accesstoken.Service) error {
				return svc.AddClaimsTransformer(func(ctx context.Context, claims jwt.MapClaims) error {
					n := int(mints.Add(1)) - 1 // The first is of the caller
					if n >= 1 && n <= tc.times {
						return tc.err
					}
					return nil
				})
			})
			ran := 0
			var actorSub any
			steps := connector.New("transformer.errors.test")
			err := steps.Subscribe("Steps", func(w http.ResponseWriter, r *http.Request) error {
				graph := workflow.NewGraph("Steps")
				graph.SetURL("A", "https://transformer.errors.test:428/step")
				graph.AddTransition("A", workflow.End)
				return json.MarshalWrite(w, map[string]any{"graph": graph})
			}, sub.At("GET", ":428/steps"), sub.Workflow(struct{}{}, struct{}{}))
			assert.NoError(err)
			err = steps.Subscribe("Step", func(w http.ResponseWriter, r *http.Request) error {
				var flow workflow.Flow
				err := json.UnmarshalRead(r.Body, workflow.RequestCarrier(&flow))
				if err != nil {
					return errors.Trace(err)
				}
				ran++
				var claims map[string]any
				frame.Of(r).ParseActor(&claims)
				actorSub = claims["sub"]
				return json.MarshalWrite(w, workflow.ResultCarrier(&flow))
			}, sub.At("POST", ":428/step"), sub.Task(struct{}{}, struct{}{}))
			assert.NoError(err)
			tester := connector.New("tester.client")
			app := application.New()
			app.Add(tokens, NewService(), steps, tester)
			app.RunInTest(t)

			token, err := accesstokenapi.NewClient(tester).Mint(t.Context(), map[string]any{"iss": "bearer.token.core", "sub": "someone"})
			assert.NoError(err)
			outcome, err := foremanapi.NewClient(tester).
				WithOptions(pub.Token(token)).
				Run(t.Context(), "https://transformer.errors.test:428/steps", nil, nil)
			if assert.NoError(err) {
				assert.Equal(tc.status, outcome.Status, outcome.Error)
			}
			if tc.status == workflow.StatusCompleted {
				assert.Equal(1, ran)
				assert.Equal(tc.sub, actorSub)
			} else {
				assert.Equal(0, ran)
			}
		})
	}
}

// TestForeman_ActorWithoutIssuer checks that a flow of an actor whose token cannot be minted fails at once, and says why.
func TestForeman_ActorWithoutIssuer(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	baggage, err := workflow.NewState(map[string]any{"sub": "someone"})
	assert.NoError(err)
	svc := NewService()
	err = svc.ExecuteTask(workflow.ContextWithBaggage(t.Context(), baggage), "https://no.such.host:428/task", workflow.NewFlow())
	assert.Contains(err, "no iss claim")
}

// TestForeman_CallAfterShutdown checks that a request that is still being handled when the microservice shuts down fails
// with a 503 rather than panics.
func TestForeman_CallAfterShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	err := svc.Shutdown(t.Context())
	assert.NoError(err)
	err = errors.CatchPanic(func() error {
		_, err := svc.Snapshot(t.Context(), "1-1-1-0123456789abcdef")
		return err
	})
	assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
}

// TestForeman_UndeliveredTasks checks that the metric counts each time that a step is sent again for lack of a
// microservice to take its task, and the one time that the foreman gives up on it.
func TestForeman_UndeliveredTasks(t *testing.T) { // MARKER: UndeliveredTasks
	// No parallel: sets environment variables
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")
	assert := testarossa.For(t)
	ctx := t.Context()

	const host = "undelivered.tasks.test"
	wf := connector.New(host)
	subscribeGraph(wf, "Graph", ":428/graph", func() *workflow.Graph {
		g := workflow.NewGraph("Absent")
		g.SetURL("Gone", "absent.host:428/gone")
		g.AddTransition("Gone", workflow.End)
		return g
	})
	svc := NewService()
	// The first redelivery waits about a second, and the second would wait two more
	svc.SetRedeliveryHorizon(2 * time.Second)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(svc, wf, tester)
	app.RunInTest(t)

	outcome, err := foremanapi.NewClient(tester).Run(ctx, host+":428/graph", nil, nil)
	if assert.NoError(err) {
		assert.Equal(workflow.StatusFailed, outcome.Status)
	}
	res, err := tester.Request(ctx, pub.GET("https://"+foremanapi.Hostname+":888/metrics"))
	assert.MustNoError(err)
	body, err := io.ReadAll(res.Body)
	assert.NoError(err)
	counts := map[string]string{}
	for line := range strings.Lines(string(body)) {
		if !strings.HasPrefix(line, "microbus_foreman_undelivered_tasks_total{") {
			continue
		}
		assert.Contains(line, `task_url="absent.host:428/gone"`)
		for _, result := range []string{"retry", "giveup"} {
			if strings.Contains(line, `outcome="`+result+`"`) {
				counts[result] = strings.TrimSpace(line[strings.LastIndex(line, " "):])
			}
		}
	}
	assert.Equal(map[string]string{"retry": "1", "giveup": "1"}, counts)
}

func TestForeman_Interrupts(t *testing.T) { // MARKER: Interrupts
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := foremanapi.NewClient(tester)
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

			interrupts, err := client.Interrupts(ctx, flowKey)
			assert.Expect(
				interrupts, expectedInterrupts,
				err, nil,
			)
		})
	*/
}
