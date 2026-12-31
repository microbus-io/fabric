## Initial scaffold

Create a new microservice `agentstudio` in `devservices/` with hostname `agentstudio.dev`.

Add the following web endpoints:
- At `/flows`, show the flows (sourced from `foreman.core`) in two tabs, each a matrix table with columns for
  status, workflow name, error, and an action to drill in. The "Open" tab lists the running and interrupted flows (`ListOpen`). The "Closed" tab lists
  the flows closed within a window picked from a dropdown (8 hours, 24 hours by default, 7 days, 30 days): those not
  archived yet (`ListRecentlyClosed`), then the archived ones (`ListClosed`), dropping duplicates by flow key, with
  the time each closed. Keep the open and closed lists in separate tabs. Pagination and
  sorting use the bespa Table widget. Clicking a row opens the flow detail screen.
- At `/flows/{flowKey}`, render a detail page with tabs: "Overview" (flow key, status, step count, creation time,
  duration, error or terminate/cancel reason), "DAG" (the Mermaid diagram of the history), "Log" (the step history as a
  table), "Input" and "Output" (the state of the first step, and that after the last). While the flow is open, long-poll
  its `Fingerprint` and redraw all tabs when it changes.
- At `/steps/{stepKey}`, a step's detail page, which opens in a side panel of the flow, has Overview, Input, Output
  and (when the step parked on one) Interrupt tabs. A step that called a subgraph also has a "Subgraph" tab: `Snapshot` its `SubgraphKey` and show the child flow's status, a
  link to its flow page, and its final state, which is what the subgraph returned. `Step` leaves the subgraph fields
  and `StartedAt` empty, so take them from the flow's `History`.
- At `/workflows`, list the workflows that the OpenAPI documents of all microservices declare. At
  `/workflows/{workflowURL...}`, show the graph as a Mermaid diagram, with a side panel for the task that is clicked and
  a "Run" form.
- At `/dashboard`, show charts for the last 8 or 24 hours: flows by status, errors, task activity and task duration. Read
  at most 500 open and 500 closed flows and the histories of 200, those that went wrong first, and say so when the page
  shows a sample. The errors are the steps that failed, were terminated or were cancelled, by task.

Use the [bespa](https://github.com/microbus-io/bespa) library to render the pages. The microservice refuses to
start outside the `LOCAL` and `TESTING` deployments.

## Flow controls

On the flow detail page, offer app-bar actions gated by the flow's status: Resume while interrupted; a graceful
Cancel (`foreman.Cancel`) and a forceful Terminate (`foreman.Terminate`) while running or interrupted;
Fork once the flow is terminal (`completed`, `failed`, `terminated`, or `cancelled`), and Continue
(`foreman.Continue` of this flow's key) once it is `completed`. Run, Resume, Continue and Fork open a form that takes a
state in JSON or YAML, and show in the form why the foreman refused. The Resume form offers the interrupts that the flow
and its subgraphs wait on (`Interrupts`), with their payloads, and answers the chosen one. Cancel, Terminate and Continue
take a root flow's key, so read the flow's `Summary`: on a subgraph child, hide Cancel and Terminate, disable Continue,
and show a link to the root flow among the global properties. Fork needs the root closed, so offer it on a flow
page, and on a step's page, only once the root's status (read through `Summary`) is terminal. A flow stays open for a
moment after either stop is asked of it: while its outcome reports `Terminating`, hide Resume, Cancel and Terminate,
while it reports `Cancelling`, hide Cancel, and name the stop among the global properties. Show `terminated` alongside
the other statuses in the list filter, status chips, and dashboard charts.
