package src

import (
	"testing"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/cmd/genservice/testdata/src/srcapi"
	"github.com/microbus-io/fabric/connector"
)

func TestSrc_OnSrcEvent(t *testing.T) { // MARKER: OnSrcEvent
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	trigger := srcapi.NewMulticastTrigger(tester)
	hook := srcapi.NewHook(tester)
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

			unsub, err := hook.WithOptions(sub.Queue("UniqueQueueName")).OnSrcEvent(
				func(ctx context.Context, detail string, origin url.URL) (ok bool, err error) {
					// Implement event sink here...
					return ok, nil
				},
			)
			if assert.NoError(err) {
				defer unsub()
			}
			responses := 0
			for e := range trigger.OnSrcEvent(ctx, detail, origin) {
				if frame.Of(e.HTTPResponse).FromHost() == tester.Hostname() {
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
