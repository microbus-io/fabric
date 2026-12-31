# agentstudio.dev

AgentStudio is a developer-facing console for inspecting flows running under the Foreman.
It renders pages with the [bespa](https://github.com/microbus-io/bespa) backend-SPA library.

## Flow diagram color tokens

The diagrams of a flow's history and of a workflow's graph are rendered by the `workflow` package's `NewFlowRenderer`
and `NewGraphRenderer`. AgentStudio gives them the palette constants of bespa's `mermaid` package, such as
`mermaid.PrimaryContainer`, which are CSS `var()` references to the Material Design 3 colors of the page.

The bespa mermaid widget's var-expansion pass (`bespa/mermaid/varexpand.go`) detects the `var()`
references inside the renderer's classDef and style directives, rewrites the values to
`currentColor`, and emits bridge CSS rules that resolve the original references through the host
page's cascade. The diagram tracks the BESPA theme live, re-coloring on a light/dark toggle without
any work in AgentStudio.

The var-expansion exists because Mermaid's flowchart parser tokenizes classDef values with a narrow
grammar that rejects CSS function syntax. Without the bridge, every `var()` reference would fail
parsing with a `PS` (paren-start) token error. The widget hides that grammar quirk so callers can use
CSS variables anywhere they would in a normal stylesheet.

The status nodes use the MD3 `*-container` tonal variants, the softer brand tones paired with the
`on-*-container` text color, which is the MD3 convention for badges and chips. `completed`/`running`
specifically use `primary-container` rather than the `ok`/`on-ok` success extension, because completed
is the dominant state in a happy-path flow and should read as the brand voice rather than as a
"success" green.

## Live updates

The FlowDetail page tracks an in-flight flow through a bespa `Progress` widget that long-polls
`PollFlow`. The bar is purely a transport for the polling loop: its visual role is the spinner
while work is in flight, gone the moment the flow stops.

**Long-poll fingerprint.** `PollFlow` blocks up to `pollFlowMaxWait` (15s, under the HTTP ingress's 20s
`TimeBudget`) and returns early when the foreman's `Fingerprint` of the flow differs from the `since` of the query. The
fingerprint changes with what the diagram shows, so activity that leaves the graph as it is does not wake the poll.

**An outage of the foreman does not end the polling.** `flowstopped` is never cleared, so stopping on any error would
freeze the page of a flow that is still running. `PollFlow` stops only on a `404` that is the foreman's own answer, and not
on one with a fault code, which means that no foreman took the request.

**Baseline ordering invariant.** `FlowDetail` captures the `since` baseline (a `Fingerprint`
call) *before* the `Snapshot`/`History` reads that render the graph, not after. The render and the
baseline are two separate reads of a live flow, so if the flow completes between them and the
baseline is taken last, the first `PollFlow` finds its fingerprint already equal to `since`, never
appends `flowrefresh`, and the graph is left frozen on the last-rendered (often a `pending` step)
state until a manual refresh. Taking the baseline first guarantees `since` is never newer than the
rendered graph: a stale render always differs from the next poll, so `flowrefresh` fires and the
diagram converges. The cost is a possible harmless redundant redraw when the flow finishes inside
the tiny window between `Fingerprint` and `History` (the graph is already current; it just repaints once). This
matters most when forking from a near-terminal step, whose short remaining run can finish before a late
baseline is read.

**Two state vars, two redraw scopes.** The action URL returned to the client carries two
independent pieces:

- `flowrefresh=<token>` - appended whenever the fingerprint differs. The content of each tab and each
  appbar button bind `RedrawIfChanged(r, "flowrefresh")` so they swap on every real change. This
  is the high-cadence channel; it can fire many times during a running flow.
- `flowstopped=1` - appended only on the terminal-state transition (and never cleared). The
  progress widget binds `HideIfEq(r, "flowstopped", "1").RedrawIfChanged(r, "flowstopped")` so the
  bar is left untouched across the noisy stream of `flowrefresh` updates and only redraws once,
  to the empty placeholder, when the flow stops. Bound to `flowrefresh`, it would flash on each poll.

**Initial render seeding.** A flow opened in a terminal state has `flowstopped=1` written into the
page's state at render time, so `HideIfEq` immediately resolves the progress widget to a
`Tag.When(false)` empty placeholder. No spurious first poll and no transient flicker on
already-finished flows.

**Fork path.** A terminal flow is immutable, so recovery is a Fork: the Fork button (flow-level,
forking from the entry step) and the per-step Fork affordance both call `foreman.Fork`, which spawns a
new running flow and redirects to that new flow's detail page. The redirect is a full navigation, not a
partial redraw, so the fresh server-side render builds the new flow's page from scratch with
`flowstopped` unset and the bar live again, with no explicit un-hide path needed. The original flow's
page is never mutated.

**Bespa swap mechanics, briefly.** On a partial redraw, the browser swaps elements by `data-id`, and drops an element
whose `data-id` is not in the page yet. So a widget that appears only after an action, such as an error message, must be in
the page from the start: add it always, and hide it with `HideIf`, which draws an empty placeholder. Leaving it out until
there is something to show means that it never shows. A widget that is not redrawn for a state key keeps its DOM.

## State values

**State is shown as the JSON that it is stored as**, and not decoded into an `any`, which would round a large integer, such
as an ID, that the tasks read exactly from a typed field. `Changes` holds a null for a field that the step deleted, so
the output of a step is its state with those fields removed.

**The page of a step reads the flow's `History` beside the `Step`**, since `Step` leaves the subgraph fields and
`StartedAt` empty. It takes the flow from the `flow` query argument.

## Flows list

**Open and closed flows are separate tabs, never one merged list.** The foreman lists open flows (`ListOpen`,
running or interrupted, by when each last changed) and closed flows separately, so the page keeps two tabs rather
than mixing the two orderings. The Closed tab merges the foreman's two closed lists: `ListRecentlyClosed`, the flows
closed in the last minute or so that the engine has not archived yet, then `ListClosed`, the archived ones, with
duplicates dropped by key. It calls them in that order because a flow archived between the two calls is then in
both rather than in neither. The time column is when each flow closed. The tab needs a window because `ListClosed`
requires both bounds and accepts at most 31 days; its dropdown tops out at 30 days, the default retention. The tab
switcher is dynamic, so only the active tab's lists are fetched. The dashboard merges all three lists, since it
buckets flows by creation time and the order of the lists does not matter there.

**Continue is enabled only on a completed root flow.** `Continue` builds on exactly the flow it is given, so the
button is gated on the flow's own status; continuing the same flow twice makes two successors. `Cancel`, `Terminate`
and `Continue` take a root's key and refuse a subgraph child's, so the flow page reads the flow's `Summary`: on a
subgraph child it hides Cancel and Terminate, disables Continue, and links to the root flow, where those actions apply.

**The Resume form says which interrupt it answers.** Several branches can wait at once, so the form lists what `Interrupts`
returns for the flow, those of its subgraphs included, and submits the key of the flow that asks with the name of the
interrupt. One that is no longer listed when the form is submitted was answered since. It is still sent, so that the
foreman's refusal shows in the form.

## Dashboard

**The dashboard shows a sample, which suits development and not production.** It reads up to 500 open and 500 closed flows,
and the histories of 200 of them, and says so when it leaves some out. The flows that went wrong come first, since the
chart of the errors reads the histories: it has an event for each step that failed, was terminated or was cancelled, with
the task and the error of the step. A flow whose history was not read, or has no such step, is one event with no task.

Do not turn the errors by task into a metric instead. A graph can be built per flow, so the names of its tasks have no
bound, and each would be a time series. In production, the traces have a span for each task, with its error.

**Fork is offered only once the tree's root is closed.** `Fork` takes a step anywhere in a tree, a subgraph child's
included, but refuses with a 409 while the root is open. Neither a subgraph child's own status nor a step's tells
that: a child or a step can complete while its root still runs or waits on an interrupt. So the flow page and the
step page read the root's status (`rootStatus`, through `Summary` and the summary's `RootFlowKey`). The step page
learns its flow from the `flow` query argument the flow page puts on its link, since a step carries no flow key, and
offers no Fork when it is opened without one.

**A stop takes effect after the request returns.** `Cancel` and `Terminate` only record the request, so the page that
answers the click still shows an open flow. It reads `Terminating` and `Cancelling` off the outcome to hide the actions
that no longer apply and to show that a stop is under way. The flow's fingerprint changes when either does and again
when the flow closes, so the polling page picks up the rest, Fork included.
