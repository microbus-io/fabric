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

package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/service"
	"github.com/microbus-io/fabric/trc"
	"go.opentelemetry.io/otel/trace"
)

// The phases of a connector's life. A connector starts up once: once it has started, or failed to, it ends shut down.
const (
	notStarted = iota
	startingUp
	startedUp
	shuttingDown
	shutDown
)

// SetOnStartup sets the function to be called during the starting up of the microservice, when its configs are
// available and it can call other microservices. If the function returns an error, the microservice fails to start up,
// and OnShutdown is called to clean up. SetOnStartup must be called before the microservice starts up.
func (c *Connector) SetOnStartup(handler service.StartupHandler) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	c.onStartup = handler
	return nil
}

// SetOnShutdown sets the function to be called during the shutting down of the microservice. The function is also
// called if the startup fails once OnStartup was called, so it has to handle resources that OnStartup did not get to
// set up. SetOnShutdown must be called before the microservice starts up.
func (c *Connector) SetOnShutdown(handler service.ShutdownHandler) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	c.onShutdown = handler
	return nil
}

/*
Startup starts up the microservice by connecting to the messaging bus, calling OnStartup, and activating the
subscriptions. A microservice starts up once: once it has started, or failed to, Startup returns an error.

The deadline on ctx, if any, applies to the whole operation, OnStartup included. When ctx is done, so is the context of
OnStartup, but Startup waits for OnStartup to return, even past the deadline. The startup then fails, even if OnStartup
returned without an error. If startup fails, the microservice is shut down with a budget of its own of 8 seconds, which
includes calling OnShutdown if OnStartup was called.

In the PROD deployment, Startup fails if the connection to NATS does not use TLS.
*/
func (c *Connector) Startup(ctx context.Context) (err error) {
	if !c.phase.CompareAndSwap(notStarted, startingUp) {
		return errors.New("already started once")
	}
	defer func() {
		if c.phase.CompareAndSwap(startingUp, shutDown) {
			c.runtimeCancel()
			c.lifetimeCancel()
		}
	}()
	if c.initErr != nil {
		return errors.Trace(c.initErr)
	}
	if c.hostname == "" {
		return errors.New("hostname is not set")
	}

	// Identify the environment deployment
	if c.deployment == "" {
		if deployment := env.Get("MICROBUS_DEPLOYMENT"); deployment != "" {
			err := c.setDeployment(deployment)
			if err != nil {
				return errors.Trace(err)
			}
		}
		if c.deployment == "" && c.underTest {
			c.deployment = TESTING
		}
		if c.deployment == "" {
			c.deployment = LOCAL
			natsURL := env.Get("MICROBUS_NATS")
			if natsURL != "" && !isLocalNATS(natsURL) {
				c.deployment = PROD
			}
		}
	}
	c.configLock.Lock()
	configSetEarly := c.configSetEarly
	c.configLock.Unlock()
	if configSetEarly && c.deployment != TESTING {
		return errors.New("setting value of config property is not allowed outside %s deployment", TESTING)
	}

	// Determine the communication plane
	if c.plane == "" {
		if plane := env.Get("MICROBUS_PLANE"); plane != "" {
			err := c.setPlane(plane)
			if err != nil {
				return errors.Trace(err)
			}
		}
		if c.plane == "" && c.underTest {
			c.plane = planeOfTest(c.underTestName, testRunID)
		}
		if c.plane == "" && c.deployment == LOCAL {
			c.plane = projectPlane()
		}
		if c.plane == "" {
			c.plane = "microbus"
		}
	}

	// Determine the geographic locality
	if c.locality == "" {
		if locality := env.Get("MICROBUS_LOCALITY"); locality != "" {
			err := c.setLocality(locality)
			if err != nil {
				return errors.Trace(err)
			}
		}
	}
	c.locality, err = determineCloudLocality(c.locality)
	if err != nil {
		return errors.Trace(err)
	}

	// Call shutdown to clean up, if there's an error.
	// All errors must be assigned to err.
	span := trc.NewSpan(nil)
	startTime := time.Now()
	defer func() {
		// err is the named return value
		if err != nil {
			c.LogError(ctx, "Starting up", "error", err)
			// OpenTelemetry: record the error
			span.SetError(err)
			c.ForceTrace(ctx)
		} else {
			span.SetOK(http.StatusOK)
		}
		span.End()
		_ = c.RecordHistogram(
			ctx,
			"microbus_callback_duration_seconds",
			time.Since(startTime).Seconds(),
			"name", "OnStartup",
			"type", "lifecycle",
			"error", func() string {
				if err != nil {
					return "ERROR"
				}
				return "OK"
			}(),
		)
		if err != nil {
			// Clean up with a budget of its own, not what remains of the startup budget
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failedStartupCleanupBudget)
			c.phase.Store(shuttingDown)
			c.shutdown(cleanupCtx, false)
			cancel()
		}
	}()
	// OpenTelemetry: init
	err = c.initMeter(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	err = c.initTracer(ctx)
	if err != nil {
		return errors.Trace(err)
	}

	// OpenTelemetry: create a span for the callback
	ctx, span = c.StartSpan(ctx, "startup", trc.Internal())

	// Initialize logger
	err = c.initLogger(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	c.LogInfo(ctx, "Startup")

	// Connect to the transport.
	err = c.transportConn.Open(ctx, c.hostname, c)
	if err != nil {
		return errors.Trace(err)
	}

	// Refuse an unencrypted transport in PROD before sending anything over it
	err = c.refuseInsecureTransport(ctx, c.transportConn.Secure())
	if err != nil {
		return errors.Trace(err)
	}

	c.maxFragmentSize = c.transportConn.MaxPayload() - headerReserve
	if c.maxFragmentSize < 64<<10 {
		return errors.New("message size limit is too restrictive")
	}
	c.networkRoundtrip = c.transportConn.Latency()
	c.ackTimeout = c.networkRoundtrip
	c.LogInfo(ctx, "Transport latency", "latency", c.networkRoundtrip)

	// Configure the fragment-reassembly caches now that the round-trip time is known.
	c.requestDefrags.configureSweeper(8 * c.ackTimeout)
	c.responseDefrags.configureSweeper(8 * c.ackTimeout)
	err = c.cachedMulticasts.SetMaxAge(c.ackTimeout)
	if err != nil {
		return errors.Trace(err)
	}

	// Subscribe to the response subject
	c.responseSub, err = c.transportConn.QueueSubscribe(subjectOfResponseSub(c.plane, c.hostname, c.id), c.id, c.onResponse)
	if err != nil {
		return errors.Trace(err)
	}

	// Fetch configs
	err = c.refreshConfig(ctx, false)
	if err != nil {
		return errors.Trace(err)
	}
	c.logConfigs(ctx)

	// Register the :888 control subscriptions, but don't yet activate them
	err = c.subscribeControl()
	if err != nil {
		return errors.Trace(err)
	}

	// Call the callback function
	c.onStartupCalled = true
	if c.onStartup != nil {
		stopWatch := c.logOverdue(ctx, "OnStartup")
		stopProgress := c.logStillStarting(ctx, 20*time.Second)
		err = errors.CatchPanic(func() error {
			return c.onStartup(ctx)
		})
		stopProgress()
		stopWatch()
		if err != nil {
			return errors.Trace(err)
		}
	}

	// A startup that ran out of time fails, even if OnStartup returned without an error
	if ctx.Err() != nil {
		return errors.Trace(ctx.Err())
	}

	// Go live, unless OnStartup already did
	err = c.ActivateAutomaticSubscriptions()
	if err != nil {
		return errors.Trace(err)
	}

	// Fetch the configs again, since a refresh sent before the microservice went live did not reach it
	if c.deployment != TESTING {
		refreshCtx, cancel := context.WithTimeout(ctx, c.defaultTimeBudget)
		refreshErr := c.refreshConfig(refreshCtx, true)
		cancel()
		if refreshErr != nil {
			c.LogWarn(ctx, "Refreshing configs at startup", "error", refreshErr)
		}
	}
	c.seams.Checkpoint(ctx, checkpointBeforeStartedUp)
	if ctx.Err() != nil {
		return errors.Trace(ctx.Err())
	}

	c.startupTime = time.Now().UTC()
	c.markStartedUp()
	return nil
}

// refuseInsecureTransport returns an error in PROD if the transport is not secure, and logs a warning in LAB.
func (c *Connector) refuseInsecureTransport(ctx context.Context, secure bool) error {
	if secure {
		return nil
	}
	switch c.deployment {
	case PROD:
		return errors.New("refusing to start over an insecure transport, connect to NATS with TLS", "deployment", c.deployment)
	case LAB:
		c.LogWarn(ctx, "Insecure transport, connect to NATS with TLS")
	}
	return nil
}

/*
Shutdown shuts down the microservice by deactivating its subscriptions, calling OnShutdown, and disconnecting from the
messaging bus. If OnShutdown returns an error, Shutdown completes nonetheless and then returns an error.

The deadline on ctx, if any, applies to the whole operation. The requests in flight, the tickers and the goroutines
launched with [Connector.Go] have up to half of that time to complete before their contexts are cancelled, and up to a
quarter of it to return after that. If ctx has no deadline, these are 4 and 2 seconds. Work that ignores the
cancellation can still be running during OnShutdown, so release resources in a way that late work fails on cleanly.

OnShutdown and the teardown share what's left. Steps that need time are skipped once ctx is done, and steps that need
none, such as disconnecting, still run. OnShutdown is called in any case, and Shutdown waits for it to return, even past
the deadline.

Shutdown does not wait for the requests on subscriptions marked sub.Manual, which take requests until OnShutdown takes
them off with [Connector.DeactivateSubscription]. One that is still active after OnShutdown is taken off without waiting
for its requests.

Shutdown returns an error if the microservice is not started. While the microservice is starting up, wait for Startup to
return, or cancel its context.
*/
func (c *Connector) Shutdown(ctx context.Context) (err error) {
	if !c.phase.CompareAndSwap(startedUp, shuttingDown) {
		if c.isPhase(startingUp) {
			return errors.New("starting up")
		}
		return errors.New("not started")
	}
	return c.shutdown(ctx, true)
}

// shutdown shuts the microservice down, once its phase is shuttingDown, whether it was started up or failed to.
func (c *Connector) shutdown(ctx context.Context, wasStartedUp bool) (err error) {
	// OpenTelemetry: create a span using the caller's ctx so its deadline propagates.
	ctx, span := c.StartSpan(ctx, "shutdown", trc.Internal())

	startTime := time.Now()
	var lastErr error

	// Stop all tickers
	err = c.stopTickers()
	if err != nil {
		lastErr = errors.Trace(err)
	}

	// Stop the fragment sweepers in the prepare phase (like tickers) so their goroutines exit before teardown.
	c.requestDefrags.stop()
	c.responseDefrags.stop()

	// Deactivate the auto subscriptions. Manual subscriptions (distributed caches, Python venv
	// handlers, etc.) stay active so OnShutdown code can still use them, and take them off.
	err = c.deactivateAutoSubs(ctx)
	if err != nil {
		lastErr = errors.Trace(err)
	}

	// Drain what runs on the runtime context: the requests on the automatic subscriptions, the ticker invocations
	// and the goroutines launched with Go. Then cancel it, and give what still runs a moment to observe the
	// cancellation, so that none of it overlaps OnShutdown unless it ignores the cancellation.
	runtimeSoftDrain, runtimeHardDrain := c.requestDrainBudgets(ctx)
	softDeadline := time.Now().Add(runtimeSoftDrain)
	undrained := drainOps(ctx, softDeadline, c.runtimeOps.Load)
	if undrained == 0 && wasStartedUp { // An observer may be among those that still run
		c.observeLastMetrics(ctx, softDeadline)
	}
	c.runtimeCancel()
	// Even when the first drain found nothing, a launch counted just before the cancellation may still be running
	undrained = drainOps(ctx, time.Now().Add(runtimeHardDrain), c.runtimeOps.Load)
	if undrained > 0 {
		c.LogWarn(ctx, "Unable to drain runtime operations",
			"ops", int(undrained),
		)
	}

	// Call OnShutdown to clean up while the lifetime context is still valid, the transport
	// is up and outbound calls work. The requests on the automatic subscriptions have completed, other
	// than any that outlasted the drain, and Go refuses to launch goroutines. User code that owns input of its own, or
	// manual subscriptions, drains them here, bounded by ctx.
	if c.onStartupCalled && c.onShutdown != nil {
		stopWatch := c.logOverdue(ctx, "OnShutdown")
		err = errors.CatchPanic(func() error {
			return c.onShutdown(ctx)
		})
		stopWatch()
		if err != nil {
			lastErr = errors.Trace(err)
		}
	}

	// Take off the manual subscriptions that OnShutdown left active, without draining them
	err = c.deactivateLeftoverSubs(ctx)
	if err != nil {
		lastErr = errors.Trace(err)
	}

	// Cancel the lifetime context, which ends the requests still in flight on the subscriptions
	// left active and what the connector launched on their behalf
	c.lifetimeCancel()

	// Hard drain: short tail for cancellation-aware goroutines to exit after observing it.
	hardDrain := c.shutdownDrainBudget(ctx)
	undrained = drainOps(ctx, time.Now().Add(hardDrain), c.lifetimeOps.Load)
	if undrained > 0 {
		c.LogWarn(ctx, "Unable to drain pending operations",
			"ops", int(undrained),
		)
	}

	// The mandatory teardown runs on the same context, capped at teardownBudget, so it gets
	// only what remains of the shutdown budget. Unsubscribing and disconnecting the transport
	// still run with no time left; the OTel flush does not.
	mctx, mcancel := context.WithTimeout(ctx, teardownBudget)
	defer mcancel()

	// Unsubscribe from the response subject
	if c.responseSub != nil {
		err = c.responseSub.Unsubscribe()
		if err != nil {
			lastErr = errors.Trace(err)
		}
		c.responseSub = nil
	}

	// Last chance to log an error
	if lastErr != nil {
		c.LogError(mctx, "Shutting down", "error", lastErr)
		// OpenTelemetry: record the error
		span.SetError(lastErr)
		c.ForceTrace(mctx)
	}
	_ = c.RecordHistogram(
		mctx,
		"microbus_callback_duration_seconds",
		time.Since(startTime).Seconds(),
		"name", "OnShutdown",
		"type", "lifecycle",
		"error", func() string {
			if lastErr != nil {
				return "ERROR"
			}
			return "OK"
		}(),
	)

	// Final log entry, recorded while the meter and tracer are still live so its log counter and span event are
	// captured before their providers are flushed.
	c.LogInfo(mctx, "Shutdown")
	span.End()

	// Disconnect the transport and flush the telemetry at the same time, returning a panic of any of them
	steps := []func(){
		func() { c.transportConn.Close() },
		func() { _ = c.termLogger(mctx) },
		func() { _ = c.termTracer(mctx) },
		func() { _ = c.termMeter(mctx) },
	}
	panics := make([]error, len(steps))
	var wg sync.WaitGroup
	for i, step := range steps {
		wg.Go(func() {
			panics[i] = errors.CatchPanic(func() error {
				step()
				return nil
			})
		})
	}
	wg.Wait()
	lastErr = errors.Join(append([]error{lastErr}, panics...)...)

	// Drop fragment reassemblies still in flight.
	c.requestDefrags.clear()
	c.responseDefrags.clear()

	c.phase.Store(shutDown)

	return lastErr
}

// teardownBudget caps the mandatory teardown steps of Shutdown (unsubscribing, disconnecting, flushing OTel),
// which run on the shutdown context and get only what remains of it.
// The per-export OTLP timeout (see OTel docs) governs each network attempt within that.
const teardownBudget = 2 * time.Second

// failedStartupCleanupBudget is the time allotted to shutting down after a failed startup.
const failedStartupCleanupBudget = 8 * time.Second

// overdueGrace is how long a lifecycle callback can keep running once its context is done before it is logged as
// overdue.
const overdueGrace = time.Second

// logOverdue logs an error if the named lifecycle callback is still running overdueGrace after ctx is done, whether
// ctx ended while it ran or was already done when it began. The returned function stops the watch, and is called
// once the callback returns.
func (c *Connector) logOverdue(ctx context.Context, callback string) (stop func()) {
	returned := make(chan struct{})
	go func() {
		select {
		case <-returned:
			return
		case <-ctx.Done():
		}
		timer := time.NewTimer(overdueGrace)
		defer timer.Stop()
		select {
		case <-returned:
		case <-timer.C:
			c.LogError(ctx, "Callback overdue",
				"callback", callback,
				"error", ctx.Err(),
			)
		}
	}()
	return func() {
		close(returned)
	}
}

// logStillStarting logs at every interval that OnStartup is still running. The returned function stops it, and is
// called once the callback returns.
func (c *Connector) logStillStarting(ctx context.Context, interval time.Duration) (stop func()) {
	returned := make(chan struct{})
	startTime := time.Now()
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-returned:
				return
			case <-ticker.C:
				c.LogInfo(ctx, "Still starting up",
					"elapsed", time.Since(startTime).Round(time.Second),
				)
			}
		}
	}()
	return func() {
		close(returned)
	}
}

// drainOps polls count until it returns zero, the deadline passes or ctx is done, and returns its last count. A zero
// deadline sets no limit.
func drainOps(ctx context.Context, deadline time.Time, count func() int32) (undrained int32) {
	const pollInterval = 20 * time.Millisecond
	for count() > 0 && ctx.Err() == nil && (deadline.IsZero() || time.Now().Before(deadline)) {
		wait := pollInterval
		if !deadline.IsZero() {
			wait = min(wait, time.Until(deadline))
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	return count()
}

// requestDrainBudgets returns how long shutdown waits for requests in flight, and for the other work on the runtime
// context, before and after it cancels them: a half and a quarter of what remains of ctx, or 4s and 2s when ctx has no
// deadline.
func (c *Connector) requestDrainBudgets(ctx context.Context) (soft, hard time.Duration) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 4 * time.Second, 2 * time.Second
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return 0, 0
	}
	return remaining / 2, remaining / 4
}

// shutdownDrainBudget returns how long shutdown waits for what runs after it cancels the lifetime context: a quarter
// of what remains past teardownBudget, between 100ms and 2s but no more than what remains.
func (c *Connector) shutdownDrainBudget(ctx context.Context) time.Duration {
	const (
		maxDrain = 2 * time.Second
		minDrain = 100 * time.Millisecond
	)
	deadline, ok := ctx.Deadline()
	if !ok {
		return maxDrain
	}
	remaining := time.Until(deadline) - teardownBudget
	if remaining <= 0 {
		return 0
	}
	return min(max(remaining/4, minDrain), maxDrain, remaining)
}

// IsStarted reports whether the microservice has successfully started up and has not begun to shut down.
func (c *Connector) IsStarted() bool {
	return c.isPhase(startedUp)
}

// isPhase checks if the microservice is in any of the indicates lifecycle phases.
func (c *Connector) isPhase(phase ...int) bool {
	actual := int(c.phase.Load())
	for _, p := range phase {
		if p == actual {
			return true
		}
	}
	return false
}

// Lifetime returns a context that is valid until OnShutdown returns, when it is cancelled.
// Use it as the root context of long-lived goroutines that OnStartup launches and OnShutdown stops, such as worker
// pools, and of outbound calls that should outlive the request that made them.
func (c *Connector) Lifetime() context.Context {
	return c.lifetimeCtx
}

// runtime returns the context that the requests on the automatic subscriptions, the ticker invocations and the
// goroutines launched with Go run on. It is a child of the lifetime context, and shutdown cancels it before
// OnShutdown.
func (c *Connector) runtime() context.Context {
	return c.runtimeCtx
}

// captureInitErr captures errors during the pre-start phase of the connector.
// If such an error occurs, the connector fails to start.
// This is useful since errors can be ignored during initialization.
func (c *Connector) captureInitErr(err error) error {
	if err != nil && c.initErr == nil && c.isPhase(notStarted) {
		c.initErr = err
	}
	return err
}

/*
Go launches a goroutine that runs f on a context carrying the actor, baggage and trace span of ctx, but not its deadline
or cancellation. The errors and panics of f are logged.

The goroutine may outlive the request that launched it, but not the start of the microservice's shutdown: shutdown waits
for up to half of its budget for the goroutine to complete, then cancels its context, and gives it up to a quarter of the
budget to return before it calls OnShutdown. A goroutine that ignores the cancellation can still be running during
OnShutdown.

You can call Go from OnStartup on. Before that, and once shutdown cancels that context, which includes OnShutdown, Go
returns an error and does not run f.

Use Go for work that finishes. A loop that runs for the microservice's lifetime belongs on a goroutine of its own,
rooted in [Connector.Lifetime] and stopped by OnShutdown.
*/
func (c *Connector) Go(ctx context.Context, f func(ctx context.Context) (err error)) error {
	if !c.isPhase(startedUp, startingUp, shuttingDown) {
		return errors.New("not started")
	}
	// Count the goroutine before checking the context, so that a shutdown either waits for it or it finds the context
	// cancelled
	c.runtimeOps.Add(1)
	c.lifetimeOps.Add(1)
	if c.seams.Enabled() {
		c.seams.Checkpoint(c.Lifetime(), checkpointGoCounted)
	}
	runtime := c.runtime()
	if runtime.Err() != nil {
		c.lifetimeOps.Add(-1)
		c.runtimeOps.Add(-1)
		return errors.New("shutting down")
	}
	c.launch(runtime, ctx, f, func() {
		c.runtimeOps.Add(-1)
	})
	return nil
}

// goLifetime launches a goroutine as Go does, but in the lifetime context, which stays valid through OnShutdown. The
// connector launches the work it does on behalf of a request this way, since a request on a manual subscription can
// arrive during OnShutdown.
func (c *Connector) goLifetime(ctx context.Context, f func(ctx context.Context) (err error)) error {
	if !c.isPhase(startedUp, startingUp, shuttingDown) {
		return errors.New("not started")
	}
	// Count the goroutine before checking the context, so that a shutdown either waits for it or it finds the context
	// cancelled
	c.lifetimeOps.Add(1)
	lifetime := c.Lifetime()
	if lifetime.Err() != nil {
		c.lifetimeOps.Add(-1)
		return errors.New("shut down")
	}
	c.launch(lifetime, ctx, f, nil)
	return nil
}

// launch runs f on a goroutine, on a child of parent that carries the frame and the span of ctx. The caller has
// counted it in lifetimeOps, which launch releases once f returns, after it calls done, if not nil.
func (c *Connector) launch(parent context.Context, ctx context.Context, f func(ctx context.Context) (err error), done func()) {
	subCtx := frame.ContextWithClonedFrameOf(parent, ctx)              // Copy the original frame headers
	subCtx = trace.ContextWithSpan(subCtx, trace.SpanFromContext(ctx)) // Copy the tracing context
	subCtx, span := c.StartSpan(subCtx, "Goroutine", trc.Consumer())

	go func() {
		err := errors.CatchPanic(func() error {
			return errors.Trace(f(subCtx))
		})
		if err != nil {
			c.LogError(subCtx, "Goroutine", "error", err)
			// OpenTelemetry: record the error
			span.SetError(err)
		}
		span.End() // Before the shutdown can stop waiting for the goroutine and take the tracer down
		if done != nil {
			done()
		}
		c.lifetimeOps.Add(-1)
	}()
}

/*
Parallel executes multiple jobs in parallel, waits for all of them to complete, and returns the first error it
encounters. A job that panics counts as one that returns an error. Jobs are passed a cancelable subcontext of ctx that
is canceled when any job errors, allowing the remaining jobs to abandon their work early.

Use Parallel to call multiple other microservices at the same time rather than wait for them one after the other. The
error does not identify the job that failed, so Parallel isn't suited for jobs that update data and have to be rolled
back on failure.
*/
func (c *Connector) Parallel(ctx context.Context, jobs ...func(ctx context.Context) (err error)) error {
	n := len(jobs)
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errChan := make(chan error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	c.lifetimeOps.Add(int32(n))
	for _, j := range jobs {
		go func() {
			defer c.lifetimeOps.Add(-1)
			defer wg.Done()
			err := errors.CatchPanic(func() error {
				return j(subCtx)
			})
			if err != nil {
				errChan <- err
				cancel()
			}
		}()
	}
	wg.Wait()
	close(errChan)
	for e := range errChan {
		if e != nil {
			return e // NoTrace
		}
	}
	return nil
}

// testRunID tells this run of the tests of a package apart from others.
var testRunID = utils.RandomIdentifier(12)

// planeOfTest returns a plane that the connectors of one test share, but not with those of another test, nor with those
// of the same test in another run at the same time.
func planeOfTest(testName string, runID string) string {
	h := sha256.Sum256([]byte(runID + "|" + testName))
	return hex.EncodeToString(h[:8])
}

// projectPlane returns the plane of the project that contains the working directory, or an empty string if there is
// no go.mod in the working directory or any of its ancestors. It is computed once per process.
var projectPlane = sync.OnceValue(func() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return planeOfProject(wd)
})

// planeOfProject returns a plane named after the nearest directory, starting at dir and walking up, that contains a
// go.mod file. The name is lowercased, and hashed if it contains characters other than letters and digits. An empty
// string is returned if no such directory exists.
func planeOfProject(dir string) string {
	for {
		info, err := os.Stat(filepath.Join(dir, "go.mod"))
		if err == nil && !info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	name := strings.ToLower(filepath.Base(dir))
	if name != "" && strings.IndexFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) < 0 {
		return name
	}
	h := sha256.Sum256([]byte(name))
	return hex.EncodeToString(h[:8])
}

// isLocalNATS reports whether every broker of a comma-separated NATS server URL list is on the local machine.
// Each URL is parsed as nats.go parses it, with a scheme assumed when it has none.
func isLocalNATS(natsURL string) bool {
	found := false
	for server := range strings.SplitSeq(natsURL, ",") {
		server = strings.TrimSpace(server)
		if server == "" {
			continue
		}
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		u, err := url.Parse(server)
		if err != nil {
			return false
		}
		switch strings.ToLower(u.Hostname()) {
		case "localhost", "127.0.0.1", "0.0.0.0", "::1":
		default:
			return false
		}
		found = true
	}
	return found
}

// determineCloudLocality determines the locality from the instance meta-data when hosted on AWS or GCP.
func determineCloudLocality(cloudProvider string) (locality string, err error) {
	var httpReq *http.Request
	switch strings.ToUpper(cloudProvider) {
	case "AWS":
		// https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/instancedata-data-retrieval.html
		// https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/instancedata-data-categories.html
		httpReq, _ = http.NewRequest("GET", "http://169.254.169.254/latest/meta-data/placement/availability-zone", nil)
	case "GCP":
		// https://cloud.google.com/compute/docs/metadata/querying-metadata
		// https://cloud.google.com/compute/docs/metadata/predefined-metadata-keys
		httpReq, _ = http.NewRequest("GET", "http://metadata.google.internal/computeMetadata/v1/instance/zone", nil)
		httpReq.Header.Set("Metadata-Flavor", "Google")
	default:
		return cloudProvider, nil
	}

	client := http.Client{
		Timeout: 2 * time.Second,
	}
	res, err := client.Do(httpReq)
	if err != nil {
		return "", errors.Trace(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", errors.New("determining %s AZ", strings.ToUpper(cloudProvider))
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return "", errors.Trace(err)
	}
	locality = localityOfZone(cloudProvider, string(body))
	err = httpx.ValidateHostname(locality)
	if err != nil {
		return "", errors.New("unexpected %s AZ '%s': %w", strings.ToUpper(cloudProvider), string(body), err)
	}
	return locality, nil
}

// localityOfZone returns the locality of an availability zone, as the cloud provider's metadata names it.
func localityOfZone(cloudProvider string, zone string) string {
	zone = strings.TrimSpace(zone)
	split := -1
	switch strings.ToUpper(cloudProvider) {
	case "AWS":
		split = len(zone) - 1 // us-east-1a
	case "GCP":
		zone = zone[strings.LastIndex(zone, "/")+1:] // projects/415104041262/zones/us-east1-a
		split = strings.IndexAny(zone, "0123456789")
	}
	if split < 0 {
		return zone
	}
	return zone[:split] + "-" + zone[split:] // us-east-1-a
}
