package svc

import (
	"testing"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/cmd/genservice/testdata/src/srcapi"
	"github.com/microbus-io/fabric/cmd/genservice/testdata/svc/svcapi"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/foreman"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
)

func TestSvc_Greet(t *testing.T) { // MARKER: Greet
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			// actor's claims must satisfy: roles->'user'
			greeting, err := client.WithOptions(pub.Actor(actor)).Greet(ctx, name, max)
			assert.Expect(
				greeting, expectedGreeting,
				err, nil,
			)
		})
	*/
}

func TestSvc_Adopt(t *testing.T) { // MARKER: Adopt
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			since, err := client.Adopt(ctx, pet)
			assert.Expect(
				since, expectedSince,
				err, nil,
			)
		})
	*/
}

func TestSvc_Ping(t *testing.T) { // MARKER: Ping
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			err := client.Ping(ctx)
			assert.NoError(err)
		})
	*/
}

func TestSvc_Dashboard(t *testing.T) { // MARKER: Dashboard
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			res, err := client.Dashboard(ctx, "GET", "", nil)
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/
}

func TestSvc_Status(t *testing.T) { // MARKER: Status
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			res, err := client.Status(ctx, "")
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/
}

func TestSvc_Upload(t *testing.T) { // MARKER: Upload
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			res, err := client.Upload(ctx, "", nil)
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/
}

func TestSvc_ProcessStep(t *testing.T) { // MARKER: ProcessStep
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := svcapi.NewExecutor(tester)
	_ = exec

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Use WithOutputFlow to also verify control signals (Goto, Retry, Interrupt, Sleep) if applicable.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			done, err := exec.ProcessStep(ctx, item)
			assert.Expect(
				done, expectedDone,
				err, nil,
			)
		})
	*/
}

func TestSvc_ReviewStep(t *testing.T) { // MARKER: ReviewStep
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := svcapi.NewExecutor(tester)
	_ = exec

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Use WithOutputFlow to also verify control signals (Goto, Retry, Interrupt, Sleep) if applicable.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			countOut, err := exec.ReviewStep(ctx, count)
			assert.Expect(
				countOut, expectedCountOut,
				err, nil,
			)
		})
	*/
}

func TestSvc_MainFlow(t *testing.T) { // MARKER: MainFlow
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	exec := svcapi.NewExecutor(tester)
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

			done, since, status, err := exec.MainFlow(ctx, item, pet)
			assert.Expect(
				err, nil,
				status, workflow.StatusCompleted,
				done, expectedDone,
				since, expectedSince,
			)
		})
	*/
}

func TestSvc_OnSrcEvent(t *testing.T) { // MARKER: OnSrcEvent
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	trigger := srcapi.NewMulticastTrigger(tester)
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
			for e := range trigger.OnSrcEvent(ctx, detail, origin) {
				if frame.Of(e.HTTPResponse).FromHost() == svc.Hostname() {
					ok, err := e.Get()
					assert.Expect(
						ok, expectedOk,
						err, nil,
					)
					responses++
				}
			}
			assert.Equal(1, responses)
		})
	*/
}

func TestSvc_OnPeerSeen(t *testing.T) { // MARKER: OnPeerSeen
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	trigger := svcapi.NewMulticastTrigger(tester)
	hook := svcapi.NewHook(tester)
	_ = trigger
	_ = hook

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern.
		Enter distinct alphanumeric queue names in sub.Queue when hooking multiple times to simulate multiple clients.

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			unsub, err := hook.WithOptions(sub.Queue("UniqueQueueName")).OnPeerSeen(
				func(ctx context.Context, peer netip.Addr) (ack bool, err error) {
					// Implement event sink here...
					return ack, nil
				},
			)
			if assert.NoError(err) {
				defer unsub()
			}
			responses := 0
			for e := range trigger.OnPeerSeen(ctx, peer) {
				if frame.Of(e.HTTPResponse).FromHost() == tester.Hostname() {
					ack, err := e.Get()
					assert.Expect(
						ack, expectedAck,
						err, nil,
					)
					responses++
				}
			}
			assert.Equal(1, responses)
		})
	*/
}

func TestSvc_OnObserveQueueDepth(t *testing.T) { // MARKER: QueueDepth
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

			err := svc.OnObserveQueueDepth(ctx)
			assert.NoError(err)
		})
	*/
}

func TestSvc_OnChangedMaxItems(t *testing.T) { // MARKER: MaxItems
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

			err := svc.SetMaxItems(value)
			assert.NoError(err)
		})
	*/
}

func TestSvc_Reconcile(t *testing.T) { // MARKER: Reconcile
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

			err := svc.Reconcile(ctx)
			assert.NoError(err)
		})
	*/
}

func TestSvc_CreatePet(t *testing.T) { // MARKER: CreatePet
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			key, httpStatusCode, err := client.CreatePet(ctx, httpRequestBody)
			assert.Expect(
				key, expectedKey,
				httpStatusCode, expectedHttpStatusCode,
				err, nil,
			)
		})
	*/
}

func TestSvc_LoadPet(t *testing.T) { // MARKER: LoadPet
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			httpResponseBody, httpStatusCode, err := client.LoadPet(ctx, petID)
			assert.Expect(
				httpResponseBody, expectedHttpResponseBody,
				httpStatusCode, expectedHttpStatusCode,
				err, nil,
			)
		})
	*/
}

func TestSvc_AltHost(t *testing.T) { // MARKER: AltHost
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)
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

			thing, err := client.AltHost(ctx)
			assert.Expect(
				thing, expectedThing,
				err, nil,
			)
		})
	*/
}

func TestSvc_OnChangedRegion(t *testing.T) { // MARKER: Region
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

			err := svc.SetRegion(value)
			assert.NoError(err)
		})
	*/
}

func TestSvc_Browse(t *testing.T) { // MARKER: Browse
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := svcapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("method_in_lowercase", func(t *testing.T) {
		assert := testarossa.For(t)

		found, err := client.Browse(ctx, [4]byte{1, 2, 3, 4}, "x")
		assert.Expect(
			found, svcapi.Page[svcapi.Pet]{Next: "x"},
			err, nil,
		)
		n := 0
		for r := range svcapi.NewMulticastClient(tester).Browse(ctx, [4]byte{}, "y") {
			found, err := r.Get()
			assert.Expect(
				found, svcapi.Page[svcapi.Pet]{Next: "y"},
				err, nil,
			)
			n++
		}
		assert.Equal(1, n)
	})
}

func TestSvc_UnmockedWorkflow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	tester := connector.New("tester.client")
	app := application.New()
	app.Add(
		NewMock(),
		tester,
	)
	app.RunInTest(t)

	_, err := tester.Request(ctx, pub.Method(svcapi.MainFlow.Method), pub.URL(svcapi.MainFlow.URL()))
	if assert.Error(err) {
		assert.Contains(err.Error(), "workflow 'MainFlow' returned no graph")
	}
}
