package foreman

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"

	"github.com/microbus-io/fabric/coreservices/accesstoken/accesstokenapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
)

// This file implements the dwarf engine.Host interface for the Microbus transport. The engine owns the
// orchestration; these two methods are the only seam to the bus:
//   - LoadGraph   - GET the workflow graph over the bus.
//   - ExecuteTask - mint the actor token from baggage, POST the flow to the task, redeliver what was not delivered.

// LoadGraph fetches a workflow graph by issuing a GET to its URL over the bus, as the flow's actor, and decoding the
// {"graph": ...} wrapper the workflow endpoint serves. A request that no microservice took is a 503, and a 404
// returned by the endpoint means no such graph. Implements engine.Host.
func (svc *Service) LoadGraph(ctx context.Context, workflowURL string) (*workflow.Graph, error) {
	u := workflowURL
	if !strings.Contains(u, "://") {
		u = "https://" + u
	}
	opts := []pub.Option{
		pub.Method("GET"),
		pub.URL(u),
		pub.GrantURL("GET https://*:0/{path...}"),
	}
	// A subgraph is loaded on the engine's context, which carries the flow's baggage but no actor
	if frame.Of(ctx).Get(frame.HeaderActor) == "" {
		actorToken, err := svc.mintActorToken(ctx)
		if errors.FaultCode(err) == "undelivered" {
			return nil, errors.Trace(err, http.StatusServiceUnavailable)
		}
		if isUndelivered(err) {
			return nil, failedForGood(err) // The spawn fails, and a redelivery of the calling task replays its failure
		}
		if err != nil {
			return nil, errors.Trace(err)
		}
		if actorToken != "" {
			opts = append(opts, pub.Token(actorToken))
		}
	}
	httpRes, err := svc.Request(ctx, opts...)
	if err != nil {
		if errors.FaultCode(err) == "undelivered" {
			return nil, errors.Trace(err, http.StatusServiceUnavailable)
		}
		if isUndelivered(err) {
			return nil, failedForGood(err) // The spawn fails, and a redelivery of the calling task replays its failure
		}
		if errors.StatusCode(err) == http.StatusNotFound {
			return nil, nil
		}
		return nil, errors.Trace(err)
	}
	var wrapper struct {
		Graph workflow.Graph `json:"graph"`
	}
	err = json.NewDecoder(httpRes.Body).Decode(&wrapper)
	if err != nil {
		return nil, errors.Trace(err)
	}
	err = wrapper.Graph.Validate()
	if err != nil {
		return nil, errors.Trace(err) // A mistake of the workflow's author, and not of the caller
	}
	return &wrapper.Graph, nil
}

// ExecuteTask dispatches one task over the bus: it mints an actor token from the flow's baggage, POSTs
// the flow's request carrier to the task URL, and reads the task's result carrier back onto the flow so the
// engine sees the changes and any control signals (goto/retry/sleep/interrupt/subgraph) the task armed.
// A step that was not delivered is sent again later with flow.Redeliver, and fails with a 503 once the waits pass
// the RedeliveryHorizon: when no microservice takes the task, when the mint of its token fails for the moment, such
// as while the database of a claims transformer is down, when the WebSocket client that the task passed the work to is
// gone, or when its work was cut off, which waits past the step's deadline too. Every other error is the task's, and is
// returned undecorated. A task that arms flow.Redeliver itself fails, since that is the host's alone. Implements
// engine.Host.
func (svc *Service) ExecuteTask(ctx context.Context, taskURL string, flow *workflow.Flow) error {
	actorToken, err := svc.mintActorToken(ctx)
	if err != nil {
		// The task was not sent, so it can be sent later. A 4xx is for good, other than a timeout, a rate limit, or work
		// that was cut off or did not reach its WebSocket client
		status := errors.StatusCode(err)
		isTemporary := errors.FaultCode(err) == "undelivered" || isUndelivered(err) || status >= 500 ||
			status == http.StatusRequestTimeout || status == http.StatusTooManyRequests
		if isTemporary && !errors.Is(err, context.Canceled) {
			_, err = svc.redeliver(flow, err, 0)
			return err // No trace
		}
		return errors.Trace(err)
	}
	body, err := json.Marshal(workflow.RequestCarrier(flow))
	if err != nil {
		return errors.Trace(err)
	}
	u := taskURL
	if !strings.Contains(u, "://") {
		u = "https://" + u
	}
	opts := []pub.Option{
		pub.Method("POST"),
		pub.URL(u),
		pub.Body(body),
		pub.ContentType("application/json"),
		pub.GrantURL("POST https://*:0/{path...}"),
	}
	if actorToken != "" {
		opts = append(opts, pub.Token(actorToken))
	}
	// The engine already bounded ctx with the step's time budget; svc.Request honors that deadline.
	httpRes, err := svc.Request(ctx, opts...)
	if err != nil {
		switch errors.FaultCode(err) {
		case "undelivered":
			// The task never ran. The engine cannot count this - it never sees the fault code.
			gaveUp, err := svc.redeliver(flow, err, 0)
			if err == nil {
				svc.IncrementUndeliveredTasks(ctx, 1, taskURL, "retry")
			} else if gaveUp {
				svc.IncrementUndeliveredTasks(ctx, 1, taskURL, "giveup")
			}
			return err // No trace
		case "websocket_gone":
			// The worker, connected over a WebSocket, went away before the work reached it
			_, err = svc.redeliver(flow, err, 0)
			return err // No trace
		case "severed":
			// The task may still run until its deadline, and what it started a little longer, so wait 30 seconds more as
			// padding for safety
			var wait time.Duration
			if deadline, ok := ctx.Deadline(); ok {
				wait = time.Until(deadline) + cmp.Or(svc.severedGrace, 30*time.Second)
			}
			_, err = svc.redeliver(flow, err, wait)
			return err // No trace
		}
		return errors.Trace(err)
	}
	respBody, err := io.ReadAll(httpRes.Body)
	if err != nil {
		return errors.Trace(err)
	}
	err = json.Unmarshal(respBody, workflow.ResultCarrier(flow))
	if err != nil {
		return errors.Trace(err)
	}
	err = workflow.ValidateResult(flow)
	return errors.Trace(err)
}

// redeliver has the engine send the step again after its backoff plus wait, and returns nil. Once the backoff would
// pass the RedeliveryHorizon, it gives up and fails the step with the error that kept it from being delivered. The
// backoff doubles from a second up to an hour, each delay shortened at random by up to a fifth so that the steps that
// waited on one microservice do not all arrive when it returns. It returns the flow's cancellation as is.
func (svc *Service) redeliver(flow *workflow.Flow, err error, wait time.Duration) (gaveUp bool, _ error) {
	yield, redeliverErr := flow.Redeliver(time.Second, 2.0, time.Hour, 0.2, svc.RedeliveryHorizon())
	if redeliverErr != nil {
		return false, errors.Trace(redeliverErr)
	}
	if !yield {
		return true, failedForGood(err)
	}
	flow.Sleep(wait)
	return false, nil
}

// isUndelivered reports whether err, raised at any depth, is of work that was cut off, or that did not reach its WebSocket
// client.
func isUndelivered(err error) bool {
	code := errors.FaultCode(err)
	return code == "severed" || code == "websocket_gone"
}

// failedForGood returns err as a 503 without its fault code. The step fails with it for good, so that a parent flow
// that returns it from its flow.Subgraph, which a redelivery replays, does not take it for one to send again.
func failedForGood(err error) error {
	tracedErr := *errors.Convert(errors.Trace(err, http.StatusServiceUnavailable))
	tracedErr.FaultCode = ""
	return &tracedErr
}

// mintActorToken mints a fresh access token from the actor claims carried in the flow's baggage (captured
// from the original caller at Create), so the downstream task runs as that actor. Returns an empty token
// when the flow has no actor claims, or when a claims transformer refuses the actor with a 401 or a 403.
func (svc *Service) mintActorToken(ctx context.Context) (string, error) {
	baggage := workflow.BaggageFrom(ctx)
	if baggage.Len() == 0 {
		return "", nil
	}
	var actorClaims map[string]any
	err := baggage.Parse(&actorClaims)
	if err != nil {
		return "", errors.Trace(err, http.StatusBadRequest)
	}
	iss, _ := actorClaims["iss"].(string)
	if iss == "" {
		return "", errors.New("actor has no iss claim", http.StatusBadRequest)
	}
	token, err := accesstokenapi.NewClient(svc).Mint(ctx, actorClaims)
	switch errors.StatusCode(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", nil // A claims transformer refused the actor, such as a user who was deleted
	}
	if err != nil {
		return "", errors.Trace(err)
	}
	return token, nil
}
