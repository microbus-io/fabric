package agentstudio

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/control/controlapi"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/openapi"
	"github.com/microbus-io/fabric/pub"

	"github.com/microbus-io/fabric/connector"

	bespa "github.com/microbus-io/bespa"
	"github.com/microbus-io/bespa/chart"
	"github.com/microbus-io/bespa/mermaid"
	"github.com/microbus-io/bespa/table"
	"github.com/microbus-io/bespa/widget"

	"github.com/microbus-io/fabric/devservices/agentstudio/agentstudioapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ *workflow.FlowOutcome
	_ agentstudioapi.Client
)

// wf is the widget factory used to construct page widgets. It combines the
// default bespa factories with the optional mermaid and chart factories.
var wf = struct {
	bespa.DefaultFactory
	mermaid.MermaidFactory
	chart.ChartFactory
}{}

// listLimit is the maximum number of flows fetched per page from the foreman.
// Pagination within the table is done in-memory by the bespa Table widget.
const listLimit = 500

/*
Service implements the agentstudio.dev microservice, a developer console for running workflows and inspecting their flows.
It starts only in the LOCAL and TESTING deployments.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("agentstudio runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

// navBar returns the navigation menu shared by every agentstudio page. It
// implements NavAreaMarker via MainMenu, so the enclosing Page auto-slots it
// into the navigation area regardless of insertion order. Each modality
// (rail / drawer / strip) gets a freshly built set of NavTargets per the
// bespa pattern - widgets are stateful and should not be shared across
// modalities. Icon names are Material Symbols ligatures.
func (svc *Service) navBar(r *http.Request) widget.Widget {
	url := func(path string) string {
		return svc.ExternalizeURL(r.Context(), path)
	}
	rail := wf.NavRail().AddTop(
		wf.NavTarget("Workflows", url("/workflows")).WithIcon("flowchart"),
		wf.NavTarget("Flows", url("/flows")).WithIcon("automation"),
		wf.NavTarget("Dashboard", url("/dashboard")).WithIcon("dashboard"),
	)
	drawer := wf.NavDrawer().AddTop(
		wf.NavTarget("Workflows", url("/workflows")).WithIcon("flowchart"),
		wf.NavTarget("Flows", url("/flows")).WithIcon("automation"),
		wf.NavTarget("Dashboard", url("/dashboard")).WithIcon("dashboard"),
	)
	strip := wf.NavStrip().AddTop(
		wf.NavTarget("Agent studio", url("/flows")).WithIcon("home"),
	)
	return wf.MainMenu().
		WithRail(rail).
		WithVertical(drawer).
		WithHorizontal(strip)
}

/*
ListWorkflows renders an HTML page with the workflows of the microservices that are running, other than those whose
required claims the user does not satisfy.
*/
func (svc *Service) ListWorkflows(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: ListWorkflows
	type wfRow struct {
		host string
		name string
		url  string
		desc string
	}
	var rows []wfRow
	for resp := range controlapi.NewMulticastClient(svc).ForHost("all").OpenAPI(r.Context()) {
		doc, status, callErr := resp.Get()
		if callErr != nil {
			svc.LogWarn(r.Context(), "OpenAPI fetch failed for one peer", "error", callErr)
			continue
		}
		if status != 0 && status != http.StatusOK {
			continue
		}
		if doc == nil {
			continue
		}
		host := doc.Info.Title
		for path, methods := range doc.Paths {
			for _, op := range methods {
				if op == nil || op.XFeatureType != openapi.FeatureWorkflow {
					continue
				}
				desc := op.Description
				if desc == "" {
					desc = op.Summary
				}
				rows = append(rows, wfRow{
					host: host,
					name: op.XName,
					url:  "https:/" + path,
					desc: desc,
				})
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].host != rows[j].host {
			return rows[i].host < rows[j].host
		}
		return rows[i].name < rows[j].name
	})

	tbl := wf.Table().
		WithDefaultPageRows(r, 50).
		Add(
			wf.Col("nwx", 28, "left").Add("Workflow"),
			wf.Col("wx", 40, "left").Add("Description"),
		)
	tbl.WithTotalRows(r, len(rows))
	from, to := tbl.DisplayRange(r)
	for _, row := range rows[from:to] {
		detailHref := svc.ExternalizeURL(r.Context(), "/workflows/"+strings.TrimPrefix(row.url, "https://"))
		tbl.Add(wf.Row().Add(
			wf.Collection(
				wf.Link(detailHref).Add(row.name),
				wf.HTMLUnsafe("<br>"),
				wf.TextStyle(row.host).WithColorDeemphasized(),
			),
			wf.Text(row.desc),
		))
	}

	page := wf.Page().Add(
		wf.AppBar("Workflows"),
		svc.navBar(r),
		wf.Toolbar().AddRight(wf.Paginator()),
		tbl,
		wf.Toolbar().AddLeft(wf.PageSizer()),
	)
	return page.Draw(w, r)
}

// fetchGraph loads the graph of a workflow from the microservice that hosts it. It is nil if the response has none.
func (svc *Service) fetchGraph(ctx context.Context, workflowURL string) (graph *workflow.Graph, err error) {
	res, err := svc.Request(ctx, pub.Method("GET"), pub.URL(workflowURL), pub.GrantURL("GET https://*:0/{path...}"))
	if err != nil {
		return nil, errors.Trace(err)
	}
	var wrapper struct {
		Graph *workflow.Graph `json:"graph"`
	}
	err = json.UnmarshalRead(res.Body, &wrapper)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return wrapper.Graph, nil
}

/*
WorkflowDetail renders an HTML page with the graph of a workflow, from which the workflow can be run. The path argument
is the URL of the workflow without its https:// prefix.
*/
func (svc *Service) WorkflowDetail(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: WorkflowDetail
	raw := r.PathValue("workflowURL")
	if raw == "" {
		return errors.New("workflowURL is required", http.StatusBadRequest)
	}
	workflowURL := "https://" + raw

	graph, err := svc.fetchGraph(r.Context(), workflowURL)
	if err != nil {
		return errors.Trace(err)
	}

	overview := wf.Form().Add(
		wf.Field().AddLeft("URL").AddRight(wf.Text(workflowURL)),
	)
	if graph != nil {
		if name := graph.Name(); name != "" {
			overview.Add(wf.Field().AddLeft("Name").AddRight(wf.Text(name)))
		}
		if entry := graph.EntryPoint(); entry != "" {
			overview.Add(wf.Field().AddLeft("Entry point").AddRight(wf.Text(entry)))
		}
	}

	var flowchartBody any = wf.Text("(graph unavailable)")
	if graph != nil {
		mmd := workflow.NewGraphRenderer(graph).
			WithPrimaryColors(mermaid.PrimaryContainer, mermaid.OnPrimaryContainer).
			WithSecondaryColors(mermaid.SecondaryContainer, mermaid.OnSecondaryContainer).
			WithLinks("task").
			Render()
		flowchartBody = wf.Mermaid(mmd).WithZoomPan(true).WithHeight("calc(100vh - 120px)")
	}

	if !wf.StateOf(r).Has("workflowTab") {
		wf.StateOf(r).Set("workflowTab", "flowchart")
	}
	tabLabels := wf.TabSwitcher().WithName("workflowTab").AddLeft(
		wf.TabLabel("overview").Add("Overview"),
		wf.TabLabel("flowchart").Add("Flowchart"),
	)
	tabBodies := wf.TabSwitcher().WithName("workflowTab").AddLeft(
		wf.TabBody("overview").Add(overview),
		wf.TabBody("flowchart").Add(flowchartBody),
	)

	taskName := wf.StateOf(r).Get("task")
	embedURL := ""
	if taskName != "" {
		q := url.Values{
			"workflow": {workflowURL},
			"task":     {taskName},
			"_back":    {"^?task="},
		}
		embedURL = "/task-detail?" + q.Encode()
	}
	taskPanel := wf.SidePanel("task").WithWidth("420px").Add(
		embedPage(r, embedURL, svc.TaskDetail),
	)

	runEmbedURL := ""
	if wf.StateOf(r).Get("run") != "" {
		q := url.Values{
			"workflow": {workflowURL},
			"_back":    {"^?run="},
		}
		runEmbedURL = "/run-workflow?" + q.Encode()
	}
	runModal := wf.Modal("run").WithMinHeight("").Add(
		embedPage(r, runEmbedURL, svc.RunWorkflow),
	)

	appBar := wf.AppBar(workflowURL).AddBottom(tabLabels)
	appBar.AddRight(
		wf.ButtonText("run").WithHref("?run=1").Add(wf.Icon("play_arrow"), "Run"),
	)

	page := wf.Page().Add(
		appBar,
		svc.navBar(r),
		tabBodies,
		taskPanel,
		runModal,
	)
	return page.Draw(w, r)
}

/*
TaskDetail renders an HTML page with the URL and description of a task of a workflow. The workflow argument is the URL of
the workflow, and the task argument is the name of the task in its graph.
*/
func (svc *Service) TaskDetail(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: TaskDetail
	workflowURL := r.URL.Query().Get("workflow")
	taskName := r.URL.Query().Get("task")
	if workflowURL == "" || taskName == "" {
		return errors.New("workflow and task are required", http.StatusBadRequest)
	}

	graph, err := svc.fetchGraph(r.Context(), workflowURL)
	if err != nil {
		return errors.Trace(err)
	}

	form := wf.Form()
	var taskURL string
	if graph != nil {
		taskURL = graph.URLOf(taskName)
	}
	if taskURL == "" || taskURL == workflow.End {
		form.Add(wf.Field().AddLeft("Status").AddRight(wf.Text("(task not registered on the graph)")))
	} else {
		form.Add(wf.Field().AddLeft("URL").AddRight(wf.Text(taskURL)))
		// Resolve description via the hosting microservice's :888/openapi.json.
		rest := strings.TrimPrefix(taskURL, "https://")
		host, _, _ := strings.Cut(rest, "/")
		host, _, _ = strings.Cut(host, ":")
		doc, status, fetchErr := controlapi.NewClient(svc).ForHost(host).OpenAPI(r.Context())
		if fetchErr == nil && (status == 0 || status == http.StatusOK) && doc != nil {
			docPath := "/" + rest
			for _, op := range doc.Paths[docPath] {
				if op == nil {
					continue
				}
				if op.Summary != "" {
					form.Add(wf.Field().AddLeft("Summary").AddRight(wf.Text(op.Summary)))
				}
				if op.Description != "" {
					form.Add(wf.Field().AddLeft("Description").AddRight(wf.Markdown(op.Description)))
				}
				break
			}
		}
	}

	page := wf.Page().Add(
		wf.AppBar(taskName),
		form,
	)
	return page.Draw(w, r)
}

/*
Dashboard renders an HTML page with charts of the flows of the last 8 or 24 hours: their statuses, their errors, and
how often and how long their tasks ran.
*/
func (svc *Service) Dashboard(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Dashboard
	window := dashboardWindow(wf.StateOf(r).Get("window"))

	now := time.Now()
	flows, err := foremanapi.NewClient(svc).ListOpen(r.Context(), foremanapi.Query{
		FromTime: now.Add(-window),
		Limit:    dashboardFlowsLimit,
	})
	if err != nil {
		return errors.Trace(err)
	}
	closed, err := svc.listClosedFlows(r.Context(), foremanapi.Query{
		FromTime: now.Add(-window),
		ToTime:   now,
		Limit:    dashboardFlowsLimit,
	})
	if err != nil {
		return errors.Trace(err)
	}
	flows = append(flows, closed...)

	// A page that leaves flows out says so
	sampled := len(flows)-len(closed) >= dashboardFlowsLimit || len(closed) >= dashboardFlowsLimit ||
		len(flows) > dashboardHistoryLimit

	// Bound the History fan-out so a busy environment doesn't blow up the page. The flows that went wrong come first, for
	// the chart of the errors.
	var histFlows, others []foremanapi.FlowSummary
	for _, f := range flows {
		if isErrorStatus(f.Status) {
			histFlows = append(histFlows, f)
		} else {
			others = append(others, f)
		}
	}
	histFlows = append(histFlows, others...)
	if len(histFlows) > dashboardHistoryLimit {
		histFlows = histFlows[:dashboardHistoryLimit]
	}
	histories := make([][]foremanapi.FlowStep, len(histFlows))
	jobs := make([]func(ctx context.Context) error, len(histFlows))
	for i := range histFlows {
		fk := histFlows[i].FlowKey
		jobs[i] = func(ctx context.Context) error {
			steps, herr := foremanapi.NewClient(svc).History(ctx, fk)
			if herr == nil {
				histories[i] = steps
			}
			return nil
		}
	}
	if len(jobs) > 0 {
		_ = svc.Parallel(r.Context(), jobs...)
	}

	windowDropdown := wf.Dropdown("window", windowKey(window)).WithAutoSubmit(true).WithRequired(true).
		AddOption("8h", "Last 8 hours").
		AddOption("24h", "Last 24 hours")

	statusChart := buildStatusTimelineChart(flows, window)
	errorChart := buildErrorTimelineChart(flows, histFlows, histories, window)
	heatmapChart := buildTaskHeatmapChart(histories, window)
	boxplotChart := buildTaskBoxplotChart(histories)

	page := wf.Page().Add(
		wf.AppBar("Dashboard"),
		svc.navBar(r),
		wf.Toolbar().AddLeft(windowDropdown).RedrawIfChanged(r, "window"),
		wf.TextStyle(fmt.Sprintf("Showing a sample: %d flows, and the tasks of %d of them", len(flows), len(histFlows))).
			WithColorDeemphasized().HideIf(!sampled).RedrawIfChanged(r, "window"),
		wf.Splitter(1, 1).
			AddToCol(0, statusChart).
			AddToCol(1, errorChart).
			RedrawIfChanged(r, "window"),
		heatmapChart.RedrawIfChanged(r, "window"),
		boxplotChart.RedrawIfChanged(r, "window"),
	)
	return page.Draw(w, r)
}

/*
ListFlows renders an HTML page with two tabs of flows: the open flows, and the flows closed within a window of 8 hours
to 30 days. Each tab lists at most 500 flows. The workflow argument limits both to the flows of one workflow URL.
*/
func (svc *Service) ListFlows(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: ListFlows
	tab := wf.StateOf(r).Get("flows")
	var openBody, closedBody any
	if tab == "closed" {
		closedBody, err = svc.closedFlowsBody(r)
	} else {
		openBody, err = svc.openFlowsBody(r)
	}
	if err != nil {
		return errors.Trace(err)
	}
	tabs := wf.TabSwitcher().WithName("flows").WithDynamic(true).AddLeft(
		wf.TabLabel("open").Add("Open"),
		wf.TabLabel("closed").Add("Closed"),
		wf.TabBody("open").Add(openBody),
		wf.TabBody("closed").Add(closedBody),
	)
	page := wf.Page().Add(
		wf.AppBar("Flows"),
		svc.navBar(r),
		tabs,
	)
	return page.Draw(w, r)
}

// openFlowsBody renders the Open tab of the flows page: the running and interrupted flows.
func (svc *Service) openFlowsBody(r *http.Request) (any, error) {
	statusFilter := wf.StateOf(r).Get("status")
	if statusFilter != workflow.StatusRunning && statusFilter != workflow.StatusInterrupted {
		statusFilter = ""
	}
	statusDropdown := wf.Dropdown("status", statusFilter).WithAutoSubmit(true).
		AddOption("", "All statuses").
		AddOption(workflow.StatusRunning, workflow.StatusRunning).
		AddOption(workflow.StatusInterrupted, workflow.StatusInterrupted)

	tbl := flowsTable(r, "Updated")
	flows, err := foremanapi.NewClient(svc).ListOpen(r.Context(), foremanapi.Query{
		WorkflowURL: strings.TrimSpace(r.URL.Query().Get("workflow")),
		Status:      statusFilter,
		Search:      strings.TrimSpace(tbl.Query(r)),
		Limit:       listLimit,
	})
	if err != nil {
		return nil, errors.Trace(err)
	}
	svc.addFlowRows(r, tbl, flows, func(f foremanapi.FlowSummary) time.Time { return f.UpdatedAt })
	return wf.Collection(
		wf.Toolbar().
			AddLeft(wf.QuickSearch(), statusDropdown).
			AddRight(wf.Paginator()).
			RedrawIfChanged(r, "status"),
		tbl.RedrawIfChanged(r, "status"),
		wf.Toolbar().AddLeft(wf.PageSizer()).RedrawIfChanged(r, "status"),
	), nil
}

// closedFlowsBody renders the Closed tab of the flows page: the flows closed within the selected window.
func (svc *Service) closedFlowsBody(r *http.Request) (any, error) {
	statusFilter := wf.StateOf(r).Get("status")
	if !workflow.IsTerminalStatus(statusFilter) {
		statusFilter = ""
	}
	statusDropdown := wf.Dropdown("status", statusFilter).WithAutoSubmit(true).
		AddOption("", "All statuses").
		AddOption(workflow.StatusCompleted, workflow.StatusCompleted).
		AddOption(workflow.StatusFailed, workflow.StatusFailed).
		AddOption(workflow.StatusTerminated, workflow.StatusTerminated).
		AddOption(workflow.StatusCancelled, workflow.StatusCancelled)

	windowKey := wf.StateOf(r).Get("window")
	window, ok := closedFlowsWindows[windowKey]
	if !ok {
		windowKey = "24h"
		window = closedFlowsWindows[windowKey]
	}
	windowDropdown := wf.Dropdown("window", windowKey).WithAutoSubmit(true).WithRequired(true).
		AddOption("8h", "Last 8 hours").
		AddOption("24h", "Last 24 hours").
		AddOption("7d", "Last 7 days").
		AddOption("30d", "Last 30 days")

	tbl := flowsTable(r, "Closed")
	now := time.Now()
	flows, err := svc.listClosedFlows(r.Context(), foremanapi.Query{
		WorkflowURL: strings.TrimSpace(r.URL.Query().Get("workflow")),
		Status:      statusFilter,
		Search:      strings.TrimSpace(tbl.Query(r)),
		FromTime:    now.Add(-window),
		ToTime:      now,
		Limit:       listLimit,
	})
	if err != nil {
		return nil, errors.Trace(err)
	}
	svc.addFlowRows(r, tbl, flows, func(f foremanapi.FlowSummary) time.Time { return f.UpdatedAt })
	return wf.Collection(
		wf.Toolbar().
			AddLeft(wf.QuickSearch(), statusDropdown, windowDropdown).
			AddRight(wf.Paginator()).
			RedrawIfChanged(r, "status", "window"),
		tbl.RedrawIfChanged(r, "status", "window"),
		wf.Toolbar().AddLeft(wf.PageSizer()).RedrawIfChanged(r, "status", "window"),
	), nil
}

// listClosedFlows lists the closed flows matching the query, those not archived yet first and then the archived ones,
// at most query.Limit of them. The window bounds when a recently closed flow closed and when an archived one was
// archived.
func (svc *Service) listClosedFlows(ctx context.Context, query foremanapi.Query) ([]foremanapi.FlowSummary, error) {
	// Recently closed first, so that a flow archived between the two calls is in both rather than in neither
	flows, err := foremanapi.NewClient(svc).ListRecentlyClosed(ctx, query)
	if err != nil {
		return nil, errors.Trace(err)
	}
	archived, err := foremanapi.NewClient(svc).ListClosed(ctx, query)
	if err != nil {
		return nil, errors.Trace(err)
	}
	seen := make(map[string]bool, len(flows))
	for _, f := range flows {
		seen[f.FlowKey] = true
	}
	for _, f := range archived {
		if !seen[f.FlowKey] {
			flows = append(flows, f)
		}
	}
	if len(flows) > query.Limit {
		flows = flows[:query.Limit]
	}
	return flows, nil
}

// rootStatus returns the status of the root of the tree the flow belongs to, given the flow's summary, or fallback
// if the root cannot be read. Fork takes a step anywhere in a tree, but only once its root is closed.
func (svc *Service) rootStatus(ctx context.Context, summary *foremanapi.FlowSummary, fallback string) string {
	if summary == nil {
		return fallback
	}
	if !summary.Subgraph || summary.RootFlowKey == "" || summary.RootFlowKey == summary.FlowKey {
		return summary.Status
	}
	root, err := foremanapi.NewClient(svc).Summary(ctx, summary.RootFlowKey)
	if err != nil || root == nil {
		return fallback
	}
	return root.Status
}

// closedFlowsWindows are the windows the Closed tab of the flows page offers, keyed by their dropdown value.
var closedFlowsWindows = map[string]time.Duration{
	"8h":  8 * time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
}

// flowsTable returns an empty table of flows whose first column shows the time labeled timeLabel.
func flowsTable(r *http.Request, timeLabel string) *table.TableWidget {
	return wf.Table().
		WithDefaultPageRows(r, 25).
		Add(
			wf.Col("wx", 14, "left").Add(timeLabel),
			wf.Col("n", 8, "left").Add(timeLabel),
			wf.Col("nwx", 28, "left").Add("Flow"),
			wf.Col("wx", 22, "left").Add("Status"),
			wf.Col("nwx", 10, "right").Add("Duration"),
			wf.Col("x", 22, "left").Add("Error / stop reason"),
		)
}

// addFlowRows adds the displayed page of flows to tbl, showing the time that at returns in the first column.
func (svc *Service) addFlowRows(
	r *http.Request, tbl *table.TableWidget, flows []foremanapi.FlowSummary, at func(foremanapi.FlowSummary) time.Time,
) {
	tbl.WithTotalRows(r, len(flows))
	from, to := tbl.DisplayRange(r)
	for _, f := range flows[from:to] {
		href := svc.ExternalizeURL(r.Context(), "/flows/"+url.PathEscape(f.FlowKey))
		errCell := f.Error
		if errCell == "" {
			errCell = f.TerminateReason
		}
		if errCell == "" {
			errCell = f.CancelReason
		}
		tbl.Add(wf.Row().Add(
			wf.DateTime(at(f).Local()),
			wf.DateOrTime(at(f).Local()),
			wf.Collection(
				wf.Link(href).Add(wf.QuickSearchUnderliner(f.FlowKey)),
				wf.HTMLUnsafe("<br>"),
				wf.TextStyle(f.WorkflowName).WithColorDeemphasized(),
			),
			statusChip(f.Status),
			wf.Duration(flowDuration(f)),
			wf.QuickSearchUnderliner(utils.TruncateString(errCell, 80)),
		))
	}
}

/*
FlowDetail renders an HTML page with the details, DAG diagram, step log, input and output of a flow, and updates it while
the flow is open. The page has the actions that apply to the flow: resume, cancel, terminate, continue or fork.
*/
func (svc *Service) FlowDetail(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: FlowDetail
	flowKey := r.PathValue("flowKey")
	if flowKey == "" {
		return errors.New("flowKey is required", http.StatusBadRequest)
	}

	var failedAction string
	if wf.StateOf(r).Get("cancel") != "" {
		err := foremanapi.NewClient(svc).Cancel(r.Context(), flowKey, "cancelled from agentstudio")
		if err != nil {
			svc.LogWarn(r.Context(), "Cancel failed", "flowKey", flowKey, "error", err)
			failedAction = "Cancel failed: " + err.Error()
		}
		wf.StateOf(r).Del("cancel")
	}
	if wf.StateOf(r).Get("terminate") != "" {
		err := foremanapi.NewClient(svc).Terminate(r.Context(), flowKey, "terminated from agentstudio")
		if err != nil {
			svc.LogWarn(r.Context(), "Terminate failed", "flowKey", flowKey, "error", err)
			failedAction = "Terminate failed: " + err.Error()
		}
		wf.StateOf(r).Del("terminate")
	}

	// Capture the poll baseline before reading the snapshot/history that render the
	// graph, so `since` can never be newer than the rendered state.
	initialToken, _, _ := foremanapi.NewClient(svc).Fingerprint(r.Context(), flowKey)

	outcome, err := foremanapi.NewClient(svc).Snapshot(r.Context(), flowKey)
	if err != nil {
		return errors.Trace(err)
	}
	steps, err := foremanapi.NewClient(svc).History(r.Context(), flowKey)
	if err != nil {
		return errors.Trace(err)
	}
	// Cancel, Terminate and Continue take the root's key and refuse a subgraph child's
	var rootFlowKey string
	summary, err := foremanapi.NewClient(svc).Summary(r.Context(), flowKey)
	if err != nil && errors.StatusCode(err) != http.StatusNotFound {
		return errors.Trace(err)
	}
	if err != nil {
		summary = nil
	}
	if summary != nil && summary.Subgraph {
		rootFlowKey = summary.RootFlowKey
	}
	subgraph := rootFlowKey != ""

	var createdAt, startedAt, updatedAt time.Time
	if len(steps) > 0 {
		createdAt = steps[0].CreatedAt
		// StartedAt of the entry step is when this attempt actually began dispatching.
		// Falls back to CreatedAt for steps that never started.
		if steps[0].HasStarted() && !steps[0].StartedAt.IsZero() {
			startedAt = steps[0].StartedAt
		} else {
			startedAt = steps[0].CreatedAt
		}
		updatedAt = steps[len(steps)-1].UpdatedAt
	}
	stepCount := countSteps(steps)

	overview := wf.Form().Add(
		wf.Field().AddLeft("Flow key").AddRight(wf.Text(flowKey)),
		wf.Field().AddLeft("Status").AddRight(statusChip(statusOf(outcome))),
	)
	if stopping := stoppingOf(outcome); stopping != "" {
		overview.Add(wf.Field().AddLeft("Stopping").AddRight(wf.Text(stopping)))
	}
	if subgraph {
		rootHref := svc.ExternalizeURL(r.Context(), "/flows/"+url.PathEscape(rootFlowKey))
		overview.Add(wf.Field().AddLeft("Root flow").AddRight(wf.Link(rootHref).Add(rootFlowKey)))
	}
	if errStr := errorOf(outcome); errStr != "" {
		overview.Add(wf.Field().AddLeft("Error").AddRight(wf.Text(errStr)))
	}
	if reason := stopReasonOf(outcome); reason != "" {
		overview.Add(wf.Field().AddLeft("Reason").AddRight(wf.Text(reason)))
	}
	overview.Add(
		wf.Field().AddLeft("Steps").AddRight(wf.Text(fmt.Sprintf("%d", stepCount))),
		wf.Field().AddLeft("Created").AddRight(wf.DateTime(createdAt.Local())),
		wf.Field().AddLeft("Duration").AddRight(wf.Duration(updatedAt.Sub(startedAt))),
	)
	overview.RedrawIfChanged(r, "flowrefresh")

	mmd := workflow.NewFlowRenderer(steps).
		WithPrimaryColors(mermaid.PrimaryContainer, mermaid.OnPrimaryContainer).
		WithSecondaryColors(mermaid.SecondaryContainer, mermaid.OnSecondaryContainer).
		WithErrorColors(mermaid.ErrorContainer, mermaid.OnErrorContainer).
		WithAttentionColors(mermaid.TertiaryContainer, mermaid.OnTertiaryContainer).
		WithLinks("step").
		Render()
	mmdWidget := wf.Mermaid(mmd).WithZoomPan(true).WithHeight("calc(100vh - 120px)").RedrawIfChanged(r, "flowrefresh")
	// Seed flowstopped so a flow opened in a terminal state renders the bar
	// already hidden: Tag.When(false) emits a stable empty placeholder, no
	// polling kicks off, no first-poll flicker.
	if !isLiveStatus(statusOf(outcome)) {
		wf.StateOf(r).Set("flowstopped", "1")
	}
	pollURL := svc.ExternalizeURL(r.Context(), "/poll-flow") +
		"?flow=" + url.QueryEscape(flowKey) +
		"&since=" + url.QueryEscape(initialToken)
	progressBar := wf.Progress().
		WithMax(1).
		WithValue(-1).
		WithRefreshURL(pollURL).
		WithRefreshInterval(250*time.Millisecond).
		WithWidth("100%").
		HideIfEq(r, "flowstopped", "1").
		RedrawIfChanged(r, "flowstopped")

	// Input/Output tabs need the first and last step's state, which History
	// intentionally omits. Fetch via foreman.Step (one or two extra round
	// trips). The tabs are drawn also without a state, since a live update can
	// replace only what the page already has. A live update that cannot read the
	// state leaves the one on the page.
	inputForm, outputForm := stateUnavailable(), stateUnavailable()
	if len(steps) > 0 {
		firstStep, err := foremanapi.NewClient(svc).Step(r.Context(), steps[0].StepKey)
		if err == nil && firstStep != nil {
			inputForm = renderStateForm(r, "expFlowIn", stateMap(firstStep.State), nil).RedrawIfChanged(r, "flowrefresh")
		}
		lastKey := steps[len(steps)-1].StepKey
		lastStep := firstStep
		if lastKey != steps[0].StepKey {
			lastStep, err = foremanapi.NewClient(svc).Step(r.Context(), lastKey)
			if err != nil {
				lastStep = nil
			}
		}
		if lastStep != nil {
			output := outputMap(lastStep.State, lastStep.Changes)
			outputForm = renderStateForm(r, "expFlowOut", output, nil).RedrawIfChanged(r, "flowrefresh")
		}
	}

	logTbl := wf.Table().
		WithName("log").
		WithDefaultPageRows(r, 50).
		Add(
			wf.Col("nwx", 8, "right").Add("T+"),
			wf.Col("nwx", 10, "left").Add("Status"),
			wf.Col("nwx", 28, "left").Add("Task"),
			wf.Col("x", 24, "left").Add("Error"),
		).
		RedrawIfChanged(r, "flowrefresh")
	flat := flattenSteps(steps, 0)
	var origin time.Time
	if len(steps) > 0 {
		origin = steps[0].CreatedAt
	}
	logTbl.WithTotalRows(r, len(flat))
	from, to := logTbl.DisplayRange(r)
	for _, fs := range flat[from:to] {
		taskCell := wf.Link("?step=" + fs.step.StepKey).Add(strings.Repeat("\u00a0\u00a0\u00a0\u00a0", fs.depth) + fs.step.TaskName)
		logTbl.Add(wf.Row().Add(
			formatDelta(fs.step.UpdatedAt, origin),
			statusChip(fs.step.Status),
			taskCell,
			utils.TruncateString(fs.step.Error, 80),
		))
	}

	// Seed the flow-tab state so the labels switcher (no WithSelected) and the
	// bodies switcher agree on the initial render. Default to the DAG tab.
	if !wf.StateOf(r).Has("flowTab") {
		wf.StateOf(r).Set("flowTab", "dag")
	}
	tabLabels := wf.TabSwitcher().WithName("flowTab").AddLeft(
		wf.TabLabel("overview").Add("Overview"),
		wf.TabLabel("dag").Add("DAG"),
		wf.TabLabel("log").Add("Log"),
		wf.TabLabel("input").Add("Input"),
		wf.TabLabel("output").Add("Output"),
	)
	tabBodies := wf.TabSwitcher().WithName("flowTab").AddLeft(
		wf.TabBody("overview").Add(overview),
		wf.TabBody("dag").Add(mmdWidget, progressBar),
		wf.TabBody("log").Add(
			logTbl,
			wf.Toolbar().
				AddLeft(wf.Paginator().ForTable("log")).
				AddRight(wf.PageSizer().ForTable("log")).
				RedrawIfChanged(r, "flowrefresh"),
		),
		wf.TabBody("input").Add(inputForm),
		wf.TabBody("output").Add(outputForm),
	)

	stepKey := wf.StateOf(r).Get("step")
	embedURL := ""
	if stepKey != "" {
		q := url.Values{
			"_back": {"^?step="},
			"flow":  {flowKey},
		}
		embedURL = "/steps/" + url.PathEscape(stepKey) + "?" + q.Encode()
	}
	stepModal := wf.SidePanel("step").WithWidth("420px").Add(
		embedPage(r, embedURL, func(w http.ResponseWriter, r *http.Request) error {
			r.SetPathValue("stepKey", stepKey)
			return svc.StepDetail(w, r)
		}),
	)

	continueEmbedURL := ""
	if wf.StateOf(r).Get("continue") != "" {
		q := url.Values{
			"flow":  {flowKey},
			"_back": {"^?continue="},
		}
		continueEmbedURL = "/continue-flow?" + q.Encode()
	}
	continueModal := wf.Modal("continue").WithMinHeight("").Add(
		embedPage(r, continueEmbedURL, svc.ContinueFlow),
	)

	resumeEmbedURL := ""
	if wf.StateOf(r).Get("resume") != "" {
		q := url.Values{
			"flow":  {flowKey},
			"_back": {"^?resume="},
		}
		resumeEmbedURL = "/resume-flow?" + q.Encode()
	}
	resumeModal := wf.Modal("resume").WithMinHeight("").Add(
		embedPage(r, resumeEmbedURL, svc.ResumeFlow),
	)

	// The flow-level fork re-runs the whole flow as a new self-contained flow by
	// forking from its entry step (the original is immutable). The DAG's per-step
	// fork affordance handles forking from any later step.
	forkEmbedURL := ""
	if wf.StateOf(r).Get("fork") != "" && len(steps) > 0 {
		q := url.Values{
			"step":  {steps[0].StepKey},
			"flow":  {flowKey},
			"_back": {"^?fork="},
		}
		forkEmbedURL = "/fork-from-step?" + q.Encode()
	}
	forkModal := wf.Modal("fork").WithMinHeight("").Add(
		embedPage(r, forkEmbedURL, svc.ForkFromStep),
	)

	// Render every status-dependent button unconditionally and gate visibility
	// with HideIf so each button keeps a stable data-id across renders. With
	// RedrawIfChanged(r, "flowrefresh") the poll-driven page navigation swaps
	// just the buttons whose visibility flipped, not the whole appbar.
	currentStatus := statusOf(outcome)
	open := isLiveStatus(currentStatus)
	// A flow asked to stop stays open until its tree has drained, and takes no second request
	terminating := outcome != nil && outcome.Terminating
	cancelling := outcome != nil && outcome.Cancelling
	// Fork needs the root closed, which a subgraph child's own status does not tell
	forkable := isForkableStatus(currentStatus)
	if subgraph {
		forkable = isForkableStatus(svc.rootStatus(r.Context(), summary, ""))
	}
	appBar := wf.AppBar("Flow " + flowKey).AddBottom(tabLabels)
	appBar.AddRight(wf.ButtonText("resume").
		WithHref("?resume=1").
		Add(wf.Icon("play_arrow"), "Resume").
		HideIf(currentStatus != workflow.StatusInterrupted || terminating).
		RedrawIfChanged(r, "flowrefresh"))
	appBar.AddRight(wf.ButtonText("cancel").
		WithHref("?cancel=1").
		Add(wf.Icon("cancel"), "Cancel").
		HideIf(subgraph || !open || terminating || cancelling).
		RedrawIfChanged(r, "flowrefresh"))
	appBar.AddRight(wf.ButtonText("terminate").
		WithHref("?terminate=1").
		Add(wf.Icon("stop_circle"), "Terminate").
		HideIf(subgraph || !open || terminating).
		RedrawIfChanged(r, "flowrefresh"))
	appBar.AddRight(wf.ButtonText("continue").
		WithHref("?continue=1").
		WithDisabled(subgraph || currentStatus != workflow.StatusCompleted).
		Add(wf.Icon("play_arrow"), "Continue").
		HideIf(open).
		RedrawIfChanged(r, "flowrefresh"))
	appBar.AddRight(wf.ButtonText("fork").
		WithHref("?fork=1").
		Add(wf.Icon("fork_right"), "Fork").
		HideIf(!forkable).
		RedrawIfChanged(r, "flowrefresh"))

	page := wf.Page().Add(
		appBar,
		svc.navBar(r),
		wf.Snackbar().Add(failedAction).HideIf(failedAction == "").RedrawIf(failedAction != ""),
		tabBodies,
		stepModal,
		continueModal,
		resumeModal,
		forkModal,
	)
	return page.Draw(w, r)
}

/*
StepDetail renders an HTML page with the details of one execution step, such as its input, output and error. The page
shows the duration and the subgraph of the step, and offers to fork the flow, only if the flow argument names its flow.
*/
func (svc *Service) StepDetail(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: StepDetail
	stepKey := r.PathValue("stepKey")
	if stepKey == "" {
		return errors.New("stepKey is required", http.StatusBadRequest)
	}
	step, err := foremanapi.NewClient(svc).Step(r.Context(), stepKey)
	if err != nil {
		return errors.Trace(err)
	}
	// Only History tells when the step started and which subgraph it called
	parentFlowKey := strings.TrimSpace(r.URL.Query().Get("flow"))
	if parentFlowKey != "" {
		steps, err := foremanapi.NewClient(svc).History(r.Context(), parentFlowKey)
		if err == nil {
			recorded := findStep(steps, stepKey)
			if recorded != nil {
				step.StartedAt = recorded.StartedAt
				step.SubgraphKey = recorded.SubgraphKey
				step.SubgraphName = recorded.SubgraphName
			}
		}
	}

	// Overview tab: high-level metadata. Errors render inline under Status; the
	// Interrupt payload still gets its own tab because it is a structured map.
	overview := wf.Form().Add(
		wf.Field().AddLeft("Step key").AddRight(wf.Text(step.StepKey)),
		wf.Field().AddLeft("Status").AddRight(statusChip(step.Status)),
	)
	if step.Error != "" {
		overview.Add(wf.Field().AddLeft("Error").AddRight(wf.Text(step.Error)))
	}
	overview.Add(
		wf.Field().AddLeft("Depth").AddRight(wf.Text(fmt.Sprintf("%d", step.StepDepth))),
		wf.Field().AddLeft("Created").AddRight(wf.DateTime(step.CreatedAt.Local())),
	)
	if step.Attempt > 0 {
		overview.Add(wf.Field().AddLeft("Attempt").AddRight(wf.Text(fmt.Sprintf("%d", step.Attempt))))
	}
	if step.InterruptName != "" {
		overview.Add(wf.Field().AddLeft("Interrupt").AddRight(wf.Text(step.InterruptName)))
	}
	if step.HasStarted() && !step.StartedAt.IsZero() && !step.UpdatedAt.IsZero() {
		overview.Add(wf.Field().AddLeft("Duration").AddRight(
			wf.Text(strings.TrimPrefix(formatDelta(step.UpdatedAt, step.StartedAt), "+")),
		))
	}

	// Input tab: state snapshot as the task saw it on entry. One row per key.
	inputForm := renderStateForm(r, "expIn", stateMap(step.State), nil)

	// Output tab: the state after the step, less the keys it deleted. Keys carried over from the input render
	// dimmed. Only shown when the step has produced at least one change or reached a status where its output is
	// meaningful.
	showOutput := step.Changes.Len() > 0 || workflow.IsTerminalStatus(step.Status) || step.Status == workflow.StatusInterrupted
	var outputForm any
	if showOutput {
		outputForm = renderStateForm(r, "expOut", outputMap(step.State, step.Changes), func(k string) bool {
			return !step.Changes.Has(k)
		})
	}

	defaultTab := "input"
	if showOutput {
		defaultTab = "output"
	}

	var interruptForm any
	if stepInterrupt := stateMap(step.InterruptPayload); len(stepInterrupt) > 0 {
		interruptForm = renderStateForm(r, "expIntr", stepInterrupt, nil)
	}

	// A step that called a subgraph names the child flow; its outcome is what the subgraph returned
	var subgraphForm any
	if step.SubgraphKey != "" {
		name := step.SubgraphName
		if name == "" {
			name = step.SubgraphKey
		}
		href := svc.ExternalizeURL(r.Context(), "/flows/"+url.PathEscape(step.SubgraphKey))
		childOutcome, err := foremanapi.NewClient(svc).Snapshot(r.Context(), step.SubgraphKey)
		if err != nil {
			subgraphForm = wf.Collection(wf.Link(href).Add(name), wf.HTMLUnsafe("<br>"), wf.Text(err.Error()))
		} else {
			subgraphForm = wf.Collection(
				statusChip(childOutcome.Status), " ", wf.Link(href).Add(name),
				renderStateForm(r, "expSub", stateMap(childOutcome.State), nil),
			)
		}
	}

	// The labels switcher and the bodies switcher each pick the "first added"
	// when the state variable is unset, which makes them disagree on the
	// initial render. Seed the state to defaultTab so both render the same
	// selected tab on the first paint.
	if !wf.StateOf(r).Has("stepTab") {
		wf.StateOf(r).Set("stepTab", defaultTab)
	}
	tabLabels := wf.TabSwitcher().WithName("stepTab").AddLeft(
		wf.TabLabel("overview").Add("Overview"),
		wf.TabLabel("input").Add("Input"),
	)
	tabBodies := wf.TabSwitcher().WithName("stepTab").AddLeft(
		wf.TabBody("overview").Add(overview),
		wf.TabBody("input").Add(inputForm),
	)
	if showOutput {
		tabLabels.AddLeft(wf.TabLabel("output").Add("Output"))
		tabBodies.AddLeft(wf.TabBody("output").Add(outputForm))
	}
	if interruptForm != nil {
		tabLabels.AddLeft(wf.TabLabel("interrupt").Add("Interrupt"))
		tabBodies.AddLeft(wf.TabBody("interrupt").Add(interruptForm))
	}
	if subgraphForm != nil {
		tabLabels.AddLeft(wf.TabLabel("subgraph").Add("Subgraph"))
		tabBodies.AddLeft(wf.TabBody("subgraph").Add(subgraphForm))
	}

	// Fork takes any step of a tree, but only once the tree's root is closed: a step's own status does not tell
	forkable := false
	if parentFlowKey != "" && isForkableStatus(step.Status) {
		summary, err := foremanapi.NewClient(svc).Summary(r.Context(), parentFlowKey)
		if err == nil {
			forkable = isForkableStatus(svc.rootStatus(r.Context(), summary, ""))
		}
	}
	appBar := wf.AppBar(step.TaskName).AddBottom(tabLabels)
	if forkable {
		appBar.AddRight(wf.ButtonText("fork").
			WithHref("?fork=1").
			Add(wf.Icon("fork_right"), "Fork"))
	}

	forkEmbedURL := ""
	if wf.StateOf(r).Get("fork") != "" {
		q := url.Values{
			"step":  {stepKey},
			"flow":  {parentFlowKey},
			"_back": {"^?fork="},
		}
		forkEmbedURL = "/fork-from-step?" + q.Encode()
	}
	forkModal := wf.Modal("fork").WithMinHeight("").Add(
		embedPage(r, forkEmbedURL, svc.ForkFromStep),
	)

	page := wf.Page().Add(
		appBar,
		tabBodies,
		forkModal,
	)
	return page.Draw(w, r)
}

/*
Assets serves the CSS and JavaScript of the pages, at /bespa/ of the HTTP ingress.
*/
func (svc *Service) Assets(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Assets
	widget.AssetRegistry.ServeHTTP(w, r)
	return nil
}

/*
RunWorkflow renders a form that runs the workflow whose URL is in the workflow argument, with an initial state in JSON or
YAML, and then redirects to the page of the new flow.
*/
func (svc *Service) RunWorkflow(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: RunWorkflow
	workflowURL := strings.TrimSpace(wf.StateOf(r).Get("workflow"))
	if workflowURL == "" {
		return errors.New("workflow is required", http.StatusBadRequest)
	}
	return drawStateForm(w, r, stateForm{
		title:  "Run workflow",
		label:  "Initial state",
		button: "Run",
		opener: "run",
		commit: func(state any) (string, error) {
			return foremanapi.NewClient(svc).Create(r.Context(), workflowURL, state, nil)
		},
	})
}

/*
ContinueFlow renders a form that continues the completed flow whose key is in the flow argument, with additional state in
JSON or YAML, and then redirects to the page of the new flow.
*/
func (svc *Service) ContinueFlow(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: ContinueFlow
	flowKey := strings.TrimSpace(wf.StateOf(r).Get("flow"))
	if flowKey == "" {
		return errors.New("flow is required", http.StatusBadRequest)
	}
	return drawStateForm(w, r, stateForm{
		title:  "Continue flow",
		label:  "Additional state",
		button: "Continue",
		opener: "continue",
		commit: func(state any) (string, error) {
			return foremanapi.NewClient(svc).Continue(r.Context(), flowKey, state, nil)
		},
	})
}

/*
PollFlow tells the page of FlowDetail when to redraw. It responds in JSON as soon as the flow in the flow argument differs
from the fingerprint in the since argument or is closed, or after about 15 seconds.
*/
func (svc *Service) PollFlow(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: PollFlow
	flowKey := strings.TrimSpace(r.URL.Query().Get("flow"))
	if flowKey == "" {
		return errors.New("flow is required", http.StatusBadRequest)
	}
	since := strings.TrimSpace(r.URL.Query().Get("since"))

	deadline := time.Now().Add(pollFlowMaxWait)
	var (
		token string
		stop  bool
	)
	for {
		fp, status, err := foremanapi.NewClient(svc).Fingerprint(r.Context(), flowKey)
		if err == nil {
			token = fp
			stop = !isLiveStatus(status)
		} else {
			// Go on polling through an outage of the foreman, and stop if it does not know the flow
			token = since
			stop = errors.StatusCode(err) == http.StatusNotFound && errors.FaultCode(err) == ""
		}
		if token != since || stop || time.Now().After(deadline) {
			break
		}
		select {
		case <-time.After(pollFlowTick):
		case <-r.Context().Done():
			return nil
		}
	}

	value := -1
	if stop {
		value = 0
	}
	resp := struct {
		Value  int    `json:"value"`
		Stop   bool   `json:"stop"`
		Action string `json:"action,omitempty"`
	}{
		Value: value,
		Stop:  stop,
	}
	parts := []string{}
	if token != since {
		parts = append(parts, "flowrefresh="+url.QueryEscape(token))
	}
	if stop {
		parts = append(parts, "flowstopped=1")
	}
	if len(parts) > 0 {
		resp.Action = "?" + strings.Join(parts, "&")
	}
	body, err := json.Marshal(resp)
	if err != nil {
		return errors.Trace(err)
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(body)
	return errors.Trace(err)
}

const (
	pollFlowMaxWait = 15 * time.Second
	pollFlowTick    = 1 * time.Second
)

/*
ForkFromStep renders a form that forks a closed flow from the step whose key is in the step argument, with optional state
overrides in JSON or YAML, and then redirects to the page of the new flow.
*/
func (svc *Service) ForkFromStep(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: ForkFromStep
	stepKey := strings.TrimSpace(wf.StateOf(r).Get("step"))
	if stepKey == "" {
		return errors.New("step is required", http.StatusBadRequest)
	}
	return drawStateForm(w, r, stateForm{
		title:  "Fork from step",
		label:  "State overrides",
		button: "Fork",
		opener: "fork",
		commit: func(state any) (string, error) {
			return foremanapi.NewClient(svc).Fork(r.Context(), stepKey, state, nil)
		},
	})
}

/*
ResumeFlow renders a form that answers one of the interrupts that the flow whose key is in the flow argument waits on, with
a resume payload in JSON or YAML, and then redirects to the page of the flow. The interrupts of its subgraphs are among
them.
*/
func (svc *Service) ResumeFlow(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: ResumeFlow
	flowKey := strings.TrimSpace(wf.StateOf(r).Get("flow"))
	if flowKey == "" {
		return errors.New("flow is required", http.StatusBadRequest)
	}
	interrupts, err := foremanapi.NewClient(svc).Interrupts(r.Context(), flowKey)
	if err != nil {
		return errors.Trace(err)
	}
	// The value of an option is the key of the flow that asks and the name of the interrupt, which cannot contain a |
	value := ""
	if len(interrupts) > 0 {
		value = interrupts[0].FlowKey + "|" + interrupts[0].Name
	}
	dropdown := wf.Dropdown("interrupt", value).WithRequired(true)
	submitted := dropdown.Value(r)
	fields := []any{wf.Field().AddLeft("Interrupt").AddRight(dropdown)}
	if submitted == "" {
		fields = []any{wf.Field().AddLeft("Interrupt").AddRight(wf.Text("The flow waits on nothing"))}
	}
	listed := false
	for _, in := range interrupts {
		value := in.FlowKey + "|" + in.Name
		listed = listed || value == submitted
		dropdown.AddOption(value, in.TaskName+" - "+in.Name)
		if in.Payload.Len() == 0 {
			continue
		}
		payload, err := json.Marshal(in.Payload, json.Deterministic(true))
		if err != nil {
			return errors.Trace(err)
		}
		style := func(s string) any { return wf.Text(s) }
		fields = append(fields, stateField(r, stateKeyFor("expPayload", value), "Payload of "+in.Name, string(payload), style))
	}
	if !listed && submitted != "" {
		// Answered since the form was drawn. The foreman refuses a second answer, and the form shows why.
		_, name, _ := strings.Cut(submitted, "|")
		dropdown.AddOption(submitted, name)
	}
	return drawStateForm(w, r, stateForm{
		title:  "Resume flow",
		label:  "Resume payload",
		button: "Resume",
		opener: "resume",
		fields: fields,
		commit: func(state any) (string, error) {
			askingFlowKey, name, ok := strings.Cut(submitted, "|")
			if !ok {
				return "", errors.New("there is no interrupt to answer", http.StatusConflict)
			}
			return flowKey, foremanapi.NewClient(svc).Resume(r.Context(), askingFlowKey, name, state)
		},
	})
}
