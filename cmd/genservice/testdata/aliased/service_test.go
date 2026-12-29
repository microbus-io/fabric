package aliased

import (
	"testing"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/cmd/genservice/testdata/aliased/aliasedapi"
	client "github.com/microbus-io/fabric/cmd/genservice/testdata/aliasedsrc/aliasedsrcapi"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/foreman"
)

func TestAliased_Wait(t *testing.T) { // MARKER: Wait
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := aliasedapi.NewClient(tester)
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

			at, span, err := client.Wait(ctx, delay, claims, doc)
			assert.Expect(
				at, expectedAt,
				span, expectedSpan,
				err, nil,
			)
		})
	*/
}

func TestAliased_Tick(t *testing.T) { // MARKER: Tick
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.Tick(ctx)
			assert.NoError(err)
		})
	*/
}

func TestAliased_OnTock(t *testing.T) { // MARKER: OnTock
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	trigger := client.NewMulticastTrigger(tester)
	_ = trigger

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

			responses := 0
			for e := range trigger.OnTock(ctx, origin) {
				if frame.Of(e.HTTPResponse).FromHost() == svc.Hostname() {
					delay, err := e.Get()
					assert.Expect(
						delay, expectedDelay,
						err, nil,
					)
					responses++
				}
			}
			assert.Equal(1, responses)
		})
	*/
}

func TestAliased_Flow(t *testing.T) { // MARKER: Flow
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	exec := aliasedapi.NewExecutor(tester)
	_ = exec

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		foreman.NewService(),
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			status, err := exec.Flow(ctx, addr)
			assert.Expect(
				err, nil,
				status, workflow.StatusCompleted,
			)
		})
	*/
}
