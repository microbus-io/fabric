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

// Application is a collection of microservices that run in a single process and share the same lifecycle. Create one with
// [New].
//
// While the app is starting up or shutting down, calls to Add, Remove, Startup and Shutdown wait for it to finish. An
// OnStartup or OnShutdown callback must therefore not call them, since it would deadlock. It can call Interrupt.
type Application struct {
	groups     []group
	sig        chan os.Signal
	plane      string
	deployment string
	mux        sync.Mutex
}

// New creates an application without microservices. Add them with [Application.Add], then call [Application.Run], or
// [Application.RunInTest] in a test.
//
// The app takes its plane of communication and its deployment from the MICROBUS_PLANE and MICROBUS_DEPLOYMENT environment
// variables, as they are set when New is called.
func New() *Application {
	app := &Application{
		sig:        make(chan os.Signal, 1),
		plane:      env.Get("MICROBUS_PLANE"),
		deployment: env.Get("MICROBUS_DEPLOYMENT"),
	}
	return app
}

/*
Add adds microservices to the app as a group, without starting them. [Application.Run], [Application.Startup] and
[Application.RunInTest] start the microservices of a group in parallel, and the groups one after the other, in the order
that they were added.

Add sets the plane and the deployment of each microservice to those of the app, even if you set them on the microservice
before. If the MICROBUS_PLANE or MICROBUS_DEPLOYMENT environment variable is not set, the microservice uses its default
instead. A microservice that has already started keeps its own.

In the following example, A is started first, then B1 and B2 in parallel, and finally C1 and C2 in parallel.

	app := application.New()
	app.Add(a)
	app.Add(b1, b2)
	app.Add(c1, c2)
	err := app.Run()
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

// Remove removes microservices from the app without shutting them down. A microservice that is running keeps running on
// the same plane of communication, and the app no longer shuts it down, so you have to.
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

/*
Startup starts the microservices of the app that are not running. Microservices that were added together start in
parallel, and each group starts only after those added before it have started.

Startup is all or nothing. It fails if a microservice fails to start, or if ctx is done before every microservice has
started. It then starts no further groups, and shuts down the microservices that this call started, in reverse order.
That shutdown has a time budget of 8 seconds, or the duration in the MICROBUS_SHUTDOWN_TIME_BUDGET environment variable
if that is shorter. The returned error joins the errors of the startup with those of the shutdown.

The deadline on ctx, if any, applies to the startup as a whole, but Startup waits for every OnStartup and OnShutdown
callback to return, even past the deadline.

You can call Startup again to start microservices that were added since, and those that are running are left alone. A
microservice starts only once, so the call fails if the app still has one that was shut down or that failed to start.
*/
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

/*
Shutdown shuts down the microservices of the app that are running, in the reverse order of their startup. Microservices
that were added together shut down in parallel. If one fails to shut down, the others are still shut down, and the
returned error joins the errors of all that failed, each with the hostname of its microservice.

The deadline on ctx, if any, applies to the shutdown as a whole. Each group of microservices gets half of the time that
remains, and the last group gets all of it, so the time that a group does not use is left to the next ones. Shutdown
waits for every OnShutdown callback to return, even past the deadline.
*/
func (app *Application) Shutdown(ctx context.Context) error {
	app.mux.Lock()
	defer app.mux.Unlock()

	err := shutdownGroups(ctx, app.groups)
	return errors.Trace(err)
}

// WaitForInterrupt blocks until the process receives a SIGTERM or SIGINT, or until [Application.Interrupt] is called. Use
// it between [Application.Startup] and [Application.Shutdown]. [Application.Run] does not need it.
//
// These signals no longer end the process by themselves once WaitForInterrupt is called, even after it returns, so a
// second Ctrl-C does not cut a slow shutdown short.
func (app *Application) WaitForInterrupt() {
	signal.Notify(app.sig, syscall.SIGINT, syscall.SIGTERM)
	<-app.sig
}

// Interrupt tells the app to shut down, as a SIGINT or SIGTERM does. It returns without waiting for the shutdown.
//
// If [Application.Run] is still starting up the microservices, Interrupt cancels the startup, and Run shuts down those
// that started and returns an error. Otherwise, Run shuts the app down. Interrupt also ends
// [Application.WaitForInterrupt]. If neither was called yet, the interrupt takes effect when one is. Calling Interrupt
// again during the shutdown has no effect on it.
func (app *Application) Interrupt() {
	select {
	case app.sig <- syscall.SIGINT:
	default: // An interrupt is already pending
	}
}

/*
Run starts up the microservices of the app, waits for an interrupt, and then shuts them down. The interrupt is a SIGINT, a
SIGTERM or a call to [Application.Interrupt]. Run returns an error if the startup or the shutdown fails. If the startup
fails, the microservices that started are shut down first.

The startup has no time limit unless the MICROBUS_STARTUP_TIME_BUDGET environment variable sets one. The shutdown has 28
seconds, or the duration in MICROBUS_SHUTDOWN_TIME_BUDGET. Both take a positive duration such as "1m30s", and any other
value is ignored. The budget sets the deadline of the ctx of OnStartup and OnShutdown, but Run waits for every callback
to return, even past the deadline. During the shutdown, each group of microservices gets half of the time that remains,
and the last group all of it.

An interrupt during the startup cancels it, and Run returns an error once the microservices that started are shut down.

A second SIGINT or SIGTERM ends the process at once, without completing the shutdown, with exit code 128 plus the number
of the signal. One that arrives within a second of the first is ignored, since some process runners deliver the same
interrupt twice. Only signals count: if Interrupt began the shutdown, the first signal does not end the process, but the
second does.

To control the startup and the shutdown yourself, use [Application.Startup] and [Application.Shutdown].
*/
func (app *Application) Run() error {
	osSig := make(chan os.Signal, 1)
	signal.Notify(osSig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(osSig)

	// The first signal or call to Interrupt cancels the startup, if still running, and starts the shutdown.
	// A second signal ends the process.
	ctx, cancel := startupContext()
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

	err := app.Startup(ctx)
	cancel()
	if err != nil {
		return errors.Trace(err)
	}
	<-interrupted

	ctx, cancelShutdown := context.WithTimeout(context.Background(), shutdownBudget())
	defer cancelShutdown()
	err = app.Shutdown(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// duplicateSignalWindow is how soon after the first signal another one is taken as the same signal delivered twice.
const duplicateSignalWindow = time.Second

// startupContext returns the context that Run starts up on. It has a deadline only if MICROBUS_STARTUP_TIME_BUDGET
// sets one.
func startupContext() (ctx context.Context, cancel context.CancelFunc) {
	budget := envDurationOrDefault("MICROBUS_STARTUP_TIME_BUDGET", 0)
	if budget <= 0 {
		return context.WithCancel(context.Background())
	}
	return context.WithTimeout(context.Background(), budget)
}

// shutdownBudget returns the duration in MICROBUS_SHUTDOWN_TIME_BUDGET, or 28 seconds.
func shutdownBudget() time.Duration {
	return envDurationOrDefault("MICROBUS_SHUTDOWN_TIME_BUDGET", 28*time.Second)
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

/*
RunInTest starts up the microservices of the app for the duration of a test, and shuts them down when the test and its
subtests complete. The startup and the shutdown each have a time budget of 8 seconds, but RunInTest waits for every
OnStartup and OnShutdown callback to return, even past the deadline.

If the startup fails, RunInTest fails the test and ends it at once, so there is no need to check the returned error, which
is always nil. If the shutdown fails, the test fails too.

RunInTest sets the deployment of the microservices to TESTING, and their plane of communication to a random one that
isolates them from other apps. These replace the values that you set on a microservice, and those of the MICROBUS_PLANE
and MICROBUS_DEPLOYMENT environment variables. A microservice that has already started keeps its own.
*/
func (app *Application) RunInTest(t testing.TB) error {
	app.mux.Lock()
	app.plane = utils.RandomIdentifier(12)
	app.deployment = connector.TESTING
	for _, g := range app.groups {
		for _, s := range g {
			s.SetPlane(app.plane)
			s.SetDeployment(app.deployment)
		}
	}
	app.mux.Unlock()

	assert := testarossa.For(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second*8)
		shutdownErr := app.Shutdown(ctx)
		cancel()
		assert.NoError(shutdownErr)
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*8)
	startupErr := app.Startup(ctx)
	cancel()
	if !assert.NoError(startupErr) {
		t.FailNow()
	}
	return nil
}
