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
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/configurator"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

func TestApplication_StartStop(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	alpha := connector.New("alpha.start.stop.application")
	beta := connector.New("beta.start.stop.application")
	app := New()
	app.Add(alpha, beta)

	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())

	err := app.Startup(ctx)
	assert.NoError(err)

	assert.True(alpha.IsStarted())
	assert.True(beta.IsStarted())

	err = app.Shutdown(ctx)
	assert.NoError(err)

	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())
}

func TestApplication_Interrupt(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	con := connector.New("interrupt.application")
	app := New()
	app.Add(con)

	ch := make(chan bool)
	go func() {
		err := app.Startup(ctx)
		assert.NoError(err)
		go func() {
			app.WaitForInterrupt()
			err := app.Shutdown(ctx)
			assert.NoError(err)
			ch <- true
		}()
		ch <- true
	}()

	<-ch
	assert.True(con.IsStarted())
	app.Interrupt()
	<-ch
	assert.False(con.IsStarted())
}

func TestApplication_NoConflict(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create first testing app
	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	alpha := connector.New("no.conflict.application")
	alpha.Subscribe("ID",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("alpha"))
			return nil
		},
		sub.At("GET", "id"),
		sub.Web(),
	)
	appAlpha := New()
	appAlpha.Add(alpha)
	env.Pop("MICROBUS_PLANE")
	env.Pop("MICROBUS_DEPLOYMENT")

	// Create second testing app
	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	beta := connector.New("no.conflict.application")
	beta.Subscribe("ID",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("beta"))
			return nil
		},
		sub.At("GET", "id"),
		sub.Web(),
	)
	appBeta := New()
	appBeta.Add(beta)
	env.Pop("MICROBUS_PLANE")
	env.Pop("MICROBUS_DEPLOYMENT")

	// Start the apps
	err := appAlpha.Startup(ctx)
	assert.NoError(err)
	defer appAlpha.Shutdown(ctx)
	err = appBeta.Startup(ctx)
	assert.NoError(err)
	defer appBeta.Shutdown(ctx)

	// Assert different planes of communication
	assert.NotEqual(alpha.Plane(), beta.Plane())
	assert.Equal(connector.TESTING, alpha.Deployment())
	assert.Equal(connector.TESTING, beta.Deployment())

	// Alpha should never see beta
	for range 32 {
		response, err := alpha.GET(ctx, "https://no.conflict.application/id")
		assert.NoError(err)
		body, err := io.ReadAll(response.Body)
		assert.NoError(err)
		assert.Equal("alpha", string(body))
	}

	// Beta should never see alpha
	for range 32 {
		response, err := beta.GET(ctx, "https://no.conflict.application/id")
		assert.NoError(err)
		body, err := io.ReadAll(response.Body)
		assert.NoError(err)
		assert.Equal("beta", string(body))
	}
}

func TestApplication_DependencyStart(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	newPair := func() (alpha, beta *connector.Connector) {
		// Alpha is dependent on beta to start
		alpha = connector.New("alpha.dependency.start.application")
		alpha.SetOnStartup(func(ctx context.Context) error {
			_, err := alpha.Request(ctx, pub.GET("https://beta.dependency.start.application/ok"))
			return errors.Trace(err)
		})
		// Beta takes a moment to start
		beta = connector.New("beta.dependency.start.application")
		beta.Subscribe("Ok",
			func(w http.ResponseWriter, r *http.Request) error {
				return nil
			},
			sub.At("GET", "/ok"),
			sub.Web(),
		)
		beta.SetOnStartup(func(ctx context.Context) error {
			time.Sleep(time.Millisecond * 100)
			return nil
		})
		return alpha, beta
	}

	// In one group, alpha fails, since a failed startup is not retried
	alpha, beta := newPair()
	app := New()
	app.Add(alpha, beta)
	err := app.Startup(ctx)
	assert.Error(err)
	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())

	// In a later group, alpha starts once beta has
	alpha, beta = newPair()
	app = New()
	app.Add(beta)
	app.Add(alpha)
	err = app.Startup(ctx)
	assert.NoError(err)
	app.Shutdown(ctx)
}

func TestApplication_FailStart(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	startupTimeout := time.Second

	// Alpha fails to start
	failCount := 0
	alpha := connector.New("alpha.fail.start.application")
	alpha.SetOnStartup(func(ctx context.Context) error {
		failCount++
		return errors.New("oops")
	})

	// Beta starts without a hitch
	beta := connector.New("beta.fail.start.application")

	app := New()
	app.Add(alpha, beta)
	t0 := time.Now()
	shortCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	err := app.Startup(shortCtx)
	cancel()
	dur := time.Since(t0)
	assert.Error(err)
	assert.Equal(1, failCount) // Not retried
	assert.True(dur < startupTimeout)
	// Beta started, and was shut down again when alpha failed
	assert.False(beta.IsStarted())
	assert.False(alpha.IsStarted())

	err = app.Shutdown(ctx)
	assert.NoError(err)
	assert.False(beta.IsStarted())
	assert.False(alpha.IsStarted())
}

func TestApplication_FailStartRollsBackEarlierGroups(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	// Alpha was running before, beta starts in the first group, gamma fails in the second
	alpha := connector.New("alpha.rollback.application")
	beta := connector.New("beta.rollback.application")
	var betaShutdowns atomic.Int32
	beta.SetOnShutdown(func(ctx context.Context) error {
		betaShutdowns.Add(1)
		return nil
	})
	gammaErr := errors.New("gamma failure")
	gamma := connector.New("gamma.rollback.application")
	gamma.SetOnStartup(func(ctx context.Context) error {
		return gammaErr
	})

	app := New()
	app.Add(alpha)
	err := app.Startup(ctx)
	assert.NoError(err)
	app.Add(beta)
	app.Add(gamma)

	shortCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err = app.Startup(shortCtx)
	cancel()
	if assert.Error(err) {
		assert.True(errors.Is(err, gammaErr))
	}
	assert.True(alpha.IsStarted())
	assert.False(beta.IsStarted())
	assert.Equal(int32(1), betaShutdowns.Load())
	assert.False(gamma.IsStarted())

	err = app.Shutdown(ctx)
	assert.NoError(err)
	assert.False(alpha.IsStarted())
}

type failStartupService struct {
	*connector.Connector
	cause     error
	attempted chan<- struct{}
}

func (s *failStartupService) Startup(ctx context.Context) error {
	s.attempted <- struct{}{}
	return s.cause
}

func TestApplication_ReportsAllStartupFailures(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	attempted := make(chan struct{}, 2)
	alphaErr := errors.New("alpha failure")
	betaErr := errors.New("beta failure")
	app := New()
	app.Add(
		&failStartupService{connector.New("alpha.fail.group"), alphaErr, attempted},
		&failStartupService{connector.New("beta.fail.group"), betaErr, attempted},
	)
	go func() {
		for range 2 {
			select {
			case <-attempted:
			case <-ctx.Done():
				return
			}
		}
		cancel()
	}()
	err := app.Startup(ctx)
	if assert.Error(err) {
		assert.True(errors.Is(err, alphaErr))
		assert.True(errors.Is(err, betaErr))
		assert.Contains(err.Error(), "alpha.fail.group")
		assert.Contains(err.Error(), "beta.fail.group")
	}
}

// countStartupService counts the calls to Startup whose context was already done.
type countStartupService struct {
	*connector.Connector
	late *atomic.Int32
}

func (s *countStartupService) Startup(ctx context.Context) error {
	if ctx.Err() != nil {
		s.late.Add(1)
	}
	return errors.Trace(ctx.Err())
}

func TestApplication_RunStartupDeadline(t *testing.T) {
	// No parallel: overrides environment variables
	assert := testarossa.For(t)
	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	defer env.Pop("MICROBUS_PLANE")
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_DEPLOYMENT")

	// startupRemaining runs an app and returns the time that its OnStartup is given, or 0 if it has no deadline
	startupRemaining := func(budget string) (remaining time.Duration) {
		env.Push("MICROBUS_STARTUP_TIME_BUDGET", budget)
		defer env.Pop("MICROBUS_STARTUP_TIME_BUDGET")
		app := New()
		con := connector.New("run.startup.deadline.application")
		con.SetOnStartup(func(ctx context.Context) error {
			deadline, ok := ctx.Deadline()
			if ok {
				remaining = time.Until(deadline)
			}
			return nil
		})
		app.Add(con)
		done := make(chan error, 1)
		go func() {
			done <- app.Run()
		}()
		for !con.IsStarted() && len(done) == 0 {
			time.Sleep(time.Millisecond)
		}
		app.Interrupt()
		assert.NoError(<-done)
		return remaining
	}

	assert.Zero(startupRemaining(""))
	assert.Zero(startupRemaining("not a duration"))
	remaining := startupRemaining("30m")
	assert.True(remaining > 29*time.Minute && remaining <= 30*time.Minute, remaining)
}

// TestApplication_NoStartupPastDeadline pins that a microservice whose turn comes after the startup's deadline is not
// started, since it can start only once.
func TestApplication_NoStartupPastDeadline(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var late atomic.Int32
	var grp group
	for range 200 {
		grp = append(grp, &countStartupService{connector.New("no.startup.past.deadline.application"), &late})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	_, err := grp.Startup(ctx)
	assert.Error(err)
	assert.True(time.Since(t0) < 150*time.Millisecond)
	assert.True(late.Load() <= 2, "%d late", late.Load()) // The deadline can pass just before the call
}

func TestApplication_ShutdownContinuesPastFailures(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	// The later group shuts down first, and both of its members fail
	betaErr := errors.New("beta failure")
	gammaErr := errors.New("gamma failure")
	alpha := connector.New("alpha.shutdown.failures.application")
	beta := connector.New("beta.shutdown.failures.application")
	beta.SetOnShutdown(func(ctx context.Context) error { return betaErr })
	gamma := connector.New("gamma.shutdown.failures.application")
	gamma.SetOnShutdown(func(ctx context.Context) error { return gammaErr })
	app := New()
	app.Add(alpha)
	app.Add(beta, gamma)

	err := app.Startup(ctx)
	assert.NoError(err)

	err = app.Shutdown(ctx)
	if assert.Error(err) {
		assert.True(errors.Is(err, betaErr))
		assert.True(errors.Is(err, gammaErr))
		assert.Contains(err.Error(), beta.Hostname())
		assert.Contains(err.Error(), gamma.Hostname())
	}
	// The earlier group is still shut down
	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())
	assert.False(gamma.IsStarted())
}

func TestApplication_ShutdownBudgetPerGroup(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	// Each microservice records the budget its OnShutdown is given, and the first two spend part of it
	budgets := map[string]time.Duration{}
	var mux sync.Mutex
	recorder := func(name string, spend time.Duration) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			deadline, _ := ctx.Deadline()
			mux.Lock()
			budgets[name] = time.Until(deadline)
			mux.Unlock()
			time.Sleep(spend)
			return nil
		}
	}
	alpha := connector.New("alpha.shutdown.budget.application")
	alpha.SetOnShutdown(recorder("alpha", 0))
	beta := connector.New("beta.shutdown.budget.application")
	beta.SetOnShutdown(recorder("beta", 500*time.Millisecond))
	gamma := connector.New("gamma.shutdown.budget.application")
	gamma.SetOnShutdown(recorder("gamma", time.Second))
	app := New()
	app.Add(alpha)
	app.Add(beta)
	app.Add(gamma)
	err := app.Startup(ctx)
	assert.NoError(err)

	shutdownCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err = app.Shutdown(shutdownCtx)
	assert.NoError(err)

	// Gamma shuts down first with half of the 4s and spends 1s, beta gets half of the 3s that remain and spends 0.5s,
	// and alpha, the last, gets the 2.5s that remain
	within := func(name string, want time.Duration) {
		got := budgets[name]
		assert.True(got > want-300*time.Millisecond && got <= want, "%s got %v, want about %v", name, got, want)
	}
	within("gamma", 2*time.Second)
	within("beta", 1500*time.Millisecond)
	within("alpha", 2500*time.Millisecond)
}

func TestApplication_ShutdownBudgetOfLastStartedGroup(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	// The first group is emptied, so the second is the last group with anything to shut down
	var budget time.Duration
	alpha := connector.New("alpha.shutdown.budget.last.application")
	beta := connector.New("beta.shutdown.budget.last.application")
	beta.SetOnShutdown(func(ctx context.Context) error {
		deadline, _ := ctx.Deadline()
		budget = time.Until(deadline)
		return nil
	})
	app := New()
	app.Add(alpha)
	app.Add(beta)
	err := app.Startup(ctx)
	assert.NoError(err)
	app.Remove(alpha)
	defer alpha.Shutdown(ctx)

	shutdownCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err = app.Shutdown(shutdownCtx)
	assert.NoError(err)
	assert.True(budget > 3700*time.Millisecond && budget <= 4*time.Second, "budget %v", budget)
}

func TestApplication_Remove(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	alpha := connector.New("alpha.remove.application")
	beta := connector.New("beta.remove.application")

	app := New()
	app.Add(alpha, beta)
	err := app.Startup(ctx)
	assert.NoError(err)
	assert.True(alpha.IsStarted())
	assert.True(beta.IsStarted())
	assert.Equal(alpha.Plane(), beta.Plane())

	app.Remove(beta)
	assert.True(alpha.IsStarted())
	assert.True(beta.IsStarted())
	assert.Equal(alpha.Plane(), beta.Plane())

	err = app.Shutdown(ctx)
	assert.NoError(err)
	assert.False(alpha.IsStarted())
	assert.True(beta.IsStarted()) // Should remain up because no longer under management of the app

	err = beta.Shutdown(ctx)
	assert.NoError(err)
	assert.False(beta.IsStarted())
}

func TestApplication_Run(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	con := connector.New("run.application")
	config := configurator.NewService()
	app := New()
	app.Add(config)
	app.Add(con)

	go func() {
		err := app.Run()
		assert.NoError(err)
	}()

	time.Sleep(2 * time.Second)
	assert.True(con.IsStarted())
	assert.True(config.IsStarted())

	app.Interrupt()

	time.Sleep(time.Second)
	assert.False(con.IsStarted())
	assert.False(config.IsStarted())
}

func TestApplication_RunInterruptedDuringStartup(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	alpha, beta, entered := newSlowStartingApp("run.interrupted.application")
	app := New()
	app.Add(alpha)
	app.Add(beta)

	done := make(chan error, 1)
	go func() {
		done <- app.Run()
	}()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("startup did not reach the second group")
	}
	assert.True(alpha.IsStarted())

	app.Interrupt()
	select {
	case err := <-done:
		assert.Error(err)
	case <-time.After(8 * time.Second):
		t.Fatal("run did not return")
	}
	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())
}

// newSlowStartingApp returns two microservices, the second of which closes entered when its OnStartup is
// called and then waits for its context to be done.
func newSlowStartingApp(hostnameSuffix string) (alpha, beta *connector.Connector, entered <-chan struct{}) {
	alpha = connector.New("alpha." + hostnameSuffix)
	beta = connector.New("beta." + hostnameSuffix)
	ch := make(chan struct{})
	var once sync.Once
	beta.SetOnStartup(func(ctx context.Context) error {
		once.Do(func() { close(ch) })
		<-ctx.Done()
		return ctx.Err()
	})
	return alpha, beta, ch
}

// lateStartService starts its connector at once, but returns only once its context is done.
type lateStartService struct {
	*connector.Connector
}

func (s *lateStartService) Startup(ctx context.Context) error {
	err := s.Connector.Startup(context.Background())
	<-ctx.Done()
	return err
}

func TestApplication_StartupLateSuccess(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	alpha := connector.New("alpha.late.success.application")
	beta := &lateStartService{connector.New("beta.late.success.application")}
	app := New()
	app.Add(alpha)
	app.Add(beta)

	shortCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err := app.Startup(shortCtx)
	cancel()
	assert.Error(err)
	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())
}

// failsAfterStart starts its connector and then fails, as an override of Startup can.
type failsAfterStart struct {
	*connector.Connector
}

func (s *failsAfterStart) Startup(ctx context.Context) error {
	err := s.Connector.Startup(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	return errors.New("failed after starting")
}

// TestApplication_FailAfterStarting pins that a microservice's error fails the startup although its connector is
// running, and that it is rolled back with the others.
func TestApplication_FailAfterStarting(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	alpha := connector.New("alpha.fail.after.starting.application")
	beta := &failsAfterStart{connector.New("beta.fail.after.starting.application")}
	shutDown := false
	beta.SetOnShutdown(func(ctx context.Context) error {
		shutDown = true
		return nil
	})
	app := New()
	app.Add(alpha)
	app.Add(beta)

	err := app.Startup(ctx)
	if assert.Error(err) {
		assert.Contains(err.Error(), "failed after starting")
	}
	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())
	assert.True(shutDown)
}

// TestApplication_InterruptDoesNotBlock pins that Interrupt may be called any number of times, from any callback.
func TestApplication_InterruptDoesNotBlock(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	for _, duringStartup := range []bool{false, true} {
		app := New()
		interrupt := func() {
			for range 5 {
				app.Interrupt()
			}
		}
		con := connector.New("interrupt.does.not.block.application")
		con.SetOnStartup(func(ctx context.Context) error {
			if duringStartup {
				interrupt()
			}
			return nil
		})
		con.SetOnShutdown(func(ctx context.Context) error {
			interrupt()
			return nil
		})
		app.Add(con)
		done := make(chan error, 1)
		go func() {
			done <- app.Run()
		}()
		if !duringStartup {
			time.Sleep(500 * time.Millisecond) // Until Run waits for the interrupt
			assert.True(con.IsStarted())
			go interrupt()
		}
		select {
		case err := <-done:
			assert.Equal(duringStartup, err != nil)
		case <-time.After(10 * time.Second):
			t.Fatal("blocked")
		}
		assert.False(con.IsStarted())
	}
}

func TestApplication_StartupAgainStartsAdded(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	var alphaStartups atomic.Int32
	alpha := connector.New("alpha.startup.again.application")
	alpha.SetOnStartup(func(ctx context.Context) error {
		alphaStartups.Add(1)
		return nil
	})
	beta := connector.New("beta.startup.again.application")

	app := New()
	app.Add(alpha)
	err := app.Startup(ctx)
	assert.NoError(err)

	// A microservice added later joins the app's plane and starts with the next call to Startup
	app.Add(beta)
	assert.Equal(alpha.Plane(), beta.Plane())
	err = app.Startup(ctx)
	assert.NoError(err)
	assert.True(alpha.IsStarted())
	assert.True(beta.IsStarted())
	assert.Equal(int32(1), alphaStartups.Load())

	err = app.Shutdown(ctx)
	assert.NoError(err)
	assert.False(alpha.IsStarted())
	assert.False(beta.IsStarted())
}

func TestApplication_StartupNothingToStart(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	alpha := connector.New("alpha.nothing.to.start.application")
	app := New()
	app.Add(alpha)
	err := app.Startup(ctx)
	assert.NoError(err)

	// With every microservice running, a Startup whose context is done has nothing to fail on
	expired, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	err = app.Startup(expired)
	assert.NoError(err)
	assert.True(alpha.IsStarted())

	err = app.Shutdown(ctx)
	assert.NoError(err)
}

func TestApplication_RollbackBudget(t *testing.T) {
	// No parallel - Setting envars
	assert := testarossa.For(t)
	ctx := t.Context()

	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	// Alpha starts, then beta fails at the deadline, and the rollback shuts alpha down
	alpha := connector.New("alpha.rollback.budget.application")
	var remaining time.Duration
	alpha.SetOnShutdown(func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if ok {
			remaining = time.Until(deadline)
		}
		return nil
	})
	beta := connector.New("beta.rollback.budget.application")
	beta.SetOnStartup(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	app := New()
	app.Add(alpha)
	app.Add(beta)

	shortCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	err := app.Startup(shortCtx)
	cancel()
	assert.Error(err)
	assert.False(alpha.IsStarted())

	// The rollback runs on a budget of its own, not on the spent startup budget
	budget := min(rollbackBudget, shutdownBudget())
	assert.True(remaining > budget-time.Second && remaining <= budget, "remaining %v", remaining)
}

// panicService panics in its Startup or its Shutdown, after that of its connector if it has started.
type panicService struct {
	*connector.Connector
	inStartup     bool
	inShutdown    bool
	afterStartup  bool
	shutdownCalls int
}

func (s *panicService) Startup(ctx context.Context) error {
	if s.inStartup && !s.afterStartup {
		panic("panic in startup")
	}
	err := s.Connector.Startup(ctx)
	if s.inStartup {
		panic("panic in startup")
	}
	return err
}

func (s *panicService) Shutdown(ctx context.Context) error {
	s.shutdownCalls++
	err := s.Connector.Shutdown(ctx)
	if s.inShutdown {
		panic("panic in shutdown")
	}
	return err
}

// TestApplication_Panic checks that a panic in the Startup or Shutdown of a microservice fails that microservice like an
// error, and that the others are still shut down.
func TestApplication_Panic(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	env.Push("MICROBUS_DEPLOYMENT", connector.TESTING)
	defer env.Pop("MICROBUS_PLANE")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	for name, afterStartup := range map[string]bool{"startup": false, "after_startup": true} {
		t.Run(name, func(t *testing.T) {
			assert := testarossa.For(t)
			alpha := connector.New("alpha.panic.application")
			beta := &panicService{
				Connector:    connector.New("beta.panic.application"),
				inStartup:    true,
				afterStartup: afterStartup,
			}
			app := New()
			app.Add(alpha)
			app.Add(beta)
			err := app.Startup(ctx)
			if assert.Error(err) {
				assert.Contains(err.Error(), "starting 'beta.panic.application'")
				assert.Contains(err.Error(), "panic in startup")
			}
			assert.False(alpha.IsStarted())
			assert.False(beta.IsStarted())
			assert.Equal(afterStartup, beta.shutdownCalls == 1)
		})
	}

	t.Run("shutdown", func(t *testing.T) {
		assert := testarossa.For(t)
		alpha := connector.New("alpha.panic.application")
		beta := &panicService{
			Connector:  connector.New("beta.panic.application"),
			inShutdown: true,
		}
		app := New()
		app.Add(alpha)
		app.Add(beta)
		err := app.Startup(ctx)
		assert.NoError(err)
		err = app.Shutdown(ctx)
		if assert.Error(err) {
			assert.Contains(err.Error(), "shutting down 'beta.panic.application'")
			assert.Contains(err.Error(), "panic in shutdown")
		}
		assert.False(alpha.IsStarted())
	})
}

// instantService is started, and shuts down at once.
type instantService struct {
	*connector.Connector
	shutDown atomic.Bool
}

func (s *instantService) IsStarted() bool {
	return true
}

func (s *instantService) Shutdown(ctx context.Context) error {
	s.shutDown.Store(true)
	return nil
}

// TestApplication_ShutdownStaggerWithinBudget checks that the delays that stagger the shutdown of a group end with its
// budget, and that every microservice is still shut down.
func TestApplication_ShutdownStaggerWithinBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		assert := testarossa.For(t)
		grp := group{}
		for range 200 {
			grp = append(grp, &instantService{Connector: connector.New("shutdown.stagger.application")})
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		t0 := time.Now()
		err := grp.Shutdown(ctx)
		assert.NoError(err)
		assert.Equal(20*time.Millisecond, time.Since(t0))
		for _, s := range grp {
			assert.True(s.(*instantService).shutDown.Load())
		}
	})
}
