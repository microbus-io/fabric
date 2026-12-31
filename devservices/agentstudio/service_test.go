package agentstudio

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/foreman"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/devservices/agentstudio/agentstudioapi"
)

var (
	_ context.Context
	_ io.Reader
	_ *http.Request
	_ *regexp.Regexp
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ httpx.BodyReader
	_ pub.Option
	_ sub.Option
	_ *errors.TracedError
	_ *workflow.Flow
	_ testarossa.Asserter
	_ agentstudioapi.Client
)

func TestAgentStudio_ListFlows(t *testing.T) { // MARKER: ListFlows
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foreman.NewService(),
		tester,
	)
	app.RunInTest(t)

	for _, query := range []string{"", "?flows=open&status=interrupted", "?flows=closed", "?flows=closed&window=30d&status=failed"} {
		t.Run("tab"+query, func(t *testing.T) {
			assert := testarossa.For(t)
			res, err := client.ListFlows(ctx, "GET", query, nil)
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
				body, _ := io.ReadAll(res.Body)
				assert.Contains(string(body), "Open")
				assert.Contains(string(body), "Closed")
			}
		})
	}
}

// webMethod is the signature of the client's methods for the pages.
type webMethod func(ctx context.Context, method string, relativeURL string, body any) (res *http.Response, err error)

// drawPage returns the HTML of a page.
func drawPage(t *testing.T, page webMethod, query string) string {
	t.Helper()
	res, err := page(t.Context(), "GET", query, nil)
	if !testarossa.For(t).NoError(err) {
		return ""
	}
	body, _ := io.ReadAll(res.Body)
	return string(body)
}

// submitForm posts the state to a form as the browser does, and returns either the elements to redraw or the location of
// the redirect.
func submitForm(t *testing.T, page webMethod, args url.Values, state string) string {
	t.Helper()
	form := url.Values{
		"_submit":  {"form"},
		"_changed": {"_submit,state"},
		"state":    {state},
	}
	for k, v := range args {
		form[k] = v
	}
	res, err := page(t.Context(), "POST", "", form)
	if !testarossa.For(t).NoError(err) {
		return ""
	}
	body, _ := io.ReadAll(res.Body)
	return string(body) + res.Header.Get("Location")
}

// replaced returns the elements of a partial redraw that show in the browser, which are only those whose data-id is
// already in the page.
func replaced(page string, redraw string) string {
	var sb strings.Builder
	for _, elem := range strings.Split(redraw, "\n<!-- ")[1:] {
		id, _, _ := strings.Cut(elem, " -->")
		if strings.Contains(page, `data-id="`+id+`"`) {
			sb.WriteString(elem)
		}
	}
	return sb.String()
}

func TestAgentStudio_OnlyInDevelopment(t *testing.T) {
	t.Parallel()

	for _, deployment := range []string{connector.PROD, connector.LAB} {
		t.Run(deployment, func(t *testing.T) {
			assert := testarossa.For(t)
			svc := NewService()
			svc.SetDeployment(deployment)
			assert.Error(svc.OnStartup(t.Context()))
		})
	}
}

func TestAgentStudio_FlowDetail(t *testing.T) { // MARKER: FlowDetail
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	newState := func(t *testing.T, pairs ...any) workflow.State {
		state, err := workflow.NewState(pairs...)
		testarossa.For(t).NoError(err)
		return state
	}
	foremanMock := foreman.NewMock()
	foremanMock.MockFingerprint(func(ctx context.Context, flowKey string) (fingerprint string, status string, err error) {
		return "token", workflow.StatusRunning, nil
	})
	foremanMock.MockSnapshot(func(ctx context.Context, flowKey string) (outcome *workflow.FlowOutcome, err error) {
		return &workflow.FlowOutcome{Status: workflow.StatusRunning}, nil
	})
	foremanMock.MockSummary(func(ctx context.Context, flowKey string) (summary *foremanapi.FlowSummary, err error) {
		return &foremanapi.FlowSummary{FlowKey: flowKey, RootFlowKey: flowKey, Status: workflow.StatusRunning}, nil
	})
	foremanMock.MockHistory(func(ctx context.Context, flowKey string) (steps []foremanapi.FlowStep, err error) {
		return []foremanapi.FlowStep{
			{StepKey: "s1", TaskName: "First", Status: workflow.StatusCompleted},
			{StepKey: "s2", TaskName: "Last", Status: workflow.StatusCompleted},
		}, nil
	})
	var stepsFail atomic.Bool
	foremanMock.MockStep(func(ctx context.Context, stepKey string) (step *foremanapi.FlowStep, err error) {
		if stepsFail.Load() {
			return nil, errors.New("shutting down", http.StatusServiceUnavailable)
		}
		switch stepKey {
		case "s1":
			return &foremanapi.FlowStep{
				StepKey: stepKey,
				State:   newState(t, "orderID", int64(1234567890123456789)),
			}, nil
		case "s2":
			return &foremanapi.FlowStep{
				StepKey: stepKey,
				State:   newState(t, "kept", "value-kept", "removed", "value-removed"),
				Changes: newState(t, "added", "value-added", "removed", nil),
			}, nil
		}
		return nil, errors.New("step not found", http.StatusNotFound)
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foremanMock,
		tester,
	)
	app.RunInTest(t)

	t.Run("input_and_output", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.FlowDetail, "?flowKey=f1")
		assert.Contains(page, "1234567890123456789")
		assert.Contains(page, "value-kept")
		assert.Contains(page, "value-added")
		assert.NotContains(page, "value-removed")
	})

	t.Run("live_update_redraws_all_tabs", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.FlowDetail, "?flowKey=f1")
		redraw := replaced(page, drawPage(t, client.FlowDetail, "?flowKey=f1&flowrefresh=token2&_changed=flowrefresh"))
		assert.Contains(redraw, "MermaidSource")
		assert.Contains(redraw, "Flow key")
		assert.Contains(redraw, "?step=s2")
		assert.Contains(redraw, "value-added")
	})

	t.Run("live_update_recovers_failed_state", func(t *testing.T) {
		assert := testarossa.For(t)

		stepsFail.Store(true)
		page := drawPage(t, client.FlowDetail, "?flowKey=f1")
		stepsFail.Store(false)
		assert.Contains(page, "The state is not available")
		assert.NotContains(page, "value-added")
		redraw := replaced(page, drawPage(t, client.FlowDetail, "?flowKey=f1&flowrefresh=token2&_changed=flowrefresh"))
		assert.Contains(redraw, "1234567890123456789")
		assert.Contains(redraw, "value-added")
	})

	t.Run("failed_live_update_keeps_state", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.FlowDetail, "?flowKey=f1")
		stepsFail.Store(true)
		redraw := replaced(page, drawPage(t, client.FlowDetail, "?flowKey=f1&flowrefresh=token2&_changed=flowrefresh"))
		stepsFail.Store(false)
		assert.Contains(redraw, "Flow key")
		assert.NotContains(redraw, "The state is not available")
	})

	t.Run("failed_action_is_reported", func(t *testing.T) {
		foremanMock.MockCancel(func(ctx context.Context, flowKey string, reason string) (err error) {
			return errors.New("cannot be cancelled now", http.StatusConflict)
		})
		foremanMock.MockTerminate(func(ctx context.Context, flowKey string, reason string) (err error) {
			return errors.New("cannot be terminated now", http.StatusConflict)
		})
		assert := testarossa.For(t)

		page := drawPage(t, client.FlowDetail, "?flowKey=f1")
		redraw := replaced(page, drawPage(t, client.FlowDetail, "?flowKey=f1&cancel=1&_changed=cancel"))
		assert.Contains(redraw, "cannot be cancelled now")
		redraw = replaced(page, drawPage(t, client.FlowDetail, "?flowKey=f1&terminate=1&_changed=terminate"))
		assert.Contains(redraw, "cannot be terminated now")
	})

	t.Run("failed_panel_says_why", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.Contains(drawPage(t, client.FlowDetail, "?flowKey=f1&step=s3"), "step not found")
	})
}

func TestAgentStudio_StepDetail(t *testing.T) { // MARKER: StepDetail
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	foremanMock := foreman.NewMock()
	foremanMock.MockStep(func(ctx context.Context, stepKey string) (step *foremanapi.FlowStep, err error) {
		state, _ := workflow.NewState("kept", "value-kept", "markup", "<script>alert(1)</script>")
		changes, _ := workflow.NewState("added", map[string]any{"id": int64(1234567890123456789)})
		payload, _ := workflow.NewState("question", "value-question")
		return &foremanapi.FlowStep{
			StepKey:          stepKey,
			TaskName:         "Ask",
			Status:           workflow.StatusInterrupted,
			State:            state,
			Changes:          changes,
			InterruptPayload: payload,
		}, nil
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foremanMock,
		tester,
	)
	app.RunInTest(t)

	t.Run("state", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.StepDetail, "?stepKey=s1")
		assert.Contains(page, "value-kept")
		assert.Contains(page, "1234567890123456789")
		assert.Contains(page, "value-question")
		assert.NotContains(page, "<script>alert(1)")
		assert.Contains(page, "&lt;script&gt;alert(1)")
	})
}

// newOrderWorkflow returns a microservice that serves the graph of a workflow of one task.
func newOrderWorkflow() *connector.Connector {
	return connector.New("order.agentstudio").Init(func(c *connector.Connector) error {
		c.Subscribe("OrderFlow", func(w http.ResponseWriter, r *http.Request) error {
			g := workflow.NewGraph("OrderFlow")
			g.SetURL("ShipOrder", "https://order.agentstudio:428/ship-order")
			g.AddTransition("ShipOrder", workflow.End)
			w.Header().Set("Content-Type", "application/json")
			return errors.Trace(json.MarshalWrite(w, map[string]any{"graph": g}))
		}, sub.At("GET", ":428/order-flow"), sub.Workflow(struct{}{}, struct{}{}), sub.Description("Fulfills an order"))
		c.Subscribe("ShipOrder", func(w http.ResponseWriter, r *http.Request) error {
			return nil
		}, sub.At("POST", ":428/ship-order"), sub.Task(struct{}{}, struct{}{}), sub.Description("Hands it to the carrier"))
		return nil
	})
}

func TestAgentStudio_ListWorkflows(t *testing.T) { // MARKER: ListWorkflows
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		newOrderWorkflow(),
		newOrderWorkflow(),
		tester,
	)
	app.RunInTest(t)

	t.Run("one_row_whatever_the_replicas", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.ListWorkflows, "")
		assert.Equal(1, strings.Count(page, `href="/agentstudio.dev/workflows/order.agentstudio:428/order-flow"`))
		assert.Contains(page, "Fulfills an order")
		assert.NotContains(page, "ShipOrder")
	})
}

func TestAgentStudio_WorkflowDetail(t *testing.T) { // MARKER: WorkflowDetail
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		newOrderWorkflow(),
		tester,
	)
	app.RunInTest(t)

	t.Run("graph", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.WorkflowDetail, "?workflowURL=order.agentstudio:428/order-flow")
		assert.Contains(page, "OrderFlow")
		assert.Contains(page, "?task=ShipOrder")
	})

	t.Run("task_panel", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.WorkflowDetail, "?workflowURL=order.agentstudio:428/order-flow&task=ShipOrder")
		assert.Contains(page, "Hands it to the carrier")
	})

	t.Run("no_such_workflow", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.WorkflowDetail(ctx, "GET", "?workflowURL=no.such.host:428/order-flow", nil)
		assert.Error(err)
	})
}

func TestAgentStudio_RunWorkflow(t *testing.T) { // MARKER: RunWorkflow
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	var created []any
	foremanMock := foreman.NewMock()
	foremanMock.MockCreate(func(ctx context.Context, workflowURL string, initialState any, opts *workflow.FlowOptions) (flowKey string, err error) {
		if workflowURL != "https://order.agentstudio:428/order-flow" {
			return "", errors.New("no such workflow", http.StatusNotFound)
		}
		created = append(created, initialState)
		return "f1", nil
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foremanMock,
		tester,
	)
	app.RunInTest(t)

	order := url.Values{"workflow": {"https://order.agentstudio:428/order-flow"}}
	formPage := drawPage(t, client.RunWorkflow, "?"+order.Encode())

	t.Run("json_and_yaml", func(t *testing.T) {
		assert := testarossa.For(t)

		created = nil
		for _, state := range []string{`{"customer":"alice"}`, "customer: alice", ""} {
			assert.Contains(submitForm(t, client.RunWorkflow, order, state), "/agentstudio.dev/flows/f1")
		}
		assert.Equal([]any{map[string]any{"customer": "alice"}, map[string]any{"customer": "alice"}, nil}, created)
	})

	t.Run("invalid_state_is_reported", func(t *testing.T) {
		assert := testarossa.For(t)

		created = nil
		assert.Contains(replaced(formPage, submitForm(t, client.RunWorkflow, order, "{: [")), "neither valid JSON")
		assert.Len(created, 0)
	})

	t.Run("refusal_is_reported", func(t *testing.T) {
		assert := testarossa.For(t)

		other := url.Values{"workflow": {"https://order.agentstudio:428/other"}}
		assert.Contains(replaced(formPage, submitForm(t, client.RunWorkflow, other, "")), "no such workflow")
	})
}

func TestAgentStudio_ContinueFlow(t *testing.T) { // MARKER: ContinueFlow
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	foremanMock := foreman.NewMock()
	foremanMock.MockContinue(func(ctx context.Context, flowKey string, additionalState any, opts *workflow.FlowOptions) (newFlowKey string, err error) {
		if flowKey != "f1" {
			return "", errors.New("refused by the foreman", http.StatusConflict)
		}
		testarossa.For(t).Equal(map[string]any{"answer": 42.0}, additionalState)
		return "f2", nil
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foremanMock,
		tester,
	)
	app.RunInTest(t)

	t.Run("accepted", func(t *testing.T) {
		assert := testarossa.For(t)

		res := submitForm(t, client.ContinueFlow, url.Values{"flow": {"f1"}}, `{"answer":42}`)
		assert.Contains(res, "/agentstudio.dev/flows/f2")
	})

	t.Run("refusal_is_reported", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.ContinueFlow, "?flow=other")
		res := submitForm(t, client.ContinueFlow, url.Values{"flow": {"other"}}, `{"answer":42}`)
		assert.Contains(replaced(page, res), "refused by the foreman")
	})
}

func TestAgentStudio_ResumeFlow(t *testing.T) { // MARKER: ResumeFlow
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	foremanMock := foreman.NewMock()
	foremanMock.MockInterrupts(func(ctx context.Context, flowKey string) (interrupts []foremanapi.Interrupt, err error) {
		if flowKey == "waits-on-nothing" {
			return nil, nil
		}
		payload, _ := workflow.NewState("question", "Ship it?")
		return []foremanapi.Interrupt{
			{FlowKey: flowKey, Name: "manager", TaskName: "AskManager", Payload: payload},
			{FlowKey: "child", Name: "director", TaskName: "AskDirector"},
		}, nil
	})
	foremanMock.MockResume(func(ctx context.Context, flowKey string, interruptName string, resumeData any) (err error) {
		if flowKey+"|"+interruptName != "f1|manager" && flowKey+"|"+interruptName != "child|director" {
			return errors.New("refused by the foreman", http.StatusConflict)
		}
		testarossa.For(t).Equal(map[string]any{"answer": 42.0}, resumeData)
		return nil
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foremanMock,
		tester,
	)
	app.RunInTest(t)

	t.Run("accepted", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.ResumeFlow, "?flow=f1")
		assert.Contains(page, "AskManager - manager")
		assert.Contains(page, "AskDirector - director")
		assert.Contains(page, "Ship it?")

		res := submitForm(t, client.ResumeFlow, url.Values{"flow": {"f1"}, "interrupt": {"f1|manager"}}, `{"answer":42}`)
		assert.Contains(res, "/agentstudio.dev/flows/f1")

		// The interrupt of a subgraph is answered by the key of the subgraph, and leads back to the page of the root
		res = submitForm(t, client.ResumeFlow, url.Values{"flow": {"f1"}, "interrupt": {"child|director"}}, `{"answer":42}`)
		assert.Contains(res, "/agentstudio.dev/flows/f1")
	})

	t.Run("nothing_to_answer", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.ResumeFlow, "?flow=waits-on-nothing")
		assert.Contains(page, "waits on nothing")
		res := submitForm(t, client.ResumeFlow, url.Values{"flow": {"waits-on-nothing"}}, `{"answer":42}`)
		assert.Contains(replaced(page, res), "no interrupt to answer")
	})

	t.Run("refusal_is_reported", func(t *testing.T) {
		assert := testarossa.For(t)

		// Answered by someone else since the page was drawn
		page := drawPage(t, client.ResumeFlow, "?flow=other")
		res := submitForm(t, client.ResumeFlow, url.Values{"flow": {"other"}, "interrupt": {"other|gone"}}, `{"answer":42}`)
		assert.Contains(replaced(page, res), "refused by the foreman")
	})
}

func TestAgentStudio_ForkFromStep(t *testing.T) { // MARKER: ForkFromStep
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	foremanMock := foreman.NewMock()
	foremanMock.MockFork(func(ctx context.Context, stepKey string, stateOverrides any, opts *workflow.FlowOptions) (newFlowKey string, err error) {
		if stepKey != "s1" {
			return "", errors.New("refused by the foreman", http.StatusConflict)
		}
		testarossa.For(t).Equal(map[string]any{"answer": 42.0}, stateOverrides)
		return "f2", nil
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foremanMock,
		tester,
	)
	app.RunInTest(t)

	t.Run("accepted", func(t *testing.T) {
		assert := testarossa.For(t)

		res := submitForm(t, client.ForkFromStep, url.Values{"step": {"s1"}}, `{"answer":42}`)
		assert.Contains(res, "/agentstudio.dev/flows/f2")
	})

	t.Run("refusal_is_reported", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.ForkFromStep, "?step=other")
		res := submitForm(t, client.ForkFromStep, url.Values{"step": {"other"}}, `{"answer":42}`)
		assert.Contains(replaced(page, res), "refused by the foreman")
	})
}

func TestAgentStudio_PollFlow(t *testing.T) { // MARKER: PollFlow
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	calls := 0
	foremanMock := foreman.NewMock()
	foremanMock.MockFingerprint(func(ctx context.Context, flowKey string) (fingerprint string, status string, err error) {
		calls++
		switch flowKey {
		case "running":
			return "token", workflow.StatusRunning, nil
		case "completed":
			return "token", workflow.StatusCompleted, nil
		case "unavailable-once":
			if calls == 1 {
				return "", "", errors.New("shutting down", http.StatusServiceUnavailable)
			}
			return "token", workflow.StatusRunning, nil
		}
		return "", "", errors.New("flow not found", http.StatusNotFound)
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foremanMock,
		tester,
	)
	app.RunInTest(t)

	poll := func(t *testing.T, query string) string {
		calls = 0
		res, err := client.PollFlow(ctx, query)
		if !testarossa.For(t).NoError(err) {
			return ""
		}
		body, _ := io.ReadAll(res.Body)
		return string(body)
	}

	t.Run("changed", func(t *testing.T) {
		assert := testarossa.For(t)
		assert.Equal(`{"value":-1,"stop":false,"action":"?flowrefresh=token"}`, poll(t, "?flow=running&since=old"))
	})

	t.Run("closed", func(t *testing.T) {
		assert := testarossa.For(t)
		assert.Equal(`{"value":0,"stop":true,"action":"?flowrefresh=token&flowstopped=1"}`, poll(t, "?flow=completed&since=old"))
	})

	t.Run("not_found", func(t *testing.T) {
		assert := testarossa.For(t)
		assert.Contains(poll(t, "?flow=deleted&since=old"), `"stop":true`)
	})

	t.Run("goes_on_after_an_outage", func(t *testing.T) {
		assert := testarossa.For(t)
		assert.Equal(`{"value":-1,"stop":false,"action":"?flowrefresh=token"}`, poll(t, "?flow=unavailable-once&since=old"))
	})
}

func TestAgentStudio_TaskDetail(t *testing.T) { // MARKER: TaskDetail
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		newOrderWorkflow(),
		tester,
	)
	app.RunInTest(t)

	t.Run("task", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.TaskDetail, "?workflow=https://order.agentstudio:428/order-flow&task=ShipOrder")
		assert.Contains(page, "https://order.agentstudio:428/ship-order")
		assert.Contains(page, "Hands it to the carrier")
	})

	t.Run("no_such_task", func(t *testing.T) {
		assert := testarossa.For(t)

		page := drawPage(t, client.TaskDetail, "?workflow=https://order.agentstudio:428/order-flow&task=Other")
		assert.Contains(page, "not registered")
	})
}

func TestAgentStudio_Dashboard(t *testing.T) { // MARKER: Dashboard
	t.Parallel()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	foremanMock := foreman.NewMock()
	foremanMock.MockListOpen(func(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) {
		return nil, nil
	})
	foremanMock.MockListRecentlyClosed(func(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) {
		return nil, nil
	})
	foremanMock.MockListClosed(func(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) {
		closed := time.Now().Add(-time.Hour)
		return []foremanapi.FlowSummary{{
			FlowKey:   "f1",
			Status:    workflow.StatusFailed,
			Error:     `no value for {{ customer }} in "greeting"`,
			CreatedAt: closed.Add(-time.Minute),
			UpdatedAt: closed,
		}}, nil
	})
	foremanMock.MockHistory(func(ctx context.Context, flowKey string) (steps []foremanapi.FlowStep, err error) {
		created := time.Now().Add(-2 * time.Hour)
		return []foremanapi.FlowStep{{
			StepKey:   "s1",
			TaskName:  "ReserveStock",
			Status:    workflow.StatusCompleted,
			CreatedAt: created,
			StartedAt: created.Add(time.Minute),
			UpdatedAt: created.Add(time.Minute + 1234*time.Millisecond),
		}}, nil
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		foremanMock,
		tester,
	)
	app.RunInTest(t)

	t.Run("error_text_is_shown_as_it_is", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.Contains(drawPage(t, client.Dashboard, ""), `no value for {{ customer }} in \"greeting\"`)
	})

	t.Run("sample", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.NotContains(drawPage(t, client.Dashboard, ""), "Showing a sample")

		foremanMock.MockListOpen(func(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) {
			return make([]foremanapi.FlowSummary, dashboardHistoryLimit), nil
		})
		defer foremanMock.MockListOpen(func(ctx context.Context, query foremanapi.Query) (flows []foremanapi.FlowSummary, err error) {
			return nil, nil
		})
		assert.Contains(drawPage(t, client.Dashboard, ""), "Showing a sample: 201 flows, and the tasks of 200 of them")
	})

	t.Run("duration_excludes_the_wait_to_start", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.Contains(drawPage(t, client.Dashboard, ""), "[1234,1234,1234,1234,1234]")
	})
}

// TestAgentStudio_ErrorTimeline checks that the chart of the errors has an event for each step that went wrong.
func TestAgentStudio_ErrorTimeline(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	at := time.Now().Add(-time.Hour)
	step := func(task string, status string, msg string, subHistory ...foremanapi.FlowStep) foremanapi.FlowStep {
		return foremanapi.FlowStep{TaskName: task, Status: status, Error: msg, UpdatedAt: at, SubHistory: subHistory}
	}
	flows := []foremanapi.FlowSummary{
		{FlowKey: "fanout", Status: workflow.StatusFailed, Error: "flow-error", UpdatedAt: at},
		{FlowKey: "subgraph", Status: workflow.StatusFailed, UpdatedAt: at},
		{FlowKey: "unread", Status: workflow.StatusCancelled, CancelReason: "reason-of-unread", UpdatedAt: at},
	}
	histories := [][]foremanapi.FlowStep{
		{
			step("Split", workflow.StatusCompleted, ""),
			step("BranchA", workflow.StatusFailed, "error-of-a"),
			step("BranchB", workflow.StatusFailed, "error-of-b"),
		},
		{
			step("CallsFailing", workflow.StatusFailed, "passed-on", step("Inner", workflow.StatusFailed, "error-of-inner")),
			step("CallsWorking", workflow.StatusFailed, "error-of-caller", step("Fine", workflow.StatusCompleted, "")),
		},
		nil,
	}
	var page strings.Builder
	err := buildErrorTimelineChart(flows, flows, histories, 8*time.Hour).Draw(&page, httptest.NewRequest("GET", "/", nil))
	assert.NoError(err)
	for _, shown := range []string{
		"BranchA - error-of-a", "BranchB - error-of-b", "Inner - error-of-inner", "CallsWorking - error-of-caller",
		"(no task) - reason-of-unread",
	} {
		assert.Contains(page.String(), shown)
	}
	for _, hidden := range []string{"flow-error", "passed-on", "Split", "Fine"} {
		assert.NotContains(page.String(), hidden)
	}
}

func TestAgentStudio_Assets(t *testing.T) { // MARKER: Assets
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("script_and_style", func(t *testing.T) {
		assert := testarossa.For(t)

		for path, contentType := range map[string]string{"script.js": "javascript", "style.css": "css"} {
			res, err := client.Assets(ctx, "?path="+path)
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
				assert.Contains(res.Header.Get("Content-Type"), contentType)
			}
		}
	})
}
