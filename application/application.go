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

package application

import (
	"context"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/service"
	"github.com/microbus-io/testarossa"
)

// Application is a collection of microservices that run in a single process and share the same lifecycle.
type Application struct {
	groups     []group
	sig        chan os.Signal
	plane      string
	deployment string
	mux        sync.Mutex
}

// New creates a new application.
// An application is a collection of microservices that run in a single process and share the same lifecycle.
// A unique plane of communication is used to isolate the app if it is running in a unit test environment.
func New() *Application {
	app := &Application{
		sig:        make(chan os.Signal, 1),
		plane:      env.Get("MICROBUS_PLANE"),
		deployment: env.Get("MICROBUS_DEPLOYMENT"),
	}
	return app
}

/*
Add adds a collection of microservices to be managed by the app.
Added microservices are not started up immediately. An explicit call to [Startup] or [Run] is required.
Microservices that are added together are started in parallel.
Otherwise, microservices are started sequentially in order of inclusion.

In the following example, A is started first, then B1 and B2 in parallel, and finally C1 and C2 in parallel.

	app := application.New()
	app.Add(a)
	app.Add(b1, b2)
	app.Add(c1, c2)
	app.Run()
*/
func (app *Application) Add(services ...service.Service) {
	app.mux.Lock()
	g := group{}
	for _, s := range services {
		s.SetPlane(app.plane)
		s.SetDeployment(app.deployment)
	}
	g = append(g, services...)
	app.groups = append(app.groups, g)
	app.mux.Unlock()
}

// Remove removes the microservices from under management of the app.
// Removed microservices are not shut down automatically and remain running on the same plane of communications.
func (app *Application) Remove(services ...service.Service) {
	toRemove := map[service.Service]bool{}
	for _, s := range services {
		toRemove[s] = true
	}
	app.mux.Lock()
	for gi := range app.groups {
		g := group{}
		for si := range app.groups[gi] {
			s := app.groups[gi][si]
			if !toRemove[s] {
				g = append(g, s)
			}
		}
		if len(app.groups[gi]) != len(g) {
			app.groups[gi] = g
		}
	}
	app.mux.Unlock()
}

// Startup starts all unstarted microservices included in this app.
// Microservices that are included together are started in parallel together.
// Otherwise, microservices are started sequentially in order of inclusion.
// Startup is all or nothing: if a microservice fails to start, or the context is done before every microservice
// has started, the microservices that this call started are shut down again in reverse order, within 8 seconds
// or the budget in MICROBUS_SHUTDOWN_TIME_BUDGET if that is shorter, and the returned error joins the startup
// error with any shutdown error.
// The context deadline is used to limit the time allotted to the operation, but Startup waits for every
// OnStartup and OnShutdown callback to return, so one that ignores its context can hold it up past the deadline.
// A microservice that fails to start is not retried. Calling Startup again starts every microservice that has not
// started, such as those added since, and leaves running the ones that are; a microservice that was shut down cannot
// start again.
func (app *Application) Startup(ctx context.Context) error {
	app.mux.Lock()
	defer app.mux.Unlock()

	err := startupGroups(ctx, app.groups)
	return errors.Trace(err)
}

// startupGroups starts the groups sequentially. If a group fails, or ctx is done before the last group has
// started, it shuts down the microservices that it started, in reverse order.
func startupGroups(ctx context.Context, groups []group) error {
	var started []group
	for _, g := range groups {
		startedByUs, err := g.Startup(ctx)
		started = append(started, startedByUs)
		if err == nil && ctx.Err() != nil && len(startedByUs) > 0 {
			// A microservice can finish starting after the deadline
			err = errors.Trace(ctx.Err())
		}
		if err != nil {
			return errors.Join(err, rollbackGroups(ctx, started))
		}
	}
	return nil
}

// rollbackBudget is the most time allotted to shutting down the microservices of a failed startup.
const rollbackBudget = 8 * time.Second

// rollbackGroups shuts down the groups in reverse order after a failed startup, within rollbackBudget or the
// shutdown budget if that is shorter, rather than what remains of the startup budget.
func rollbackGroups(ctx context.Context, groups []group) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), min(rollbackBudget, shutdownBudget()))
	defer cancel()
	return shutdownGroups(ctx, groups)
}

// shutdownGroups shuts down the groups in reverse order. When ctx has a deadline, each group gets half of what
// remains of it, and the last group that has a started microservice all of it, so that the groups that shut down
// first get precedence and the time a group does not use carries over to the next.
func shutdownGroups(ctx context.Context, groups []group) error {
	last := 0
	for i := range groups {
		if slices.ContainsFunc(groups[i], service.Service.IsStarted) {
			last = i
			break
		}
	}
	var errs []error
	for i := len(groups) - 1; i >= 0; i-- {
		groupCtx, cancel := ctx, context.CancelFunc(func() {})
		deadline, ok := ctx.Deadline()
		if ok && i > last && time.Until(deadline) > 0 {
			groupCtx, cancel = context.WithDeadline(ctx, time.Now().Add(time.Until(deadline)/2))
		}
		errs = append(errs, groups[i].Shutdown(groupCtx))
		cancel()
	}
	return errors.Join(errs...)
}

// Shutdown shuts down all started microservices included in this app in the reverse order of their starting up.
// A microservice that fails to shut down does not stop the others from shutting down.
// The returned error joins the error of each microservice that failed, naming its hostname.
// The context deadline limits the time allotted to the operation. Each group gets half of what remains of it, and the
// last group with a started microservice all of it, so the time a group does not use carries over to the next. Shutdown waits for every
// OnShutdown callback to return, so one that ignores its context can hold it up past the deadline.
func (app *Application) Shutdown(ctx context.Context) error {
	app.mux.Lock()
	defer app.mux.Unlock()

	err := shutdownGroups(ctx, app.groups)
	return errors.Trace(err)
}

// WaitForInterrupt blocks until an interrupt is received through
// a SIGTERM, SIGINT or a call to interrupt.
func (app *Application) WaitForInterrupt() {
	signal.Notify(app.sig, syscall.SIGINT, syscall.SIGTERM)
	<-app.sig
}

// Interrupt the app. A call during Run's startup cancels the startup, which then fails and rolls back, so Run
// returns an error. A call once Run has started shuts the app down, as a SIGINT or SIGTERM does.
func (app *Application) Interrupt() {
	app.sig <- syscall.SIGINT
}

// Run starts up all microservices included in this app, waits for interrupt, then shuts them down.
// Defaults: 120 seconds for startup and 24 seconds for shutdown. The 24-second shutdown budget sits
// under Kubernetes' 30-second default terminationGracePeriodSeconds, leaving ~6 seconds for the
// runtime and orchestrator to finalize before SIGKILL. Kubernetes does not impose a comparable
// hard ceiling on startup (startup probes and progressDeadlineSeconds are operator-tuned and much
// longer), so 120 seconds gives microservices headroom to warm caches, load ML models, or wait on
// slow dependencies. Override either via the env vars MICROBUS_STARTUP_TIME_BUDGET /
// MICROBUS_SHUTDOWN_TIME_BUDGET. The chosen budget is applied as a deadline on the ctx passed to
// each microservice's OnStartup / OnShutdown.
//
// A SIGINT or SIGTERM received during startup cancels it, and the microservices that started are shut
// down again, as after any failed startup. After the first signal, a second one ends the process at once
// with exit code 128 plus the signal number, unless it arrives within a second of the first, which is taken
// as the same interrupt delivered twice. Only OS signals count: a shutdown begun by [Application.Interrupt] is
// ended by the second OS signal, not the first. Otherwise, Run waits for every callback to return.
// For programmatic control, use [Application.Startup] and [Application.Shutdown] directly.
func (app *Application) Run() error {
	osSig := make(chan os.Signal, 1)
	signal.Notify(osSig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(osSig)

	// The first signal or call to Interrupt cancels the startup, if still running, and starts the shutdown.
	// A second signal ends the process.
	ctx, cancel := context.WithTimeout(context.Background(), startupBudget())
	defer cancel()
	interrupted := make(chan struct{})
	runDone := make(chan struct{})
	defer close(runDone)
	go func() {
		var firstSignal time.Time
		select {
		case <-osSig:
			firstSignal = time.Now()
		case <-app.sig:
		case <-runDone:
			return
		}
		close(interrupted)
		cancel()
		for {
			select {
			case sig := <-osSig:
				if firstSignal.IsZero() || time.Since(firstSignal) < duplicateSignalWindow {
					// The first signal, or the first delivered again
					if firstSignal.IsZero() {
						firstSignal = time.Now()
					}
					continue
				}
				exitCode := 1
				if n, ok := sig.(syscall.Signal); ok {
					exitCode = 128 + int(n)
				}
				os.Exit(exitCode)
			case <-runDone:
				return
			}
		}
	}()

	err := errors.CatchPanic(func() error {
		return app.Startup(ctx)
	})
	cancel()
	if err != nil {
		return errors.Trace(err)
	}
	<-interrupted

	ctx, cancelShutdown := context.WithTimeout(context.Background(), shutdownBudget())
	defer cancelShutdown()
	err = errors.CatchPanic(func() error {
		return app.Shutdown(ctx)
	})
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// duplicateSignalWindow is how soon after the first signal another one is taken as the same signal delivered twice.
const duplicateSignalWindow = time.Second

// startupBudget returns the duration in MICROBUS_STARTUP_TIME_BUDGET, or 120 seconds.
func startupBudget() time.Duration {
	return envDurationOrDefault("MICROBUS_STARTUP_TIME_BUDGET", 120*time.Second)
}

// shutdownBudget returns the duration in MICROBUS_SHUTDOWN_TIME_BUDGET, or 24 seconds.
func shutdownBudget() time.Duration {
	return envDurationOrDefault("MICROBUS_SHUTDOWN_TIME_BUDGET", 24*time.Second)
}

// envDurationOrDefault reads a duration env var via the env package, falling back to def when
// unset or unparseable. Unparseable values are silently treated as unset so a typo never
// reduces the budget to zero.
func envDurationOrDefault(name string, def time.Duration) time.Duration {
	v := env.Get(name)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// RunInTest starts up all microservices included in this app, waits for the test to finish, then shuts them down.
// A random plane of communication is used to isolate the testing app from other apps.
// Errors in startup or shutdown will fail the test.
func (app *Application) RunInTest(t testing.TB) error {
	app.plane = utils.RandomIdentifier(12)
	app.deployment = connector.TESTING
	for _, g := range app.groups {
		for _, s := range g {
			s.SetPlane(app.plane)
			s.SetDeployment(app.deployment)
		}
	}

	assert := testarossa.For(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second*8)
		shutdownErr := errors.CatchPanic(func() error {
			return app.Shutdown(ctx)
		})
		cancel()
		assert.NoError(shutdownErr)
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*8)
	startupErr := errors.CatchPanic(func() error {
		return app.Startup(ctx)
	})
	cancel()
	if !assert.NoError(startupErr) {
		t.FailNow()
	}
	return nil
}
