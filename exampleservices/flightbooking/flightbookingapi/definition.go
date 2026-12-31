package flightbookingapi

import "github.com/microbus-io/fabric/define"

var _ = define.None

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "flightbooking.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "FlightBooking"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 10

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `FlightBooking is an example of an agentic workflow that waits for a human. It searches for flights, proposes them to the traveler one at a time, and has an LLM pick a seat on the flight that the traveler accepts.`

// Demo serves a web page for booking a flight with the BookFlight workflow. The page shows one proposed flight at a
// time, for the traveler to accept or to keep searching.
var Demo = define.Web{ // MARKER: Demo
	Name: "Demo",
	Host: Hostname, Method: "ANY", Route: "/demo",
}

// SearchFlights finds the flights between two cities, for the workflow to propose one at a time.
var SearchFlights = define.Task{ // MARKER: SearchFlights
	Name: "SearchFlights",
	Host: Hostname, Method: "POST", Route: ":428/search-flights",
	In: SearchFlightsIn{}, Out: SearchFlightsOut{},
}

// SearchFlightsIn are the input arguments of SearchFlights.
type SearchFlightsIn struct { // MARKER: SearchFlights
	Origin      string `json:"origin,omitzero"`
	Destination string `json:"destination,omitzero"`
}

// SearchFlightsOut are the output arguments of SearchFlights.
type SearchFlightsOut struct { // MARKER: SearchFlights
	Candidates  []Flight `json:"candidates"`
	FlightIndex int      `json:"flightIndex"`
}

// ProposeFlight picks the next flight to propose, or reports that none is left.
var ProposeFlight = define.Task{ // MARKER: ProposeFlight
	Name: "ProposeFlight",
	Host: Hostname, Method: "POST", Route: ":428/propose-flight",
	In: ProposeFlightIn{}, Out: ProposeFlightOut{},
}

// ProposeFlightIn are the input arguments of ProposeFlight.
type ProposeFlightIn struct { // MARKER: ProposeFlight
	Candidates  []Flight `json:"candidates,omitzero"`
	FlightIndex int      `json:"flightIndex,omitzero"`
}

// ProposeFlightOut are the output arguments of ProposeFlight.
type ProposeFlightOut struct { // MARKER: ProposeFlight
	CurrentFlight Flight `json:"currentFlight"`
	Exhausted     bool   `json:"exhausted"`
}

// AwaitDecision pauses the workflow until the traveler accepts the proposed flight or decides to keep searching, which
// sends the workflow back to propose the next flight.
var AwaitDecision = define.Task{ // MARKER: AwaitDecision
	Name: "AwaitDecision",
	Host: Hostname, Method: "POST", Route: ":428/await-decision",
	In: AwaitDecisionIn{}, Out: AwaitDecisionOut{},
}

// AwaitDecisionIn are the input arguments of AwaitDecision.
type AwaitDecisionIn struct { // MARKER: AwaitDecision
	CurrentFlight Flight `json:"currentFlight,omitzero"`
	FlightIndex   int    `json:"flightIndex,omitzero"`
}

// AwaitDecisionOut are the output arguments of AwaitDecision.
type AwaitDecisionOut struct { // MARKER: AwaitDecision
	Accepted       bool `json:"accepted"`
	FlightIndexOut int  `json:"flightIndex"`
}

// ChooseSeat runs the ChooseSeatAgent workflow to choose a seat on the accepted flight. If that workflow fails, such as
// when no LLM provider is configured, ChooseSeat takes the first available seat.
var ChooseSeat = define.Task{ // MARKER: ChooseSeat
	Name: "ChooseSeat",
	Host: Hostname, Method: "POST", Route: ":428/choose-seat",
	In: ChooseSeatIn{}, Out: ChooseSeatOut{},
}

// ChooseSeatIn are the input arguments of ChooseSeat.
type ChooseSeatIn struct { // MARKER: ChooseSeat
	SeatPreference string `json:"seatPreference,omitzero"`
	CurrentFlight  Flight `json:"currentFlight,omitzero"`
}

// ChooseSeatOut are the output arguments of ChooseSeat.
type ChooseSeatOut struct { // MARKER: ChooseSeat
	Seat string `json:"seat"`
}

// ConfirmBooking confirms the booking of the accepted flight and the chosen seat.
var ConfirmBooking = define.Task{ // MARKER: ConfirmBooking
	Name: "ConfirmBooking",
	Host: Hostname, Method: "POST", Route: ":428/confirm-booking",
	In: ConfirmBookingIn{}, Out: ConfirmBookingOut{},
}

// ConfirmBookingIn are the input arguments of ConfirmBooking.
type ConfirmBookingIn struct { // MARKER: ConfirmBooking
	CurrentFlight Flight `json:"currentFlight,omitzero"`
	Seat          string `json:"seat,omitzero"`
}

// ConfirmBookingOut are the output arguments of ConfirmBooking.
type ConfirmBookingOut struct { // MARKER: ConfirmBooking
	Confirmation string `json:"confirmation"`
	Airline      string `json:"airline"`
	FlightNo     string `json:"flightNo"`
}

// NoFlights ends the workflow without a booking, when there are no flights between the cities or the traveler declined
// them all.
var NoFlights = define.Task{ // MARKER: NoFlights
	Name: "NoFlights",
	Host: Hostname, Method: "POST", Route: ":428/no-flights",
	In: NoFlightsIn{}, Out: NoFlightsOut{},
}

// NoFlightsIn are the input arguments of NoFlights.
type NoFlightsIn struct { // MARKER: NoFlights
}

// NoFlightsOut are the output arguments of NoFlights.
type NoFlightsOut struct { // MARKER: NoFlights
	Confirmation string `json:"confirmation"`
}

// PickSeat asks the LLM to choose one seat from the available list that best matches the traveler's preference.
var PickSeat = define.Task{ // MARKER: PickSeat
	Name: "PickSeat",
	Host: Hostname, Method: "POST", Route: ":428/pick-seat",
	In: PickSeatIn{}, Out: PickSeatOut{},
}

// PickSeatIn are the input arguments of PickSeat.
type PickSeatIn struct { // MARKER: PickSeat
	SeatPreference string   `json:"seatPreference,omitzero"`
	AvailableSeats []string `json:"availableSeats,omitzero"`
}

// PickSeatOut are the output arguments of PickSeat.
type PickSeatOut struct { // MARKER: PickSeat
	Seat string `json:"seat"`
}

// BookFlight books a flight between two cities, with a human in the loop. It proposes one flight at a time, and each
// time pauses with an interrupt whose payload has the flight. Answer it with {"accepted": true} to book that flight, or
// with {"accepted": false} to go on to the next one. Once a flight is accepted, BookFlight chooses a seat by the traveler's
// preference and returns the confirmation. If there are no flights left to propose, it completes without a booking.
var BookFlight = define.Workflow{ // MARKER: BookFlight
	Name: "BookFlight",
	Host: Hostname, Method: "GET", Route: ":428/book-flight",
	In: BookFlightIn{}, Out: BookFlightOut{},
}

// BookFlightIn are the input arguments of BookFlight.
type BookFlightIn struct { // MARKER: BookFlight
	Origin         string `json:"origin,omitzero" jsonschema_description:"Origin is the departure city, e.g. San Francisco"`
	Destination    string `json:"destination,omitzero" jsonschema_description:"Destination is the arrival city, e.g. London"`
	SeatPreference string `json:"seatPreference,omitzero" jsonschema_description:"SeatPreference is a natural-language seat request, e.g. a window seat near the front"`
}

// BookFlightOut are the output arguments of BookFlight.
type BookFlightOut struct { // MARKER: BookFlight
	Confirmation string `json:"confirmation" jsonschema_description:"Confirmation is the human-readable booking confirmation, or a not-booked message"`
	Airline      string `json:"airline" jsonschema_description:"Airline is the booked flight's airline"`
	FlightNo     string `json:"flightNo" jsonschema_description:"FlightNo is the booked flight number"`
	Seat         string `json:"seat" jsonschema_description:"Seat is the assigned seat label"`
}

// ChooseSeatAgent has an LLM choose the available seat that best matches a preference given in natural language. The
// BookFlight workflow runs it as a subgraph.
var ChooseSeatAgent = define.Workflow{ // MARKER: ChooseSeatAgent
	Name: "ChooseSeatAgent",
	Host: Hostname, Method: "GET", Route: ":428/choose-seat-agent",
	In: ChooseSeatAgentIn{}, Out: ChooseSeatAgentOut{},
}

// ChooseSeatAgentIn are the input arguments of ChooseSeatAgent.
type ChooseSeatAgentIn struct { // MARKER: ChooseSeatAgent
	SeatPreference string   `json:"seatPreference,omitzero" jsonschema_description:"SeatPreference is a natural-language seat request, e.g. an aisle seat with legroom"`
	AvailableSeats []string `json:"availableSeats,omitzero" jsonschema_description:"AvailableSeats are the seat labels the traveler may choose from, e.g. 1A, 14C, 22F"`
}

// ChooseSeatAgentOut are the output arguments of ChooseSeatAgent.
type ChooseSeatAgentOut struct { // MARKER: ChooseSeatAgent
	Seat string `json:"seat" jsonschema_description:"Seat is the chosen seat label"`
}
