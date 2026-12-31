# Flight Booking

The `flightbooking.example` microservice is the suite's showcase for the parts of the framework a synchronous LLM call cannot express: a durable graph, subgraph composition, and a **real human-in-the-loop pause** via `flow.Interrupt` / `foreman.Resume`. Where Credit Flow (9) is human-in-the-loop *by branching* and Weather (12) is a single-node agent, this workflow actually *parks* mid-run and waits for the traveler's decision. The `BookFlight` workflow searches a route, proposes one candidate flight at a time, and parks on an accept/keep-searching decision. Accepting a flight runs a separate `ChooseSeatAgent` child workflow as an isolated subgraph to pick a seat; keep-searching drives a goto loop back to the next candidate; an exhausted list ends with a not-booked message.

Because Interrupt/Resume is stateful and multi-round, the stop is a `/demo` web page rather than a clickable functional URL: a single stateless request cannot round-trip a parked flow. The page starts the flow, presents each proposed flight, and its **Accept** / **Keep searching** buttons resume the parked flow, carrying the flow key and the name of the interrupt in hidden fields so nothing has to be copy-pasted.

Unlike Weather, this example is usable **without** a real LLM provider: only the final seat selection uses the LLM, and it degrades gracefully to the first available seat when no provider is configured, so the human-in-the-loop booking still completes end-to-end. If the user set up a provider key during the Chatbox step (10) and restarted the app, the seat is instead chosen by the model to match the natural-language preference. Real-provider calls are billable.

Explain the microservice to the user and present the following link for them to experiment with in their browser:

- http://localhost:8080/flightbooking.example/demo - the human-in-the-loop booking page (pre-filled San Francisco to London); push Search Flights, then Accept or Keep searching on each proposed flight

Suggest the user try Keep searching a couple of times to watch the goto loop propose the next candidate, then Accept to see the seat-selection subgraph and the final booking. The Execution History and Flow Diagram on the page show each task step, the `interrupted` park, and the nested subgraph.

**Explore more** (offer, optional): show the `BookFlight` graph in `service.go` (the `AwaitDecision` task's `flow.Interrupt` park and the `flow.Goto` keep-searching loop), the `ChooseSeatAgent` subgraph invoked via the typed `NewSubgraph` client, and the rendered `BOOKFLIGHT.mmd` diagram. Contrast the real Interrupt/Resume here with Credit Flow's branch-based approval. The user may ask to see the full implementation code of any feature.

Return to the Example Menu.
