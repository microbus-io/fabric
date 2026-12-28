package foreman

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json/jsontext"
	"fmt"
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

The foreman orchestrates agentic workflow execution. It is a thin Microbus adapter over an embedded
dwarf workflow engine: the engine owns all orchestration logic (scheduling, execution, fan-out/fan-in,
transitions, retries, subgraphs), while this microservice translates bus endpoints to engine calls and injects
bus-flavored implementations of the engine's Host interface.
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

// OnStartup is called when the microservice is started up. It builds the dwarf engine from the current
// config, injects this microservice as the engine's Host plus the connector's observability providers, and
// starts it against the configured shards.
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

// OnShutdown is called when the microservice is shut down. It shuts down the engine within the deadline of ctx: the
// engine takes no new work, cancels the calls to tasks still running at 80% of the time to the deadline, hands their
// steps back to run again later, and closes its database connections.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	if svc.engine != nil {
		err = svc.engine.Shutdown(ctx)
		svc.engine = nil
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
	var claims map[string]jsontext.Value // Raw, so that a large number keeps its digits
	frame.Of(ctx).ParseActor(&claims)
	if len(claims) == 0 {
		return nil
	}
	return claims
}

/*
Create creates a flow for a workflow and immediately runs it, returning the running flow's key. There is no separate
start step; for a deferred start, have the entry task call flow.Interrupt and Resume it when ready. The flow's tasks run
as the caller's actor, or with no actor if the caller has none.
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
Snapshot returns the current outcome of a flow.
*/
func (svc *Service) Snapshot(ctx context.Context, flowKey string) (outcome *workflow.FlowOutcome, err error) { // MARKER: Snapshot
	return svc.engine.Snapshot(ctx, flowKey)
}

/*
Fingerprint returns a short opaque hash that changes when the flow's status, its step count, or the time any of its
steps was last updated changes, across the flow and its nested subgraphs.
*/
func (svc *Service) Fingerprint(ctx context.Context, flowKey string) (fingerprint string, status string, err error) { // MARKER: Fingerprint
	return svc.engine.Fingerprint(ctx, flowKey)
}

/*
Resume continues an interrupted flow, delivering resumeData to the task that armed flow.Interrupt.
*/
func (svc *Service) Resume(ctx context.Context, flowKey string, resumeData any) (err error) { // MARKER: Resume
	return svc.engine.Resume(ctx, flowKey, resumeData)
}

/*
Cancel gracefully stops a flow. It returns once the request is recorded, not when the flow stops: use Await for that. A
task already running finishes, and each step that would start after the call receives the cancellation on its onError
transition instead, so the workflow can react. A step that is sleeping, backing off or interrupted is woken to receive
it. A flow whose last step is running completes.
*/
func (svc *Service) Cancel(ctx context.Context, flowKey string, reason string) (err error) { // MARKER: Cancel
	return svc.engine.Cancel(ctx, flowKey, reason)
}

/*
Fork creates a new, self-contained running flow that re-executes the given step of a closed flow, and continues from
there, with optional stateOverrides applied to the step's state. The original flow is never modified. The fork point may
be any recorded step, including one inside a subgraph. The fork holds only what re-executing the step needs, so its
history starts there, and the earlier steps stay in the original.

The fork runs as the actor of the original flow, whoever calls Fork. An option that is left unset, or nil opts, keeps that
of the original, except that DeleteOnCompletion is never kept, and that another FairnessKey takes the default FairnessWeight
unless one is set.
*/
func (svc *Service) Fork(ctx context.Context, stepKey string, stateOverrides any, opts *workflow.FlowOptions) (newFlowKey string, err error) { // MARKER: Fork
	ro, err := svc.resolveOptions(opts)
	if err != nil {
		return "", errors.Trace(err)
	}
	return svc.engine.Fork(ctx, stepKey, stateOverrides, ro)
}

/*
History returns the step-by-step execution history of a flow.
*/
func (svc *Service) History(ctx context.Context, flowKey string) (steps []foremanapi.FlowStep, err error) { // MARKER: History
	return svc.engine.History(ctx, flowKey)
}

/*
Step returns the full detail of one execution step, including the state, changes and interrupt payload that History
omits.
*/
func (svc *Service) Step(ctx context.Context, stepKey string) (step *foremanapi.FlowStep, err error) { // MARKER: Step
	return svc.engine.Step(ctx, stepKey)
}

/*
ListOpen lists the open (running or interrupted) flows matching the query, most recently updated first. Query.Limit is
required. Query.FromTime and Query.ToTime optionally bound when a flow was last updated. A flow that closes leaves this
list at once for ListRecentlyClosed.
*/
func (svc *Service) ListOpen(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) { // MARKER: ListOpen
	return svc.engine.ListOpen(ctx, query)
}

/*
ListClosed lists the closed (completed, failed, terminated or cancelled) flows matching the query, most recently
archived first. A flow is archived about a minute after it closes, and is in ListRecentlyClosed until then. Query.Limit,
Query.FromTime and Query.ToTime are required, and the window may reach at most 31 days of the archive.
*/
func (svc *Service) ListClosed(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) { // MARKER: ListClosed
	return svc.engine.ListClosed(ctx, query)
}

/*
Delete removes a closed flow and its subgraphs. An open flow is a 409: Terminate it first. A flow that is being
terminated is removed once it closes.
*/
func (svc *Service) Delete(ctx context.Context, flowKey string) (err error) { // MARKER: Delete
	return svc.engine.Delete(ctx, flowKey)
}

/*
Purge removes the closed flows that ListClosed lists for the query, and their subgraphs, oldest archived first.
Query.Limit, Query.FromTime and Query.ToTime are required, and Limit caps the flows removed per call. Call it until done
is true. Open flows are never touched.
*/
func (svc *Service) Purge(ctx context.Context, query foremanapi.Query) (removed int, done bool, err error) { // MARKER: Purge
	return svc.engine.Purge(ctx, query)
}

/*
PurgeBefore drops the archive's records of every UTC day before the one containing the given time, on every shard,
whatever the retention. A time after today is a 400.
*/
func (svc *Service) PurgeBefore(ctx context.Context, before time.Time) (err error) { // MARKER: PurgeBefore
	return svc.engine.PurgeBefore(ctx, before)
}

/*
ShardInfo returns per-shard health (latency, error) for every database shard.
*/
func (svc *Service) ShardInfo(ctx context.Context) (shards []foremanapi.ShardSummary, err error) { // MARKER: ShardInfo
	return svc.engine.ShardInfo(ctx)
}

/*
Await blocks until the flow stops, that is, until it closes or is interrupted, then returns the outcome. An interrupted
flow that is being terminated or cancelled has not stopped yet.
*/
func (svc *Service) Await(ctx context.Context, flowKey string) (outcome *workflow.FlowOutcome, err error) { // MARKER: Await
	return svc.engine.Await(ctx, flowKey)
}

// pollBudgetFraction is the share of the request's remaining time budget that Poll spends awaiting the flow,
// leaving the rest as headroom to return the running outcome before the caller's own deadline fires.
const pollBudgetFraction = 4.0 / 5.0

/*
Poll returns a flow's current outcome, waiting up to the request's time budget for it to stop. Unlike Await, a
timeout is not an error: a still-running flow returns a running outcome (Outcome.Stopped() is false) so a caller
bridging an open-ended flow to a bounded request can answer within its budget and re-poll immediately.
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
Run creates a new flow, starts it, and blocks until it stops. Returns the terminal outcome. The flow's tasks run as the
caller's actor, or with no actor if the caller has none.

Run is a convenience for tests and for short flows. If the time budget of the request runs out first, Run fails with a 408
and the flow keeps running, with no key by which to await or cancel it, and running it again starts a second flow. In
production, use Create, keep the key that it returns, and wait for the flow with Await.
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
additional state folded in through the graph's reducers. Continuing one flow twice makes two flows, so a caller keeping a
chain continues the key the last Continue returned. A flow that is not completed is a 409.

The new flow runs as the actor of the flow that it continues, whoever calls Continue. An option that is left unset, or nil
opts, keeps that of the flow that it continues, except that DeleteOnCompletion is never kept, and that another FairnessKey
takes the default FairnessWeight unless one is set.
*/
func (svc *Service) Continue(ctx context.Context, flowKey string, additionalState any, opts *workflow.FlowOptions) (newFlowKey string, err error) { // MARKER: Continue
	ro, err := svc.resolveOptions(opts)
	if err != nil {
		return "", errors.Trace(err)
	}
	return svc.engine.Continue(ctx, flowKey, additionalState, ro)
}

/*
HistoryMermaid renders an HTML page with a Mermaid diagram of the flow's execution history.
*/
func (svc *Service) HistoryMermaid(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: HistoryMermaid
	flowKey := r.URL.Query().Get("flowKey")
	if flowKey == "" {
		return errors.New("flowKey is required", http.StatusBadRequest)
	}

	steps, err := svc.engine.History(r.Context(), flowKey)
	if err != nil {
		return errors.Trace(err)
	}

	mmd := workflow.NewFlowRenderer(steps).WithLinks("step").Render()

	if r.URL.Query().Get("format") == "raw" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, mmd)
		return nil
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<title>Flow History - %s</title>
<script src="https://cdn.jsdelivr.net/npm/mermaid/dist/mermaid.min.js"></script>
<style>
body { font-family: sans-serif; margin: 2em; background: #fafafa; }
.mermaid { background: #fff; padding: 1em; border-radius: 8px; border: 1px solid #ddd; }
</style>
</head>
<body>
<pre class="mermaid">
%s
</pre>
<script>mermaid.initialize({startOnLoad:true, securityLevel:'loose'});</script>
</body>
</html>`, flowKey, mmd)
	return nil
}

/*
Terminate forcefully and unconditionally stops a running or interrupted flow and its subgraph hierarchy, taking no
onError transition. It returns once the request is recorded, not when the flow stops: use Await for that. Until then,
the outcome reports Terminating. A terminated flow has no final state.
*/
func (svc *Service) Terminate(ctx context.Context, flowKey string, reason string) (err error) { // MARKER: Terminate
	return svc.engine.Terminate(ctx, flowKey, reason)
}

/*
ListRecentlyClosed lists the closed (completed, failed, terminated or cancelled) flows not archived yet matching the
query, most recently closed first. A flow is listed here from when it closes until it is archived, about a minute later,
and then in ListClosed. To list every closed flow, call ListRecentlyClosed and then ListClosed, and drop duplicates by
FlowKey. Query.Limit is required. Query.FromTime and Query.ToTime optionally bound when a flow closed.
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
