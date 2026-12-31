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
const Version = 77

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `The foreman runs agentic workflows. Use it to start a flow of a workflow, wait for its outcome, resume, cancel or fork it, and read its history.`

/*
Shards lists the databases that hold flows and their steps. Use these fields in each entry:

  - index identifies the shard in flow keys. Use a unique positive integer and keep the mapping from index to dsn
    consistent across replicas and restarts.
  - dsn is the database connection string. It is used as written, except that times in MySQL and MariaDB are always
    in UTC, whatever its loc parameter.
  - maxConnections is how many connections the replicas that run the steps of the shard share. Every other replica
    opens one or two of its own. Use 0 to derive the number from the database.
  - weight is the shard's share of new flows, relative to the other shards. An omitted or zero weight means 1. While
    the weights of all shards that are not cordoned are 1, a replica places new flows on the shards whose steps it
    runs, if there are any. With any other weight, every replica spreads its new flows over the shards by weight.
  - cordoned excludes the shard from placement for Create and Run, which fail with a 503 while every shard is
    cordoned. Existing flows, their subgraphs, continuations and forks can still use the shard.

Changes take effect on restart. To add a shard, restart every replica with the new shard cordoned, then restart
them with it available for placement. To retire a shard, cordon it on every replica and remove its entry once its
flows are no longer needed. With an empty list, LOCAL uses a SQLite file in the working directory and LAB and PROD
fail to start. TESTING uses a test database regardless of this setting.
*/
var Shards = define.Config{ // MARKER: Shards
	Name:       "Shards",
	Value:      []ShardSpec{},
	Default:    "[]",
	Secret:     true,
	Validation: "json",
}

/*
Workers is the maximum number of steps that each replica executes at the same time. Leave it at -1 to derive the maximum
from the connections and the measured round-trip time of each shard. At 0, the replica creates flows, waits for them and
serves reads, but never executes a task, expires a flow or maintains the archive, which it leaves to the other replicas.
A change takes effect on restart.
*/
var Workers = define.Config{ // MARKER: Workers
	Name:       "Workers",
	Value:      int(0),
	Default:    "-1",
	Validation: "int [-1,2147483647]",
}

/*
TimeBudget is the most time that a single execution of a task may take, unless the flow or the task sets another. A flow
sets its own with FlowOptions.TimeBudget, up to 15 minutes, and a task endpoint may declare a shorter one with
sub.TimeBudget. A change takes effect on restart, for the flows created after it.
*/
var TimeBudget = define.Config{ // MARKER: TimeBudget
	Name:       "TimeBudget",
	Value:      time.Duration(0),
	Default:    "2m",
	Validation: "dur [1s,15m]",
}

/*
MaxPriority is the number of priority levels flows may use. Priorities run from 1 (served first) to MaxPriority, and a
flow that sets none gets the midpoint. A flow that sets a higher one is refused with a 400. Set the same value on every
replica; it takes effect on restart.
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
microservice takes it, the token of its actor cannot be minted for the moment, or its work was cut off before it
replied. It counts the waits between attempts, from 1 second doubling to 1 hour, so the default of 96 hours covers an
outage over a long weekend. A step past it fails with a 503.
*/
var RedeliveryHorizon = define.Config{ // MARKER: RedeliveryHorizon
	Name:       "RedeliveryHorizon",
	Value:      time.Duration(0),
	Default:    "96h",
	Validation: "dur [1s,]",
}

/*
Create creates a flow for a workflow and immediately runs it, returning the running flow's key. Keep the key, and wait
for the flow with Await or Poll. There is no separate start step; for a deferred start, have the entry task call
flow.Interrupt and Resume it when ready. The flow's tasks run as the caller's actor, or with no actor if the caller has
none.

Create fails with a 503 if no microservice serves the workflow. The flow may exist all the same after a 504, after a 500
if the request ended or the database connection was lost while the flow was being saved, and after a 503 if the foreman
was shutting down. Creating it again may then start a second flow.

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
	FlowKey string `json:"flowKey"`
}

/*
Snapshot returns the current outcome of a flow without waiting: its status, and what goes with it. A completed, failed or
cancelled flow has its final state, with the error or the reason. A running or interrupted flow has no state yet, and a
terminated one has only the reason. Call Interrupts for what an interrupted flow waits on. An unknown key is a 404.
*/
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

/*
Fingerprint returns the status of a flow, and a short opaque hash that changes when the status does, when a step of the
flow or of its nested subgraphs is created or updated, or when the flow starts to be terminated or cancelled. Use it to
poll a flow for progress, and read Snapshot or History only when the hash differs from the last one.
*/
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
	Fingerprint string `json:"fingerprint"`
	Status      string `json:"status"`
}

/*
Interrupts lists the interrupts that a flow waits on, its own and those of its subgraphs, in the order in which their
steps were created. Each has the key of the flow that asks, the name of the interrupt, and the payload that the task gave
to flow.Interrupt. Pass the flow key and the name to Resume to answer it. A flow is interrupted from its first interrupt
on, while its other branches still run, so more can follow.

The key of a subgraph lists the interrupts of that subgraph and those below it. The list is empty for a flow that waits on
nothing, a closed one included, and for one that is being terminated. It is not paged. An unknown key is a 404.
*/
var Interrupts = define.Function{ // MARKER: Interrupts
	Name: "Interrupts",
	Host: Hostname, Method: "GET", Route: ":444/interrupts",
	In: InterruptsIn{}, Out: InterruptsOut{},
}

// InterruptsIn are the input arguments of Interrupts.
type InterruptsIn struct { // MARKER: Interrupts
	FlowKey string `json:"flowKey,omitzero"`
}

// InterruptsOut are the output arguments of Interrupts.
type InterruptsOut struct { // MARKER: Interrupts
	Interrupts []Interrupt `json:"interrupts"`
}

/*
Resume answers the interrupt that a flow waits on under a name: the one that its task passed to flow.Interrupt, or the
generated one that Interrupts lists. The interrupted task starts from the top and receives resumeData from its call to
flow.Interrupt. To keep that data in the flow's state, the task must write it there. The flow runs again once all its
interrupts are answered.

Use the key of the flow whose task asks, which for a task of a subgraph is the key of the subgraph and not that of the
root. Interrupts returns it, and so does flow.FlowKey in the task.

An answer can come before its question. If no task of the flow has asked under the name yet, Resume keeps the answer and
the task receives it when it asks. A misspelled name, or the key of the wrong flow, therefore returns no error, and the
interrupt goes on waiting: Interrupts tells.

A second answer to the same interrupt is a 409, as is a flow that is closed or being terminated. If a call fails with a 503
or its response is lost, it is safe to repeat: if the first call took effect, the second is normally a 409. If the task has
called flow.Retry since and asks again under the same name, the second call answers that new question.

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
	FlowKey       string `json:"flowKey,omitzero" jsonschema_description:"The key of the flow whose task asks, which can be a subgraph"`
	InterruptName string `json:"interruptName,omitzero" jsonschema_description:"The name of the interrupt to answer"`
	ResumeData    any    `json:"resumeData,omitzero" jsonschema_description:"The answer, a JSON object"`
}

// ResumeOut are the output arguments of Resume.
type ResumeOut struct { // MARKER: Resume
}

/*
Cancel requests graceful cancellation of a root flow. It returns when the request is recorded. Use Await to wait for
the outcome.

Tasks already running finish and keep their results. Every step that starts after the call, including one that waits on
a timer or an interrupt, takes its onError transition with a cancellation error instead of running its task. A handler
that catches the cancellation runs and continues the flow, and neither it nor the steps after it are cancelled. If no
handler recovers an affected step, the flow ends cancelled unless an unrecovered task failure makes it fail. A flow whose
last step is running completes.

A task that was running at the time of the call can still interrupt the flow, which then waits for the answer. Once it is
answered, the step receives the cancellation, and the answer is not used.

Cancelling a closed flow or calling Cancel again has no effect. Use Terminate to stop a flow that continued after
cancellation.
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

A task already running is not told, and what it does outside the flow stands. Terminating a closed flow does nothing. The
flowKey must be that of the root flow, and not of a subgraph. Prefer Cancel if the workflow should get to clean up.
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
Fork starts a new flow at a recorded step of a closed flow, using the graphs stored with the original. Use it to recover
a flow that failed. The step can be inside a subgraph. Entries in stateOverrides replace fields of the step's input, and
null deletes a field. The original flow retains its state and history.

The fork runs as the actor of the original flow, whoever calls Fork. An option that is left unset, or nil opts, keeps
that of the original, except that DeleteOnCompletion is never kept, and that another FairnessKey takes the default
FairnessWeight unless one is set.

An integer of 2^53 or more in stateOverrides is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.

A step of an open flow is a 409, also one in a subgraph that has closed while its root is open. A step of a deleted flow is
a 404, or a 409 if the flow was deleted before it was archived and is not removed yet. The fork may exist all the same
after a 504, after a 500 if the request ended or the database connection was lost while the fork was being saved, and after
a 503 if the foreman was shutting down. Retrying can then create another one.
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
	NewFlowKey string `json:"newFlowKey"`
}

/*
History returns the steps of a flow in order, with their status, timing and errors, and those of its subgraphs nested in
the steps that called them. The state, changes and interrupt payload of the steps are left out: call Step for those.
*/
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
	Steps []FlowStep `json:"steps"`
}

/*
Step returns one execution step with its data, which History omits: the state that its task received, the changes that it
made and the payload of its latest interrupt, which stays after the interrupt is answered. It leaves out when the step
started and the subgraph that it called, which only History returns.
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
required, and there is no pagination. Query.FromTime and Query.ToTime optionally bound when a flow last changed its status
or raised another interrupt. A flow that closes leaves this list at once for ListRecentlyClosed.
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
	Flows []FlowSummary `json:"flows"`
}

/*
ListClosed lists the archived closed (completed, failed, terminated or cancelled) flows matching the query, most recently
archived first. A flow is archived about a minute after it closes, and is in ListRecentlyClosed until then. Query.Limit,
Query.FromTime and Query.ToTime are required. The times bound when a flow was archived, and may reach at most 31 days of
the archive.

ListClosed never splits the flows that were archived in the same millisecond, so it can return more than Limit, by a few
hundred on a busy system. To page backward, set Query.ToTime to the ArchivedAt of the last flow and call again, until a
call returns fewer than Limit.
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
	Flows []FlowSummary `json:"flows"`
}

/*
ListRecentlyClosed lists the closed (completed, failed, terminated or cancelled) flows not archived yet matching the
query, most recently closed first. A flow is listed here from when it closes until it is archived, about a minute later,
and then in ListClosed. To combine the two lists, call ListRecentlyClosed and then ListClosed, and drop duplicates by
FlowKey. A flow that is deleted without archiving is never in ListClosed. Query.Limit is required, and there is no
pagination. Query.FromTime and Query.ToTime optionally bound when a flow closed.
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
	Flows []FlowSummary `json:"flows"`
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
terminated is removed once it closes. The flowKey must be that of the root flow, and not of a subgraph.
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
is true. If Purge returns an error, removed still counts the flows that it removed: call it again for the rest. Open
flows are never touched, nor are flows that closed but are not archived yet. Use Purge to remove specific
flows, and PurgeBefore to remove whole days.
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
	Removed int  `json:"removed"`
	Done    bool `json:"done"`
}

/*
PurgeBefore drops the archive's records of every UTC day before the one containing the given time, on every shard,
whatever the retention. Open flows, and closed ones that are not archived yet, are not affected.

A time after today is a 400, and drops nothing. After any other error some days may be dropped and others not: call
PurgeBefore again with the same time to drop the rest.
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

/*
ShardInfo returns the health of every database shard: whether it answers, and how fast. A shard that does not answer is
returned with its error, and does not fail the call. Neither does a request that runs out of time: the shards that have not
answered by then are returned with an error, so a time budget that is too short makes healthy shards look down.
*/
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
	Shards []ShardSummary `json:"shards"`
}

/*
Await blocks until the flow stops, that is, until it closes or is interrupted, then returns the outcome. An interrupted
flow that is being terminated or cancelled has not stopped yet. If the time budget of the request runs out first, Await
fails with a 408 and the flow keeps running: call Await again to keep waiting.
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
Poll returns a flow's current outcome, waiting for it to stop for up to 80% of the request's time budget. Unlike Await,
running out of time is not an error: a flow that has not stopped returns its outcome so far (Outcome.Stopped() is false),
so a caller bridging an open-ended flow to a bounded request can answer within its budget and re-poll immediately.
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
Run starts a new flow and waits until it closes or is interrupted. Check the status of the returned outcome for a
workflow failure. The flow's tasks run as the caller's actor, if any.

If the wait expires, Run returns 408 and the flow can continue. A 504, a 503 if the foreman was shutting down, and a 500
if the request ended or the database connection was lost while the flow was being saved, can also leave a flow behind. Run
returns no flow key on these errors, and retrying may start a second flow. To keep a handle once creation succeeds, call
Create, save its key and wait with Await or Poll.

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
Continue starts a new flow with the stored graph and final state of the completed root flow. It folds additionalState
into that state using the graph's reducers. Save the returned key to continue a chain of flows. A flow that has not
completed is a 409. A deleted flow is a 404, or a 409 if it was deleted before it was archived and is not removed yet.

Each call that succeeds creates another successor. The new flow may exist all the same after a 504, after a 500 if the
request ended or the database connection was lost while the flow was being saved, and after a 503 if the foreman was
shutting down. Retrying can then create another one.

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
	NewFlowKey string `json:"newFlowKey"`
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
