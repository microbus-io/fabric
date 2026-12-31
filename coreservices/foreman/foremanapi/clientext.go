/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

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

package foremanapi

import (
	"context"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
)

// RunAndParse creates a flow, starts it, blocks until it stops, then unmarshals the outcome's State into result, unless
// result is nil. A workflow that fails is not an error: inspect outcome.Status and outcome.Error to learn whether it
// succeeded. If State cannot be unmarshaled, the outcome is returned along with the error. If the time budget of the
// request runs out first, RunAndParse fails with a 408 and the flow keeps running, with no key by which to await or
// cancel it, so in production use [Client.Create] and [Client.AwaitAndParse].
func (_c Client) RunAndParse(ctx context.Context, workflowURL string, initialState any, opts *workflow.FlowOptions, result any) (outcome *workflow.FlowOutcome, err error) {
	outcome, err = _c.Run(ctx, workflowURL, initialState, opts)
	if err != nil {
		return outcome, errors.Trace(err)
	}
	if result != nil && outcome != nil {
		err = outcome.State.Parse(result)
		if err != nil {
			return outcome, errors.Trace(err)
		}
	}
	return outcome, nil
}

// AwaitAndParse blocks until the flow closes or is interrupted, then unmarshals the outcome's State into result, unless
// result is nil. A flow that failed is not an error: inspect outcome.Status. If State cannot be unmarshaled, the outcome
// is returned along with the error. If the time budget of the request runs out first, AwaitAndParse fails with a 408 and
// the flow keeps running: call it again to keep waiting.
func (_c Client) AwaitAndParse(ctx context.Context, flowKey string, result any) (outcome *workflow.FlowOutcome, err error) {
	outcome, err = _c.Await(ctx, flowKey)
	if err != nil {
		return outcome, errors.Trace(err)
	}
	if result != nil && outcome != nil {
		err = outcome.State.Parse(result)
		if err != nil {
			return outcome, errors.Trace(err)
		}
	}
	return outcome, nil
}

// PollAndParse waits for the flow to stop for up to 80% of the time budget of the request, and returns its outcome. If the
// flow stopped, it unmarshals the outcome's State into result, unless result is nil. If not, outcome.Stopped() is false,
// which is not an error, and result is left untouched: call PollAndParse again to keep waiting. If State cannot be
// unmarshaled, the outcome is returned along with the error.
func (_c Client) PollAndParse(ctx context.Context, flowKey string, result any) (outcome *workflow.FlowOutcome, err error) {
	outcome, err = _c.Poll(ctx, flowKey)
	if err != nil {
		return outcome, errors.Trace(err)
	}
	if result != nil && outcome != nil && outcome.Stopped() {
		err = outcome.State.Parse(result)
		if err != nil {
			return outcome, errors.Trace(err)
		}
	}
	return outcome, nil
}

// SnapshotAndParse returns the current outcome of the flow without waiting, and unmarshals its State into result, unless
// result is nil. The State of a running, an interrupted or a terminated flow is empty, which leaves result untouched. If
// State cannot be unmarshaled, the outcome is returned along with the error.
func (_c Client) SnapshotAndParse(ctx context.Context, flowKey string, result any) (outcome *workflow.FlowOutcome, err error) {
	outcome, err = _c.Snapshot(ctx, flowKey)
	if err != nil {
		return outcome, errors.Trace(err)
	}
	if result != nil && outcome != nil {
		err = outcome.State.Parse(result)
		if err != nil {
			return outcome, errors.Trace(err)
		}
	}
	return outcome, nil
}
