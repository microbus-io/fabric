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
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestConnector_Ticker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("ticker.connector")
	con.SetDeployment(LAB) // Tickers are disabled in TESTING

	interval := 200 * time.Millisecond
	var count atomic.Int32
	step := make(chan bool)
	con.StartTicker("myticker", interval, func(ctx context.Context) error {
		count.Add(1)
		step <- true
		return nil
	})

	assert.Zero(count.Load())

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	<-step // at 1 intervals
	assert.Equal(int32(1), count.Load())
	time.Sleep(interval / 2) // at 1.5 intervals
	assert.Equal(int32(1), count.Load())
	<-step // at 2 intervals
	assert.Equal(int32(2), count.Load())
	<-step // at 3 intervals
	assert.Equal(int32(3), count.Load())
}

func TestConnector_TickerSkippingBeats(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("ticker.skipping.beats.connector")
	con.SetDeployment(LAB) // Tickers are disabled in TESTING

	interval := 200 * time.Millisecond
	var count atomic.Int32
	step := make(chan bool)
	con.StartTicker("myticker", interval, func(ctx context.Context) error {
		count.Add(1)
		step <- true
		time.Sleep(2*interval + interval/4) // 2.25 intervals
		return nil
	})

	assert.Zero(count.Load())

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	<-step // at 1 intervals
	assert.Equal(int32(1), count.Load())
	time.Sleep(interval + interval/2) // at 2.5 intervals
	assert.Equal(int32(1), count.Load())
	time.Sleep(interval) // at 3.5 intervals
	assert.Equal(int32(1), count.Load())

	<-step // at 4 intervals
	assert.Equal(int32(2), count.Load())
}

func TestConnector_TickerPendingOps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("ticker.pending.ops.connector")
	con.SetDeployment(LAB) // Tickers are disabled in TESTING

	// The first invocation of each ticker blocks until released, later ones return at once
	blockFirst := func(entered chan struct{}, release chan struct{}) func(ctx context.Context) error {
		var calls atomic.Int32
		return func(ctx context.Context) error {
			if calls.Add(1) > 1 {
				return nil
			}
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		}
	}
	entered1, release1 := make(chan struct{}), make(chan struct{})
	entered2, release2 := make(chan struct{}), make(chan struct{})
	interval := 50 * time.Millisecond
	con.StartTicker("myticker1", interval, blockFirst(entered1, release1))
	con.StartTicker("myticker2", interval, blockFirst(entered2, release2))

	assert.Zero(con.lifetimeOps.Load())

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Each running ticker goroutine holds one pending op; invocations hold one more
	<-entered1
	<-entered2
	assert.Equal(int32(4), con.lifetimeOps.Load())

	// Hold each ticker once its first invocation is done, so that a later tick cannot change the count.
	// Resuming before the deferred shutdown lets the tickers exit.
	for _, name := range []string{"myticker1", "myticker2"} {
		con.seams.Break(checkpointAfterTick(name))
		defer con.seams.Resume(checkpointAfterTick(name))
	}

	close(release1)
	assert.True(con.seams.WaitTimeout(ctx, checkpointAfterTick("myticker1"), 5*time.Second))
	assert.Equal(int32(3), con.lifetimeOps.Load())
	close(release2)
	assert.True(con.seams.WaitTimeout(ctx, checkpointAfterTick("myticker2"), 5*time.Second))
	assert.Equal(int32(2), con.lifetimeOps.Load())
}

func TestConnector_TickerTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("ticker.timeout.connector")
	con.SetDeployment(LAB) // Tickers are disabled in TESTING

	interval := 400 * time.Millisecond
	start := make(chan bool)
	end := make(chan bool)
	con.StartTicker("ticker", interval, func(ctx context.Context) error {
		start <- true
		ctx, cancel := context.WithTimeout(ctx, interval/4)
		defer cancel()
		<-ctx.Done()
		end <- true
		return nil
	})

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	<-start
	t0 := time.Now()
	<-end
	dur := time.Since(t0)
	assert.True(dur >= interval/4-interval/20, dur) // 5% margin of error
	assert.True(dur < interval/2, dur)
}

func TestConnector_TickerLifetimeCancellation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("ticker.lifetime.cancellation.connector")
	con.SetDeployment(LAB) // Tickers are disabled in TESTING

	interval := 200 * time.Millisecond
	start := make(chan bool)
	end := make(chan bool)
	con.StartTicker("ticker", interval, func(ctx context.Context) error {
		start <- true
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		<-ctx.Done()
		end <- true
		return nil
	})

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	<-start
	t0 := time.Now()
	con.lifetimeCancel() // Cancel the lifetime context
	<-end
	dur := time.Since(t0)
	assert.True(dur < interval)
}

func TestConnector_TickersDisabledInTestingApp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("tickers.disabled.in.testing.app.connector")

	interval := 200 * time.Millisecond
	var count atomic.Int32
	con.StartTicker("myticker", interval, func(ctx context.Context) error {
		count.Add(1)
		return nil
	})

	assert.Zero(count.Load())

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	time.Sleep(5 * interval)
	assert.Zero(count.Load())
}

func TestConnector_TickerStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("ticker.stop.connector")
	con.SetDeployment(LAB) // Tickers are disabled in TESTING

	interval := 200 * time.Millisecond
	var count atomic.Int32
	enter := make(chan bool)
	exit := make(chan bool)
	con.StartTicker("my-ticker_123", interval, func(ctx context.Context) error {
		count.Add(1)
		enter <- true
		exit <- true
		return nil
	})

	assert.Zero(count.Load())

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	<-enter
	assert.Equal(int32(1), count.Load())
	con.StopTicker("my-ticker_123")
	<-exit

	time.Sleep(2 * interval)
	assert.Equal(int32(1), count.Load())

	// Restart
	con.StartTicker("my-ticker_123", interval, func(ctx context.Context) error {
		count.Add(1)
		enter <- true
		exit <- true
		return nil
	})

	<-enter
	assert.Equal(int32(2), count.Load())
	<-exit
}

func TestConnector_TickerStopDoesNotLeakGoroutine(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("ticker.stop.leak.connector")
	con.SetDeployment(LAB) // Tickers are disabled in TESTING
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Each running ticker goroutine holds one pending op, so lifetimeOps observes their exit
	n := int32(100)
	before := con.lifetimeOps.Load()
	for i := range n {
		err = con.StartTicker(fmt.Sprintf("ticker-%d", i), time.Hour, func(ctx context.Context) error {
			return nil
		})
		assert.NoError(err)
	}
	assert.Equal(before+n, con.lifetimeOps.Load())
	for i := range n {
		err = con.StopTicker(fmt.Sprintf("ticker-%d", i))
		assert.NoError(err)
	}
	// The ticker goroutines should exit promptly
	deadline := time.Now().Add(4 * time.Second)
	for con.lifetimeOps.Load() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	assert.Equal(before, con.lifetimeOps.Load())
}

func TestConnector_Sleep(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("sleep.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Natural expiration
	t0 := time.Now()
	err = con.Sleep(ctx, time.Millisecond*100)
	dur := time.Since(t0)
	assert.True(dur > time.Millisecond*100 && dur < time.Millisecond*900)
	assert.NoError(err)

	// Context timeout
	ctxTimeout, cancel := context.WithTimeout(t.Context(), time.Millisecond*100)
	t0 = time.Now()
	err = con.Sleep(ctxTimeout, time.Millisecond*1000)
	dur = time.Since(t0)
	assert.True(dur > time.Millisecond*100 && dur < time.Millisecond*900)
	assert.True(errors.Is(err, context.DeadlineExceeded))
	cancel()

	// Context cancellation
	ctxCancel, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	t0 = time.Now()
	err = con.Sleep(ctxCancel, time.Millisecond*1000)
	dur = time.Since(t0)
	assert.True(dur > time.Millisecond*100 && dur < time.Millisecond*900)
	assert.True(errors.Is(err, context.Canceled))

	// Lifetime cancellation
	go func() {
		time.Sleep(100 * time.Millisecond)
		con.Shutdown(ctx)
	}()
	t0 = time.Now()
	err = con.Sleep(ctx, time.Millisecond*1000)
	dur = time.Since(t0)
	assert.True(dur > time.Millisecond*100 && dur < time.Millisecond*900)
	assert.True(errors.Is(err, context.Canceled))
}

func TestConnector_ShutdownWhileTickersStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("shutdown.while.tickers.start.connector")
	con.SetDeployment(LAB) // Tickers are disabled in TESTING
	con.StartTicker("Tick", time.Hour, func(ctx context.Context) error { return nil })

	// Hold the startup where it marks the connector started up and starts its tickers
	con.seams.Break(checkpointBeforeStartedUp)
	done := make(chan error, 1)
	go func() {
		done <- con.Startup(ctx)
	}()
	assert.True(con.seams.WaitTimeout(ctx, checkpointBeforeStartedUp, 5*time.Second))
	con.tickersLock.Lock()
	con.seams.Resume(checkpointBeforeStartedUp)
	time.Sleep(100 * time.Millisecond) // Let the startup reach the tickers' lock

	// Until its tickers run, the connector is starting up, and a shutdown is refused
	assert.False(con.IsStarted())
	err := con.Shutdown(ctx)
	assert.Error(err)
	con.tickersLock.Unlock()
	assert.NoError(<-done)

	// Once started up, the connector's tickers run, and a shutdown stops them
	con.tickersLock.Lock()
	assert.NotNil(con.tickers["Tick"].Ticker)
	con.tickersLock.Unlock()
	err = con.Shutdown(ctx)
	assert.NoError(err)
	con.tickersLock.Lock()
	assert.Nil(con.tickers["Tick"].Ticker)
	con.tickersLock.Unlock()
}
