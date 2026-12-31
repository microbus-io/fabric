package flightbooking

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/foreman"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/coreservices/llm"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/exampleservices/flightbooking/flightbookingapi"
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
	_ = flightbookingapi.Hostname
)

func TestFlightBooking_SearchFlights(t *testing.T) { // MARKER: SearchFlights
	t.Parallel()
	ctx := t.Context()

	svc := NewService()

	tester := connector.New("tester.client")
	exec := flightbookingapi.NewExecutor(tester)

	app := application.New()
	app.Add(
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("known_route", func(t *testing.T) {
		assert := testarossa.For(t)

		candidates, flightIndex, err := exec.SearchFlights(ctx, "San Francisco", "London")
		assert.NoError(err)
		assert.Equal(flightIndex, 0)
		assert.True(len(candidates) >= 2)
		assert.Equal(candidates[0].Origin, "San Francisco")
		assert.Equal(candidates[0].Destination, "London")
	})

	t.Run("unknown_route_is_empty", func(t *testing.T) {
		assert := testarossa.For(t)

		candidates, _, err := exec.SearchFlights(ctx, "Nowhere", "Elsewhere")
		assert.NoError(err)
		assert.Equal(len(candidates), 0)
	})
}

func TestFlightBooking_ProposeFlight(t *testing.T) { // MARKER: ProposeFlight
	t.Parallel()
	ctx := t.Context()

	svc := NewService()

	tester := connector.New("tester.client")
	exec := flightbookingapi.NewExecutor(tester)

	app := application.New()
	app.Add(
		svc,
		tester,
	)
	app.RunInTest(t)

	candidates := []flightbookingapi.Flight{
		{Airline: "Oceanic", FlightNo: "OA815"},
		{Airline: "Meridian", FlightNo: "ME221"},
	}

	t.Run("in_range", func(t *testing.T) {
		assert := testarossa.For(t)

		current, exhausted, err := exec.ProposeFlight(ctx, candidates, 1)
		assert.NoError(err)
		assert.False(exhausted)
		assert.Equal(current.FlightNo, "ME221")
	})

	t.Run("past_end_is_exhausted", func(t *testing.T) {
		assert := testarossa.For(t)

		_, exhausted, err := exec.ProposeFlight(ctx, candidates, 2)
		assert.NoError(err)
		assert.True(exhausted)
	})
}

// mockSeatAgent mocks llm.core's ChatLoop so seat selection runs without a provider key.
func mockSeatAgent(seat string) *llm.Mock {
	llmMock := llm.NewMock()
	llmMock.MockChatLoop(func(ctx context.Context, flow *workflow.Flow, provider string, model string, items []llmapi.Item, toolURLs []string, options *llmapi.ChatOptions) (itemsOut []llmapi.Item, usage llmapi.Usage, err error) {
		itemsOut = append(items, llmapi.NewMessage("assistant", seat).AsItem())
		return itemsOut, llmapi.Usage{}, nil
	})
	return llmMock
}

// proposedFlight returns the flight on which the flow is parked, and the name of the interrupt that waits for a decision.
func proposedFlight(t *testing.T, client foremanapi.Client, flowKey string) (flight flightbookingapi.Flight, name string) {
	assert := testarossa.For(t)
	interrupts, err := client.Interrupts(t.Context(), flowKey)
	if !assert.NoError(err) || !assert.Len(interrupts, 1) {
		return flight, ""
	}
	ok, err := interrupts[0].Payload.Get("flight", &flight)
	assert.Expect(
		ok, true,
		err, nil,
	)
	return flight, interrupts[0].Name
}

func TestFlightBooking_BookFlight_AcceptFirst(t *testing.T) { // MARKER: BookFlight
	t.Parallel()
	ctx := t.Context()

	svc := NewService()

	tester := connector.New("tester.client")
	foremanClient := foremanapi.NewClient(tester)

	app := application.New()
	app.Add(
		svc,
		foreman.NewService(),
		mockSeatAgent("14A"),
		tester,
	)
	app.RunInTest(t)

	assert := testarossa.For(t)

	in := flightbookingapi.BookFlightIn{Origin: "San Francisco", Destination: "London", SeatPreference: "a window seat"}
	flowKey, err := foremanClient.Create(ctx, flightbookingapi.BookFlight.URL(), in, nil)
	assert.NoError(err)

	// The flow parks on the first proposed flight.
	outcome, err := foremanClient.Await(ctx, flowKey)
	assert.NoError(err)
	assert.Equal(outcome.Status, workflow.StatusInterrupted)
	flight, name := proposedFlight(t, foremanClient, flowKey)
	assert.Equal(flight.Destination, "London")

	// Accept it; the flow chooses a seat via the child agent and confirms the booking.
	err = foremanClient.Resume(ctx, flowKey, name, map[string]any{"accepted": true})
	assert.NoError(err)
	outcome, err = foremanClient.Await(ctx, flowKey)
	assert.NoError(err)
	assert.Equal(outcome.Status, workflow.StatusCompleted)

	var out flightbookingapi.BookFlightOut
	_, err = foremanClient.SnapshotAndParse(ctx, flowKey, &out)
	assert.NoError(err)
	assert.Equal(out.Seat, "14A")
	assert.NotEqual(out.Airline, "")
	assert.NotEqual(out.Confirmation, "")
}

func TestFlightBooking_BookFlight_KeepSearching(t *testing.T) { // MARKER: BookFlight
	t.Parallel()
	ctx := t.Context()

	svc := NewService()

	tester := connector.New("tester.client")
	foremanClient := foremanapi.NewClient(tester)

	app := application.New()
	app.Add(
		svc,
		foreman.NewService(),
		mockSeatAgent("7A"),
		tester,
	)
	app.RunInTest(t)

	assert := testarossa.For(t)

	in := flightbookingapi.BookFlightIn{Origin: "San Francisco", Destination: "London", SeatPreference: "an aisle seat"}
	flowKey, err := foremanClient.Create(ctx, flightbookingapi.BookFlight.URL(), in, nil)
	assert.NoError(err)

	outcome, err := foremanClient.Await(ctx, flowKey)
	assert.NoError(err)
	assert.Equal(outcome.Status, workflow.StatusInterrupted)
	first, firstName := proposedFlight(t, foremanClient, flowKey)

	// Keep searching: the flow loops back and proposes a different flight.
	err = foremanClient.Resume(ctx, flowKey, firstName, map[string]any{"accepted": false})
	assert.NoError(err)
	outcome, err = foremanClient.Await(ctx, flowKey)
	assert.NoError(err)
	assert.Equal(outcome.Status, workflow.StatusInterrupted)
	second, secondName := proposedFlight(t, foremanClient, flowKey)
	assert.NotEqual(second.FlightNo, first.FlightNo)

	// Accept the second candidate. A late decision on the first does not reach it.
	err = foremanClient.Resume(ctx, flowKey, firstName, map[string]any{"accepted": true})
	assert.Equal(http.StatusConflict, errors.StatusCode(err))
	err = foremanClient.Resume(ctx, flowKey, secondName, map[string]any{"accepted": true})
	assert.NoError(err)
	outcome, err = foremanClient.Await(ctx, flowKey)
	assert.NoError(err)
	assert.Equal(outcome.Status, workflow.StatusCompleted)
}

func TestFlightBooking_BookFlight_NoFlights(t *testing.T) { // MARKER: BookFlight
	t.Parallel()
	ctx := t.Context()

	svc := NewService()

	tester := connector.New("tester.client")
	foremanClient := foremanapi.NewClient(tester)

	app := application.New()
	app.Add(
		svc,
		foreman.NewService(),
		tester,
	)
	app.RunInTest(t)

	assert := testarossa.For(t)

	in := flightbookingapi.BookFlightIn{Origin: "Nowhere", Destination: "Elsewhere"}
	var out flightbookingapi.BookFlightOut
	outcome, err := foremanClient.RunAndParse(ctx, flightbookingapi.BookFlight.URL(), in, nil, &out)
	assert.NoError(err)
	assert.Equal(outcome.Status, workflow.StatusCompleted)
	assert.Equal(out.Airline, "")
	assert.NotEqual(out.Confirmation, "")
}

func TestFlightBooking_Demo(t *testing.T) { // MARKER: Demo
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := flightbookingapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		foreman.NewService(),
		mockSeatAgent("14A"),
		tester,
	)
	app.RunInTest(t)

	search := url.Values{
		"origin":         {"San Francisco"},
		"destination":    {"London"},
		"seatPreference": {"a window seat"},
	}

	t.Run("get_form", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.Demo(ctx, "GET", "", nil)
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.Contains(body, "San Francisco")
			assert.NotContains(body, "Proposed flight")
		}
	})

	t.Run("search_then_accept_second", func(t *testing.T) {
		assert := testarossa.For(t)

		body := postDemo(t, client, search)
		assert.HTMLMatch(body, "TD B", "^Oceanic OA815$")
		assert.HTMLMatch(body, "TD SMALL", `"exhausted":false`) // What a step changed is in the history
		flowKey := demoFlowKey(body)

		assert.Contains(body, `name="interruptName" value="decision-0"`)

		body = postDemo(t, client, url.Values{"flowKey": {flowKey}, "interruptName": {"decision-0"}, "decision": {"keep"}})
		assert.HTMLMatch(body, "TD B", "^Meridian ME221$")
		assert.Equal(flowKey, demoFlowKey(body))

		// A second click on the page of the first flight does not book the second
		body = postDemo(t, client, url.Values{"flowKey": {flowKey}, "interruptName": {"decision-0"}, "decision": {"accept"}})
		assert.HTMLMatch(body, "TD B", "^Meridian ME221$")

		body = postDemo(t, client, url.Values{"flowKey": {flowKey}, "interruptName": {"decision-1"}, "decision": {"accept"}})
		assert.HTMLMatch(body, "P.booked", "^Booked Meridian ME221 ")
		assert.HTMLMatch(body, "PRE.mermaid", "ConfirmBooking")
	})

	t.Run("no_flights", func(t *testing.T) {
		assert := testarossa.For(t)

		body := postDemo(t, client, url.Values{"origin": {"Nowhere"}, "destination": {"<b>Elsewhere"}})
		assert.Contains(body, "No flight was booked")
		assert.NotContains(body, "<b>Elsewhere")
	})

	t.Run("flow_of_another_workflow", func(t *testing.T) {
		assert := testarossa.For(t)

		flowKey, err := foremanapi.NewClient(tester).Create(ctx, flightbookingapi.ChooseSeatAgent.URL(), flightbookingapi.ChooseSeatAgentIn{}, nil)
		assert.NoError(err)
		_, err = client.Demo(ctx, "POST", "", url.Values{"flowKey": {flowKey}})
		assert.Equal(http.StatusNotFound, errors.StatusCode(err))
	})

	t.Run("unknown_flow", func(t *testing.T) {
		assert := testarossa.For(t)

		// The failure is an error of the endpoint, not a page
		_, err := client.Demo(ctx, "POST", "", url.Values{"flowKey": {"no-such-flow"}, "interruptName": {"decision-0"}, "decision": {"accept"}})
		assert.Error(err)
	})
}

// postDemo posts a form to the demo page and returns the page.
func postDemo(t *testing.T, client flightbookingapi.Client, form url.Values) []byte {
	assert := testarossa.For(t)
	res, err := client.Demo(t.Context(), "POST", "", form)
	if !assert.NoError(err) {
		return nil
	}
	body, err := io.ReadAll(res.Body)
	assert.NoError(err)
	return body
}

var flowKeyInput = regexp.MustCompile(`name="flowKey" value="([^"]+)"`)

// demoFlowKey returns the key of the flow that the buttons of the demo page carry, or an empty string if there is none.
func demoFlowKey(body []byte) string {
	match := flowKeyInput.FindSubmatch(body)
	if match == nil {
		return ""
	}
	return string(match[1])
}

func TestFlightBooking_DemoStillRunning(t *testing.T) { // MARKER: Demo
	t.Parallel()
	assert := testarossa.For(t)

	// The seat agent takes longer than the request that accepts the flight
	release := make(chan struct{})
	llmMock := llm.NewMock()
	llmMock.MockChatLoop(func(ctx context.Context, flow *workflow.Flow, provider string, model string, items []llmapi.Item, toolURLs []string, options *llmapi.ChatOptions) (itemsOut []llmapi.Item, usage llmapi.Usage, err error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, llmapi.Usage{}, ctx.Err()
		}
		itemsOut = append(items, llmapi.NewMessage("assistant", "14F").AsItem())
		return itemsOut, llmapi.Usage{}, nil
	})

	tester := connector.New("tester.client")
	client := flightbookingapi.NewClient(tester)
	app := application.New()
	app.Add(NewService(), foreman.NewService(), llmMock, tester)
	app.RunInTest(t)

	body := postDemo(t, client, url.Values{"origin": {"San Francisco"}, "destination": {"London"}})
	flowKey := demoFlowKey(body)
	assert.NotEqual("", flowKey)

	// The page keeps the key of the flow, with which to check on it again
	body = postDemo(t, client.WithOptions(pub.Timeout(2*time.Second)), url.Values{"flowKey": {flowKey}, "interruptName": {"decision-0"}, "decision": {"accept"}})
	assert.Contains(body, "still working")
	assert.Equal(flowKey, demoFlowKey(body))

	close(release)
	body = postDemo(t, client, url.Values{"flowKey": {flowKey}})
	assert.HTMLMatch(body, "P.booked", "seat 14F")
}

// TestFlightBooking_FailureMessage checks that only a developer sees why a flow failed.
func TestFlightBooking_FailureMessage(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	outcome := &workflow.FlowOutcome{
		Status: workflow.StatusFailed,
		Error:  "the cause",
	}
	for deployment, expected := range map[string]string{
		connector.LOCAL:   "the cause",
		connector.TESTING: "the cause",
		connector.LAB:     "the workflow failed",
		connector.PROD:    "the workflow failed",
	} {
		svc := NewService()
		err := svc.SetDeployment(deployment)
		assert.NoError(err)
		assert.Equal(expected, svc.failureMessage(outcome))
	}
}

func TestFlightBooking_AwaitDecision(t *testing.T) { // MARKER: AwaitDecision
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := flightbookingapi.NewExecutor(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("parks_on_the_flight", func(t *testing.T) {
		assert := testarossa.For(t)

		// The decisions are tested through the workflow, in TestFlightBooking_BookFlight_KeepSearching
		var out workflow.Flow
		accepted, flightIndexOut, err := exec.WithOutputFlow(&out).AwaitDecision(ctx, flightbookingapi.Flight{FlightNo: "OA815"}, 1)
		assert.Expect(
			accepted, false,
			flightIndexOut, 1,
			err, nil,
		)
		raw := workflow.RawFlow{Flow: out}
		name, payload, ok := raw.InterruptRequested()
		assert.Expect(
			name, "decision-1",
			ok, true,
		)
		var flight flightbookingapi.Flight
		_, err = payload.Get("flight", &flight)
		assert.Expect(
			flight.FlightNo, "OA815",
			err, nil,
		)
	})
}

func TestFlightBooking_ChooseSeat(t *testing.T) { // MARKER: ChooseSeat
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	foremanClient := foremanapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		foreman.NewService(),
		llm.NewService(),
		tester,
	)
	app.RunInTest(t)

	t.Run("first_seat_without_a_provider", func(t *testing.T) {
		assert := testarossa.For(t)

		in := flightbookingapi.BookFlightIn{
			Origin:      "San Francisco",
			Destination: "London",
		}
		flowKey, err := foremanClient.Create(ctx, flightbookingapi.BookFlight.URL(), in, nil)
		assert.NoError(err)
		_, err = foremanClient.Await(ctx, flowKey)
		assert.NoError(err)
		err = foremanClient.Resume(ctx, flowKey, "decision-0", map[string]any{"accepted": true})
		assert.NoError(err)
		var out flightbookingapi.BookFlightOut
		outcome, err := foremanClient.AwaitAndParse(ctx, flowKey, &out)
		if assert.NoError(err) {
			assert.Expect(
				outcome.Status, workflow.StatusCompleted,
				out.Seat, "3A",
			)
		}
	})
}

func TestFlightBooking_ConfirmBooking(t *testing.T) { // MARKER: ConfirmBooking
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := flightbookingapi.NewExecutor(tester)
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

			confirmation, airline, flightNo, err := exec.ConfirmBooking(ctx, currentFlight, seat)
			assert.Expect(
				confirmation, expectedConfirmation,
				airline, expectedAirline,
				flightNo, expectedFlightNo,
				err, nil,
			)
		})
	*/
}

func TestFlightBooking_NoFlights(t *testing.T) { // MARKER: NoFlights
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := flightbookingapi.NewExecutor(tester)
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

			confirmation, err := exec.NoFlights(ctx)
			assert.Expect(
				confirmation, expectedConfirmation,
				err, nil,
			)
		})
	*/
}

func TestFlightBooking_PickSeat(t *testing.T) { // MARKER: PickSeat
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester
	tester := connector.New("tester.client")
	exec := flightbookingapi.NewExecutor(tester)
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

			seat, err := exec.PickSeat(ctx, seatPreference, availableSeats)
			assert.Expect(
				seat, expectedSeat,
				err, nil,
			)
		})
	*/
}

func TestFlightBooking_ChooseSeatAgent(t *testing.T) { // MARKER: ChooseSeatAgent
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	exec := flightbookingapi.NewExecutor(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		foreman.NewService(),
		mockSeatAgent("I suggest seat 12A."),
		tester,
	)
	app.RunInTest(t)

	t.Run("seat_in_a_sentence", func(t *testing.T) {
		assert := testarossa.For(t)

		seat, status, err := exec.ChooseSeatAgent(ctx, "a window seat", []string{"2A", "12A"})
		assert.Expect(
			err, nil,
			status, workflow.StatusCompleted,
			seat, "12A",
		)
	})
}

func TestFlightBooking_MatchSeat(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	seats := []string{"2A", "12A", "14F"}
	for answer, expected := range map[string]string{
		"14F":                     "14F",
		" 14f\n":                  "14F",
		"**12A**":                 "12A",
		"Seat 12A is by a window": "12A",
		"30C":                     "2A", // Not available, so the first seat
		"":                        "2A",
	} {
		assert.Equal(expected, matchSeat(answer, seats), answer)
	}
	assert.Equal("", matchSeat("14F", nil))
}

func TestFlightBooking_BookFlight(t *testing.T) { // MARKER: BookFlight
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	exec := flightbookingapi.NewExecutor(tester)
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

			confirmation, airline, flightNo, seat, status, err := exec.BookFlight(ctx, origin, destination, seatPreference)
			assert.Expect(
				err, nil,
				status, workflow.StatusCompleted,
				confirmation, expectedConfirmation,
				airline, expectedAirline,
				flightNo, expectedFlightNo,
				seat, expectedSeat,
			)
		})
	*/
}
