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
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/cfg"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// mockConfigurator serves the values a test sets, and refreshes the configs of a microservice on demand.
type mockConfigurator struct {
	con    *Connector
	lock   sync.Mutex
	values map[string]string
}

// newMockConfigurator starts a mock configurator on the plane.
func newMockConfigurator(t *testing.T, plane string, values map[string]string) *mockConfigurator {
	m := &mockConfigurator{
		con:    New("configurator.core"),
		values: values,
	}
	m.con.SetDeployment(LAB) // Configs are disabled in TESTING
	m.con.SetPlane(plane)
	m.con.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			m.lock.Lock()
			body, _ := json.Marshal(map[string]any{"values": m.values})
			m.lock.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Write(body)
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)
	err := m.con.Startup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.con.Shutdown(context.Background()) })
	return m
}

// set replaces the values the configurator serves.
func (m *mockConfigurator) set(values map[string]string) {
	m.lock.Lock()
	m.values = values
	m.lock.Unlock()
}

// refresh asks the microservice at the host to refresh its configs.
func (m *mockConfigurator) refresh(ctx context.Context, host string) error {
	_, err := m.con.GET(ctx, "https://"+host+":888/config-refresh")
	return err
}

// newConfigured creates a connector on the plane in LAB, so that it fetches its configs from the configurator.
func newConfigured(hostname string, plane string) *Connector {
	con := New(hostname)
	con.SetDeployment(LAB)
	con.SetPlane(plane)
	return con
}

func TestConnector_RefreshRetriesFailedCallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"A": "1", "B": "1"})

	con := newConfigured("retries.failed.callback.connector", plane)
	var aCalls, bCalls atomic.Int32
	var aFails atomic.Bool
	aFails.Store(true)
	con.DefineConfig("A", cfg.OnChanged(func(ctx context.Context) error {
		aCalls.Add(1)
		if aFails.Load() {
			return errors.New("port in use")
		}
		return nil
	}))
	con.DefineConfig("B", cfg.OnChanged(func(ctx context.Context) error {
		bCalls.Add(1)
		return nil
	}))
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	// Both callbacks run though the first fails, and the failure is reported
	mockCfg.set(map[string]string{"A": "2", "B": "2"})
	err = mockCfg.refresh(ctx, con.Hostname())
	if assert.Error(err) {
		assert.Contains(err.Error(), "callback of config 'A' failed")
		assert.Contains(err.Error(), "port in use")
		assert.NotContains(err.Error(), "'B'")
	}
	assert.Expect(
		con.Config("A"), "2",
		con.Config("B"), "2",
		aCalls.Load(), int32(1),
		bCalls.Load(), int32(1),
	)

	// A refresh with the same values calls only the callback that failed
	aFails.Store(false)
	err = mockCfg.refresh(ctx, con.Hostname())
	assert.NoError(err)
	assert.Expect(
		aCalls.Load(), int32(2),
		bCalls.Load(), int32(1),
	)

	// Once it succeeded, a refresh with the same values calls neither
	err = mockCfg.refresh(ctx, con.Hostname())
	assert.NoError(err)
	assert.Expect(
		aCalls.Load(), int32(2),
		bCalls.Load(), int32(1),
	)
}

func TestConnector_RefreshRejectsRevisionWhole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"N": "1", "S": "a", "D": "x"})

	con := newConfigured("rejects.revision.whole.connector", plane)
	var nCalls, sCalls, dCalls atomic.Int32
	con.DefineConfig("N", cfg.Validation("int"), cfg.DefaultValue("0"), cfg.OnChanged(func(ctx context.Context) error {
		nCalls.Add(1)
		return nil
	}))
	con.DefineConfig("S", cfg.OnChanged(func(ctx context.Context) error {
		sCalls.Add(1)
		return nil
	}))
	con.DefineConfig("D", cfg.Validation("set x|y|z"), cfg.OnChanged(func(ctx context.Context) error {
		dCalls.Add(1)
		return errors.New("cannot apply")
	}))
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	// D's value is committed, but its callback fails
	mockCfg.set(map[string]string{"N": "1", "S": "a", "D": "y"})
	err = mockCfg.refresh(ctx, con.Hostname())
	assert.Error(err)
	assert.Expect(
		con.Config("D"), "y",
		dCalls.Load(), int32(1),
	)

	// A revision with an invalid value commits nothing, calls only the pending callback, and names the invalid value
	mockCfg.set(map[string]string{"N": "x", "S": "b", "D": "w"})
	err = mockCfg.refresh(ctx, con.Hostname())
	if assert.Error(err) {
		assert.Equal(http.StatusInternalServerError, errors.StatusCode(err))
		assert.Contains(err.Error(), "invalid value 'x' of config 'N'")
		assert.Contains(err.Error(), "invalid value 'w' of config 'D'")
		assert.Contains(err.Error(), "callback of config 'D' failed")
	}
	assert.Expect(
		con.Config("N"), "1",
		con.Config("S"), "a",
		con.Config("D"), "y",
		nCalls.Load(), int32(0),
		sCalls.Load(), int32(0),
		dCalls.Load(), int32(2),
	)

	// An absent value takes the default
	mockCfg.set(map[string]string{"S": "a", "D": "y"})
	err = mockCfg.refresh(ctx, con.Hostname())
	assert.Error(err) // D's callback still fails
	assert.Expect(
		con.Config("N"), "0",
		nCalls.Load(), int32(1),
	)
}

func TestConnector_StartupRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"N": "x", "B": "maybe"})

	// required is a config whose validator rejects its empty default
	required := cfg.Validator(func(ctx context.Context, value string) error {
		if value == "" {
			return errors.New("required")
		}
		return nil
	})
	newCon := func() *Connector {
		con := newConfigured("startup.rejects.invalid.connector", plane)
		con.DefineConfig("N", cfg.Validation("int"))
		con.DefineConfig("B", cfg.Validation("bool"))
		con.DefineConfig("R", required)
		return con
	}

	// Every invalid value is named, and a required value that is absent is too
	con := newCon()
	err := con.Startup(ctx)
	if assert.Error(err) {
		assert.Contains(err.Error(), "of config 'N'")
		assert.Contains(err.Error(), "of config 'B'")
		assert.Contains(err.Error(), "of config 'R'")
	}

	// Valid values start
	mockCfg.set(map[string]string{"N": "5", "B": "true", "R": "given"})
	con = newCon()
	err = con.Startup(ctx)
	if assert.NoError(err) {
		con.Shutdown(ctx)
	}
}

func TestConnector_OneCallbackForSeveralConfigs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"A": "1", "B": "1"})

	con := newConfigured("one.callback.several.configs.connector", plane)
	var calls atomic.Int32
	onChanged := cfg.OnChanged(func(ctx context.Context) error {
		calls.Add(1)
		return nil
	})
	con.DefineConfig("A", onChanged)
	con.DefineConfig("B", onChanged)
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	mockCfg.set(map[string]string{"A": "2", "B": "2"})
	err = mockCfg.refresh(ctx, con.Hostname())
	assert.NoError(err)
	assert.Equal(int32(2), calls.Load())
}

func TestConnector_RefreshesDoNotOverlap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"A": "1"})

	con := newConfigured("refreshes.do.not.overlap.connector", plane)
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	var running, maxRunning atomic.Int32
	con.DefineConfig("A", cfg.OnChanged(func(ctx context.Context) error {
		n := running.Add(1)
		if n > maxRunning.Load() {
			maxRunning.Store(n)
		}
		entered <- struct{}{}
		<-release
		running.Add(-1)
		return nil
	}))
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	// The first refresh blocks in the callback
	mockCfg.set(map[string]string{"A": "2"})
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- mockCfg.refresh(ctx, con.Hostname())
	}()
	<-entered

	// A refresh queued behind it gives up once its request runs out of time
	mockCfg.set(map[string]string{"A": "3"})
	shortCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err = mockCfg.refresh(shortCtx, con.Hostname())
	cancel()
	if assert.Error(err) {
		assert.Contains(err.Error(), "still running")
	}

	// Another one waits, and runs once the first is done
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- mockCfg.refresh(ctx, con.Hostname())
	}()
	close(release)
	assert.NoError(<-firstDone)
	assert.NoError(<-secondDone)
	assert.Equal("3", con.Config("A"))
	assert.Equal(int32(1), maxRunning.Load())
}

func TestConnector_RefreshDuringShutdown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"A": "1", "B": "1"})

	con := newConfigured("refresh.during.shutdown.connector", plane)
	entered := make(chan struct{})
	var bCalled atomic.Bool
	con.DefineConfig("A", cfg.OnChanged(func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}))
	con.DefineConfig("B", cfg.OnChanged(func(ctx context.Context) error {
		bCalled.Store(true)
		return nil
	}))
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}

	mockCfg.set(map[string]string{"A": "2", "B": "2"})
	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- mockCfg.refresh(ctx, con.Hostname())
	}()
	<-entered

	// Shutdown cancels the refresh's callback before OnShutdown, and the configs after it are skipped
	shutdownCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)
	err = <-refreshDone
	if assert.Error(err) {
		assert.Contains(err.Error(), "callbacks of configs 'B' skipped")
	}
	assert.False(bCalled.Load())
	assert.Equal("2", con.Config("B"), "the revision was committed before shutdown")
}

func TestConnector_RestartWaitsForCallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"A": "1"})

	con := newConfigured("restart.waits.for.callback.connector", plane)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	con.DefineConfig("A", cfg.OnChanged(func(ctx context.Context) error {
		entered <- struct{}{}
		<-release // Ignores its context
		return errors.New("failed after its lifetime")
	}))
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}

	mockCfg.set(map[string]string{"A": "2"})
	go mockCfg.refresh(ctx, con.Hostname())
	<-entered
	shutdownCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	err = con.Shutdown(shutdownCtx)
	cancel()
	assert.NoError(err)

	// A restart in place waits for the callback of the previous lifetime, and fails if it outlasts its budget
	startupCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err = con.Startup(startupCtx)
	cancel()
	if assert.Error(err) {
		assert.Contains(err.Error(), "still running")
	}

	// Once the callback returns, the restart starts, and the callback's failure is not pending in it
	close(release)
	err = con.Startup(ctx)
	if assert.NoError(err) {
		defer con.Shutdown(ctx)
	}
	con.configLock.Lock()
	pending := len(con.configDirty)
	con.configLock.Unlock()
	assert.Zero(pending)
}

func TestConnector_RefreshReportsCallbackErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"A": "1", "P": "1"})

	con := newConfigured("reports.callback.errors.connector", plane)
	con.DefineConfig("A", cfg.OnChanged(func(ctx context.Context) error {
		return errors.New("downstream not found", http.StatusNotFound)
	}))
	con.DefineConfig("P", cfg.OnChanged(func(ctx context.Context) error {
		panic("callback panicked")
	}))
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	// A callback's 404 is reported as a 500 that names the replica, so it cannot pass for an ack timeout
	mockCfg.set(map[string]string{"A": "2", "P": "2"})
	err = mockCfg.refresh(ctx, con.Hostname())
	if assert.Error(err) {
		assert.Equal(http.StatusInternalServerError, errors.StatusCode(err))
		assert.Contains(err.Error(), "downstream not found")
		assert.Contains(err.Error(), "callback panicked")
		assert.Contains(err.Error(), con.Hostname())
		assert.Contains(err.Error(), con.ID())
	}
	con.configLock.Lock()
	assert.True(con.configDirty["A"])
	assert.True(con.configDirty["P"])
	con.configLock.Unlock()
}

func TestConnector_RefreshCommitsRevisionAtOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"A": "0", "B": "0"})

	con := newConfigured("commits.revision.at.once.connector", plane)
	con.DefineConfig("A")
	con.DefineConfig("B")
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	// A reader that holds the lock never sees part of a revision
	stop := make(chan struct{})
	var mixed atomic.Bool
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			con.configLock.Lock()
			if con.configs["A"].Value != con.configs["B"].Value {
				mixed.Store(true)
			}
			con.configLock.Unlock()
		}
	})
	for i := range 20 {
		v := string(rune('1' + i%2))
		mockCfg.set(map[string]string{"A": v, "B": v})
		err = mockCfg.refresh(ctx, con.Hostname())
		assert.NoError(err)
	}
	close(stop)
	wg.Wait()
	assert.False(mixed.Load())
}

func TestConnector_RefreshChecksLivenessUnderLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	mockCfg := newMockConfigurator(t, plane, map[string]string{"A": "1"})

	con := newConfigured("liveness.under.lock.connector", plane)
	validating := make(chan struct{}, 1)
	proceed := make(chan struct{})
	con.DefineConfig("A", cfg.Validator(func(ctx context.Context, value string) error {
		if value == "2" {
			validating <- struct{}{}
			<-proceed
		}
		return nil
	}))
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	// The refresh validates, then waits for the lock while its runtime context is cancelled
	mockCfg.set(map[string]string{"A": "2"})
	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- mockCfg.refresh(ctx, con.Hostname())
	}()
	<-validating
	con.configLock.Lock()
	close(proceed)
	time.Sleep(100 * time.Millisecond) // Let the refresh reach the lock
	con.runtimeCancel()
	con.configLock.Unlock()
	assert.Error(<-refreshDone)
	assert.Equal("1", con.Config("A"))
}
