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
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/cfg"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestConnector_StartupShutdown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	var startupCalled, shutdownCalled bool

	con := New("startup.shutdown.connector")
	con.SetOnStartup(func(ctx context.Context) error {
		startupCalled = true
		return nil
	})
	con.SetOnShutdown(func(ctx context.Context) error {
		shutdownCalled = true
		return nil
	})

	assert.False(startupCalled)
	assert.False(shutdownCalled)
	assert.False(con.IsStarted())

	err := con.Startup(ctx)
	assert.NoError(err)
	assert.True(startupCalled)
	assert.False(shutdownCalled)
	assert.True(con.IsStarted())

	err = con.Shutdown(ctx)
	assert.NoError(err)
	assert.True(startupCalled)
	assert.True(shutdownCalled)
	assert.False(con.IsStarted())
}

func TestConnector_StartupError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	var startupCalled, shutdownCalled bool

	con := New("startup.error.connector")
	con.SetOnStartup(func(ctx context.Context) error {
		startupCalled = true
		return errors.New("oops")
	})
	con.SetOnShutdown(func(ctx context.Context) error {
		shutdownCalled = true
		return nil
	})

	assert.False(startupCalled)
	assert.False(shutdownCalled)
	assert.False(con.IsStarted())

	err := con.Startup(ctx)
	assert.Error(err)
	assert.True(startupCalled)
	assert.True(shutdownCalled)
	assert.False(con.IsStarted())

	err = con.Shutdown(ctx)
	assert.Error(err)
	assert.True(startupCalled)
	assert.True(shutdownCalled)
	assert.False(con.IsStarted())
}

func TestConnector_StartupPanic(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("startup.panic.connector")
	con.SetOnStartup(func(ctx context.Context) error {
		panic("really bad")
	})
	err := con.Startup(ctx)
	assert.Error(err)
	assert.Equal("really bad", err.Error())
}

func TestConnector_ShutdownPanic(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("shutdown.panic.connector")
	con.SetOnShutdown(func(ctx context.Context) error {
		panic("really bad")
	})
	err := con.Startup(ctx)
	assert.NoError(err)
	err = con.Shutdown(ctx)
	assert.Error(err)
	assert.Equal("really bad", err.Error())
}

func TestConnector_StartupTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("startup.timeout.connector")

	done := make(chan bool)
	con.SetOnStartup(func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		<-ctx.Done()
		return ctx.Err()
	})

	go func() {
		err := con.Startup(ctx)
		assert.Error(err)
		done <- true
	}()
	time.Sleep(600 * time.Millisecond)
	<-done
	assert.False(con.IsStarted())
}

func TestConnector_ShutdownTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("shutdown.timeout.connector")

	done := make(chan bool)
	con.SetOnShutdown(func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		<-ctx.Done()
		return ctx.Err()
	})

	err := con.Startup(ctx)
	assert.NoError(err)
	assert.True(con.IsStarted())

	go func() {
		err := con.Shutdown(ctx)
		assert.Error(err)
		done <- true
	}()
	time.Sleep(600 * time.Millisecond)
	<-done
	assert.False(con.IsStarted())
}

func TestConnector_StartsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// A connector that started and shut down cannot start again
	con := New("starts.once.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.Error(err)
	err = con.Shutdown(ctx)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.Error(err)
	err = con.Shutdown(ctx)
	assert.Error(err)

	// Nor can one that failed to start
	con = New("starts.once.connector")
	con.SetOnStartup(func(ctx context.Context) error {
		return errors.New("failed")
	})
	err = con.Startup(ctx)
	assert.Error(err)
	con.SetOnStartup(func(ctx context.Context) error {
		return nil
	})
	err = con.Startup(ctx)
	assert.Error(err)
	assert.False(con.IsStarted())
}

func TestConnector_ShutdownWhileStartingUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	entered := make(chan bool)
	release := make(chan bool)
	con := New("shutdown.while.starting.up.connector")
	con.SetOnStartup(func(ctx context.Context) error {
		entered <- true
		<-release
		return nil
	})
	started := make(chan error, 1)
	go func() {
		started <- con.Startup(ctx)
	}()
	<-entered

	// Shutdown refuses while the connector starts up, and the startup completes
	err := con.Shutdown(ctx)
	assert.Error(err)
	close(release)
	assert.NoError(<-started)
	assert.True(con.IsStarted())
	err = con.Shutdown(ctx)
	assert.NoError(err)
}

func TestConnector_InitError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("init.error.connector")
	err := con.DefineConfig("Hundred", cfg.DefaultValue("101"), cfg.Validation("int [1,100]"))
	assert.Error(err)
	err = con.Startup(ctx)
	assert.Error(err)
	err = con.Startup(ctx) // A retry fails too
	assert.Error(err)

	con = New("init.error.connector")
	err = con.DefineConfig("Hundred", cfg.DefaultValue("1"), cfg.Validation("int [1,100]"))
	assert.NoError(err)
	err = con.SetConfig("Hundred", "101")
	assert.Error(err)
	err = con.Startup(ctx)
	assert.Error(err)
	err = con.Startup(ctx) // A retry fails too
	assert.Error(err)

	con = New("init.error.connector")
	err = con.Subscribe("BadPath",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", ":BAD/path"),
		sub.Web(),
	)
	assert.Error(err)
	err = con.Startup(ctx)
	assert.Error(err)
	err = con.Startup(ctx) // A retry fails too
	assert.Error(err)

	con = New("init.error.connector")
	err = con.StartTicker("ticktock", -time.Minute, func(ctx context.Context) error {
		return nil
	})
	assert.Error(err)
	err = con.Startup(ctx)
	assert.Error(err)
	err = con.Startup(ctx) // A retry fails too
	assert.Error(err)
}

func TestConnector_GoGracefulShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("go.graceful.shutdown.connector")
	err := con.Startup(ctx)
	assert.NoError(err)

	done500 := false
	con.Go(ctx, func(ctx context.Context) (err error) {
		time.Sleep(500 * time.Millisecond)
		done500 = true
		return nil
	})
	done300 := false
	con.Go(ctx, func(ctx context.Context) (err error) {
		time.Sleep(400 * time.Millisecond)
		done300 = true
		return nil
	})
	started := time.Now()
	err = con.Shutdown(ctx)
	assert.NoError(err)
	dur := time.Since(started)
	assert.True(dur >= 500*time.Millisecond)
	assert.True(done500)
	assert.True(done300)
}

func TestConnector_GoDuringShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("go.during.shutdown.connector")
	var finished, cancelled atomic.Bool
	var finishedBeforeOnShutdown, cancelledBeforeOnShutdown bool
	var launchErr error
	con.SetOnShutdown(func(ctx context.Context) error {
		finishedBeforeOnShutdown = finished.Load()
		cancelledBeforeOnShutdown = cancelled.Load()
		launchErr = con.Go(ctx, func(ctx context.Context) (err error) { return nil })
		return nil
	})
	lateErr := make(chan error, 1)
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	// A goroutine that completes during the drain
	con.Go(ctx, func(ctx context.Context) (err error) {
		time.Sleep(200 * time.Millisecond)
		finished.Store(true)
		return nil
	})
	// A goroutine that runs until its context is cancelled
	con.Go(ctx, func(ctx context.Context) (err error) {
		<-ctx.Done()
		lateErr <- con.Go(ctx, func(ctx context.Context) (err error) { return nil })
		cancelled.Store(true)
		return nil
	})

	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)

	// Both goroutines ended before OnShutdown
	assert.True(finishedBeforeOnShutdown)
	assert.True(cancelledBeforeOnShutdown)
	// A launch once the runtime context is cancelled is refused, as is one in OnShutdown
	select {
	case err = <-lateErr:
		assert.Error(err)
	default:
		t.Error("late launch did not run")
	}
	assert.Error(launchErr)
	// A launch after shutdown is refused
	err = con.Go(ctx, func(ctx context.Context) (err error) { return nil })
	assert.Error(err)
}

func TestConnector_GoCountedBeforeCheck(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("go.counted.before.check.connector")
	var ran atomic.Bool
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}

	// A launch pauses after it is counted, while the shutdown drains and cancels the runtime context
	con.seams.Break(checkpointGoCounted)
	defer con.seams.Resume(checkpointGoCounted)
	launched := make(chan error, 1)
	go func() {
		launched <- con.Go(ctx, func(ctx context.Context) (err error) {
			ran.Store(true)
			return nil
		})
	}()
	assert.True(con.seams.WaitTimeout(ctx, checkpointGoCounted, 5*time.Second))
	shutDown := make(chan error, 1)
	go func() {
		shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		shutDown <- con.Shutdown(shutdownCtx)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for con.runtime().Err() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	assert.Error(con.runtime().Err())
	con.seams.Resume(checkpointGoCounted)

	// The launch finds the context cancelled and refuses, so the goroutine never runs
	assert.Error(<-launched)
	assert.NoError(<-shutDown)
	assert.False(ran.Load())
}

func TestConnector_NoHandlerAfterDrain(t *testing.T) {
	// No parallel - drives a breakpoint
	assert := testarossa.For(t)
	ctx := t.Context()

	var ran atomic.Bool
	con := New("no.handler.after.drain.connector")
	con.Subscribe("Late",
		func(w http.ResponseWriter, r *http.Request) error {
			ran.Store(true)
			return nil
		},
		sub.At("GET", "late"),
		sub.Web(),
	)
	result := make(chan error, 1)
	var resultInOnShutdown error
	var handlerRanInOnShutdown bool
	con.SetOnShutdown(func(ctx context.Context) error {
		// Release the request held since before the drain, and wait for its answer
		con.seams.Resume(checkpointAfterAck)
		select {
		case resultInOnShutdown = <-result:
		case <-time.After(2 * time.Second):
			resultInOnShutdown = errors.New("no answer")
		}
		handlerRanInOnShutdown = ran.Load()
		return nil
	})
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}

	// Warmup flushes residual control traffic so the breakpoint catches only the measured request
	_, err = con.GET(ctx, "https://no.handler.after.drain.connector/late")
	assert.NoError(err)
	ran.Store(false)

	// The request is acked and counted, then held past the drain
	con.seams.Break(checkpointAfterAck)
	defer con.seams.Resume(checkpointAfterAck)
	go func() {
		_, err := con.GET(ctx, "https://no.handler.after.drain.connector/late")
		result <- err
	}()
	assert.True(con.seams.WaitTimeout(ctx, checkpointAfterAck, 5*time.Second))

	// A short budget, of which the runtime drains take three quarters
	shutdownCtx, cancel := context.WithTimeout(ctx, teardownBudget+500*time.Millisecond)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)

	// The handler does not run during OnShutdown, and the caller is told the microservice is shutting down
	assert.False(handlerRanInOnShutdown)
	if assert.Error(resultInOnShutdown) {
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(resultInOnShutdown))
		assert.Equal("undelivered", errors.FaultCode(resultInOnShutdown))
	}
}

func TestConnector_RequestsDrainBeforeOnShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	entered := make(chan bool, 2)
	var completed, cancelled atomic.Bool
	var completedBeforeOnShutdown, cancelledBeforeOnShutdown bool
	con := New("requests.drain.before.on.shutdown.connector")
	con.Subscribe("Short",
		func(w http.ResponseWriter, r *http.Request) error {
			entered <- true
			time.Sleep(200 * time.Millisecond)
			completed.Store(true)
			return nil
		},
		sub.At("GET", "short"),
		sub.Web(),
	)
	con.Subscribe("Long",
		func(w http.ResponseWriter, r *http.Request) error {
			entered <- true
			<-r.Context().Done()
			cancelled.Store(true)
			return r.Context().Err()
		},
		sub.At("GET", "long"),
		sub.Web(),
	)
	con.SetOnShutdown(func(ctx context.Context) error {
		completedBeforeOnShutdown = completed.Load()
		cancelledBeforeOnShutdown = cancelled.Load()
		return nil
	})
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}

	shortErr := make(chan error, 1)
	longErr := make(chan error, 1)
	go func() {
		_, err := con.GET(ctx, "https://requests.drain.before.on.shutdown.connector/short")
		shortErr <- err
	}()
	go func() {
		_, err := con.GET(ctx, "https://requests.drain.before.on.shutdown.connector/long")
		longErr <- err
	}()
	<-entered
	<-entered

	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)

	// The request that completes on its own is drained, and the other is cancelled, before OnShutdown
	assert.True(completedBeforeOnShutdown)
	assert.True(cancelledBeforeOnShutdown)
	assert.NoError(<-shortErr)
	err = <-longErr
	if assert.Error(err) {
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
		assert.Equal("severed", errors.FaultCode(err))
	}
}

func TestConnector_UnsubscribedRequestDrainsBeforeOnShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	entered := make(chan bool, 1)
	var completed atomic.Bool
	var completedBeforeOnShutdown bool
	con := New("unsubscribed.request.drains.connector")
	con.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			entered <- true
			time.Sleep(200 * time.Millisecond)
			completed.Store(true)
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
	)
	con.SetOnShutdown(func(ctx context.Context) error {
		completedBeforeOnShutdown = completed.Load()
		return nil
	})
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	called := make(chan error, 1)
	go func() {
		_, err := con.GET(ctx, "https://unsubscribed.request.drains.connector/slow")
		called <- err
	}()
	<-entered

	// The subscription is removed while its request is in flight, and the shutdown still waits for the request
	err = con.Unsubscribe("Slow")
	assert.NoError(err)
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)
	assert.True(completedBeforeOnShutdown)
	assert.NoError(<-called)
}

func TestConnector_ManualSubscriptionDuringOnShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("manual.subscription.during.on.shutdown.connector")
	con.Subscribe("Manual",
		func(w http.ResponseWriter, r *http.Request) error {
			return r.Context().Err()
		},
		sub.At("GET", "manual"),
		sub.Web(),
		sub.Manual(),
	)
	var duringErr, afterErr error
	con.SetOnStartup(func(ctx context.Context) error {
		return con.ActivateSubscription("Manual")
	})
	con.SetOnShutdown(func(ctx context.Context) error {
		// The manual subscription still takes requests, on a context that is not cancelled
		_, duringErr = con.GET(ctx, "https://manual.subscription.during.on.shutdown.connector/manual")
		err := con.DeactivateSubscription(ctx, "Manual")
		if err != nil {
			return err
		}
		_, afterErr = con.GET(ctx, "https://manual.subscription.during.on.shutdown.connector/manual")
		return nil
	})
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)
	assert.NoError(duringErr)
	assert.Error(afterErr)
}

func TestConnector_Parallel(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("parallel.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	j1 := false
	j2 := false
	j3 := false
	started := time.Now()
	err = con.Parallel(ctx,
		func(ctx context.Context) (err error) {
			time.Sleep(100 * time.Millisecond)
			j1 = true
			return nil
		},
		func(ctx context.Context) (err error) {
			time.Sleep(200 * time.Millisecond)
			j2 = true
			return nil
		},
		func(ctx context.Context) (err error) {
			time.Sleep(300 * time.Millisecond)
			j3 = true
			return nil
		},
	)
	dur := time.Since(started)
	assert.True(dur >= 300*time.Millisecond)
	assert.NoError(err)
	assert.True(j1)
	assert.True(j2)
	assert.True(j3)
}

func TestConnector_ParallelCancelOnError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("parallel.cancel.on.error.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	canceled := false
	started := time.Now()
	err = con.Parallel(ctx,
		func(ctx context.Context) (err error) {
			return errors.New("oops")
		},
		func(ctx context.Context) (err error) {
			select {
			case <-ctx.Done():
				canceled = true
			case <-time.After(4 * time.Second):
			}
			return nil
		},
	)
	dur := time.Since(started)
	assert.Error(err, "oops")
	assert.True(canceled)
	assert.True(dur < 4*time.Second)
}

func TestConnector_IsLocalNATS(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for _, local := range []string{
		"nats://127.0.0.1:4222",
		"nats://0.0.0.0:4222",
		"nats://localhost:4222",
		"nats://[::1]:4222",
		"nats://user:pass@localhost:4222",
		"nats://token@127.0.0.1:4222",
		"tls://user:pass@0.0.0.0:4222",
		"localhost:4222",
		"user:pass@localhost:4222",
		"localhost",
		"nats://localhost",
		"ws://localhost:8080/",
		"NATS://LocalHost:4222",
		"nats://localhost:4222,nats://127.0.0.1:4223",
		"nats://localhost:4222, localhost:4223,",
	} {
		assert.True(isLocalNATS(local), local)
	}
	for _, remote := range []string{
		"nats://nats.example.com:4222",
		"nats://user:pass@nats.example.com:4222",
		"nats://localhost.example.com:4222",
		"nats://mylocalhost:4222",
		"nats://127.0.0.10:4222",
		"nats://localhost:pass@nats.example.com:4222",
		"wss://nats.example.com/localhost",
		"localhost.example.com:4222",
		"nats://nats.example.com:4222,nats://localhost:4222",
		"nats://localhost:4222, nats.example.com:4222",
		"nats://nats.example.com:4222?x=@localhost",
		"nats://nats.example.com:4222#x@localhost",
		"nats.example.com:4222?x=@localhost",
		"",
		",",
	} {
		assert.False(isLocalNATS(remote), remote)
	}
}

func TestConnector_ShutdownDrainBudgets(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("shutdown.drain.budgets.connector")

	// No deadline
	soft, hard := con.requestDrainBudgets(context.Background())
	assert.Equal(4*time.Second, soft)
	assert.Equal(2*time.Second, hard)
	assert.Equal(2*time.Second, con.shutdownDrainBudget(context.Background()))

	// Nothing remains
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Millisecond))
	soft, hard = con.requestDrainBudgets(ctx)
	assert.Zero(soft)
	assert.Zero(hard)
	cancel()

	// No more than the teardown budget remains
	ctx, cancel = context.WithTimeout(context.Background(), teardownBudget)
	assert.Zero(con.shutdownDrainBudget(ctx))
	cancel()

	// The floor of the drain after the lifetime context is cancelled does not exceed what remains
	ctx, cancel = context.WithTimeout(context.Background(), teardownBudget+50*time.Millisecond)
	drain := con.shutdownDrainBudget(ctx)
	cancel()
	assert.True(drain > 0 && drain <= 50*time.Millisecond, "drain %v", drain)

	// The runtime drains take a half and a quarter of what remains, however much it is
	for _, budget := range []time.Duration{time.Second, 24 * time.Second, 10 * time.Minute} {
		ctx, cancel = context.WithTimeout(context.Background(), budget)
		soft, hard = con.requestDrainBudgets(ctx)
		cancel()
		assert.True(soft > budget/2-50*time.Millisecond && soft <= budget/2, "budget %v soft drain %v", budget, soft)
		assert.True(hard > budget/4-50*time.Millisecond && hard <= budget/4, "budget %v hard drain %v", budget, hard)
	}

	// The drain after the lifetime context is cancelled is capped
	ctx, cancel = context.WithTimeout(context.Background(), teardownBudget+20*time.Second)
	assert.Equal(2*time.Second, con.shutdownDrainBudget(ctx))
	cancel()
}

func TestConnector_NewDistribCache(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Two replicas share a cache
	var alphaCache, betaCache *dlru.Cache
	alpha := New("new.distrib.cache.connector")
	alpha.SetOnStartup(func(ctx context.Context) (err error) {
		alphaCache, err = alpha.NewDistribCache(ctx, "Shared", 1<<20, time.Minute)
		return err
	})
	alpha.SetOnShutdown(func(ctx context.Context) error {
		return alphaCache.Close(ctx)
	})
	beta := New("new.distrib.cache.connector")
	beta.SetOnStartup(func(ctx context.Context) (err error) {
		betaCache, err = beta.NewDistribCache(ctx, "Shared", 1<<20, time.Minute)
		return err
	})
	beta.SetOnShutdown(func(ctx context.Context) error {
		return betaCache.Close(ctx)
	})
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	assert.Equal(1<<20, alphaCache.MaxMemory())
	assert.Equal(time.Minute, alphaCache.MaxAge())

	err = alphaCache.Set(ctx, "key", "value")
	assert.NoError(err)
	var value string
	found, err := betaCache.Get(ctx, "key", &value)
	assert.NoError(err)
	assert.True(found)
	assert.Equal("value", value)

	// The cache's subscriptions are named after it
	_, ok := alpha.subs.Load("DcacheSharedAll")
	assert.True(ok)
	_, ok = alpha.subs.Load("DcacheSharedOne")
	assert.True(ok)

	// A name must be a letter followed by letters or digits
	for _, name := range []string{"", "1st", "my-cache", "my_cache", "my cache"} {
		_, err = alpha.NewDistribCache(ctx, name, 1<<20, time.Minute)
		assert.Error(err, name)
	}

	// A name is used once, regardless of case
	for _, name := range []string{"Shared", "shared", "SHARED"} {
		_, err = alpha.NewDistribCache(ctx, name, 1<<20, time.Minute)
		if assert.Error(err, name) {
			assert.Contains(err.Error(), "already used")
		}
	}

	// A size of zero disables the cache
	for _, tc := range []struct {
		name      string
		maxMemory int
		maxAge    time.Duration
	}{
		{"NoMemory", 0, time.Minute},
		{"NoAge", 1 << 20, 0},
	} {
		disabled, err := alpha.NewDistribCache(ctx, tc.name, tc.maxMemory, tc.maxAge)
		if !assert.NoError(err, tc.name) {
			continue
		}
		err = disabled.Set(ctx, "key", "value")
		assert.NoError(err, tc.name)
		found, err := disabled.Get(ctx, "key", &value)
		assert.NoError(err, tc.name)
		assert.False(found, tc.name)
		disabled.Close(ctx)
	}
}

func TestConnector_DistribCacheLeftOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// A cache left open is taken off the bus once OnShutdown returns, like any manual subscription
	con := New("distrib.cache.left.open.connector")
	con.SetOnStartup(func(ctx context.Context) (err error) {
		_, err = con.NewDistribCache(ctx, "Forgotten", 1<<20, time.Minute)
		return err
	})
	err := con.Startup(ctx)
	assert.NoError(err)
	err = con.Shutdown(ctx)
	assert.NoError(err)
	for _, name := range []string{"DcacheForgottenAll", "DcacheForgottenOne"} {
		s, ok := con.subs.Load(name)
		if assert.True(ok, name) {
			assert.Len(s.Subs, 0, name)
		}
	}
}

func TestConnector_FailedStartupCleanupBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Startup fails at its deadline, and the cleanup still gets a budget of its own
	con := New("failed.startup.cleanup.connector")
	con.SetOnStartup(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	var remaining time.Duration
	con.SetOnShutdown(func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if ok {
			remaining = time.Until(deadline)
		}
		return nil
	})
	startupCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	err := con.Startup(startupCtx)
	cancel()
	assert.Error(err)
	assert.False(con.IsStarted())
	assert.True(remaining > failedStartupCleanupBudget-time.Second && remaining <= failedStartupCleanupBudget,
		"remaining %v", remaining)
}

func TestConnector_StartupLateSuccess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// OnStartup returns without an error, but only after its deadline
	con := New("startup.late.success.connector")
	con.SetOnStartup(func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	})
	startupCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	err := con.Startup(startupCtx)
	cancel()
	assert.Error(err)
	assert.False(con.IsStarted())
}

// TestConnector_ShutdownEndsFragmentSweepers pins that shutdown does not wait for the next tick of a fragment sweeper.
func TestConnector_ShutdownEndsFragmentSweepers(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	dc := newDefragCache[*httpx.DefragRequest]("undelivered")
	dc.configureSweeper(time.Minute)
	assert.True(dc.admit(transferKey{msgID: "a"}, httpx.NewDefragRequest(), time.Now().Add(time.Minute), 0, nil))
	done := make(chan bool)
	go func() {
		dc.stop()
		dc.stop() // Idempotent
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		assert.True(false, "waiting for the sweeper's tick")
	}

	// No sweeper starts after that
	dc.admit(transferKey{msgID: "b"}, httpx.NewDefragRequest(), time.Now().Add(time.Minute), 0, nil)
	assert.Nil(dc.sweeperDone)
}

// TestConnector_SpansDuringShutdown pins that a goroutine that outlives the drains can start spans while shutdown takes
// the tracer down. The race detector catches it if it cannot.
func TestConnector_SpansDuringShutdown(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	env.Push("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "nil")
	defer env.Pop("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	con := New("spans.during.shutdown.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	stop := make(chan bool)
	stopped := make(chan bool)
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				_, span := con.StartSpan(ctx, "late")
				span.End()
				con.TracerProvider()
			}
		}
	}()
	err = con.Shutdown(ctx)
	assert.NoError(err)
	close(stop)
	<-stopped
}

func TestConnector_ShutdownStopsTelemetryWorkers(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	env.Push("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
	env.Push("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "nil")
	env.Push("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "http://127.0.0.1:14319") // Valid format, never dialed
	defer env.Pop("OTEL_EXPORTER_OTLP_PROTOCOL")
	defer env.Pop("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	defer env.Pop("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT")

	// Count the goroutines of the trace and log batch processors
	workers := func() int {
		buf := make([]byte, 1<<20)
		for {
			n := runtime.Stack(buf, true)
			if n < len(buf) {
				stacks := string(buf[:n])
				return strings.Count(stacks, "(*batchSpanProcessor).processQueue") +
					strings.Count(stacks, "sdk/log.(*BatchProcessor).process.func1")
			}
			buf = make([]byte, 2*len(buf))
		}
	}
	before := workers()

	con := New("shutdown.telemetry.workers.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	assert.Equal(before+2, workers())

	// The shutdown budget is already spent, and the workers still stop
	expired, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	con.Shutdown(expired)
	stopped := false
	for range 100 {
		if workers() == before {
			stopped = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	assert.True(stopped, "%d telemetry workers still running", workers()-before)
}

// TestConnector_GenericOTLPEndpointOverHTTP checks that, over HTTP, each signal is exported to its own path under the
// generic OTLP endpoint, which keeps the path it names.
func TestConnector_GenericOTLPEndpointOverHTTP(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	var mux sync.Mutex
	paths := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.Lock()
		paths[r.URL.Path] = true
		mux.Unlock()
	}))
	defer server.Close()
	env.Push("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	defer env.Pop("OTEL_EXPORTER_OTLP_PROTOCOL")
	env.Push("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL+"/otlp/")
	defer env.Pop("OTEL_EXPORTER_OTLP_ENDPOINT")

	con := New("generic.otlp.endpoint.over.http.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)

	mux.Lock()
	defer mux.Unlock()
	for _, path := range []string{"/otlp/v1/logs", "/otlp/v1/traces", "/otlp/v1/metrics"} {
		assert.True(paths[path], "nothing exported to %s, only to %v", path, paths)
	}
	assert.Len(paths, 3)
}

// TestConnector_ShutdownFlushesFinalTelemetry pins that the teardown, which flushes the three signals at once, still
// exports the last log of the shutdown, its count and the span of the shutdown.
func TestConnector_ShutdownFlushesFinalTelemetry(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	var mux sync.Mutex
	var finalLog, finalCount, shutdownSpan bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		mux.Lock()
		defer mux.Unlock()
		switch r.URL.Path {
		case "/v1/logs":
			var req collectorlogs.ExportLogsServiceRequest
			if proto.Unmarshal(body, &req) == nil {
				for _, rl := range req.ResourceLogs {
					for _, sl := range rl.ScopeLogs {
						for _, rec := range sl.LogRecords {
							finalLog = finalLog || rec.GetBody().GetStringValue() == "Shutdown"
						}
					}
				}
			}
		case "/v1/traces":
			var req collectortrace.ExportTraceServiceRequest
			if proto.Unmarshal(body, &req) == nil {
				for _, rs := range req.ResourceSpans {
					for _, ss := range rs.ScopeSpans {
						for _, span := range ss.Spans {
							shutdownSpan = shutdownSpan || span.GetName() == "shutdown"
						}
					}
				}
			}
		case "/v1/metrics":
			var req collectormetrics.ExportMetricsServiceRequest
			if proto.Unmarshal(body, &req) == nil {
				for _, rm := range req.ResourceMetrics {
					for _, sm := range rm.ScopeMetrics {
						for _, m := range sm.Metrics {
							if m.GetName() != "microbus_log_messages" {
								continue
							}
							for _, dp := range m.GetSum().GetDataPoints() {
								for _, attr := range dp.GetAttributes() {
									if attr.GetKey() == "message" && attr.GetValue().GetStringValue() == "Shutdown" {
										finalCount = true
									}
								}
							}
						}
					}
				}
			}
		}
	}))
	defer server.Close()
	env.Push("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	defer env.Pop("OTEL_EXPORTER_OTLP_PROTOCOL")
	for _, signal := range []string{"LOGS", "TRACES", "METRICS"} {
		env.Push("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT", server.URL+"/v1/"+strings.ToLower(signal))
		defer env.Pop("OTEL_EXPORTER_OTLP_" + signal + "_ENDPOINT")
	}

	con := New("shutdown.flushes.final.telemetry.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)

	mux.Lock()
	defer mux.Unlock()
	assert.True(finalLog, "final log not exported")
	assert.True(finalCount, "final log not counted")
	assert.True(shutdownSpan, "shutdown span not exported")
}

func TestConnector_StartupCancelledDuringActivation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// The startup is cancelled after its subscriptions are activated, just before the connector is marked started
	con := New("startup.cancelled.activation.connector")
	con.seams.Break(checkpointBeforeStartedUp)
	defer con.seams.Resume(checkpointBeforeStartedUp)
	startupCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- con.Startup(startupCtx)
	}()
	assert.True(con.seams.WaitTimeout(ctx, checkpointBeforeStartedUp, 5*time.Second))
	cancel()
	err := <-done
	assert.Error(err)
	assert.False(con.IsStarted())
}

// countingSpanExporter counts the spans exported to it, and closes shutdown when it is shut down.
type countingSpanExporter struct {
	exported atomic.Int32
	shutdown chan struct{}
}

func (e *countingSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	e.exported.Add(int32(len(spans)))
	return nil
}

func (e *countingSpanExporter) Shutdown(ctx context.Context) error {
	close(e.shutdown)
	return nil
}

func TestConnector_TermTracerDiscardsAfterBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// A span is queued in the batch processor when the shutdown budget is already spent
	con := New("term.tracer.discards.connector")
	counter := &countingSpanExporter{shutdown: make(chan struct{})}
	con.spanExporter = &discardingSpanExporter{SpanExporter: counter}
	con.spanProcessor = sdktrace.NewBatchSpanProcessor(con.spanExporter)
	con.traceProvider.Store(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(con.spanProcessor)))
	_, span := con.traceProvider.Load().Tracer("").Start(ctx, "queued")
	span.End()

	expired, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	con.termTracer(expired)

	// The processor's drain, which runs on a context of its own and ends before it shuts the exporter down, exports
	// nothing
	select {
	case <-counter.shutdown:
	case <-time.After(5 * time.Second):
		t.Fatal("the batch processor did not shut down its exporter")
	}
	assert.Zero(counter.exported.Load())
}

func TestConnector_StartupAnnouncementReplyCapped(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// A peer acks the announcement of new subscriptions but holds back its reply
	peer := New("peer.announcement.capped.connector")
	err := peer.Startup(ctx)
	assert.NoError(err)
	defer peer.Shutdown(ctx)
	peer.seams.Break(checkpointBeforeResponseSend)
	defer peer.seams.Resume(checkpointBeforeResponseSend)

	con := New("announcer.announcement.capped.connector")
	con.Subscribe("Ok",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "/ok"),
		sub.Web(),
	)
	t0 := time.Now()
	err = con.Startup(ctx)
	dur := time.Since(t0)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.True(dur < 5*time.Second, "startup waited %v for the peer's reply", dur)
}

// lockedBuffer is a buffer that is safe for concurrent writes and reads.
type lockedBuffer struct {
	mux sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mux.Lock()
	defer b.mux.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mux.Lock()
	defer b.mux.Unlock()
	return b.buf.String()
}

func TestConnector_LogOverdue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("log.overdue.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	var buf lockedBuffer
	con.logger.Store(slog.New(&logHandler{c: con, console: slog.NewTextHandler(&buf, nil)}))

	// A callback that returns promptly is not logged, even when its context was already done when it began
	expired, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	stop := con.logOverdue(expired, "Prompt")
	stop()

	// A callback still running a grace after its context is done is logged
	stop = con.logOverdue(expired, "Stuck")
	time.Sleep(overdueGrace + 200*time.Millisecond)
	stop()

	logged := buf.String()
	assert.NotContains(logged, "callback=Prompt")
	assert.Contains(logged, `msg="Callback overdue" callback=Stuck`)
}

func TestConnector_LogStillStarting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("log.still.starting.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	var buf lockedBuffer
	con.logger.Store(slog.New(&logHandler{c: con, console: slog.NewTextHandler(&buf, nil)}))

	// A callback that returns within the interval is not logged
	stop := con.logStillStarting(ctx, time.Minute)
	stop()
	assert.NotContains(buf.String(), "Still starting up")

	// One that keeps running is logged at every interval
	stop = con.logStillStarting(ctx, 50*time.Millisecond)
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if strings.Count(buf.String(), `msg="Still starting up"`) >= 2 {
			break
		}
	}
	stop()
	assert.True(strings.Count(buf.String(), `msg="Still starting up" elapsed=`) >= 2)
}

func TestConnector_RefuseInsecureTransport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	for _, deployment := range []string{PROD, LAB, LOCAL, TESTING} {
		con := New("refuse.insecure.transport.connector")
		con.SetDeployment(deployment)
		assert.NoError(con.refuseInsecureTransport(ctx, true), deployment)
		err := con.refuseInsecureTransport(ctx, false)
		assert.Equal(deployment == PROD, err != nil, deployment)
	}

	// Startup applies the policy to the transport of the environment, which is secure unless it is NATS without TLS
	plane := utils.RandomIdentifier(12)
	probe := New("probe.insecure.transport.connector")
	probe.SetDeployment(LAB)
	probe.SetPlane(plane)
	err := probe.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer probe.Shutdown(ctx)
	con := New("refuse.insecure.transport.connector")
	con.SetDeployment(PROD)
	con.SetPlane(plane)
	err = con.Startup(ctx)
	if probe.transportConn.Secure() {
		if assert.NoError(err) {
			con.Shutdown(ctx)
		}
	} else if assert.Error(err) {
		assert.Contains(err.Error(), "insecure transport")
	}
}
