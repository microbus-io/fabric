package foreman

import (
	"context"
	"crypto/rand"
	"io"
	"math"
	"net/http"
	"regexp"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/engine"
	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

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

			err := client.Resume(ctx, flowKey, resumeData)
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

			newFlowKey, err := client.Fork(ctx, stepKey, stateOverrides)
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

			outcome, err := client.Poll(ctx, flowKey)
			assert.Expect(
				outcome, expectedOutcome,
				err, nil,
			)
		})
	*/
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

			newFlowKey, err := client.Continue(ctx, flowKey, additionalState)
			assert.Expect(
				newFlowKey, expectedNewFlowKey,
				err, nil,
			)
		})
	*/
}

func TestForeman_HistoryMermaid(t *testing.T) { // MARKER: HistoryMermaid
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

			res, err := client.HistoryMermaid(ctx, "")
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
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

// TestForeman_WorkersLimit checks that a count of workers that the engine cannot take is refused rather than ignored. The
// largest that it takes is not started, since the engine would start that many goroutines.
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
	assert.Error(start(math.MaxInt32 + 1))
	assert.NoError(engine.NewEngine().SetWorkers(math.MaxInt32))
	assert.Error(engine.NewEngine().SetWorkers(math.MaxInt32 + 1))
}
