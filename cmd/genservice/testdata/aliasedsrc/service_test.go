package aliasedsrc

import (
	"testing"

	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/cmd/genservice/testdata/aliasedsrc/aliasedsrcapi"
	"github.com/microbus-io/fabric/connector"
)

func TestAliasedSrc_OnTock(t *testing.T) { // MARKER: OnTock
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	trigger := aliasedsrcapi.NewMulticastTrigger(tester)
	hook := aliasedsrcapi.NewHook(tester)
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

			unsub, err := hook.WithOptions(sub.Queue("UniqueQueueName")).OnTock(
				func(ctx context.Context, origin u.URL) (delay time.Duration, err error) {
					// Implement event sink here...
					return delay, nil
				},
			)
			if assert.NoError(err) {
				defer unsub()
			}
			responses := 0
			for e := range trigger.OnTock(ctx, origin) {
				if frame.Of(e.HTTPResponse).FromHost() == tester.Hostname() {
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
