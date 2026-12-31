package agentstudio

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/foreman"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/devservices/agentstudio/agentstudioapi"
)

func TestAgentStudio_SubgraphChildActions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// Parent runs P, which calls Child as a subgraph, then W, which interrupts. So the child completes while its
	// root is still open.
	const host = "subgraph.actions.agentstudio"
	graph := func(name, route string, build func() *workflow.Graph) func(c *connector.Connector) {
		return func(c *connector.Connector) {
			c.Subscribe(name, func(w http.ResponseWriter, r *http.Request) error {
				w.Header().Set("Content-Type", "application/json")
				return errors.Trace(json.MarshalWrite(w, struct {
					Graph *workflow.Graph `json:"graph"`
				}{Graph: build()}))
			}, sub.At("GET", route), sub.Workflow(struct{}{}, struct{}{}))
		}
	}
	task := func(name, route string, body func(f *workflow.Flow) error) func(c *connector.Connector) {
		return func(c *connector.Connector) {
			c.Subscribe(name, func(w http.ResponseWriter, r *http.Request) error {
				var flow workflow.Flow
				err := json.UnmarshalRead(r.Body, workflow.RequestCarrier(&flow))
				if err != nil {
					return errors.Trace(err)
				}
				err = body(&flow)
				if err != nil {
					return err // No trace
				}
				w.Header().Set("Content-Type", "application/json")
				return errors.Trace(json.MarshalWrite(w, workflow.ResultCarrier(&flow)))
			}, sub.At("POST", route), sub.Task(struct{}{}, struct{}{}))
		}
	}
	wf := connector.New(host).Init(func(c *connector.Connector) error {
		graph("ParentGraph", ":428/parent", func() *workflow.Graph {
			g := workflow.NewGraph("Parent")
			g.SetURL("P", host+":428/p")
			g.SetURL("W", host+":428/w")
			g.AddTransition("P", "W")
			g.AddTransition("W", workflow.End)
			return g
		})(c)
		graph("ChildGraph", ":428/child", func() *workflow.Graph {
			g := workflow.NewGraph("Child")
			g.SetURL("K", host+":428/k")
			g.AddTransition("K", workflow.End)
			return g
		})(c)
		task("P", ":428/p", func(f *workflow.Flow) error {
			var out map[string]any
			_, err := f.Subgraph(host+":428/child", nil, &out)
			return err
		})(c)
		task("W", ":428/w", func(f *workflow.Flow) error {
			var resume map[string]any
			f.Interrupt("need-input", map[string]any{"need": "input"}, &resume)
			return nil
		})(c)
		task("K", ":428/k", func(f *workflow.Flow) error {
			f.SetInt("k", 1)
			return nil
		})(c)
		return nil
	})

	tester := connector.New("tester.client")
	client := agentstudioapi.NewClient(tester)
	fm := foremanapi.NewClient(tester)

	app := application.New()
	app.Add(
		NewService(),
		foreman.NewService(),
		wf,
		tester,
	)
	app.RunInTest(t)

	assert := testarossa.For(t)
	rootKey, err := fm.Create(ctx, host+":428/parent", nil, nil)
	if !assert.NoError(err) {
		return
	}
	out, err := fm.Await(ctx, rootKey)
	if !assert.NoError(err) || !assert.Equal(workflow.StatusInterrupted, out.Status) {
		return
	}
	rootSteps, err := fm.History(ctx, rootKey)
	if !assert.NoError(err) || !assert.True(len(rootSteps) > 0) {
		return
	}
	childKey := rootSteps[0].SubgraphKey
	childSteps, err := fm.History(ctx, childKey)
	if !assert.NoError(err) || !assert.True(len(childSteps) > 0) {
		return
	}
	childStepKey := childSteps[0].StepKey

	flowPage := func(t *testing.T, flowKey string) string {
		res, err := client.FlowDetail(ctx, "GET", "?flowKey="+url.QueryEscape(flowKey), nil)
		if !testarossa.For(t).NoError(err) {
			return ""
		}
		body, _ := io.ReadAll(res.Body)
		return string(body)
	}
	// bespa writes a tag's attributes in no fixed order
	continueTag := regexp.MustCompile(`<button[^>]*\bname="continue"[^>]*>`)
	disabledAttr := regexp.MustCompile(`\sdisabled\b`)
	continueDisabled := func(page string) bool {
		return disabledAttr.MatchString(continueTag.FindString(page))
	}
	stepPage := func(t *testing.T, stepKey string, flowKey string) string {
		res, err := client.StepDetail(ctx, "GET", "?stepKey="+url.QueryEscape(stepKey)+"&flow="+url.QueryEscape(flowKey), nil)
		if !testarossa.For(t).NoError(err) {
			return ""
		}
		body, _ := io.ReadAll(res.Body)
		return string(body)
	}

	t.Run("step_that_called_a_subgraph", func(t *testing.T) {
		assert := testarossa.For(t)

		page := stepPage(t, rootSteps[0].StepKey, rootKey)
		assert.Contains(page, `href="/agentstudio.dev/flows/`+childKey+`"`)
		assert.Contains(page, ">Child<")
		assert.Contains(page, "Duration")

		// The step of a subgraph is found in the flow of the root too
		assert.Contains(stepPage(t, childStepKey, rootKey), "Duration")
	})

	t.Run("child_of_an_open_root", func(t *testing.T) {
		assert := testarossa.For(t)

		// The child completed, but Cancel, Terminate and Continue take the root's key, and Fork needs the root closed
		page := flowPage(t, childKey)
		assert.Contains(page, "Root flow")
		assert.True(continueDisabled(page))
		assert.NotContains(page, ">Resume<")
		assert.NotContains(page, "stop_circle")
		assert.NotContains(page, "fork_right")

		assert.NotContains(stepPage(t, childStepKey, childKey), "fork_right")
	})

	t.Run("open_root", func(t *testing.T) {
		assert := testarossa.For(t)

		page := flowPage(t, rootKey)
		assert.NotContains(page, "Root flow")
		assert.Contains(page, ">Resume<")
		assert.Contains(page, ">Cancel<")
		assert.Contains(page, "stop_circle")
		assert.NotContains(page, "fork_right")

		// A completed step of an open flow cannot be forked yet
		assert.NotContains(stepPage(t, rootSteps[0].StepKey, rootKey), "fork_right")
	})

	t.Run("closed_root", func(t *testing.T) {
		assert := testarossa.For(t)

		err := fm.Resume(ctx, rootKey, "need-input", map[string]any{"answer": 1})
		if !assert.NoError(err) {
			return
		}
		out, err := fm.Await(ctx, rootKey)
		if !assert.NoError(err) || !assert.Equal(workflow.StatusCompleted, out.Status) {
			return
		}

		// Once the root is closed, any step of the tree can be forked
		assert.Contains(flowPage(t, rootKey), "fork_right")
		page := flowPage(t, childKey)
		assert.Contains(page, "fork_right")
		assert.True(continueDisabled(page))
		assert.Contains(stepPage(t, childStepKey, childKey), "fork_right")
		assert.Contains(stepPage(t, rootSteps[0].StepKey, rootKey), "fork_right")
	})
	t.Run("terminated_root", func(t *testing.T) {
		assert := testarossa.For(t)

		flowKey, err := fm.Create(ctx, host+":428/parent", nil, nil)
		if !assert.NoError(err) {
			return
		}
		_, err = fm.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		err = fm.Terminate(ctx, flowKey, "test")
		if !assert.NoError(err) {
			return
		}

		// The flow stays open until its tree drains. Until then it offers no action, Fork included.
		page := flowPage(t, flowKey)
		assert.NotEqual(strings.Contains(page, "terminating"), strings.Contains(page, "fork_right"))
		assert.NotContains(page, ">Resume<")
		assert.NotContains(page, ">Cancel<")
		assert.NotContains(page, "stop_circle")

		out, err := fm.Await(ctx, flowKey)
		if assert.NoError(err) {
			assert.Equal(workflow.StatusTerminated, out.Status)
			assert.Contains(flowPage(t, flowKey), "fork_right")
		}
	})
}
