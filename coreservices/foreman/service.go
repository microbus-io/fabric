package foreman

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"net/http"
	"time"

	"github.com/microbus-io/dwarf/engine"
	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/sequel"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"

	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
)

/*
Service implements the foreman.core microservice.

The foreman runs agentic workflows: it sends each step of a flow to its task over the bus, and keeps the flows in the
databases of its Shards config. Add it to the application in a group of its own, after the microservices that host tasks
and before the ingresses, so that it starts once they are up and stops before them.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	// engine is the embedded dwarf workflow engine. All orchestration logic lives here; the service
	// is a thin adapter. Built and started in OnStartup, shut down in OnShutdown. The service itself
	// implements engine.Host (see host.go), so it is injected via SetHost(svc).
	engine *engine.Engine

	// severedGrace replaces the 30 seconds that a step whose work was cut off waits past its deadline, when set before
	// startup.
	severedGrace time.Duration
}

// OnStartup is called when the microservice is started up. It opens the databases of the Shards config, migrates their
// schema, and starts to run the flows in them. It fails if a database cannot be opened, or if a PROD or LAB deployment
// declares none.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	shards, err := svc.resolveShards()
	if err != nil {
		return errors.Trace(err)
	}
	eng := engine.NewEngine()
	for _, shard := range shards {
		err = eng.SetShard(shard)
		if err != nil {
			return errors.Trace(err)
		}
	}
	if w := svc.Workers(); w >= 0 {
		err = eng.SetMaxWorkers(w)
		if err != nil {
			return errors.Trace(err)
		}
	}
	for _, err := range []error{
		eng.SetEngineID(engineID(svc.ID())),
		eng.SetTimeBudget(svc.TimeBudget()),
		eng.SetMaxPriority(svc.MaxPriority()),
		eng.SetRetention(svc.Retention()),
		eng.SetFlowExpiration(svc.FlowExpiration()),
		eng.SetHost(svc),
		eng.SetLogger(svc.Logger()),
		eng.SetMeterProvider(svc.MeterProvider()),
		eng.SetTracerProvider(svc.TracerProvider()),
	} {
		if err != nil {
			return errors.Trace(err)
		}
	}
	svc.engine = eng

	err = eng.Startup(ctx)
	return errors.Trace(err)
}

// testingMaxConnections is the connection budget of the testing database, kept small since the test apps that run in
// parallel may all share one server.
const testingMaxConnections = 4

// resolveShards returns the shard set to open: the configured one, or a single local SQLite file when a LOCAL
// deployment declares none. In TESTING it is a single database that is dropped once closed, keyed by the plane so that
// the replicas of one test app share it.
func (svc *Service) resolveShards() (shards []foremanapi.ShardSpec, err error) {
	if svc.Deployment() == connector.TESTING {
		// The suffix keeps it apart from a testing database that another microservice of the app keys by the plane
		dsn, err := sequel.CreateTestingDatabase("", "", svc.Plane()+"_foreman")
		if err != nil {
			return nil, errors.Trace(err)
		}
		return []foremanapi.ShardSpec{{Index: 1, DSN: dsn, MaxConnections: testingMaxConnections}}, nil
	}
	shards = svc.Shards()
	if len(shards) == 0 && svc.Deployment() == connector.LOCAL {
		shards = []foremanapi.ShardSpec{{Index: 1, DSN: "file:shard_1.local.sqlite?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=auto_vacuum(FULL)"}}
	}
	return shards, nil
}

// engineID derives the engine's peer-registry identity from the microservice's instance ID. The engine
// requires a positive int64 that is unique among the replicas sharing the databases, which is exactly what
// the instance ID guarantees.
func engineID(id string) int64 {
	sum := sha256.Sum256([]byte(id))
	return int64(binary.BigEndian.Uint64(sum[:8])&math.MaxInt64) | 1
}

// OnShutdown is called when the microservice is shut down. It shuts down within the deadline of ctx: it takes no new
// work, cancels the calls to tasks still running at 80% of the time to the deadline, leaves their steps to run again
// later, and closes the database connections. A request still being handled fails with a 503.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	if svc.engine != nil {
		err = svc.engine.Shutdown(ctx)
	}
	return errors.Trace(err)
}

// maxTimeBudget is the ceiling on a per-flow FlowOptions.TimeBudget, rejected (not clamped) at every
// inbound flow-creating call.
const maxTimeBudget = 15 * time.Minute

// resolveOptions returns a copy of the caller's options with the time budget validated and without the Baggage, which is
// not the caller's to set.
func (svc *Service) resolveOptions(opts *workflow.FlowOptions) (*workflow.FlowOptions, error) {
	var ro workflow.FlowOptions
	if opts != nil {
		ro = *opts
	}
	if ro.TimeBudget > maxTimeBudget {
		return nil, errors.New("time budget %s exceeds the maximum %s", ro.TimeBudget, maxTimeBudget, http.StatusBadRequest)
	}
	ro.Baggage = nil
	return &ro, nil
}

// actorBaggage returns the claims of the caller's actor as the baggage of a new flow, or nil for a caller with no actor.
func actorBaggage(ctx context.Context) any {
	var claims map[string]any
	frame.Of(ctx).ParseActor(&claims)
	if len(claims) == 0 {
		return nil
	}
	return claims
}

/*
Create creates a flow for a workflow and immediately runs it, returning the running flow's key. Keep the key, and wait
for the flow with Await or Poll. There is no separate start step; for a deferred start, have the entry task call
flow.Interrupt and Resume it when ready. The flow's tasks run as the caller's actor, or with no actor if the caller has
none.

Create fails with a 503 if no microservice serves the workflow. After a 504, the flow may exist all the same, and
creating it again may start a second flow.

An integer of 2^53 or more in initialState is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
func (svc *Service) Create(ctx context.Context, workflowURL string, initialState any, opts *workflow.FlowOptions) (flowKey string, err error) { // MARKER: Create
	ro, err := svc.resolveOptions(opts)
	if err != nil {
		return "", errors.Trace(err)
	}
	ro.Baggage = actorBaggage(ctx)
	return svc.engine.Create(ctx, workflowURL, initialState, ro)
}

/*
Snapshot returns the current outcome of a flow without waiting: its status, and what goes with it. A completed, failed or
cancelled flow has its final state, with the error or the reason. An interrupted flow has its state at the interrupt and
the payload of the interrupt. A running flow has no state yet, and a terminated one has only the reason. An unknown key
is a 404.
*/
func (svc *Service) Snapshot(ctx context.Context, flowKey string) (outcome *workflow.FlowOutcome, err error) { // MARKER: Snapshot
	return svc.engine.Snapshot(ctx, flowKey)
}

/*
Fingerprint returns the status of a flow, and a short opaque hash that changes when the status does, when a step of the
flow or of its nested subgraphs is created or updated, or when the flow starts to be terminated or cancelled. Use it to
poll a flow for progress, and read Snapshot or History only when the hash differs from the last one.
*/
func (svc *Service) Fingerprint(ctx context.Context, flowKey string) (fingerprint string, status string, err error) { // MARKER: Fingerprint
	return svc.engine.Fingerprint(ctx, flowKey)
}

/*
Resume continues an interrupted flow, delivering resumeData to the task that called flow.Interrupt, which then runs again
from the top. The data is not written to the state of the flow. If more than one interrupt is pending, each call resolves
one, the one that Snapshot reports. The flowKey must be that of the root flow, even if the interrupt is in a subgraph. A
flow that is not interrupted, or that is being terminated, is a 409.

An integer of 2^53 or more in resumeData is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
func (svc *Service) Resume(ctx context.Context, flowKey string, resumeData any) (err error) { // MARKER: Resume
	return svc.engine.Resume(ctx, flowKey, resumeData)
}

/*
Cancel gracefully stops a flow. It returns once the request is recorded, not when the flow stops: use Await for that. A
task already running finishes, and each step that would start after the call receives the cancellation on its onError
transition instead, so the workflow can react. A step that is sleeping, backing off or interrupted is woken to receive
it. A flow whose last step is running completes.

If the steps have no onError transition, the flow ends cancelled, or failed if another of its steps failed. A workflow
that handles the cancellation may carry on, and cancelling it again does nothing: use Terminate to stop it. Cancelling a
closed flow does nothing either. The flowKey must be that of the root flow, and not of a subgraph.
*/
func (svc *Service) Cancel(ctx context.Context, flowKey string, reason string) (err error) { // MARKER: Cancel
	return svc.engine.Cancel(ctx, flowKey, reason)
}

/*
Fork creates a new, self-contained running flow that re-executes the given step of a closed flow, and continues from
there. Use it to recover a flow that failed. Each field in the optional stateOverrides replaces that field of the step's
state, and a null deletes it. The original flow is never modified. The fork point may be any recorded step, including one
inside a subgraph. The fork holds only what re-executing the step needs, so its history starts there, and the earlier
steps stay in the original. A flow that is not closed is a 409.

A fork from a step inside a fan-out branch keeps the other branches as the original ended them, so one that failed is
still lost. To run all the branches again, fork at the step that fans out.

The fork runs as the actor of the original flow, whoever calls Fork. An option that is left unset, or nil opts, keeps that
of the original, except that DeleteOnCompletion is never kept, and that another FairnessKey takes the default FairnessWeight
unless one is set.

An integer of 2^53 or more in stateOverrides is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
func (svc *Service) Fork(ctx context.Context, stepKey string, stateOverrides any, opts *workflow.FlowOptions) (newFlowKey string, err error) { // MARKER: Fork
	ro, err := svc.resolveOptions(opts)
	if err != nil {
		return "", errors.Trace(err)
	}
	return svc.engine.Fork(ctx, stepKey, stateOverrides, ro)
}

/*
History returns the steps of a flow in order, with their status, timing and errors, and those of its subgraphs nested in
the steps that called them. The state, changes and interrupt payload of the steps are left out: call Step for those.
*/
func (svc *Service) History(ctx context.Context, flowKey string) (steps []foremanapi.FlowStep, err error) { // MARKER: History
	return svc.engine.History(ctx, flowKey)
}

/*
Step returns one execution step with its data, which History omits: the state that its task received, the changes that it
made and the payload of its interrupt. It leaves out when the step started and the subgraph that it called, which only
History returns.
*/
func (svc *Service) Step(ctx context.Context, stepKey string) (step *foremanapi.FlowStep, err error) { // MARKER: Step
	return svc.engine.Step(ctx, stepKey)
}

/*
ListOpen lists the open (running or interrupted) flows matching the query, most recently updated first. Query.Limit is
required, and there is no pagination. Query.FromTime and Query.ToTime optionally bound when the status of a flow last
changed. A flow that closes leaves this list at once for ListRecentlyClosed.
*/
func (svc *Service) ListOpen(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) { // MARKER: ListOpen
	return svc.engine.ListOpen(ctx, query)
}

/*
ListClosed lists the archived closed (completed, failed, terminated or cancelled) flows matching the query, most recently
archived first. A flow is archived about a minute after it closes, and is in ListRecentlyClosed until then. Query.Limit,
Query.FromTime and Query.ToTime are required, and there is no pagination. The times bound when a flow was archived, and
may reach at most 31 days of the archive.
*/
func (svc *Service) ListClosed(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) { // MARKER: ListClosed
	return svc.engine.ListClosed(ctx, query)
}

/*
Delete removes a closed flow and its subgraphs. An open flow is a 409: Terminate it first. A flow that is being
terminated is removed once it closes. The flowKey must be that of the root flow, and not of a subgraph.
*/
func (svc *Service) Delete(ctx context.Context, flowKey string) (err error) { // MARKER: Delete
	return svc.engine.Delete(ctx, flowKey)
}

/*
Purge removes the closed flows that ListClosed lists for the query, and their subgraphs, oldest archived first.
Query.Limit, Query.FromTime and Query.ToTime are required, and Limit caps the flows removed per call. Call it until done
is true. Open flows are never touched, nor are flows that closed but are not archived yet. Use Purge to remove specific
flows, and PurgeBefore to remove whole days.
*/
func (svc *Service) Purge(ctx context.Context, query foremanapi.Query) (removed int, done bool, err error) { // MARKER: Purge
	return svc.engine.Purge(ctx, query)
}

/*
PurgeBefore drops the archive's records of every UTC day before the one containing the given time, on every shard,
whatever the retention. A time after today is a 400. Open flows, and closed ones that are not archived yet, are not
affected.
*/
func (svc *Service) PurgeBefore(ctx context.Context, before time.Time) (err error) { // MARKER: PurgeBefore
	return svc.engine.PurgeBefore(ctx, before)
}

/*
ShardInfo returns the health of every database shard: whether it answers, and how fast. A shard that does not answer is
returned with its error, and does not fail the call.
*/
func (svc *Service) ShardInfo(ctx context.Context) (shards []foremanapi.ShardSummary, err error) { // MARKER: ShardInfo
	return svc.engine.ShardInfo(ctx)
}

/*
Await blocks until the flow stops, that is, until it closes or is interrupted, then returns the outcome. An interrupted
flow that is being terminated or cancelled has not stopped yet. If the time budget of the request runs out first, Await
fails with a 408 and the flow keeps running: call Await again to keep waiting.
*/
func (svc *Service) Await(ctx context.Context, flowKey string) (outcome *workflow.FlowOutcome, err error) { // MARKER: Await
	return svc.engine.Await(ctx, flowKey)
}

// pollBudgetFraction is the share of the request's remaining time budget that Poll spends awaiting the flow,
// leaving the rest as headroom to return the running outcome before the caller's own deadline fires.
const pollBudgetFraction = 4.0 / 5.0

/*
Poll returns a flow's current outcome, waiting for it to stop for up to 80% of the request's time budget. Unlike Await,
running out of time is not an error: a flow that has not stopped returns its outcome so far (Outcome.Stopped() is false),
so a caller bridging an open-ended flow to a bounded request can answer within its budget and re-poll immediately.
*/
func (svc *Service) Poll(ctx context.Context, flowKey string) (outcome *workflow.FlowOutcome, err error) { // MARKER: Poll
	if deadline, ok := ctx.Deadline(); ok {
		window := time.Duration(float64(time.Until(deadline)) * pollBudgetFraction)
		if window > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, window)
			defer cancel()
		}
	}
	return svc.engine.Poll(ctx, flowKey)
}

/*
Run creates a new flow, starts it, and blocks until it stops. Returns the outcome, which is that of a closed flow or of
an interrupted one. A workflow that fails is not an error of Run: check the status of the outcome. The flow's tasks run as
the caller's actor, or with no actor if the caller has none.

Run is a convenience for tests and for short flows. If the time budget of the request runs out first, Run fails with a 408
and the flow keeps running, with no key by which to await or cancel it, and running it again starts a second flow. In
production, use Create, keep the key that it returns, and wait for the flow with Await.

An integer of 2^53 or more in initialState is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
func (svc *Service) Run(ctx context.Context, workflowURL string, initialState any, opts *workflow.FlowOptions) (outcome *workflow.FlowOutcome, err error) { // MARKER: Run
	ro, err := svc.resolveOptions(opts)
	if err != nil {
		return nil, errors.Trace(err)
	}
	ro.Baggage = actorBaggage(ctx)
	// engine.Run returns the new flow's key first; the foreman's Run endpoint does not expose it (callers
	// needing the key use Create+Await, since Create now auto-runs), so discard it here.
	_, outcome, err = svc.engine.Run(ctx, workflowURL, initialState, ro)
	return outcome, err
}

/*
Continue creates a new running flow from the completed root flow that flowKey names, starting from its final state with
additional state folded in through the graph's reducers. Use it for the next turn of a conversation. Continuing one flow
twice makes two flows, so a caller keeping a chain continues the key the last Continue returned. A flow that is not
completed, or that is about to be deleted, such as for its DeleteOnCompletion option, is a 409.

The new flow runs as the actor of the flow that it continues, whoever calls Continue. An option that is left unset, or nil
opts, keeps that of the flow that it continues, except that DeleteOnCompletion is never kept, and that another FairnessKey
takes the default FairnessWeight unless one is set.

An integer of 2^53 or more in additionalState is rounded, even if it comes from an int64 field. Pass an ID that can be
that large as a string.
*/
func (svc *Service) Continue(ctx context.Context, flowKey string, additionalState any, opts *workflow.FlowOptions) (newFlowKey string, err error) { // MARKER: Continue
	ro, err := svc.resolveOptions(opts)
	if err != nil {
		return "", errors.Trace(err)
	}
	return svc.engine.Continue(ctx, flowKey, additionalState, ro)
}

/*
Terminate forcefully and unconditionally stops a running or interrupted flow and its subgraph hierarchy, taking no
onError transition. It returns once the request is recorded, not when the flow stops: use Await for that. Until then,
the outcome reports Terminating. A terminated flow has no final state.

A task already running is not told, and what it does outside the flow stands. Terminating a closed flow does nothing. The
flowKey must be that of the root flow, and not of a subgraph. Prefer Cancel if the workflow should get to clean up.
*/
func (svc *Service) Terminate(ctx context.Context, flowKey string, reason string) (err error) { // MARKER: Terminate
	return svc.engine.Terminate(ctx, flowKey, reason)
}

/*
ListRecentlyClosed lists the closed (completed, failed, terminated or cancelled) flows not archived yet matching the
query, most recently closed first. A flow is listed here from when it closes until it is archived, about a minute later,
and then in ListClosed. To combine the two lists, call ListRecentlyClosed and then ListClosed, and drop duplicates by
FlowKey. A flow that is deleted without archiving is never in ListClosed. Query.Limit is required, and there is no
pagination. Query.FromTime and Query.ToTime optionally bound when a flow closed.
*/
func (svc *Service) ListRecentlyClosed(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) { // MARKER: ListRecentlyClosed
	return svc.engine.ListRecentlyClosed(ctx, query)
}

/*
Summary returns the summary of one flow by its key, as the lists return it, whether open or closed, archived or not. An
unknown key is a 404.
*/
func (svc *Service) Summary(ctx context.Context, flowKey string) (summary *foremanapi.FlowSummary, err error) { // MARKER: Summary
	return svc.engine.Summary(ctx, flowKey)
}
