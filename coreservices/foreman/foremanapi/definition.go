package foremanapi

import (
	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/fabric/define"
	"time"
)

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "foreman.core"

// Name is the decorative PascalCase name of the microservice.
const Name = "Foreman"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 75

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Foreman orchestrates agentic workflow execution.`

/*
Shards declares the database shards that hold flows and steps, one entry per shard. Each carries its own
Index (>= 1, unique, stable across restarts and identical on every replica), DSN (used verbatim, no
templating), MaxConnections (the connection budget shared by the replicas that dispatch the shard, 0 to let the
engine derive it), Weight (the shard's relative share of new-flow placement; any weight other than 1 switches the
fleet to weighted placement), and Cordoned (excludes the shard from new-flow placement while everything already
resident keeps running). A change takes effect as each replica restarts. To add a shard, restart every replica with the
shard cordoned, and then again with it not cordoned. To retire one, restart every replica with it cordoned, and drop its
entry once none of its flows is needed. Left empty, a LOCAL deployment falls back to a single SQLite
file shard, and a PROD or LAB deployment fails to start.
*/
var Shards = define.Config{ // MARKER: Shards
	Name:       "Shards",
	Value:      []ShardSpec{},
	Default:    "[]",
	Secret:     true,
	Validation: "json",
}

/*
Workers is the maximum number of concurrent workers that process flow steps. Leave at -1 to let the engine derive the
ceiling from each shard's connection budget and measured round-trip time. 0 stands up a replica that creates, awaits,
and serves reads but never executes a task.
*/
var Workers = define.Config{ // MARKER: Workers
	Name:       "Workers",
	Value:      int(0),
	Default:    "-1",
	Validation: "int [-1,2147483647]",
}

/*
TimeBudget is the default time budget for a single task step's execution, applied as the timeout on the task dispatch
call. A flow may override it per-flow via FlowOptions.TimeBudget, up to a hard 15m ceiling; a task endpoint may declare
a shorter budget of its own via sub.TimeBudget.
*/
var TimeBudget = define.Config{ // MARKER: TimeBudget
	Name:       "TimeBudget",
	Value:      time.Duration(0),
	Default:    "2m",
	Validation: "dur [1s,15m]",
}

/*
MaxPriority is the number of priority levels flows may use. Priorities run from 1 (served first) to MaxPriority, and a
flow that sets none gets the midpoint. Set the same value on every replica; it takes effect on restart.
*/
var MaxPriority = define.Config{ // MARKER: MaxPriority
	Name:       "MaxPriority",
	Value:      int(0),
	Default:    "5",
	Validation: "int [1,100]",
}

/*
Retention is the number of days the archive keeps closed flows. A flow moves to the archive about a minute after it
closes, and is dropped with its archive day once the retention has passed. 0 keeps no archive: a closed flow is deleted
instead. Set the same value on every replica; it takes effect on restart.
*/
var Retention = define.Config{ // MARKER: Retention
	Name:       "Retention",
	Value:      int(0),
	Default:    "30",
	Validation: "int [0,]",
}

/*
FlowExpiration terminates a flow that is still running or interrupted this long after its creation, with its subgraphs,
and deletes it without archiving. The check runs hourly, or every half of the expiration when that is shorter, so a flow
is terminated up to that long after it expires. 0 never expires a flow. Set the same value on every replica; it takes
effect on restart.
*/
var FlowExpiration = define.Config{ // MARKER: FlowExpiration
	Name:       "FlowExpiration",
	Value:      time.Duration(0),
	Default:    "0",
	Validation: "dur [0s,]",
}

/*
RedeliveryHorizon is how long the foreman keeps sending a step again while its task cannot be delivered: no
microservice takes it, the token of its actor cannot be minted, or its work was cut off before it replied. It counts
the waits between attempts, from 1 second doubling to 1 hour, so the default of 96 hours covers an outage over a long
weekend. A step past it fails with a 503.
*/
var RedeliveryHorizon = define.Config{ // MARKER: RedeliveryHorizon
	Name:       "RedeliveryHorizon",
	Value:      time.Duration(0),
	Default:    "96h",
	Validation: "dur [1s,]",
}

/*
Create creates a flow for a workflow and immediately runs it, returning the running flow's key. There is no separate
start step; for a deferred start, have the entry task call flow.Interrupt and Resume it when ready. The flow's tasks run
as the caller's actor, or with no actor if the caller has none.

An integer of 2^53 or more in initialState is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
var Create = define.Function{ // MARKER: Create
	Name: "Create",
	Host: Hostname, Method: "POST", Route: ":444/create",
	In: CreateIn{}, Out: CreateOut{},
}

// CreateIn are the input arguments of Create.
type CreateIn struct { // MARKER: Create
	WorkflowURL  string                `json:"workflowURL,omitzero"`
	InitialState any                   `json:"initialState,omitzero"`
	Opts         *workflow.FlowOptions `json:"opts,omitzero" jsonschema_description:"Options of the flow. Baggage is ignored and replaced by the caller's actor claims"`
}

// CreateOut are the output arguments of Create.
type CreateOut struct { // MARKER: Create
	FlowKey string `json:"flowKey,omitzero"`
}

// Snapshot returns the current outcome of a flow.
var Snapshot = define.Function{ // MARKER: Snapshot
	Name: "Snapshot",
	Host: Hostname, Method: "GET", Route: ":444/snapshot",
	In: SnapshotIn{}, Out: SnapshotOut{},
}

// SnapshotIn are the input arguments of Snapshot.
type SnapshotIn struct { // MARKER: Snapshot
	FlowKey string `json:"flowKey,omitzero"`
}

// SnapshotOut are the output arguments of Snapshot.
type SnapshotOut struct { // MARKER: Snapshot
	Outcome *workflow.FlowOutcome `json:"outcome,omitzero"`
}

// Fingerprint returns a short opaque hash that changes when the flow's status, its step count, or the time any of its
// steps was last updated changes, across the flow and its nested subgraphs.
var Fingerprint = define.Function{ // MARKER: Fingerprint
	Name: "Fingerprint",
	Host: Hostname, Method: "GET", Route: ":444/fingerprint",
	In: FingerprintIn{}, Out: FingerprintOut{},
}

// FingerprintIn are the input arguments of Fingerprint.
type FingerprintIn struct { // MARKER: Fingerprint
	FlowKey string `json:"flowKey,omitzero"`
}

// FingerprintOut are the output arguments of Fingerprint.
type FingerprintOut struct { // MARKER: Fingerprint
	Fingerprint string `json:"fingerprint,omitzero"`
	Status      string `json:"status,omitzero"`
}

/*
Resume continues an interrupted flow, delivering resumeData to the task that armed flow.Interrupt.

An integer of 2^53 or more in resumeData is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
var Resume = define.Function{ // MARKER: Resume
	Name: "Resume",
	Host: Hostname, Method: "POST", Route: ":444/resume",
	In: ResumeIn{}, Out: ResumeOut{},
}

// ResumeIn are the input arguments of Resume.
type ResumeIn struct { // MARKER: Resume
	FlowKey    string `json:"flowKey,omitzero"`
	ResumeData any    `json:"resumeData,omitzero"`
}

// ResumeOut are the output arguments of Resume.
type ResumeOut struct { // MARKER: Resume
}

/*
Cancel gracefully stops a flow. It returns once the request is recorded, not when the flow stops: use Await for that. A
task already running finishes, and each step that would start after the call receives the cancellation on its onError
transition instead, so the workflow can react. A step that is sleeping, backing off or interrupted is woken to receive
it. A flow whose last step is running completes.
*/
var Cancel = define.Function{ // MARKER: Cancel
	Name: "Cancel",
	Host: Hostname, Method: "POST", Route: ":444/cancel",
	In: CancelIn{}, Out: CancelOut{},
}

// CancelIn are the input arguments of Cancel.
type CancelIn struct { // MARKER: Cancel
	FlowKey string `json:"flowKey,omitzero"`
	Reason  string `json:"reason,omitzero"`
}

// CancelOut are the output arguments of Cancel.
type CancelOut struct { // MARKER: Cancel
}

/*
Terminate forcefully and unconditionally stops a running or interrupted flow and its subgraph hierarchy, taking no
onError transition. It returns once the request is recorded, not when the flow stops: use Await for that. Until then,
the outcome reports Terminating. A terminated flow has no final state.
*/
var Terminate = define.Function{ // MARKER: Terminate
	Name: "Terminate",
	Host: Hostname, Method: "POST", Route: ":444/terminate",
	In: TerminateIn{}, Out: TerminateOut{},
}

// TerminateIn are the input arguments of Terminate.
type TerminateIn struct { // MARKER: Terminate
	FlowKey string `json:"flowKey,omitzero"`
	Reason  string `json:"reason,omitzero"`
}

// TerminateOut are the output arguments of Terminate.
type TerminateOut struct { // MARKER: Terminate
}

/*
Fork creates a new, self-contained running flow that re-executes the given step of a closed flow, and continues from
there, with optional stateOverrides applied to the step's state. The original flow is never modified. The fork point may
be any recorded step, including one inside a subgraph. The fork holds only what re-executing the step needs, so its
history starts there, and the earlier steps stay in the original.

The fork runs as the actor of the original flow, whoever calls Fork. An option that is left unset, or nil opts, keeps that
of the original, except that DeleteOnCompletion is never kept, and that another FairnessKey takes the default FairnessWeight
unless one is set.

An integer of 2^53 or more in stateOverrides is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
var Fork = define.Function{ // MARKER: Fork
	Name: "Fork",
	Host: Hostname, Method: "POST", Route: ":444/fork",
	In: ForkIn{}, Out: ForkOut{},
}

// ForkIn are the input arguments of Fork.
type ForkIn struct { // MARKER: Fork
	StepKey        string                `json:"stepKey,omitzero"`
	StateOverrides any                   `json:"stateOverrides,omitzero"`
	Opts           *workflow.FlowOptions `json:"opts,omitzero" jsonschema_description:"Options that replace those of the original flow. Baggage is ignored"`
}

// ForkOut are the output arguments of Fork.
type ForkOut struct { // MARKER: Fork
	NewFlowKey string `json:"newFlowKey,omitzero"`
}

// History returns the step-by-step execution history of a flow.
var History = define.Function{ // MARKER: History
	Name: "History",
	Host: Hostname, Method: "GET", Route: ":444/history",
	In: HistoryIn{}, Out: HistoryOut{},
}

// HistoryIn are the input arguments of History.
type HistoryIn struct { // MARKER: History
	FlowKey string `json:"flowKey,omitzero"`
}

// HistoryOut are the output arguments of History.
type HistoryOut struct { // MARKER: History
	Steps []FlowStep `json:"steps,omitzero"`
}

/*
Step returns the full detail of one execution step, including the state, changes and interrupt payload that History
omits.
*/
var Step = define.Function{ // MARKER: Step
	Name: "Step",
	Host: Hostname, Method: "GET", Route: ":444/step",
	In: StepIn{}, Out: StepOut{},
}

// StepIn are the input arguments of Step.
type StepIn struct { // MARKER: Step
	StepKey string `json:"stepKey,omitzero"`
}

// StepOut are the output arguments of Step.
type StepOut struct { // MARKER: Step
	Step *FlowStep `json:"step,omitzero"`
}

/*
ListOpen lists the open (running or interrupted) flows matching the query, most recently updated first. Query.Limit is
required. Query.FromTime and Query.ToTime optionally bound when a flow was last updated. A flow that closes leaves this
list at once for ListRecentlyClosed.
*/
var ListOpen = define.Function{ // MARKER: ListOpen
	Name: "ListOpen",
	Host: Hostname, Method: "GET", Route: ":444/list-open",
	In: ListOpenIn{}, Out: ListOpenOut{},
}

// ListOpenIn are the input arguments of ListOpen.
type ListOpenIn struct { // MARKER: ListOpen
	Query Query `json:"query,omitzero"`
}

// ListOpenOut are the output arguments of ListOpen.
type ListOpenOut struct { // MARKER: ListOpen
	Flows []FlowSummary `json:"flows,omitzero"`
}

/*
ListClosed lists the closed (completed, failed, terminated or cancelled) flows matching the query, most recently
archived first. A flow is archived about a minute after it closes, and is in ListRecentlyClosed until then. Query.Limit,
Query.FromTime and Query.ToTime are required, and the window may reach at most 31 days of the archive.
*/
var ListClosed = define.Function{ // MARKER: ListClosed
	Name: "ListClosed",
	Host: Hostname, Method: "GET", Route: ":444/list-closed",
	In: ListClosedIn{}, Out: ListClosedOut{},
}

// ListClosedIn are the input arguments of ListClosed.
type ListClosedIn struct { // MARKER: ListClosed
	Query Query `json:"query,omitzero"`
}

// ListClosedOut are the output arguments of ListClosed.
type ListClosedOut struct { // MARKER: ListClosed
	Flows []FlowSummary `json:"flows,omitzero"`
}

/*
ListRecentlyClosed lists the closed (completed, failed, terminated or cancelled) flows not archived yet matching the
query, most recently closed first. A flow is listed here from when it closes until it is archived, about a minute later,
and then in ListClosed. To combine the two lists, call ListRecentlyClosed and then ListClosed, and drop duplicates by
FlowKey. A flow that is deleted without archiving is never in ListClosed. Query.Limit is required. Query.FromTime and
Query.ToTime optionally bound when a flow closed.
*/
var ListRecentlyClosed = define.Function{ // MARKER: ListRecentlyClosed
	Name: "ListRecentlyClosed",
	Host: Hostname, Method: "GET", Route: ":444/list-recently-closed",
	In: ListRecentlyClosedIn{}, Out: ListRecentlyClosedOut{},
}

// ListRecentlyClosedIn are the input arguments of ListRecentlyClosed.
type ListRecentlyClosedIn struct { // MARKER: ListRecentlyClosed
	Query Query `json:"query,omitzero"`
}

// ListRecentlyClosedOut are the output arguments of ListRecentlyClosed.
type ListRecentlyClosedOut struct { // MARKER: ListRecentlyClosed
	Flows []FlowSummary `json:"flows,omitzero"`
}

/*
Summary returns the summary of one flow by its key, as the lists return it, whether open or closed, archived or not. An
unknown key is a 404.
*/
var Summary = define.Function{ // MARKER: Summary
	Name: "Summary",
	Host: Hostname, Method: "GET", Route: ":444/summary",
	In: SummaryIn{}, Out: SummaryOut{},
}

// SummaryIn are the input arguments of Summary.
type SummaryIn struct { // MARKER: Summary
	FlowKey string `json:"flowKey,omitzero"`
}

// SummaryOut are the output arguments of Summary.
type SummaryOut struct { // MARKER: Summary
	Summary *FlowSummary `json:"summary,omitzero"`
}

/*
Delete removes a closed flow and its subgraphs. An open flow is a 409: Terminate it first. A flow that is being
terminated is removed once it closes.
*/
var Delete = define.Function{ // MARKER: Delete
	Name: "Delete",
	Host: Hostname, Method: "POST", Route: ":444/delete",
	In: DeleteIn{}, Out: DeleteOut{},
}

// DeleteIn are the input arguments of Delete.
type DeleteIn struct { // MARKER: Delete
	FlowKey string `json:"flowKey,omitzero"`
}

// DeleteOut are the output arguments of Delete.
type DeleteOut struct { // MARKER: Delete
}

/*
Purge removes the closed flows that ListClosed lists for the query, and their subgraphs, oldest archived first.
Query.Limit, Query.FromTime and Query.ToTime are required, and Limit caps the flows removed per call. Call it until done
is true. Open flows are never touched.
*/
var Purge = define.Function{ // MARKER: Purge
	Name: "Purge",
	Host: Hostname, Method: "POST", Route: ":444/purge",
	In: PurgeIn{}, Out: PurgeOut{},
}

// PurgeIn are the input arguments of Purge.
type PurgeIn struct { // MARKER: Purge
	Query Query `json:"query,omitzero"`
}

// PurgeOut are the output arguments of Purge.
type PurgeOut struct { // MARKER: Purge
	Removed int  `json:"removed,omitzero"`
	Done    bool `json:"done,omitzero"`
}

/*
PurgeBefore drops the archive's records of every UTC day before the one containing the given time, on every shard,
whatever the retention. A time after today is a 400.
*/
var PurgeBefore = define.Function{ // MARKER: PurgeBefore
	Name: "PurgeBefore",
	Host: Hostname, Method: "POST", Route: ":444/purge-before",
	In: PurgeBeforeIn{}, Out: PurgeBeforeOut{},
}

// PurgeBeforeIn are the input arguments of PurgeBefore.
type PurgeBeforeIn struct { // MARKER: PurgeBefore
	Before time.Time `json:"before,omitzero"`
}

// PurgeBeforeOut are the output arguments of PurgeBefore.
type PurgeBeforeOut struct { // MARKER: PurgeBefore
}

// ShardInfo returns per-shard health (latency, error) for every database shard.
var ShardInfo = define.Function{ // MARKER: ShardInfo
	Name: "ShardInfo",
	Host: Hostname, Method: "GET", Route: ":444/shard-info",
	In: ShardInfoIn{}, Out: ShardInfoOut{},
}

// ShardInfoIn are the input arguments of ShardInfo.
type ShardInfoIn struct { // MARKER: ShardInfo
}

// ShardInfoOut are the output arguments of ShardInfo.
type ShardInfoOut struct { // MARKER: ShardInfo
	Shards []ShardSummary `json:"shards,omitzero"`
}

/*
Await blocks until the flow stops, that is, until it closes or is interrupted, then returns the outcome. An interrupted
flow that is being terminated or cancelled has not stopped yet. If the time budget of the request runs out first, Await
fails with a 408 and the flow keeps running.
*/
var Await = define.Function{ // MARKER: Await
	Name: "Await",
	Host: Hostname, Method: "POST", Route: ":444/await",
	In: AwaitIn{}, Out: AwaitOut{},
}

// AwaitIn are the input arguments of Await.
type AwaitIn struct { // MARKER: Await
	FlowKey string `json:"flowKey,omitzero"`
}

// AwaitOut are the output arguments of Await.
type AwaitOut struct { // MARKER: Await
	Outcome *workflow.FlowOutcome `json:"outcome,omitzero"`
}

/*
Poll returns a flow's current outcome, waiting up to the request's time budget for it to stop. Unlike Await, a
timeout is not an error: a still-running flow returns a running outcome (Outcome.Stopped() is false) so a caller
bridging an open-ended flow to a bounded request can answer within its budget and re-poll immediately.
*/
var Poll = define.Function{ // MARKER: Poll
	Name: "Poll",
	Host: Hostname, Method: "POST", Route: ":444/poll",
	In: PollIn{}, Out: PollOut{},
}

// PollIn are the input arguments of Poll.
type PollIn struct { // MARKER: Poll
	FlowKey string `json:"flowKey,omitzero"`
}

// PollOut are the output arguments of Poll.
type PollOut struct { // MARKER: Poll
	Outcome *workflow.FlowOutcome `json:"outcome,omitzero"`
}

/*
Run creates a new flow, starts it, and blocks until it stops. Returns the terminal outcome. The flow's tasks run as the
caller's actor, or with no actor if the caller has none.

Run is a convenience for tests and for short flows. If the time budget of the request runs out first, Run fails with a 408
and the flow keeps running, with no key by which to await or cancel it, and running it again starts a second flow. In
production, use Create, keep the key that it returns, and wait for the flow with Await.

An integer of 2^53 or more in initialState is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
var Run = define.Function{ // MARKER: Run
	Name: "Run",
	Host: Hostname, Method: "POST", Route: ":444/run",
	In: RunIn{}, Out: RunOut{},
}

// RunIn are the input arguments of Run.
type RunIn struct { // MARKER: Run
	WorkflowURL  string                `json:"workflowURL,omitzero"`
	InitialState any                   `json:"initialState,omitzero"`
	Opts         *workflow.FlowOptions `json:"opts,omitzero" jsonschema_description:"Options of the flow. Baggage is ignored and replaced by the caller's actor claims"`
}

// RunOut are the output arguments of Run.
type RunOut struct { // MARKER: Run
	Outcome *workflow.FlowOutcome `json:"outcome,omitzero"`
}

/*
Continue creates a new running flow from the completed root flow that flowKey names, starting from its final state with
additional state folded in through the graph's reducers. Continuing one flow twice makes two flows, so a caller keeping a
chain continues the key the last Continue returned. A flow that is not completed is a 409.

The new flow runs as the actor of the flow that it continues, whoever calls Continue. An option that is left unset, or nil
opts, keeps that of the flow that it continues, except that DeleteOnCompletion is never kept, and that another FairnessKey
takes the default FairnessWeight unless one is set.

An integer of 2^53 or more in additionalState is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
var Continue = define.Function{ // MARKER: Continue
	Name: "Continue",
	Host: Hostname, Method: "POST", Route: ":444/continue",
	In: ContinueIn{}, Out: ContinueOut{},
}

// ContinueIn are the input arguments of Continue.
type ContinueIn struct { // MARKER: Continue
	FlowKey         string                `json:"flowKey,omitzero"`
	AdditionalState any                   `json:"additionalState,omitzero"`
	Opts            *workflow.FlowOptions `json:"opts,omitzero" jsonschema_description:"Options that replace those of the flow that it continues. Baggage is ignored"`
}

// ContinueOut are the output arguments of Continue.
type ContinueOut struct { // MARKER: Continue
	NewFlowKey string `json:"newFlowKey,omitzero"`
}

/*
UndeliveredTasks counts the dispatches of tasks that no handler took, because no microservice acked them, or the one
that did was shutting down or did not receive the whole request, keyed by the task endpoint and the outcome: "retry"
when the foreman sent the step again, "giveup" when the RedeliveryHorizon was spent and the step was failed. The
"giveup" series is the alertable "a microservice is missing" signal. The Prometheus exporter appends the _total suffix.
*/
var UndeliveredTasks = define.Metric{ // MARKER: UndeliveredTasks
	Name: "UndeliveredTasks",
	Kind: define.Counter, Value: int(0), Labels: []string{"task_url", "outcome"},
	OTelName: "microbus_foreman_undelivered_tasks",
}
