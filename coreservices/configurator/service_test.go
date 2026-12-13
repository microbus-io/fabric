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

package configurator

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/cfg"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/configurator/configuratorapi"
)

var (
	_ context.Context
	_ *testing.T
	_ application.Application
	_ connector.Connector
	_ pub.Option
	_ testarossa.Asserter
	_ configuratorapi.Client
)

// awaitConfig waits a few seconds at most until the config of the connector has the value.
func awaitConfig(con *connector.Connector, name string, value string) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if con.Config(name) == value {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return con.Config(name) == value
}

// MARKER: Values

// MARKER: Refresh

// MARKER: SyncRepo

// TestConfigurator_NoConfigsOfItsOwn guards the invariant that the configurator declares no config
// property of its own. A microservice with a config fetches it from configurator.core during startup,
// before its own subscriptions answer requests; if the configurator did that it would fetch from
// itself and deadlock. The service under test is run under a renamed hostname alongside a stand-in
// configurator.core, so a config-of-its-own would surface as a fetch against the stand-in.
func TestConfigurator_NoConfigsOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	// Stand-in configurator.core that records whether anyone fetched config from it. A Mock cannot be
	// used here: mocks are disallowed outside TESTING, and TESTING disables the config fetch entirely.
	var fetched atomic.Bool
	stand := connector.New("configurator.core")
	stand.SetDeployment(connector.LAB) // Configs are disabled in TESTING
	stand.SetPlane(plane)
	stand.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			fetched.Store(true)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte("{}"))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)
	err := stand.Startup(ctx)
	assert.NoError(err)
	defer stand.Shutdown(ctx)

	// The configurator under test, renamed so that a config of its own would fetch from the stand-in
	// (in production, unrenamed, it would fetch from itself and deadlock).
	svc := NewService()
	assert.NoError(svc.SetHostname("renamed.configurator.core"))
	svc.SetDeployment(connector.LAB)
	svc.SetPlane(plane)

	err = svc.Startup(ctx)
	assert.NoError(err)
	defer svc.Shutdown(ctx)

	assert.False(fetched.Load(),
		"the configurator fetched config from configurator.core during startup, which means it declares a config property of its own - adding one deadlocks its startup in production")
}

func TestConfigurator_NestedYAMLStructConfig(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	defer env.Pop("MICROBUS_PLANE")
	env.Push("MICROBUS_DEPLOYMENT", connector.LAB)
	defer env.Pop("MICROBUS_DEPLOYMENT")

	assert := testarossa.For(t)

	configSvc := NewService()
	con := connector.New("nested.yaml.configurator")
	con.DefineConfig("limits",
		cfg.Validation("json"),
		cfg.DefaultValue(`{"read":1,"write":1}`),
		cfg.Validator(func(ctx context.Context, value string) error {
			var v struct {
				Read  int `json:"read"`
				Write int `json:"write"`
			}
			err := json.Unmarshal([]byte(value), &v)
			if err != nil {
				return err
			}
			if v.Read <= 0 || v.Write <= 0 {
				return errors.New("limits must be positive")
			}
			return nil
		}),
	)

	// The nested YAML value canonicalizes to a JSON string and passes the validator
	err := configSvc.loadYAML(`
nested.yaml.configurator:
  limits:
    write: 4
    read: 8
`)
	assert.NoError(err)

	app := application.New()
	app.Add(configSvc)
	app.Add(con)
	err = app.Startup(ctx)
	assert.NoError(err)
	defer app.Shutdown(ctx)

	assert.Equal(`{"read":8,"write":4}`, con.Config("limits"))

	// A nested value failing the validator is rejected on refresh, and the current value kept
	err = configSvc.loadYAML(`
nested.yaml.configurator:
  limits:
    write: -1
    read: 8
`)
	assert.NoError(err)
	err = configSvc.Refresh(ctx)
	if assert.Error(err) {
		assert.Contains(err.Error(), "limits must be positive")
	}
	assert.Equal(`{"read":8,"write":4}`, con.Config("limits"))
}

func TestConfigurator_ManyMicroservices(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	env.Push("MICROBUS_PLANE", utils.RandomIdentifier(12))
	defer env.Pop("MICROBUS_PLANE")
	env.Push("MICROBUS_DEPLOYMENT", connector.LAB)
	defer env.Pop("MICROBUS_DEPLOYMENT")

	assert := testarossa.For(t)

	configSvc := NewService()
	services := []service.Service{}
	n := 16
	var wg sync.WaitGroup
	for range n {
		con := connector.New("many.microservices.configurator")
		con.DefineConfig("foo",
			cfg.DefaultValue("bar"),
			cfg.OnChanged(func(ctx context.Context) error {
				con.LogDebug(ctx, "Config changed",
					"foo", con.Config("foo"),
				)
				wg.Done()
				return nil
			}),
		)
		con.DefineConfig("moo")
		services = append(services, con)
	}

	app := application.New()
	app.Add(configSvc)
	app.Add(services...)
	err := app.Startup(ctx)
	assert.NoError(err)
	defer app.Shutdown(ctx)

	for i := 1; i < len(services); i++ {
		assert.Equal("bar", services[i].(*connector.Connector).Config("foo"))
		assert.Equal("", services[i].(*connector.Connector).Config("moo"))
	}

	// Load new values
	err = configSvc.loadYAML(`
many.microservices.configurator:
  foo: baz
  moo: cow
`)
	assert.NoError(err)

	wg.Add(n)
	err = configSvc.Refresh(configSvc.Lifetime())
	assert.NoError(err)
	wg.Wait()

	for i := range services {
		assert.Equal("baz", services[i].(*connector.Connector).Config("foo"))
		assert.Equal("cow", services[i].(*connector.Connector).Config("moo"))
	}

	// Restore foo to use the default value
	err = configSvc.loadYAML(`
many.microservices.configurator:
  foo:
  moo: cow
`)
	assert.NoError(err)

	wg.Add(n)
	err = configSvc.Refresh(configSvc.Lifetime())
	assert.NoError(err)
	wg.Wait()

	for i := range services {
		assert.Equal("bar", services[i].(*connector.Connector).Config("foo"))
		assert.Equal("cow", services[i].(*connector.Connector).Config("moo"))
	}
}

func TestConfigurator_Callback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	configSvc := NewService()
	configSvc.SetDeployment(connector.LAB)
	configSvc.SetPlane(plane)

	con := connector.New("callback.configurator")
	con.SetDeployment(connector.LAB)
	con.SetPlane(plane)
	var wg sync.WaitGroup
	err := con.DefineConfig("foo",
		cfg.DefaultValue("bar"),
		cfg.OnChanged(func(ctx context.Context) error {
			wg.Done()
			return nil
		}),
	)
	assert.NoError(err)

	err = configSvc.Startup(ctx)
	assert.NoError(err)
	defer configSvc.Shutdown(ctx)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Equal("bar", con.Config("foo"))

	configSvc.loadYAML(`
callback.configurator:
  foo: baz
`)

	// Force a refresh
	wg.Add(1)
	err = configSvc.Refresh(configSvc.Lifetime())
	assert.NoError(err)
	wg.Wait()

	assert.Equal("baz", con.Config("foo"))
}

func TestConfigurator_StartupReadsFiles(t *testing.T) {
	// No parallel
	ctx := t.Context()
	assert := testarossa.For(t)

	dir := t.TempDir()
	t.Chdir(dir)
	fileName := filepath.Join(dir, "config.yaml")
	write := func(content string) {
		err := os.WriteFile(fileName, []byte(content), 0o600)
		assert.NoError(err)
	}
	plane := utils.RandomIdentifier(12)
	start := func() (*Service, error) {
		svc := NewService()
		svc.SetDeployment(connector.LAB)
		svc.SetPlane(plane)
		err := svc.Startup(ctx)
		return svc, err
	}
	valueOf := func(svc *Service) (string, bool) {
		svc.lock.RLock()
		defer svc.lock.RUnlock()
		return svc.repo.Value("restart.reloads.files.configurator", "Foo")
	}
	loaded := func(svc *Service) bool {
		svc.lock.RLock()
		defer svc.lock.RUnlock()
		return !svc.repoTimestamp.IsZero()
	}

	// The file sets a value
	write(`
restart.reloads.files.configurator:
  Foo: Bar
`)
	svc, err := start()
	if !assert.NoError(err) {
		return
	}
	value, ok := valueOf(svc)
	assert.Expect(value, "Bar", ok, true)
	err = svc.Shutdown(ctx)
	assert.NoError(err)

	// An empty file sets nothing, but counts as loaded, so it is newer than the values its peers hold
	write("")
	svc, err = start()
	if !assert.NoError(err) {
		return
	}
	_, ok = valueOf(svc)
	assert.False(ok)
	assert.True(loaded(svc))
	err = svc.Shutdown(ctx)
	assert.NoError(err)

	// A missing file leaves nothing loaded
	err = os.Remove(fileName)
	assert.NoError(err)
	svc, err = start()
	if !assert.NoError(err) {
		return
	}
	_, ok = valueOf(svc)
	assert.False(ok)
	assert.False(loaded(svc))
	err = svc.Shutdown(ctx)
	assert.NoError(err)

	// A file that does not parse fails the startup, naming the file
	write("not: [valid")
	_, err = start()
	if assert.Error(err) {
		assert.Contains(err.Error(), fileName)
	}
}

func TestConfigurator_SoleConfiguratorRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	config1 := NewService()
	config1.SetDeployment(connector.LAB)
	config1.SetPlane(plane)
	config1.loadYAML(`
sole.restart.configurator:
  Foo: Bar
`)
	err := config1.Startup(ctx)
	assert.NoError(err)

	con := connector.New("sole.restart.configurator")
	con.SetDeployment(connector.LAB)
	con.SetPlane(plane)
	con.DefineConfig("Foo")
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.Equal("Bar", con.Config("Foo"))

	// The only configurator restarts with a new value while the microservice keeps running
	err = config1.Shutdown(ctx)
	assert.NoError(err)

	config2 := NewService()
	config2.SetDeployment(connector.LAB)
	config2.SetPlane(plane)
	config2.loadYAML(`
sole.restart.configurator:
  Foo: Baz
`)
	err = config2.Startup(ctx)
	if assert.NoError(err) {
		defer config2.Shutdown(ctx)
	}
	assert.True(awaitConfig(con, "Foo", "Baz"), "the startup refresh did not reach the microservice")
}

func TestConfigurator_MicroserviceErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	config1 := NewService()
	config1.SetDeployment(connector.LAB)
	config1.SetPlane(plane)
	config1.loadYAML(`
failing.callback.configurator:
  Foo: v1
blocking.callback.configurator:
  Foo: v1
`)
	err := config1.Startup(ctx)
	assert.NoError(err)

	// A microservice whose callback fails with a 404
	failing := connector.New("failing.callback.configurator")
	failing.SetDeployment(connector.LAB)
	failing.SetPlane(plane)
	failing.DefineConfig("Foo",
		cfg.OnChanged(func(ctx context.Context) error {
			return errors.New("downstream not found", http.StatusNotFound)
		}),
	)
	err = failing.Startup(ctx)
	assert.NoError(err)
	defer failing.Shutdown(ctx)

	// A microservice whose callback blocks until released
	unblock := make(chan struct{})
	var unblockOnce sync.Once
	release := func() { unblockOnce.Do(func() { close(unblock) }) }
	defer release()
	blocking := connector.New("blocking.callback.configurator")
	blocking.SetDeployment(connector.LAB)
	blocking.SetPlane(plane)
	blocking.DefineConfig("Foo",
		cfg.OnChanged(func(ctx context.Context) error {
			select {
			case <-unblock:
			case <-ctx.Done():
			}
			return nil
		}),
	)
	err = blocking.Startup(ctx)
	assert.NoError(err)
	defer blocking.Shutdown(ctx)

	// A configurator that starts with new values neither fails nor waits for the microservices' answers
	err = config1.Shutdown(ctx)
	assert.NoError(err)
	config2 := NewService()
	config2.SetDeployment(connector.LAB)
	config2.SetPlane(plane)
	config2.loadYAML(`
failing.callback.configurator:
  Foo: v2
blocking.callback.configurator:
  Foo: v2
`)
	t0 := time.Now()
	err = config2.Startup(ctx)
	if assert.NoError(err) {
		defer config2.Shutdown(ctx)
	}
	assert.True(time.Since(t0) < 5*time.Second)
	assert.True(awaitConfig(failing, "Foo", "v2"))
	release()

	// A caller of Refresh learns of the failed callback, as a 500 that names the replica though the callback's is 404
	config2.loadYAML(`
failing.callback.configurator:
  Foo: v3
`)
	err = configuratorapi.NewClient(config2).Refresh(ctx)
	if assert.Error(err) {
		assert.Equal(http.StatusInternalServerError, errors.StatusCode(err))
		assert.Contains(err.Error(), "downstream not found")
		assert.Contains(err.Error(), failing.ID())
	}
}

func TestConfigurator_PeerSync(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	// Start the first peer
	config1 := NewService()
	config1.SetDeployment(connector.LAB)
	config1.SetPlane(plane)
	config1.loadYAML(`
www.example.com:
  Foo: Bar
`)
	err := config1.Startup(ctx)
	assert.NoError(err)
	defer config1.Shutdown(ctx)

	val, ok := config1.repo.Value("www.example.com", "Foo")
	assert.True(ok)
	assert.Equal("Bar", val)

	// Start the microservice
	con := connector.New("www.example.com")
	con.SetDeployment(connector.LAB)
	con.SetPlane(plane)
	con.DefineConfig("Foo")

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Equal("Bar", con.Config("Foo"))

	// Start the second peer
	config2 := NewService()
	config2.SetDeployment(connector.LAB)
	config2.SetPlane(plane)
	config2.loadYAML(`
www.example.com:
  Foo: Baz
`)
	err = config2.Startup(ctx)
	assert.NoError(err)
	defer config2.Shutdown(ctx)

	val, ok = config2.repo.Value("www.example.com", "Foo")
	assert.True(ok)
	assert.Equal("Baz", val)

	val, ok = config1.repo.Value("www.example.com", "Foo")
	assert.True(ok)
	assert.Equal("Baz", val, "First peer should have been updated")

	assert.True(awaitConfig(con, "Foo", "Baz"), "Microservice should have been updated")
}

func TestConfigurator_Values(t *testing.T) { // MARKER: Values
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := configuratorapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			values, err := client.Values(ctx, names)
			assert.Expect(
				values, expectedValues,
				err, nil,
			)
		})
	*/
}

func TestConfigurator_Refresh(t *testing.T) { // MARKER: Refresh
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := configuratorapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.Refresh(ctx)
			assert.NoError(err)
		})
	*/
}

func TestConfigurator_SyncRepo(t *testing.T) { // MARKER: SyncRepo
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client, named as a configurator peer since SyncRepo ignores any other caller
	tester := connector.New("configurator.core")
	client := configuratorapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.SyncRepo(ctx, timestamp, values)
			assert.NoError(err)
		})
	*/

	repoOf := func(foo string) map[string]map[string]string {
		return map[string]map[string]string{"www.example.com": {"Foo": foo}}
	}
	setRepo := func(timestamp time.Time, foo string) {
		svc.lock.Lock()
		svc.repo = &repository{store: cfg.NewConfigStore(repoOf(foo))}
		svc.repoTimestamp = timestamp
		svc.lock.Unlock()
	}
	currentRepo := func() (timestamp time.Time, foo string) {
		svc.lock.RLock()
		defer svc.lock.RUnlock()
		foo, _ = svc.repo.Value("www.example.com", "Foo")
		return svc.repoTimestamp, foo
	}
	t0 := time.Now().UTC().Truncate(time.Millisecond)

	t.Run("newer_repo_wins", func(t *testing.T) {
		assert := testarossa.For(t)

		setRepo(t0, "old")
		err := client.SyncRepo(ctx, t0.Add(time.Second), repoOf("new"))
		assert.NoError(err)
		ts, foo := currentRepo()
		assert.Equal("new", foo)
		assert.True(ts.Equal(t0.Add(time.Second)))
	})

	t.Run("older_repo_loses", func(t *testing.T) {
		assert := testarossa.For(t)

		setRepo(t0.Add(time.Second), "new")
		err := client.SyncRepo(ctx, t0, repoOf("old"))
		assert.NoError(err)
		ts, foo := currentRepo()
		assert.Equal("new", foo)
		assert.True(ts.Equal(t0.Add(time.Second)))
	})

	t.Run("tie_resolves_the_same_in_either_order", func(t *testing.T) {
		assert := testarossa.For(t)

		setRepo(t0, "alpha")
		err := client.SyncRepo(ctx, t0, repoOf("beta"))
		assert.NoError(err)
		_, winner1 := currentRepo()

		setRepo(t0, "beta")
		err = client.SyncRepo(ctx, t0, repoOf("alpha"))
		assert.NoError(err)
		_, winner2 := currentRepo()

		assert.Equal(winner1, winner2)
	})

	t.Run("same_repo_keeps_later_timestamp", func(t *testing.T) {
		assert := testarossa.For(t)

		setRepo(t0, "current")
		err := client.SyncRepo(ctx, t0.Add(2*time.Second), repoOf("current"))
		assert.NoError(err)
		ts, _ := currentRepo()
		assert.True(ts.Equal(t0.Add(2 * time.Second)))

		// A different repo stamped between the two is older than the current repo's later timestamp
		err = client.SyncRepo(ctx, t0.Add(time.Second), repoOf("stale"))
		assert.NoError(err)
		_, foo := currentRepo()
		assert.Equal("current", foo)
	})

	t.Run("concurrent_deliveries_keep_the_newest", func(t *testing.T) {
		assert := testarossa.For(t)

		const n = 32
		setRepo(t0, "v0")
		var wg sync.WaitGroup
		for _, i := range rand.Perm(n) {
			wg.Go(func() {
				err := client.SyncRepo(ctx, t0.Add(time.Duration(i+1)*time.Second), repoOf(strconv.Itoa(i+1)))
				assert.NoError(err)
			})
		}
		wg.Wait()
		ts, foo := currentRepo()
		assert.Equal(strconv.Itoa(n), foo)
		assert.True(ts.Equal(t0.Add(n * time.Second)))
	})
}

func TestConfigurator_PeriodicRefreshTargetsFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	configSvc := NewService()
	configSvc.SetDeployment(connector.LAB)
	configSvc.SetPlane(plane)
	configSvc.loadYAML(`
failing.periodic.configurator:
  Foo: v1
working.periodic.configurator:
  Foo: v1
`)
	err := configSvc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer configSvc.Shutdown(ctx)

	// A microservice whose callback fails until told otherwise, and one whose callback works
	var failingCalls atomic.Int32
	var fails atomic.Bool
	failing := connector.New("failing.periodic.configurator")
	failing.SetDeployment(connector.LAB)
	failing.SetPlane(plane)
	failing.DefineConfig("Foo", cfg.OnChanged(func(ctx context.Context) error {
		failingCalls.Add(1)
		if fails.Load() {
			return errors.New("cannot apply")
		}
		return nil
	}))
	working := connector.New("working.periodic.configurator")
	working.SetDeployment(connector.LAB)
	working.SetPlane(plane)
	working.DefineConfig("Foo")
	for _, con := range []*connector.Connector{failing, working} {
		err = con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}

	// A refresh that every microservice applied makes the next tick skip
	err = configSvc.Refresh(ctx)
	assert.NoError(err)
	configSvc.loadYAML(`
failing.periodic.configurator:
  Foo: v2
working.periodic.configurator:
  Foo: v2
`)
	err = configSvc.PeriodicRefresh(ctx)
	assert.NoError(err)
	assert.Expect(
		failing.Config("Foo"), "v1",
		working.Config("Foo"), "v1",
	)

	// The tick 20 minutes after the refresh, which comes a little short of 20 minutes after it began, refreshes every
	// microservice, and records the one that failed
	fails.Store(true)
	configSvc.lastRefreshLock.Lock()
	configSvc.lastRefreshTime = configSvc.lastRefreshTime.Add(-fullRefreshInterval + 10*time.Second)
	configSvc.lastRefreshLock.Unlock()
	err = configSvc.PeriodicRefresh(ctx)
	assert.Error(err)
	assert.Expect(
		failing.Config("Foo"), "v2",
		working.Config("Foo"), "v2",
		failingCalls.Load(), int32(1),
	)
	configSvc.lastRefreshLock.Lock()
	assert.True(configSvc.failedHostnames["failing.periodic.configurator"])
	assert.False(configSvc.failedHostnames["working.periodic.configurator"])
	configSvc.lastRefreshLock.Unlock()

	// The next ticks refresh only the microservice that failed, until it succeeds
	configSvc.loadYAML(`
failing.periodic.configurator:
  Foo: v3
working.periodic.configurator:
  Foo: v3
`)
	err = configSvc.PeriodicRefresh(ctx)
	assert.Error(err)
	assert.Expect(
		failing.Config("Foo"), "v3",
		working.Config("Foo"), "v2",
		failingCalls.Load(), int32(2),
	)
	fails.Store(false)
	err = configSvc.PeriodicRefresh(ctx)
	assert.NoError(err)
	assert.Equal(int32(3), failingCalls.Load())
	err = configSvc.PeriodicRefresh(ctx)
	assert.NoError(err)
	assert.Expect(
		failingCalls.Load(), int32(3),
		working.Config("Foo"), "v2",
	)
}

func TestConfigurator_RetryOutcome(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	svc.lastRefreshTime = time.Now()
	svc.failedHostnames = map[string]bool{"a.example": true}

	// A retry that got no reply keeps the hostname queued
	svc.recordRetry("a.example", false, nil)
	assert.True(svc.failedHostnames["a.example"])

	// A retry that got a reply and no failure drops it
	svc.recordRetry("a.example", true, nil)
	assert.False(svc.failedHostnames["a.example"])

	// A failure queues the hostname, and does not make the next tick refresh every microservice
	svc.recordRetry("a.example", true, errors.New("timeout"))
	assert.True(svc.failedHostnames["a.example"])
	assert.False(svc.lastRefreshTime.IsZero())
}

func TestConfigurator_RetriesRunTogether(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	hostnames := []string{"failing.together.configurator", "first.together.configurator", "second.together.configurator"}

	configSvc := NewService()
	configSvc.SetDeployment(connector.LAB)
	configSvc.SetPlane(plane)
	load := func(value string) {
		err := configSvc.loadYAML("together.configurator:\n  Foo: " + value + "\n")
		assert.NoError(err)
	}
	load("v1")
	err := configSvc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer configSvc.Shutdown(ctx)

	// One callback fails at once, and the other two succeed only if they run at the same time
	var met sync.WaitGroup
	met.Add(2)
	for _, hostname := range hostnames {
		con := connector.New(hostname)
		con.SetDeployment(connector.LAB)
		con.SetPlane(plane)
		con.DefineConfig("Foo", cfg.OnChanged(func(ctx context.Context) error {
			if hostname == hostnames[0] {
				return errors.New("cannot apply in " + hostname)
			}
			met.Done()
			both := make(chan struct{})
			go func() {
				met.Wait()
				close(both)
			}()
			select {
			case <-both:
				return nil
			case <-time.After(5 * time.Second):
				return errors.New("alone in " + hostname)
			}
		}))
		err = con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}
	err = configSvc.Refresh(ctx)
	assert.NoError(err)

	load("v2")
	configSvc.lastRefreshLock.Lock()
	for _, hostname := range hostnames {
		configSvc.failedHostnames[hostname] = true
	}
	configSvc.lastRefreshLock.Unlock()
	err = configSvc.PeriodicRefresh(ctx)
	if assert.Error(err) {
		assert.Contains(err.Error(), "cannot apply in "+hostnames[0])
		assert.NotContains(err.Error(), "alone")
	}
	configSvc.lastRefreshLock.Lock()
	assert.Equal(map[string]bool{hostnames[0]: true}, configSvc.failedHostnames)
	configSvc.lastRefreshLock.Unlock()
}

func TestConfigurator_RefreshSyncsPeers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	var peers []*Service
	for range 2 {
		svc := NewService()
		svc.SetDeployment(connector.LAB)
		svc.SetPlane(plane)
		svc.loadYAML("www.example.com:\n  Foo: same\n")
		err := svc.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer svc.Shutdown(ctx)
		peers = append(peers, svc)
	}
	set := func(svc *Service, value string, timestamp time.Time) {
		svc.lock.Lock()
		svc.repo = &repository{store: cfg.NewConfigStore(map[string]map[string]string{"www.example.com": {"Foo": value}})}
		svc.repoTimestamp = timestamp
		svc.lock.Unlock()
	}
	get := func(svc *Service) string {
		svc.lock.RLock()
		defer svc.lock.RUnlock()
		value, _ := svc.repo.Value("www.example.com", "Foo")
		return value
	}

	// Peers that were kept apart agree after either of them refreshes
	for _, refresher := range peers {
		now := time.Now()
		set(peers[0], "new", now)
		set(peers[1], "old", now.Add(-time.Minute))
		err := refresher.Refresh(ctx)
		assert.NoError(err)
		assert.Expect(
			get(peers[0]), "new",
			get(peers[1]), "new",
		)
	}
}

func TestConfigurator_SilentPeer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	// A peer that takes a sync and does not answer it
	release := make(chan struct{})
	silent := connector.New("configurator.core")
	silent.SetDeployment(connector.LAB)
	silent.SetPlane(plane)
	silent.Subscribe("SyncRepo",
		func(w http.ResponseWriter, r *http.Request) error {
			<-release
			return nil
		},
		sub.At("POST", ":888/sync-repo"),
		sub.NoQueue(),
		sub.Web(),
	)
	err := silent.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer silent.Shutdown(ctx)
	defer close(release)

	// The startup goes on without its answer
	svc := NewService()
	svc.SetDeployment(connector.LAB)
	svc.SetPlane(plane)
	startupCtx, cancel := context.WithTimeout(ctx, 4*syncTimeout)
	defer cancel()
	t0 := time.Now()
	err = svc.Startup(startupCtx)
	if assert.NoError(err) {
		defer svc.Shutdown(ctx)
	}
	assert.True(time.Since(t0) >= syncTimeout, "the peer was not asked")
	assert.True(time.Since(t0) < 2*syncTimeout)
}

func TestConfigurator_PeriodicRefresh(t *testing.T) { // MARKER: PeriodicRefresh
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.PeriodicRefresh(ctx)
			assert.NoError(err)
		})
	*/
}

func TestConfigurator_RefreshReturnsEveryFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	configSvc := NewService()
	configSvc.SetDeployment(connector.LAB)
	configSvc.SetPlane(plane)
	configSvc.loadYAML(`
first.failing.configurator:
  Foo: v1
second.failing.configurator:
  Foo: v1
`)
	err := configSvc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer configSvc.Shutdown(ctx)

	// Two microservices whose callbacks fail once started up
	var fail atomic.Bool
	for _, hostname := range []string{"first.failing.configurator", "second.failing.configurator"} {
		con := connector.New(hostname)
		con.SetDeployment(connector.LAB)
		con.SetPlane(plane)
		con.DefineConfig("Foo", cfg.OnChanged(func(ctx context.Context) error {
			if fail.Load() {
				return errors.New("cannot apply in " + hostname)
			}
			return nil
		}))
		err = con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}
	fail.Store(true)

	// The refresh returns the failure of each of them
	configSvc.loadYAML(`
first.failing.configurator:
  Foo: v2
second.failing.configurator:
  Foo: v2
`)
	err = configSvc.Refresh(ctx)
	if assert.Error(err) {
		assert.Contains(err.Error(), "cannot apply in first.failing.configurator")
		assert.Contains(err.Error(), "cannot apply in second.failing.configurator")
	}
}
