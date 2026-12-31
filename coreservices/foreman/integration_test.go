/*
Copyright (c) 2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package foreman

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/accesstoken"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
)

// This integration test exercises the foreman end-to-end over the Microbus bus against a real downstream
// microservice that serves workflow graphs and task endpoints. Unlike the engine's in-process fixtures
// (which inject a hosts.Mux Host), this drives the actual adapter seam: host.go's LoadGraph GETs a graph
// over the bus and decodes the {"graph": …} envelope, and ExecuteTask POSTs the flow's request carrier to the
// task and reads back its result carrier - so the downstream endpoints below do their own (un)marshaling,
// mirroring what a generated workflow microservice's intermediate.go does.

// graphHandler turns a graph builder into a bus endpoint that serves the {"graph": …} envelope the
// foreman's LoadGraph expects.
func graphHandler(build func() *workflow.Graph) sub.HTTPHandler {
	return func(w http.ResponseWriter, r *http.Request) error {
		g := build()
		if err := g.Validate(); err != nil {
			return errors.Trace(err)
		}
		w.Header().Set("Content-Type", "application/json")
		return errors.Trace(json.MarshalWrite(w, struct {
			Graph *workflow.Graph `json:"graph"`
		}{Graph: g}))
	}
}

// taskHandler turns a task body into a bus endpoint: decode the posted flow carrier, run the body (which
// reads/writes state and may arm control signals), and encode the flow back for the engine to read.
func taskHandler(body func(f *workflow.Flow) error) sub.HTTPHandler {
	return func(w http.ResponseWriter, r *http.Request) error {
		var flow workflow.Flow
		if err := json.UnmarshalRead(r.Body, workflow.RequestCarrier(&flow)); err != nil {
			return errors.Trace(err)
		}
		if err := body(&flow); err != nil {
			return err // no trace: preserve the status code so the foreman can classify it
		}
		w.Header().Set("Content-Type", "application/json")
		return errors.Trace(json.MarshalWrite(w, workflow.ResultCarrier(&flow)))
	}
}

// subscribeGraph registers a workflow graph endpoint (GET on :428). The sub.Workflow feature option is
// required for the subscription to activate; its zero-struct args are only for OpenAPI reflection, which
// the foreman does not use (it GETs the graph by URL directly).
func subscribeGraph(c *connector.Connector, name, route string, build func() *workflow.Graph) {
	c.Subscribe(name, graphHandler(build), sub.At("GET", route), sub.Workflow(struct{}{}, struct{}{}))
}

// subscribeTask registers a workflow task endpoint (POST on :428). sub.Task is the required feature option.
func subscribeTask(c *connector.Connector, name, route string, body func(f *workflow.Flow) error) {
	c.Subscribe(name, taskHandler(body), sub.At("POST", route), sub.Task(struct{}{}, struct{}{}))
}

// linearGraph is A -> B -> C -> END, used by several subtests as a trivial happy path.
func linearGraph(host string) *workflow.Graph {
	g := workflow.NewGraph("Linear")
	g.SetURL("A", host+":428/a")
	g.SetURL("B", host+":428/b")
	g.SetURL("C", host+":428/c")
	g.AddTransition("A", "B")
	g.AddTransition("B", "C")
	g.AddTransition("C", workflow.End)
	return g
}

// registerLinear wires the linear graph + its A/B/C tasks (n := ((n+1)*10)+5) onto a connector.
func registerLinear(c *connector.Connector, host string) {
	subscribeGraph(c, "LinearGraph", ":428/linear", func() *workflow.Graph { return linearGraph(host) })
	subscribeTask(c, "A", ":428/a", func(f *workflow.Flow) error { f.SetInt("n", f.GetInt("n")+1); return nil })
	subscribeTask(c, "B", ":428/b", func(f *workflow.Flow) error { f.SetInt("n", f.GetInt("n")*10); return nil })
	subscribeTask(c, "C", ":428/c", func(f *workflow.Flow) error { f.SetInt("n", f.GetInt("n")+5); return nil })
}

func TestForemanIntegration(t *testing.T) {
	ctx := context.Background()
	const host = "inttest.flows"

	var retryAttempts atomic.Int32
	var relayAttempts atomic.Int32
	gateEntered := make(chan struct{}, 1)
	gateRelease := make(chan struct{})

	wf := connector.New(host).Init(func(c *connector.Connector) error {
		registerLinear(c, host)

		// WhoAmI: W -> END, where W records the actor it runs as
		subscribeGraph(c, "WhoAmIGraph", ":428/whoami-graph", func() *workflow.Graph {
			g := workflow.NewGraph("WhoAmI")
			g.SetURL("W", host+":428/whoami")
			g.AddTransition("W", workflow.End)
			return g
		})
		c.Subscribe("WhoAmI", func(w http.ResponseWriter, r *http.Request) error {
			var actor struct {
				Sub   string   `json:"sub"`
				IDP   string   `json:"idp"`
				Roles []string `json:"roles"`
			}
			_, err := frame.Of(r).ParseActor(&actor)
			if err != nil {
				return errors.Trace(err)
			}
			return taskHandler(func(f *workflow.Flow) error {
				f.SetString("sub", actor.Sub)
				f.SetString("idp", actor.IDP)
				f.SetStrings("roles", actor.Roles)
				return nil
			})(w, r)
		}, sub.At("POST", ":428/whoami"), sub.Task(struct{}{}, struct{}{}))

		// Subgraph: Parent P -> END, where P calls flow.Subgraph(Child) and adopts its output. Child K -> END.
		subscribeGraph(c, "ParentGraph", ":428/parent", func() *workflow.Graph {
			g := workflow.NewGraph("Parent")
			g.SetURL("P", host+":428/p")
			g.AddTransition("P", workflow.End)
			return g
		})
		subscribeGraph(c, "ChildGraph", ":428/child", func() *workflow.Graph {
			g := workflow.NewGraph("Child")
			g.SetURL("K", host+":428/k")
			g.AddTransition("K", workflow.End)
			return g
		})
		subscribeTask(c, "P", ":428/p", func(f *workflow.Flow) error {
			var out map[string]any
			yield, err := f.Subgraph(host+":428/child", map[string]any{"v": f.GetInt("x")}, &out)
			if yield || err != nil {
				return err
			}
			w, _ := out["w"].(float64)
			f.SetInt("result", int(w))
			return nil
		})
		subscribeTask(c, "K", ":428/k", func(f *workflow.Flow) error { f.SetInt("w", f.GetInt("v")*2); return nil })

		// SeveredParent: SP -> END, where SP returns the error of its child, whose task SK is always cut off
		subscribeGraph(c, "SeveredParentGraph", ":428/severed-parent", func() *workflow.Graph {
			g := workflow.NewGraph("SeveredParent")
			g.SetURL("SP", host+":428/sp")
			g.AddTransition("SP", workflow.End)
			return g
		})
		subscribeGraph(c, "SeveredChildGraph", ":428/severed-child", func() *workflow.Graph {
			g := workflow.NewGraph("SeveredChild")
			g.SetURL("SK", host+":428/sk")
			g.AddTransition("SK", workflow.End)
			return g
		})
		subscribeTask(c, "SP", ":428/sp", func(f *workflow.Flow) error {
			yield, err := f.Subgraph(host+":428/severed-child", nil, nil)
			if yield || err != nil {
				return err
			}
			return nil
		})
		subscribeTask(c, "SK", ":428/sk", func(f *workflow.Flow) error {
			return errors.New("cut off", http.StatusServiceUnavailable, "[severed]")
		})

		// Interrupt: I -> END. First pass parks via flow.Interrupt; on resume it records the answer.
		subscribeGraph(c, "InterruptGraph", ":428/interrupt", func() *workflow.Graph {
			g := workflow.NewGraph("Interrupt")
			g.SetURL("I", host+":428/i")
			g.AddTransition("I", workflow.End)
			return g
		})
		subscribeTask(c, "I", ":428/i", func(f *workflow.Flow) error {
			var resume map[string]any
			yield, _ := f.Interrupt("info", map[string]any{"need": "info"}, &resume)
			if yield {
				return nil
			}
			ans, _ := resume["answer"].(float64)
			f.SetInt("answer", int(ans))
			return nil
		})

		// Terminate-cascade: CancelParent's CP task subgraphs CancelChild, whose CI task parks via flow.Interrupt.
		// Running the parent parks the whole tree at interrupted (the interrupt surfaces up the surgraph chain);
		// terminating the parent must then cascade into the live subgraph child. flow.Interrupt is
		// the deterministic pause that lets the test terminate a flow with a genuinely in-flight subgraph.
		subscribeGraph(c, "CancelParentGraph", ":428/cancel-parent", func() *workflow.Graph {
			g := workflow.NewGraph("CancelParent")
			g.SetURL("CP", host+":428/cp")
			g.AddTransition("CP", workflow.End)
			return g
		})
		subscribeGraph(c, "CancelChildGraph", ":428/cancel-child", func() *workflow.Graph {
			g := workflow.NewGraph("CancelChild")
			g.SetURL("CI", host+":428/ci")
			g.AddTransition("CI", workflow.End)
			return g
		})
		subscribeTask(c, "CP", ":428/cp", func(f *workflow.Flow) error {
			var out map[string]any
			yield, err := f.Subgraph(host+":428/cancel-child", nil, &out)
			if yield || err != nil {
				return err
			}
			return nil
		})
		subscribeTask(c, "CI", ":428/ci", func(f *workflow.Flow) error {
			var resume map[string]any
			f.Interrupt("", map[string]any{"need": "info"}, &resume)
			return nil
		})

		// Cancel a running flow: Gt -> GtDone -> END, where Gt signals gateEntered and blocks on gateRelease.
		// The test cancels while Gt is provably in progress, so the step is covered by the cancel, then
		// releases it: Gt finishes, its transition to GtDone is not taken, and with no onError the flow ends
		// cancelled. The fallback timeout stays under the foreman's 1s step budget so a stuck test cannot hang.
		subscribeGraph(c, "GateGraph", ":428/gate", func() *workflow.Graph {
			g := workflow.NewGraph("Gate")
			g.SetURL("Gt", host+":428/gt")
			g.SetURL("GtDone", host+":428/gt-done")
			g.AddTransition("Gt", "GtDone")
			g.AddTransition("GtDone", workflow.End)
			return g
		})
		subscribeTask(c, "Gt", ":428/gt", func(f *workflow.Flow) error {
			gateEntered <- struct{}{}
			select {
			case <-gateRelease:
			case <-time.After(800 * time.Millisecond):
			}
			return nil
		})
		subscribeTask(c, "GtDone", ":428/gt-done", func(f *workflow.Flow) error {
			f.SetBool("gateDone", true)
			return nil
		})

		// Task-owned retry: Rt -> END. The foreman no longer classifies errors into engine dispositions, so a
		// task that wants to recover from a transient failure arms flow.Retry itself. The task "fails" on its
		// first dispatch by arming a retry, then succeeds on re-dispatch.
		subscribeGraph(c, "RetryGraph", ":428/retry", func() *workflow.Graph {
			g := workflow.NewGraph("Retry")
			g.SetURL("Rt", host+":428/rt")
			g.AddTransition("Rt", workflow.End)
			return g
		})
		subscribeTask(c, "Rt", ":428/rt", func(f *workflow.Flow) error {
			if retryAttempts.Add(1) == 1 {
				f.Sleep(10 * time.Millisecond)
				f.Retry(0, 1.0, 0, 0, 0)
				return nil
			}
			f.SetBool("served", true)
			return nil
		})

		// Redelivery is the host's alone: RD -> END, where RD arms it itself, which fails the step
		subscribeGraph(c, "RedeliverGraph", ":428/redeliver", func() *workflow.Graph {
			g := workflow.NewGraph("Redeliver")
			g.SetURL("RD", host+":428/rd")
			g.AddTransition("RD", workflow.End)
			return g
		})
		subscribeTask(c, "RD", ":428/rd", func(f *workflow.Flow) error {
			_, err := f.Redeliver(0, 1.0, 0, 0, time.Minute)
			return err
		})

		// Ack timeout: Gone -> END, where Gone's endpoint is on a host no microservice serves, so the dispatch
		// ack-times-out (404). The foreman redelivers the step until the give-up horizon, then fails it.
		subscribeGraph(c, "AbsentGraph", ":428/absent", func() *workflow.Graph {
			g := workflow.NewGraph("Absent")
			g.SetURL("Gone", "absent.host:428/gone")
			g.AddTransition("Gone", workflow.End)
			return g
		})

		// Downstream ack timeout: Rl -> END, where Rl runs and returns the ack timeout of a call of its own to a host no
		// microservice serves. The task ran, so the foreman must fail the step rather than retry it.
		subscribeGraph(c, "RelayGraph", ":428/relay", func() *workflow.Graph {
			g := workflow.NewGraph("Relay")
			g.SetURL("Rl", host+":428/rl")
			g.AddTransition("Rl", workflow.End)
			return g
		})
		subscribeTask(c, "Rl", ":428/rl", func(f *workflow.Flow) error {
			relayAttempts.Add(1)
			_, err := c.Request(context.Background(), pub.GET("https://absent.host/relay"))
			return errors.Trace(err)
		})

		// Graph dependency: the graph endpoint fails with the ack timeout of a call of its own, which is a missing
		// dependency rather than a missing graph
		c.Subscribe("DependentGraph", func(w http.ResponseWriter, r *http.Request) error {
			_, err := c.Request(r.Context(), pub.GET("https://absent.host/graph"))
			return errors.Trace(err)
		}, sub.At("GET", ":428/dependent-graph"), sub.Workflow(struct{}{}, struct{}{}))

		// Spawn failure: SF subgraphs a workflow on a host no microservice serves, so the child cannot start and
		// flow.Subgraph hands the error back to the task, which records its status code.
		subscribeGraph(c, "SpawnFailGraph", ":428/spawn-fail", func() *workflow.Graph {
			g := workflow.NewGraph("SpawnFail")
			g.SetURL("SF", host+":428/sf")
			g.AddTransition("SF", workflow.End)
			return g
		})
		subscribeTask(c, "SF", ":428/sf", func(f *workflow.Flow) error {
			yield, err := f.Subgraph("absent.host:428/flow", nil, nil)
			if yield {
				return nil
			}
			f.SetInt("status", errors.StatusCode(err))
			return nil
		})
		return nil
	})

	tester := connector.New("inttest.client")

	fmn := NewService()
	fmn.SetTimeBudget(time.Second)
	// The first redelivery waits about a second, the second two more, so a step whose task is absent fails after one
	fmn.SetRedeliveryHorizon(2 * time.Second)
	fmn.severedGrace = time.Millisecond

	app := application.New()
	app.Add(fmn, wf, tester, accesstoken.NewService())
	app.RunInTest(t)

	client := foremanapi.NewClient(tester)

	// Baggage that claims an admin identity, as a caller might plant in the flow options
	planted := map[string]any{
		"iss":   "https://access.token.core",
		"idp":   "planted.idp",
		"sub":   "mallory",
		"roles": []string{"admin"},
	}

	t.Run("anonymous_caller_cannot_plant_baggage", func(t *testing.T) {
		assert := testarossa.For(t)
		out, err := client.Run(ctx, host+":428/whoami-graph", nil, &workflow.FlowOptions{Baggage: planted})
		if assert.NoError(err) && assert.Equal(workflow.StatusCompleted, out.Status) {
			// The task runs with no actor
			assert.Equal("", out.State.GetString("sub"))
			assert.Len(out.State.GetStrings("roles"), 0)
		}
	})

	t.Run("caller_baggage_is_replaced_by_actor", func(t *testing.T) {
		assert := testarossa.For(t)
		actor := map[string]any{
			"iss":   "https://access.token.core",
			"idp":   "test.idp",
			"sub":   "alice",
			"roles": []string{"user"},
		}
		out, err := client.WithOptions(pub.Actor(actor)).Run(ctx, host+":428/whoami-graph", nil,
			&workflow.FlowOptions{Baggage: planted})
		if assert.NoError(err) && assert.Equal(workflow.StatusCompleted, out.Status) {
			// The task runs as the caller's actor
			assert.Equal("alice", out.State.GetString("sub"))
			assert.Equal([]string{"user"}, out.State.GetStrings("roles"))
		}
	})

	t.Run("actor_keeps_its_identity_provider", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, actor := range []map[string]any{
			{"iss": "https://access.token.core", "idp": "https://bearer.token.core", "sub": "alice"},
			{"iss": "https://bearer.token.core", "sub": "alice"},
		} {
			out, err := client.WithOptions(pub.Actor(actor)).Run(ctx, host+":428/whoami-graph", nil, nil)
			if assert.NoError(err) && assert.Equal(workflow.StatusCompleted, out.Status, out.Error) {
				assert.Equal("https://bearer.token.core", out.State.GetString("idp"))
			}
		}
	})

	t.Run("continue_and_fork_run_as_the_original_actor", func(t *testing.T) {
		actorOf := func(sub string, role string) foremanapi.Client {
			return client.WithOptions(pub.Actor(map[string]any{
				"iss":   "https://access.token.core",
				"idp":   "test.idp",
				"sub":   sub,
				"roles": []string{role},
			}))
		}
		assert := testarossa.For(t)
		flowKey, err := actorOf("alice", "user").Create(ctx, host+":428/whoami-graph", nil, nil)
		if !assert.NoError(err) {
			return
		}
		_, err = client.Await(ctx, flowKey)
		assert.NoError(err)
		steps, err := client.History(ctx, flowKey)
		if !assert.NoError(err) || !assert.Len(steps, 1) {
			return
		}

		// The claims of the caller, and those that it plants in the options, have no effect
		for _, caller := range []foremanapi.Client{actorOf("bob", "admin"), client} {
			for _, opts := range []*workflow.FlowOptions{nil, {Baggage: planted}} {
				continued, err := caller.Continue(ctx, flowKey, nil, opts)
				assert.NoError(err)
				forked, err := caller.Fork(ctx, steps[0].StepKey, nil, opts)
				assert.NoError(err)
				for _, key := range []string{continued, forked} {
					out, err := client.Await(ctx, key)
					if assert.NoError(err) && assert.Equal(workflow.StatusCompleted, out.Status, out.Error) {
						assert.Equal("alice", out.State.GetString("sub"))
						assert.Equal([]string{"user"}, out.State.GetStrings("roles"))
					}
				}
			}
		}
	})

	t.Run("fairness_key_is_not_derived_from_the_tenant", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.WithOptions(pub.Actor(map[string]any{
			"iss": "https://access.token.core",
			"idp": "test.idp",
			"sub": "alice",
			"tid": 42,
		})).Create(ctx, host+":428/linear", nil, nil)
		if !assert.NoError(err) {
			return
		}
		summary, err := client.Summary(ctx, flowKey)
		if assert.NoError(err) {
			assert.Equal("", summary.FairnessKey)
		}
	})

	t.Run("continue_and_fork_keep_or_replace_options", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/linear", map[string]any{"n": 1}, &workflow.FlowOptions{
			Priority:    2,
			FairnessKey: "gold",
		})
		if !assert.NoError(err) {
			return
		}
		_, err = client.Await(ctx, flowKey)
		assert.NoError(err)
		steps, err := client.History(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}

		for _, tc := range []struct {
			opts     *workflow.FlowOptions
			priority int
			key      string
		}{
			{nil, 2, "gold"},
			{&workflow.FlowOptions{Priority: 1}, 1, "gold"},
			{&workflow.FlowOptions{FairnessKey: "silver"}, 2, "silver"},
		} {
			continued, err := client.Continue(ctx, flowKey, nil, tc.opts)
			assert.NoError(err)
			forked, err := client.Fork(ctx, steps[0].StepKey, nil, tc.opts)
			assert.NoError(err)
			for _, key := range []string{continued, forked} {
				summary, err := client.Summary(ctx, key)
				if assert.NoError(err) {
					assert.Equal(tc.priority, summary.Priority)
					assert.Equal(tc.key, summary.FairnessKey)
				}
			}
		}

		tooLong := &workflow.FlowOptions{TimeBudget: maxTimeBudget + time.Second}
		_, err = client.Continue(ctx, flowKey, nil, tooLong)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		_, err = client.Fork(ctx, steps[0].StepKey, nil, tooLong)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})

	t.Run("linear_happy_path", func(t *testing.T) {
		assert := testarossa.For(t)
		out, err := client.Run(ctx, host+":428/linear", map[string]any{"n": 1}, nil)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusCompleted, out.Status)
		assert.Equal(25, out.State.GetInt("n")) // ((1+1)*10)+5
	})

	t.Run("subgraph_call_and_return", func(t *testing.T) {
		assert := testarossa.For(t)
		out, err := client.Run(ctx, host+":428/parent", map[string]any{"x": 3}, nil)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusCompleted, out.Status)
		assert.Equal(6, out.State.GetInt("result")) // child computed w = v*2 = 6, parent adopted it
	})

	t.Run("recently_closed_flows_are_listed_and_summarized", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/parent", map[string]any{"x": 3}, nil)
		if !assert.NoError(err) {
			return
		}
		out, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) || !assert.Equal(workflow.StatusCompleted, out.Status) {
			return
		}

		// The closed flow is not archived yet, so it is listed by ListRecentlyClosed, not by ListOpen
		var child *foremanapi.FlowSummary
		flows, err := client.ListRecentlyClosed(ctx, foremanapi.Query{Limit: 1000, IncludeSubgraphs: true})
		if assert.NoError(err) {
			found := false
			for i := range flows {
				found = found || flows[i].FlowKey == flowKey
				if flows[i].RootFlowKey == flowKey && flows[i].FlowKey != flowKey {
					child = &flows[i]
				}
			}
			assert.True(found)
		}
		flows, err = client.ListOpen(ctx, foremanapi.Query{Limit: 1000})
		if assert.NoError(err) {
			for _, f := range flows {
				assert.NotEqual(flowKey, f.FlowKey)
			}
		}
		_, err = client.ListRecentlyClosed(ctx, foremanapi.Query{Status: workflow.StatusRunning, Limit: 10})
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))

		// Summary reads the root by its key
		summary, err := client.Summary(ctx, flowKey)
		if assert.NoError(err) && assert.NotNil(summary) {
			assert.Expect(
				summary.FlowKey, flowKey,
				summary.Status, workflow.StatusCompleted,
				summary.Subgraph, false,
				summary.RootFlowKey, flowKey,
				summary.ParentStepKey, "",
			)
		}

		// Summary of the subgraph child names its root and the step that called it
		if assert.NotNil(child) {
			summary, err := client.Summary(ctx, child.FlowKey)
			if assert.NoError(err) && assert.NotNil(summary) {
				assert.Expect(
					summary.Subgraph, true,
					summary.RootFlowKey, flowKey,
				)
				assert.NotEqual("", summary.ParentStepKey)
			}
		}

		// An unknown key is a 404
		if assert.NoError(client.Delete(ctx, flowKey)) {
			_, err = client.Summary(ctx, flowKey)
			assert.Equal(http.StatusNotFound, errors.StatusCode(err))
		}
	})

	t.Run("step_has_the_state_that_history_omits", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/linear", map[string]any{"n": 1}, nil)
		if !assert.NoError(err) {
			return
		}
		_, err = client.Await(ctx, flowKey)
		assert.NoError(err)
		steps, err := client.History(ctx, flowKey)
		if !assert.NoError(err) || !assert.Len(steps, 3) {
			return
		}
		assert.Zero(steps[0].State.Len())
		step, err := client.Step(ctx, steps[0].StepKey)
		if assert.NoError(err) {
			assert.Equal("A", step.TaskName)
			assert.Equal(1, step.State.GetInt("n"))
			assert.Equal(2, step.Changes.GetInt("n"))
		}
	})

	t.Run("archive_takes_a_window", func(t *testing.T) {
		assert := testarossa.For(t)
		// The times of the window reach the engine, which refuses a query without them
		now := time.Now()
		window := foremanapi.Query{
			Limit:    10,
			FromTime: now.Add(-time.Hour),
			ToTime:   now.Add(time.Hour),
		}
		_, err := client.ListClosed(ctx, foremanapi.Query{Limit: 10})
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		_, err = client.ListClosed(ctx, window)
		assert.NoError(err)
		_, _, err = client.Purge(ctx, foremanapi.Query{Limit: 10})
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		_, done, err := client.Purge(ctx, window)
		assert.NoError(err)
		assert.True(done)
		err = client.PurgeBefore(ctx, now.Add(48*time.Hour))
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		err = client.PurgeBefore(ctx, now.Add(-24*time.Hour))
		assert.NoError(err)
	})

	t.Run("interrupt_then_resume", func(t *testing.T) {
		assert := testarossa.For(t)
		// foreman.Run does not return the flow key; use Create (which auto-runs) + Await so we have the key
		// to Resume.
		flowKey, err := client.Create(ctx, host+":428/interrupt", nil, nil)
		if !assert.NoError(err) {
			return
		}
		out, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		// Await returns when the flow stops, and an interrupt is a stop
		assert.Equal(workflow.StatusInterrupted, out.Status)
		interrupts, err := client.Interrupts(ctx, flowKey)
		if assert.NoError(err) && assert.Len(interrupts, 1) {
			assert.Equal(flowKey, interrupts[0].FlowKey)
			assert.Equal("info", interrupts[0].Name)
			assert.Equal("I", interrupts[0].TaskName)
			assert.Equal("info", interrupts[0].Payload.GetString("need"))
		}

		if !assert.NoError(client.Resume(ctx, flowKey, "info", map[string]any{"answer": 42})) {
			return
		}
		final, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusCompleted, final.Status)
		assert.Equal(42, final.State.GetInt("answer"))

		// The interrupt takes one answer
		err = client.Resume(ctx, flowKey, "info", map[string]any{"answer": 43})
		assert.Equal(http.StatusConflict, errors.StatusCode(err))
		interrupts, err = client.Interrupts(ctx, flowKey)
		if assert.NoError(err) {
			assert.Len(interrupts, 0)
		}
	})

	t.Run("interrupt_of_a_subgraph_is_answered_by_its_own_key", func(t *testing.T) {
		assert := testarossa.For(t)
		rootKey, err := client.Create(ctx, host+":428/cancel-parent", nil, nil)
		if !assert.NoError(err) {
			return
		}
		_, err = client.Await(ctx, rootKey)
		if !assert.NoError(err) {
			return
		}
		interrupts, err := client.Interrupts(ctx, rootKey)
		if !assert.NoError(err) || !assert.Len(interrupts, 1) {
			return
		}
		assert.NotEqual(rootKey, interrupts[0].FlowKey)
		assert.NotEqual("", interrupts[0].Name) // Generated, since the task gave none
		err = client.Resume(ctx, interrupts[0].FlowKey, interrupts[0].Name, nil)
		if !assert.NoError(err) {
			return
		}
		out, err := client.Await(ctx, rootKey)
		if assert.NoError(err) {
			assert.Equal(workflow.StatusCompleted, out.Status)
		}
	})

	t.Run("cancel_running_flow", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/gate", nil, nil)
		if !assert.NoError(err) {
			return
		}
		// Cancel only once the entry step is provably in progress, then let it finish
		select {
		case <-gateEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("gate task was not dispatched")
		}
		err = client.Cancel(ctx, flowKey, "operator")
		close(gateRelease)
		if !assert.NoError(err) {
			return
		}
		out, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusCancelled, out.Status)
		assert.Equal("operator", out.CancelReason)
		assert.False(out.State.GetBool("gateDone"))
	})

	t.Run("cancel_withdraws_the_prompt_of_an_interrupted_flow", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/cancel-parent", nil, nil)
		if !assert.NoError(err) {
			return
		}
		out, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		if !assert.Equal(workflow.StatusInterrupted, out.Status) {
			return
		}
		// The interrupted step is woken to receive the cancellation, without a Resume
		if !assert.NoError(client.Cancel(ctx, flowKey, "operator")) {
			return
		}
		out, err = client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusCancelled, out.Status)
		assert.Equal("operator", out.CancelReason)
	})

	t.Run("terminate_cascades_into_subgraph", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/cancel-parent", nil, nil)
		if !assert.NoError(err) {
			return
		}
		// The interrupt raised inside the subgraph child surfaces up and parks the parent.
		out, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		if !assert.Equal(workflow.StatusInterrupted, out.Status) {
			return
		}
		// Terminating the parent cascades into the still-live subgraph child.
		if !assert.NoError(client.Terminate(ctx, flowKey, "operator")) {
			return
		}
		out, err = client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusTerminated, out.Status)
		assert.Equal("operator", out.TerminateReason)
	})

	t.Run("task_owned_retry_recovers", func(t *testing.T) {
		assert := testarossa.For(t)
		out, err := client.Run(ctx, host+":428/retry", nil, nil)
		if !assert.NoError(err) {
			return
		}
		// The first dispatch armed flow.Retry itself; the re-dispatch succeeded, so the flow recovers to
		// completed. The engine did no classification - retry is entirely the task's doing.
		assert.Equal(workflow.StatusCompleted, out.Status)
		assert.True(out.State.GetBool("served"))
		assert.True(retryAttempts.Load() >= 2, "expected the task's own retry to re-dispatch")
	})

	t.Run("ack_timeout_redelivers_then_gives_up", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/absent", map[string]any{}, nil)
		if !assert.NoError(err) {
			return
		}
		outcome, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		// No microservice hosts the task, so every dispatch ack-times-out; the foreman redelivers the step
		// until the give-up horizon and then fails it (rather than looping forever).
		assert.Equal(workflow.StatusFailed, outcome.Status)
		// The horizon is wide enough for at least one redelivery before giving up. The wait is not an attempt of the
		// task's, which never ran.
		steps, err := client.History(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		redeliveries := 0
		for _, s := range steps {
			redeliveries = max(redeliveries, s.Redeliveries)
			assert.Equal(0, s.Attempt)
		}
		assert.True(redeliveries >= 1, "expected at least one redelivery, got %d", redeliveries)
	})

	t.Run("severed_child_that_gave_up_fails_its_parent", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/severed-parent", nil, nil)
		if !assert.NoError(err) {
			return
		}
		out, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusFailed, out.Status)
		steps, err := client.History(ctx, flowKey)
		if !assert.NoError(err) {
			return
		}
		found := false
		for _, s := range steps {
			if s.TaskName == "SP" {
				// The child's failure is final, so the parent is not sent again to replay it
				assert.Zero(s.Redeliveries)
				found = true
			}
		}
		assert.True(found)
	})

	t.Run("task_may_not_redeliver", func(t *testing.T) {
		assert := testarossa.For(t)
		out, err := client.Run(ctx, host+":428/redeliver", nil, nil)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusFailed, out.Status)
		assert.Contains(out.Error, "Redeliver")
	})

	t.Run("downstream_ack_timeout_is_not_retried", func(t *testing.T) {
		assert := testarossa.For(t)
		out, err := client.Run(ctx, host+":428/relay", nil, nil)
		if !assert.NoError(err) {
			return
		}
		// The task ran and returned the ack timeout of its own downstream call, which reaches the foreman as a 502, not
		// as an ack timeout of its dispatch
		assert.Equal(workflow.StatusFailed, out.Status)
		assert.Equal(int32(1), relayAttempts.Load())
	})

	t.Run("graph_dependency_ack_timeout_is_bad_gateway", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := client.Create(ctx, host+":428/dependent-graph", nil, nil)
		assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
	})

	t.Run("continue_builds_on_the_given_flow", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/linear", map[string]any{"n": 1}, nil)
		if !assert.NoError(err) {
			return
		}
		out, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) || !assert.Equal(workflow.StatusCompleted, out.Status) {
			return
		}
		// Each Continue of the same completed flow starts a new flow from its final state
		for range 2 {
			nextKey, err := client.Continue(ctx, flowKey, map[string]any{"n": 2}, nil)
			if !assert.NoError(err) {
				return
			}
			assert.NotEqual(flowKey, nextKey)
			next, err := client.Await(ctx, nextKey)
			if assert.NoError(err) {
				assert.Equal(workflow.StatusCompleted, next.Status)
				assert.Equal(35, next.State.GetInt("n")) // ((2+1)*10)+5
			}
		}
	})

	t.Run("open_flows_are_listed_and_not_deletable", func(t *testing.T) {
		assert := testarossa.For(t)
		flowKey, err := client.Create(ctx, host+":428/interrupt", nil, nil)
		if !assert.NoError(err) {
			return
		}
		out, err := client.Await(ctx, flowKey)
		if !assert.NoError(err) || !assert.Equal(workflow.StatusInterrupted, out.Status) {
			return
		}
		flows, err := client.ListOpen(ctx, foremanapi.Query{Status: workflow.StatusInterrupted, Limit: 1000})
		if assert.NoError(err) {
			found := false
			for _, f := range flows {
				found = found || f.FlowKey == flowKey
			}
			assert.True(found)
		}
		// Continue and Delete both refuse an open flow
		_, err = client.Continue(ctx, flowKey, nil, nil)
		assert.Equal(http.StatusConflict, errors.StatusCode(err))
		err = client.Delete(ctx, flowKey)
		assert.Equal(http.StatusConflict, errors.StatusCode(err))
		if assert.NoError(client.Terminate(ctx, flowKey, "cleanup")) {
			assert.NoError(client.Delete(ctx, flowKey))
		}
	})

	t.Run("subgraph_of_missing_workflow_is_unavailable", func(t *testing.T) {
		assert := testarossa.For(t)
		out, err := client.Run(ctx, host+":428/spawn-fail", nil, nil)
		if !assert.NoError(err) {
			return
		}
		assert.Equal(workflow.StatusCompleted, out.Status)
		assert.Equal(http.StatusServiceUnavailable, out.State.GetInt("status"))
	})
}

// TestForemanIntegration_CrossReplica runs a flow against two foreman replicas sharing one plane (hence one
// set of shard databases). Work created via one replica's client is dispatched and completed across the
// pair, with the replicas coordinating entirely through the shared databases - no message passing between
// them at any point.
func TestForemanIntegration_CrossReplica(t *testing.T) {
	ctx := context.Background()
	const host = "inttest.xr"

	wf := connector.New(host).Init(func(c *connector.Connector) error {
		registerLinear(c, host)
		return nil
	})
	tester := connector.New("inttest.xr.client")

	app := application.New()
	app.Add(NewService(), NewService(), wf, tester) // two foreman.core replicas
	app.RunInTest(t)

	client := foremanapi.NewClient(tester)
	out, err := client.Run(ctx, host+":428/linear", map[string]any{"n": 1}, nil)
	if !testarossa.For(t).NoError(err) {
		return
	}
	assert := testarossa.For(t)
	assert.Equal(workflow.StatusCompleted, out.Status)
	assert.Equal(25, out.State.GetInt("n"))
}

// TestForemanIntegration_ShutdownHandsBackTask checks that a foreman shut down while a task runs longer than its
// shutdown budget returns within the budget, and leaves the flow open, its step handed back to run again later rather
// than failed.
func TestForemanIntegration_ShutdownHandsBackTask(t *testing.T) {
	ctx := context.Background()
	assert := testarossa.For(t)
	const host = "inttest.handback"

	entered := make(chan bool, 1)
	release := make(chan bool)
	defer close(release)
	wf := connector.New(host).Init(func(c *connector.Connector) error {
		subscribeGraph(c, "SlowGraph", ":428/slow", func() *workflow.Graph {
			g := workflow.NewGraph("Slow")
			g.SetURL("Slow", host+":428/slow-task")
			g.AddTransition("Slow", workflow.End)
			return g
		})
		subscribeTask(c, "Slow", ":428/slow-task", func(f *workflow.Flow) error {
			select {
			case entered <- true:
			default:
			}
			<-release // Longer than the foreman's shutdown, whatever becomes of its caller
			return nil
		})
		return nil
	})
	first := NewService()
	tester := connector.New("inttest.handback.client")
	app := application.New()
	app.Add(first, wf, tester)
	app.RunInTest(t)

	client := foremanapi.NewClient(tester)
	flowKey, err := client.Create(ctx, host+":428/slow", nil, nil)
	assert.MustNoError(err)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the task did not start")
	}

	// Another replica, which keeps the testing database open, a closed one being dropped. The step runs on the first
	second := NewService()
	app.Add(second)
	err = second.Startup(ctx)
	assert.MustNoError(err)

	// The foreman's shutdown keeps to its budget, though the task runs on
	shutdownCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	t0 := time.Now()
	err = first.Shutdown(shutdownCtx)
	elapsed := time.Since(t0)
	assert.NoError(err)
	assert.True(elapsed < 4*time.Second, "shutdown took %v", elapsed)

	// The other replica finds the flow still open, and its step waiting to run again: handed back, not failed
	outcome, err := client.Snapshot(ctx, flowKey)
	if assert.NoError(err) {
		assert.Equal(workflow.StatusRunning, outcome.Status)
	}
	steps, err := client.History(ctx, flowKey)
	if assert.NoError(err) && assert.Len(steps, 1) {
		assert.Equal(workflow.StatusPending, steps[0].Status)
	}
}

// TestForemanIntegration_SubgraphRequiredClaims checks that a workflow with requiredClaims runs as a subgraph when the
// actor of the flow has the claims, and not otherwise.
func TestForemanIntegration_SubgraphRequiredClaims(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const host = "inttest.claims"

	wf := connector.New(host).Init(func(c *connector.Connector) error {
		subscribeGraph(c, "Parent", ":428/parent", func() *workflow.Graph {
			g := workflow.NewGraph("Parent")
			g.SetURL("P", host+":428/p")
			g.AddTransition("P", workflow.End)
			return g
		})
		subscribeTask(c, "P", ":428/p", func(f *workflow.Flow) error {
			var out map[string]any
			yield, err := f.Subgraph(host+":428/child", nil, &out)
			if yield || err != nil {
				return err
			}
			f.Set("done", out["done"])
			return nil
		})
		c.Subscribe("Child", graphHandler(func() *workflow.Graph {
			g := workflow.NewGraph("Child")
			g.SetURL("K", host+":428/k")
			g.AddTransition("K", workflow.End)
			return g
		}), sub.At("GET", ":428/child"), sub.Workflow(struct{}{}, struct{}{}), sub.RequiredClaims("roles->'admin'"))
		subscribeTask(c, "K", ":428/k", func(f *workflow.Flow) error {
			f.SetBool("done", true)
			return nil
		})
		return nil
	})
	tester := connector.New("inttest.claims.client")
	app := application.New()
	app.Add(accesstoken.NewService(), NewService(), wf, tester)
	app.RunInTest(t)

	for _, tc := range []struct {
		role   string
		status string
	}{
		{"admin", workflow.StatusCompleted},
		{"guest", workflow.StatusFailed},
		{"", workflow.StatusFailed},
	} {
		t.Run("role_"+tc.role, func(t *testing.T) {
			assert := testarossa.For(t)

			client := foremanapi.NewClient(tester)
			if tc.role != "" {
				client = client.WithOptions(pub.Actor(map[string]any{
					"iss":   "https://access.token.core",
					"idp":   "https://idp.example",
					"sub":   "alice",
					"roles": []string{tc.role},
				}))
			}
			out, err := client.Run(ctx, host+":428/parent", nil, nil)
			if assert.NoError(err) {
				assert.Equal(tc.status, out.Status, out.Error)
				assert.Equal(tc.status == workflow.StatusCompleted, out.State.GetBool("done"))
			}
		})
	}
}

// TestForemanIntegration_SeveredGraphMintFailsParent checks that a subgraph whose graph cannot be loaded because the
// mint of the actor's token was severed fails its parent, which is not sent again to replay the failure.
func TestForemanIntegration_SeveredGraphMintFailsParent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)
	const host = "severed.graph.mint"

	wf := connector.New(host).Init(func(c *connector.Connector) error {
		subscribeGraph(c, "ParentGraph", ":428/parent", func() *workflow.Graph {
			g := workflow.NewGraph("Parent")
			g.SetURL("P", host+":428/p")
			g.AddTransition("P", workflow.End)
			return g
		})
		subscribeGraph(c, "ChildGraph", ":428/child", func() *workflow.Graph {
			g := workflow.NewGraph("Child")
			g.SetURL("K", host+":428/k")
			g.AddTransition("K", workflow.End)
			return g
		})
		subscribeTask(c, "P", ":428/p", func(f *workflow.Flow) error {
			yield, err := f.Subgraph(host+":428/child", nil, nil)
			if yield || err != nil {
				return err
			}
			return nil
		})
		subscribeTask(c, "K", ":428/k", func(f *workflow.Flow) error { return nil })
		return nil
	})
	// The second mint, which loads the child's graph, is cut off. TESTING accepts an unsigned token.
	unsigned, err := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"sub": "alice"}).
		SignedString(jwt.UnsafeAllowNoneSignatureType)
	if !assert.NoError(err) {
		return
	}
	var mints atomic.Int32
	tokenMock := accesstoken.NewMock()
	tokenMock.MockMint(func(ctx context.Context, claims any) (token string, err error) {
		if mints.Add(1) == 2 {
			return "", errors.New("cut off", http.StatusServiceUnavailable, "[severed]")
		}
		return unsigned, nil
	})
	// Short waits, so that a parent sent again would show within the test
	fmn := NewService()
	fmn.SetTimeBudget(time.Second)
	fmn.SetRedeliveryHorizon(2 * time.Second)
	fmn.severedGrace = time.Millisecond
	tester := connector.New("client." + host)
	app := application.New()
	app.Add(tokenMock, fmn, wf, tester)
	app.RunInTest(t)

	client := foremanapi.NewClient(tester).WithOptions(pub.Actor(map[string]any{
		"iss": "https://access.token.core",
		"idp": "test.idp",
		"sub": "alice",
	}))
	flowKey, err := client.Create(ctx, host+":428/parent", nil, nil)
	if !assert.NoError(err) {
		return
	}
	out, err := client.Await(ctx, flowKey)
	if !assert.NoError(err) {
		return
	}
	assert.Equal(workflow.StatusFailed, out.Status)
	steps, err := client.History(ctx, flowKey)
	if assert.NoError(err) {
		found := false
		for _, s := range steps {
			if s.TaskName == "P" {
				assert.Zero(s.Redeliveries)
				found = true
			}
		}
		assert.True(found)
	}
}

// TestForemanIntegration_InvalidGraph checks that a workflow whose graph is not valid fails with a 500, whether its
// endpoint validates the graph, as a generated one does, or leaves it to the foreman.
func TestForemanIntegration_InvalidGraph(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	noEnd := func() *workflow.Graph {
		graph := workflow.NewGraph("NoEnd")
		graph.SetURL("Only", "https://invalid.graph.example:428/only")
		return graph
	}
	wf := connector.New("invalid.graph.example")
	wf.Subscribe("Validated", graphHandler(noEnd), sub.At("GET", ":428/validated"), sub.Workflow(struct{}{}, struct{}{}))
	wf.Subscribe("NotValidated", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return errors.Trace(json.MarshalWrite(w, map[string]any{"graph": noEnd()}))
	}, sub.At("GET", ":428/not-validated"), sub.Workflow(struct{}{}, struct{}{}))
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(NewService(), wf, tester)
	app.RunInTest(t)

	for _, route := range []string{"/validated", "/not-validated"} {
		t.Run(route[1:], func(t *testing.T) {
			assert := testarossa.For(t)
			_, err := foremanapi.NewClient(tester).Create(ctx, "https://invalid.graph.example:428"+route, nil, nil)
			assert.Contains(err, "no transition to END")
			assert.Equal(http.StatusInternalServerError, errors.StatusCode(err))
		})
	}
}

// TestForemanIntegration_GraphLoadedAsCaller checks that a flow is created with the caller's own token. A token is
// minted only for its tasks.
func TestForemanIntegration_GraphLoadedAsCaller(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)
	const host = "inttest.caller"

	wf := connector.New(host).Init(func(c *connector.Connector) error {
		return c.Subscribe("Protected", graphHandler(func() *workflow.Graph {
			g := workflow.NewGraph("Protected")
			g.SetURL("P", host+":428/p")
			g.AddTransition("P", workflow.End)
			return g
		}), sub.At("GET", ":428/protected"), sub.Workflow(struct{}{}, struct{}{}), sub.RequiredClaims("roles->'admin'"))
	})
	tokenMock := accesstoken.NewMock()
	tokenMock.MockMint(func(ctx context.Context, claims any) (token string, err error) {
		return "", errors.New("unavailable", http.StatusServiceUnavailable)
	})
	tester := connector.New("inttest.caller.client")
	app := application.New()
	app.Add(tokenMock, NewService(), wf, tester)
	app.RunInTest(t)

	client := foremanapi.NewClient(tester)
	flowKey, err := client.WithOptions(pub.Actor(map[string]any{
		"iss":   "https://access.token.core",
		"idp":   "https://idp.example",
		"sub":   "alice",
		"roles": []string{"admin"},
	})).Create(ctx, host+":428/protected", nil, nil)
	assert.NoError(err)
	assert.NotEqual("", flowKey)

	_, err = client.Create(ctx, host+":428/protected", nil, nil)
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
}

// TestForemanIntegration_TaskReplicaShutdown checks that a task whose microservice shuts down before it completes runs
// again on another replica, rather than fail its flow, whether the task waits on its context or on another
// microservice.
func TestForemanIntegration_TaskReplicaShutdown(t *testing.T) {
	t.Parallel()
	t.Run("waiting_on_context", func(t *testing.T) {
		t.Parallel()
		testTaskReplicaShutdown(t, "ctx.replica.shutdown", func(c *connector.Connector, r *http.Request) error {
			<-r.Context().Done()
			return errors.Trace(r.Context().Err())
		})
	})
	t.Run("waiting_on_request", func(t *testing.T) {
		t.Parallel()
		testTaskReplicaShutdown(t, "req.replica.shutdown", func(c *connector.Connector, r *http.Request) error {
			_, err := c.GET(r.Context(), "https://slow."+c.Hostname()+"/slow")
			return errors.Trace(err)
		})
	})
}

// testTaskReplicaShutdown shuts down the replica that runs the first delivery of a task, while the task waits.
func testTaskReplicaShutdown(t *testing.T, host string, wait func(c *connector.Connector, r *http.Request) error) {
	assert := testarossa.For(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	type run struct {
		replica *connector.Connector
		at      time.Time
	}
	runs := make(chan run, 10)
	newReplica := func() *connector.Connector {
		return connector.New(host).Init(func(c *connector.Connector) error {
			subscribeGraph(c, "Graph", ":428/graph", func() *workflow.Graph {
				g := workflow.NewGraph("Shutdown")
				g.SetURL("S", host+":428/s")
				g.AddTransition("S", workflow.End)
				return g
			})
			return c.Subscribe("S", func(w http.ResponseWriter, r *http.Request) error {
				var flow workflow.Flow
				err := json.UnmarshalRead(r.Body, workflow.RequestCarrier(&flow))
				if err != nil {
					return errors.Trace(err)
				}
				runs <- run{c, time.Now()}
				if flow.Redeliveries() == 0 {
					return wait(c, r)
				}
				flow.SetInt("redeliveries", flow.Redeliveries())
				flow.SetInt("attempt", flow.Attempt())
				return errors.Trace(json.MarshalWrite(w, workflow.ResultCarrier(&flow)))
			}, sub.At("POST", ":428/s"), sub.Task(struct{}{}, struct{}{}))
		})
	}
	slow := connector.New("slow." + host).Init(func(c *connector.Connector) error {
		return c.Subscribe("Slow", func(w http.ResponseWriter, r *http.Request) error {
			<-r.Context().Done()
			return errors.Trace(r.Context().Err())
		}, sub.At("GET", "/slow"), sub.Web())
	})
	const budget = 4 * time.Second
	fmn := NewService()
	fmn.SetTimeBudget(budget)
	fmn.severedGrace = time.Millisecond
	tester := connector.New("client." + host)
	app := application.New()
	app.Add(fmn, slow, newReplica(), newReplica(), tester)
	app.RunInTest(t)

	client := foremanapi.NewClient(tester)
	flowKey, err := client.Create(ctx, host+":428/graph", nil, nil)
	if !assert.NoError(err) {
		return
	}
	first := <-runs
	shutdownCtx, cancelShutdown := context.WithTimeout(ctx, 2*time.Second)
	defer cancelShutdown()
	err = first.replica.Shutdown(shutdownCtx)
	assert.NoError(err)

	out, err := client.Await(ctx, flowKey)
	if assert.NoError(err) {
		assert.Equal(workflow.StatusCompleted, out.Status, out.Error)
		assert.Equal(1, out.State.GetInt("redeliveries"))
		assert.Equal(0, out.State.GetInt("attempt")) // Sent again as it stood, not started over
		second := <-runs
		assert.True(second.replica != first.replica)
		// The step is sent again only once the first delivery's deadline has passed, so the two runs do not overlap
		assert.True(second.at.Sub(first.at) >= budget, "sent again %v after the first run", second.at.Sub(first.at))
	}
}

// TestForemanIntegration_WebSocketWorker checks that a step whose task's WebSocket client was cut off is sent again
// past the step's deadline, and that a client that the work did not reach is the task's answer, which fails the step.
func TestForemanIntegration_WebSocketWorker(t *testing.T) {
	t.Parallel()
	const budget = 3 * time.Second
	for faultCode, name := range map[string]string{
		"socket_gone": "gone",
		"severed":     "severed",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			ctx := t.Context()
			host := "websocket.worker." + name

			// Stands in for the relay of the HTTP ingress, whose client went away the first time
			var relayed atomic.Int32
			relay := connector.New("relay." + host).Init(func(c *connector.Connector) error {
				return c.Subscribe("Relay", func(w http.ResponseWriter, r *http.Request) error {
					if relayed.Add(1) == 1 {
						return errors.New("client went away", http.StatusGone, "["+faultCode+"]")
					}
					return nil
				}, sub.At("POST", "/relay"), sub.Web())
			})
			runs := make(chan time.Time, 8)
			gateway := connector.New(host).Init(func(c *connector.Connector) error {
				subscribeGraph(c, "Graph", ":428/graph", func() *workflow.Graph {
					g := workflow.NewGraph("Worker")
					g.SetURL("W", host+":428/w")
					g.AddTransition("W", workflow.End)
					return g
				})
				return c.Subscribe("W", func(w http.ResponseWriter, r *http.Request) error {
					var flow workflow.Flow
					err := json.UnmarshalRead(r.Body, workflow.RequestCarrier(&flow))
					if err != nil {
						return errors.Trace(err)
					}
					runs <- time.Now()
					_, err = c.Request(r.Context(), pub.POST("https://relay."+host+"/relay"))
					if err != nil {
						return errors.Trace(err)
					}
					flow.SetInt("redeliveries", flow.Redeliveries())
					return errors.Trace(json.MarshalWrite(w, workflow.ResultCarrier(&flow)))
				}, sub.At("POST", ":428/w"), sub.Task(struct{}{}, struct{}{}))
			})
			fmn := NewService()
			fmn.SetTimeBudget(budget)
			fmn.severedGrace = time.Millisecond
			tester := connector.New("client." + host)
			app := application.New()
			app.Add(fmn, relay, gateway, tester)
			app.RunInTest(t)

			out, err := foremanapi.NewClient(tester).Run(ctx, host+":428/graph", nil, nil)
			if !assert.NoError(err) {
				return
			}
			if faultCode == "socket_gone" {
				assert.Equal(workflow.StatusFailed, out.Status)
				assert.Len(runs, 1)
				return
			}
			assert.Equal(workflow.StatusCompleted, out.Status, out.Error)
			assert.Equal(1, out.State.GetInt("redeliveries"))
			first, second := <-runs, <-runs
			waited := second.Sub(first)
			assert.True(waited >= budget, "sent again after %v", waited)
		})
	}
}

// TestForemanIntegration_MintRedelivered checks that a step whose actor's token cannot be minted, because no
// microservice takes the mint, is sent again until it can be.
func TestForemanIntegration_MintRedelivered(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const host = "mint.redelivered"

	wf := connector.New(host).Init(func(c *connector.Connector) error {
		subscribeGraph(c, "Graph", ":428/graph", func() *workflow.Graph {
			g := workflow.NewGraph("Mint")
			g.SetURL("W", host+":428/w")
			g.AddTransition("W", workflow.End)
			return g
		})
		return c.Subscribe("W", func(w http.ResponseWriter, r *http.Request) error {
			var flow workflow.Flow
			err := json.UnmarshalRead(r.Body, workflow.RequestCarrier(&flow))
			if err != nil {
				return errors.Trace(err)
			}
			var actor struct {
				Sub string `json:"sub"`
			}
			_, err = frame.Of(r).ParseActor(&actor)
			if err != nil {
				return errors.Trace(err)
			}
			flow.SetString("sub", actor.Sub)
			return errors.Trace(json.MarshalWrite(w, workflow.ResultCarrier(&flow)))
		}, sub.At("POST", ":428/w"), sub.Task(struct{}{}, struct{}{}))
	})
	tester := connector.New("client." + host)
	app := application.New()
	app.Add(NewService(), wf, tester)
	app.RunInTest(t)

	client := foremanapi.NewClient(tester).WithOptions(pub.Actor(map[string]any{
		"iss": "https://access.token.core",
		"idp": "test.idp",
		"sub": "alice",
	}))
	flowKey, err := client.Create(ctx, host+":428/graph", nil, nil)
	if !assert.NoError(err) {
		return
	}

	// access.token.core comes up once a delivery failed to mint and the step waits to be sent again
	redelivered := func() bool {
		steps, err := client.History(ctx, flowKey)
		if err != nil {
			return false
		}
		for _, s := range steps {
			if s.Redeliveries > 0 {
				return true
			}
		}
		return false
	}
	for !redelivered() {
		if !assert.NoError(ctx.Err()) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	tokens := accesstoken.NewService()
	app.Add(tokens)
	err = tokens.Startup(ctx)
	if !assert.NoError(err) {
		return
	}

	out, err := client.Await(ctx, flowKey)
	if assert.NoError(err) {
		assert.Equal(workflow.StatusCompleted, out.Status, out.Error)
		assert.Equal("alice", out.State.GetString("sub"))
	}
	steps, err := client.History(ctx, flowKey)
	if assert.NoError(err) {
		redeliveries := 0
		for _, s := range steps {
			redeliveries = max(redeliveries, s.Redeliveries)
		}
		assert.True(redeliveries >= 1, "expected at least one redelivery, got %d", redeliveries)
	}
}
