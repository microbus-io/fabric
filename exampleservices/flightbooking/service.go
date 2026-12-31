package flightbooking

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/coreservices/llm/llmapi"
	"github.com/microbus-io/fabric/exampleservices/flightbooking/flightbookingapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.Flow
	_ = flightbookingapi.Hostname
)

/*
Service implements the flightbooking.example microservice.

FlightBooking is an example of an agentic workflow that waits for a human. It searches for flights, proposes them to the
traveler one at a time, and has an LLM pick a seat on the flight that the traveler accepts. The flights are sample data.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// HINT: Add member variables here
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("this example runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

// routes maps a normalized "origin->destination" key to the flights serving it. Deterministic mock data keeps
// the example self-contained; a production wrapper would call a real GDS through the HTTP egress proxy.
var routes = map[string][]flightbookingapi.Flight{
	"san francisco->london": {
		{Airline: "Oceanic", FlightNo: "OA815", Origin: "San Francisco", Destination: "London", Depart: "18:30", Arrive: "12:55", Stops: 0, PriceUSD: 780, Seats: []string{"3A", "3C", "14A", "14F", "27D", "31B"}},
		{Airline: "Meridian", FlightNo: "ME221", Origin: "San Francisco", Destination: "London", Depart: "09:10", Arrive: "05:20", Stops: 1, PriceUSD: 540, Seats: []string{"7A", "7B", "18C", "22F", "40E"}},
		{Airline: "Polar", FlightNo: "PL9", Origin: "San Francisco", Destination: "London", Depart: "22:45", Arrive: "17:30", Stops: 0, PriceUSD: 910, Seats: []string{"1A", "2A", "9F", "12C"}},
	},
	"new york->paris": {
		{Airline: "Meridian", FlightNo: "ME880", Origin: "New York", Destination: "Paris", Depart: "19:00", Arrive: "08:25", Stops: 0, PriceUSD: 610, Seats: []string{"4A", "4D", "16A", "16F", "33C"}},
		{Airline: "Oceanic", FlightNo: "OA402", Origin: "New York", Destination: "Paris", Depart: "16:40", Arrive: "07:55", Stops: 1, PriceUSD: 445, Seats: []string{"11B", "11C", "25A", "38F"}},
	},
	"tokyo->sydney": {
		{Airline: "Coral", FlightNo: "CR7", Origin: "Tokyo", Destination: "Sydney", Depart: "21:20", Arrive: "08:05", Stops: 0, PriceUSD: 690, Seats: []string{"2C", "5A", "15F", "19D", "28A"}},
	},
}

// lookupRoute returns the flights for a route, matching origin and destination case-insensitively.
func lookupRoute(origin, destination string) []flightbookingapi.Flight {
	key := strings.ToLower(strings.TrimSpace(origin)) + "->" + strings.ToLower(strings.TrimSpace(destination))
	return routes[key]
}

/*
SearchFlights finds the flights between two cities, for the workflow to propose one at a time.
*/
func (svc *Service) SearchFlights(ctx context.Context, flow *workflow.Flow, origin string, destination string) (candidates []flightbookingapi.Flight, flightIndex int, err error) { // MARKER: SearchFlights
	return lookupRoute(origin, destination), 0, nil
}

/*
ProposeFlight picks the next flight to propose, or reports that none is left.
*/
func (svc *Service) ProposeFlight(ctx context.Context, flow *workflow.Flow, candidates []flightbookingapi.Flight, flightIndex int) (currentFlight flightbookingapi.Flight, exhausted bool, err error) { // MARKER: ProposeFlight
	if flightIndex < 0 || flightIndex >= len(candidates) {
		return flightbookingapi.Flight{}, true, nil
	}
	return candidates[flightIndex], false, nil
}

/*
AwaitDecision pauses the workflow until the traveler accepts the proposed flight or decides to keep searching, which
sends the workflow back to propose the next flight.
*/
func (svc *Service) AwaitDecision(ctx context.Context, flow *workflow.Flow, currentFlight flightbookingapi.Flight, flightIndex int) (accepted bool, flightIndexOut int, err error) { // MARKER: AwaitDecision
	var resume struct {
		Accepted bool `json:"accepted"`
	}
	// The name of an interrupt is unique in its flow, and this task asks once for each flight
	name := fmt.Sprintf("decision-%d", flightIndex)
	yield, err := flow.Interrupt(name, map[string]any{"flight": currentFlight, "index": flightIndex}, &resume)
	if err != nil {
		return false, flightIndex, errors.Trace(err)
	}
	if yield {
		// Parked, waiting for the demo page to Resume with the traveler's decision.
		return false, flightIndex, nil
	}
	if resume.Accepted {
		return true, flightIndex, nil
	}
	// Keep searching: advance to the next candidate and loop back to ProposeFlight.
	flow.Goto("ProposeFlight")
	return false, flightIndex + 1, nil
}

/*
ChooseSeat runs the ChooseSeatAgent workflow to choose a seat on the accepted flight. If that workflow fails, such as
when no LLM provider is configured, ChooseSeat takes the first available seat.
*/
func (svc *Service) ChooseSeat(ctx context.Context, flow *workflow.Flow, seatPreference string, currentFlight flightbookingapi.Flight) (seat string, err error) { // MARKER: ChooseSeat
	seat, yield, err := flightbookingapi.NewSubgraph(flow).ChooseSeatAgent(ctx, seatPreference, currentFlight.Seats)
	if yield {
		return "", nil
	}
	if err != nil {
		// The seat agent needs a real LLM provider. Without one, fall back to the first available seat so the
		// human-in-the-loop booking still completes end-to-end; the LLM only refines this choice.
		svc.LogWarn(ctx, "seat agent unavailable, assigning first available seat", "error", err)
		if len(currentFlight.Seats) > 0 {
			return currentFlight.Seats[0], nil
		}
		return "", nil
	}
	return seat, nil
}

/*
ConfirmBooking confirms the booking of the accepted flight and the chosen seat.
*/
func (svc *Service) ConfirmBooking(ctx context.Context, flow *workflow.Flow, currentFlight flightbookingapi.Flight, seat string) (confirmation string, airline string, flightNo string, err error) { // MARKER: ConfirmBooking
	confirmation = fmt.Sprintf("Booked %s %s from %s to %s departing %s, seat %s, $%d.",
		currentFlight.Airline, currentFlight.FlightNo, currentFlight.Origin, currentFlight.Destination,
		currentFlight.Depart, seat, currentFlight.PriceUSD)
	return confirmation, currentFlight.Airline, currentFlight.FlightNo, nil
}

/*
NoFlights ends the workflow without a booking, when there are no flights between the cities or the traveler declined
them all.
*/
func (svc *Service) NoFlights(ctx context.Context, flow *workflow.Flow) (confirmation string, err error) { // MARKER: NoFlights
	return "No flight was booked. No matching flights remained to propose.", nil
}

/*
BookFlight books a flight between two cities, with a human in the loop. It proposes one flight at a time, and each
time pauses with an interrupt whose payload has the flight. Answer it with {"accepted": true} to book that flight, or
with {"accepted": false} to go on to the next one. Once a flight is accepted, BookFlight chooses a seat by the traveler's
preference and returns the confirmation. If there are no flights left to propose, it completes without a booking.
*/
func (svc *Service) BookFlight(ctx context.Context) (graph *workflow.Graph, err error) { // MARKER: BookFlight
	graph = workflow.NewGraph("BookFlight")
	graph.SetURL("SearchFlights", flightbookingapi.SearchFlights.URL())
	graph.SetURL("ProposeFlight", flightbookingapi.ProposeFlight.URL())
	graph.SetURL("AwaitDecision", flightbookingapi.AwaitDecision.URL())
	graph.SetURL("ChooseSeat", flightbookingapi.ChooseSeat.URL())
	graph.SetURL("ConfirmBooking", flightbookingapi.ConfirmBooking.URL())
	graph.SetURL("NoFlights", flightbookingapi.NoFlights.URL())

	graph.AddTransition("SearchFlights", "ProposeFlight")
	// First-match routing: exhausted ends the search, otherwise present the candidate for a decision.
	graph.AddTransitionSwitch("ProposeFlight", "NoFlights", "exhausted")
	graph.AddTransitionSwitch("ProposeFlight", "AwaitDecision", "true")
	// Accept takes the normal edge to seat selection; keep-searching drives flow.Goto back to ProposeFlight.
	graph.AddTransition("AwaitDecision", "ChooseSeat")
	graph.AddTransitionGoto("AwaitDecision", "ProposeFlight")
	graph.AddTransition("ChooseSeat", "ConfirmBooking")
	graph.AddTransition("ConfirmBooking", workflow.End)
	graph.AddTransition("NoFlights", workflow.End)
	return graph, nil
}

// matchSeat normalizes the model's reply to one of the available seat labels, falling back to the first seat.
func matchSeat(answer string, availableSeats []string) string {
	// The model may answer in a sentence. Compare whole words, since 2A is also in 12A
	words := strings.FieldsFunc(answer, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, word := range words {
		for _, seat := range availableSeats {
			if strings.EqualFold(seat, word) {
				return seat
			}
		}
	}
	if len(availableSeats) > 0 {
		return availableSeats[0]
	}
	return ""
}

/*
PickSeat asks the LLM to choose one seat from the available list that best matches the traveler's preference.
*/
func (svc *Service) PickSeat(ctx context.Context, flow *workflow.Flow, seatPreference string, availableSeats []string) (seat string, err error) { // MARKER: PickSeat
	items := []llmapi.Item{
		llmapi.NewMessage("system", "You are a seat-assignment assistant. Choose exactly one seat from the available list that best matches the traveler's preference. Reply with only the seat label and nothing else.").AsItem(),
		llmapi.NewMessage("user", fmt.Sprintf("Available seats: %s\nPreference: %s", strings.Join(availableSeats, ", "), seatPreference)).AsItem(),
	}
	result, _, yield, err := llmapi.NewSubgraph(flow).ChatLoop(ctx, llmapi.ProviderAny, llmapi.ModelDefault, items, nil, nil)
	if yield {
		return "", nil
	}
	if err != nil {
		return "", errors.Trace(err)
	}
	return matchSeat(llmapi.LastAssistantMessage(result), availableSeats), nil
}

/*
ChooseSeatAgent has an LLM choose the available seat that best matches a preference given in natural language. The
BookFlight workflow runs it as a subgraph.
*/
func (svc *Service) ChooseSeatAgent(ctx context.Context) (graph *workflow.Graph, err error) { // MARKER: ChooseSeatAgent
	graph = workflow.NewGraph("ChooseSeatAgent")
	graph.SetURL("PickSeat", flightbookingapi.PickSeat.URL())
	graph.AddTransition("PickSeat", workflow.End)
	return graph, nil
}

// demoStep holds the data for a single step row in the demo template.
type demoStep struct {
	StepKey  string
	TaskName string
	Status   string
	Changes  string
	Indent   bool
}

// flattenSteps flattens the step history into a list of demoStep structs, indenting subgraph steps.
func flattenSteps(steps []foremanapi.FlowStep, indent bool) []demoStep {
	var result []demoStep
	for _, s := range steps {
		result = append(result, demoStep{
			StepKey:  s.StepKey,
			TaskName: s.TaskName,
			Status:   s.Status,
			Indent:   indent,
		})
		result = append(result, flattenSteps(s.SubHistory, true)...)
	}
	return result
}

// loadChanges fills in what each step changed in the state of the flow, which its history leaves out.
func (svc *Service) loadChanges(ctx context.Context, steps []demoStep) (err error) {
	var jobs []func(ctx context.Context) (err error)
	for i := range steps {
		jobs = append(jobs, func(ctx context.Context) (err error) {
			step, err := foremanapi.NewClient(svc).Step(ctx, steps[i].StepKey)
			if err != nil {
				return errors.Trace(err)
			}
			if step.Changes.Len() == 0 {
				return nil
			}
			changes, err := json.Marshal(step.Changes, json.Deterministic(true))
			if err != nil {
				return errors.Trace(err)
			}
			steps[i].Changes = string(changes)
			return nil
		})
	}
	return svc.Parallel(ctx, jobs...)
}

// demoData is the view model rendered by the demo template.
type demoData struct {
	Origin         string
	Destination    string
	SeatPreference string
	Submitted      bool
	Error          string
	Status         string
	FlowKey        string
	Running        bool
	Proposed       bool
	InterruptName  string
	Flight         flightbookingapi.Flight
	Booked         bool
	Confirmation   string
	Seat           string
	Steps          []demoStep
	MermaidDiagram string
}

// failureMessage returns what the page shows of a flow that failed. Its error is for the developer alone.
func (svc *Service) failureMessage(outcome *workflow.FlowOutcome) string {
	if svc.Deployment() == connector.LOCAL || svc.Deployment() == connector.TESTING {
		return outcome.Error
	}
	return "the workflow failed"
}

// loadOutcome waits for the flow to stop, for as long as the request allows, and fills the view model with its outcome.
func (svc *Service) loadOutcome(ctx context.Context, flowKey string, data *demoData) (err error) {
	var out flightbookingapi.BookFlightOut
	outcome, err := foremanapi.NewClient(svc).PollAndParse(ctx, flowKey, &out)
	if err != nil {
		return errors.Trace(err)
	}
	data.FlowKey = flowKey
	data.Status = outcome.Status
	switch {
	case !outcome.Stopped():
		data.Running = true
	case outcome.Status == workflow.StatusInterrupted:
		interrupts, err := foremanapi.NewClient(svc).Interrupts(ctx, flowKey)
		if err != nil {
			return errors.Trace(err)
		}
		if len(interrupts) == 0 {
			data.Running = true // Answered in the meantime, such as in another tab
			break
		}
		data.InterruptName = interrupts[0].Name
		data.Proposed, err = interrupts[0].Payload.Get("flight", &data.Flight)
		if err != nil {
			return errors.Trace(err)
		}
	case outcome.Status == workflow.StatusCompleted:
		data.Booked = out.Airline != ""
		data.Confirmation = out.Confirmation
		data.Seat = out.Seat
	case outcome.Status == workflow.StatusFailed:
		data.Error = svc.failureMessage(outcome)
	}

	// The demo shows the outcome also without the history, or without the changes of its steps
	steps, err := foremanapi.NewClient(svc).History(ctx, flowKey)
	if err == nil {
		data.Steps = flattenSteps(steps, false)
		data.MermaidDiagram = workflow.NewFlowRenderer(steps).Render()
		err = svc.loadChanges(ctx, data.Steps)
	}
	if err != nil {
		svc.LogWarn(ctx, "Loading flow history",
			"flow", flowKey,
			"error", err,
		)
	}
	return nil
}

/*
Demo serves a web page for booking a flight with the BookFlight workflow. The page shows one proposed flight at a
time, for the traveler to accept or to keep searching.
*/
func (svc *Service) Demo(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Demo
	ctx := r.Context()
	err = r.ParseForm()
	if err != nil {
		return errors.Trace(err, http.StatusBadRequest)
	}

	data := demoData{
		Origin:         r.FormValue("origin"),
		Destination:    r.FormValue("destination"),
		SeatPreference: r.FormValue("seatPreference"),
	}
	if r.Method == "GET" && data.Origin == "" {
		data.Origin = "San Francisco"
		data.Destination = "London"
		data.SeatPreference = "a window seat near the front"
	}

	if r.Method == "POST" {
		data.Submitted = true
		flowKey := r.FormValue("flowKey")
		decision := r.FormValue("decision")
		if flowKey == "" {
			// Start a new booking flow; it parks on the first proposed flight
			in := flightbookingapi.BookFlightIn{
				Origin:         data.Origin,
				Destination:    data.Destination,
				SeatPreference: data.SeatPreference,
			}
			flowKey, err = foremanapi.NewClient(svc).Create(ctx, flightbookingapi.BookFlight.URL(), in, nil)
			if err != nil {
				return errors.Trace(err)
			}
		} else {
			// The foreman takes the key of any flow, so check that it is one of a booking
			summary, err := foremanapi.NewClient(svc).Summary(ctx, flowKey)
			if err != nil {
				return errors.Trace(err)
			}
			if summary.WorkflowURL != flightbookingapi.BookFlight.URL() {
				return errors.New("flow not found", http.StatusNotFound)
			}
			if decision != "" {
				// Resume the parked flow with the traveler's accept/keep-searching decision on the flight that the page
				// showed. After a double click, or in a page that is out of date, the decision was already made, and the
				// page shows where the flow stands.
				answer := map[string]any{"accepted": decision == "accept"}
				err = foremanapi.NewClient(svc).Resume(ctx, flowKey, r.FormValue("interruptName"), answer)
				if err != nil && errors.StatusCode(err) != http.StatusConflict {
					return errors.Trace(err)
				}
			}
		}
		err = svc.loadOutcome(ctx, flowKey, &data)
		if err != nil {
			return errors.Trace(err)
		}
	}

	w.Header().Set("Content-Type", "text/html")
	err = svc.WriteResTemplate(w, "demo.html", data)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}
