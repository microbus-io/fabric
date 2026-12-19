package foreman

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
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
// {"graph": ...} wrapper the workflow endpoint serves. An ack timeout of the URL is a 503, and a 404 returned by the
// endpoint means no such graph. Implements engine.Host.
func (svc *Service) LoadGraph(ctx context.Context, workflowURL string) (*workflow.Graph, error) {
	u := workflowURL
	if !strings.Contains(u, "://") {
		u = "https://" + u
	}
	opts := []pub.Option{
		pub.Method("GET"),
		pub.URL(u),
	}
	// A subgraph is loaded on the engine's context, which carries the flow's baggage but no actor
	if frame.Of(ctx).Get(frame.HeaderActor) == "" {
		actorToken, err := svc.mintActorToken(ctx)
		if errors.FaultCode(err) == "ack_timeout" {
			return nil, errors.Trace(err, http.StatusServiceUnavailable)
		}
		if errors.FaultCode(err) == "severed" {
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
		if errors.FaultCode(err) == "ack_timeout" {
			return nil, errors.Trace(err, http.StatusServiceUnavailable)
		}
		if errors.FaultCode(err) == "severed" {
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
		return nil, errors.Trace(err, http.StatusBadRequest)
	}
	return &wrapper.Graph, nil
}

// ExecuteTask dispatches one task over the bus: it mints an actor token from the flow's baggage, POSTs
// the flow's request carrier to the task URL, and reads the task's result carrier back onto the flow so the
// engine sees the changes and any control signals (goto/retry/sleep/interrupt/subgraph) the task armed.
// A step that was not delivered is sent again later with flow.Redeliver, and fails with a 503 once the waits pass
// the RedeliveryHorizon: when no microservice takes the task, when the mint of its token fails for the moment, such
// as while the database of a claims transformer is down, or when its work was cut off, which waits past the step's deadline
// too. Every other error is the task's, and is returned undecorated. A task that
// arms flow.Redeliver itself fails, since that is the host's alone. Implements engine.Host.
func (svc *Service) ExecuteTask(ctx context.Context, taskURL string, flow *workflow.Flow) error {
	actorToken, err := svc.mintActorToken(ctx)
	if err != nil {
		// The task was not sent, so it can be sent later. A 4xx is for good, other than a timeout or a rate limit
		status := errors.StatusCode(err)
		isTemporary := errors.FaultCode(err) == "ack_timeout" || status >= 500 ||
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
	}
	if actorToken != "" {
		opts = append(opts, pub.Token(actorToken))
	}
	// The engine already bounded ctx with the step's time budget; svc.Request honors that deadline.
	httpRes, err := svc.Request(ctx, opts...)
	if err != nil {
		switch errors.FaultCode(err) {
		case "ack_timeout":
			// The task never ran. The engine cannot count this - it never sees the ack timeout.
			gaveUp, err := svc.redeliver(flow, err, 0)
			if err == nil {
				svc.IncrementAckTimeouts(ctx, 1, taskURL, "retry")
			} else if gaveUp {
				svc.IncrementAckTimeouts(ctx, 1, taskURL, "giveup")
			}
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
// backoff starts at about a second and doubles up to about an hour, both scaled by one random factor so that the steps
// that waited on one microservice do not all arrive when it returns. It returns the flow's cancellation as is.
func (svc *Service) redeliver(flow *workflow.Flow, err error, wait time.Duration) (gaveUp bool, _ error) {
	spread := 0.8 + 0.4*rand.Float64()
	yield, redeliverErr := flow.Redeliver(
		time.Duration(float64(time.Second)*spread), 2.0, time.Duration(float64(time.Hour)*spread),
		svc.RedeliveryHorizon(),
	)
	if redeliverErr != nil {
		return false, errors.Trace(redeliverErr)
	}
	if !yield {
		return true, failedForGood(err)
	}
	flow.Sleep(wait)
	return false, nil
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
// The iss/idp swap mirrors the legacy foreman: the minted token's issuer is the actor's original identity
// provider.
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
	iss = stripProto(iss)
	if iss == "" {
		return "", errors.New("actor has no iss claim", http.StatusBadRequest)
	}
	actorClaims["iss"] = actorClaims["idp"]
	delete(actorClaims, "idp")
	token, err := accesstokenapi.NewClient(svc).ForHost(iss).Mint(ctx, actorClaims)
	switch errors.StatusCode(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", nil // A claims transformer refused the actor, such as a user who was deleted
	}
	if err != nil {
		return "", errors.Trace(err)
	}
	return token, nil
}

// stripProto removes the scheme (e.g. "https://") from a URL, returning the bare host/path.
func stripProto(u string) string {
	_, right, cut := strings.Cut(u, "://")
	if !cut {
		return u
	}
	return right
}
