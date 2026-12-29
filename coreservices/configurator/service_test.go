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
	"encoding/json/v2"
	"fmt"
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

// loadYAML replaces the repo with the values of a config.yaml. Before the startup, it stands in for the config files.
func (svc *Service) loadYAML(configYAML string) error {
	store, err := cfg.LoadConfigStore([]byte(configYAML))
	if err != nil {
		return errors.Trace(err)
	}
	svc.lock.Lock()
	svc.repo = store
	svc.repoTimestamp = time.Now()
	svc.lock.Unlock()
	return nil
}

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

	for i := range services {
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
	// No parallel - Changing the working directory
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

	// A file that does not parse fails the startup, naming the file but not quoting it
	write("Password: hunter22")
	_, err = start()
	if assert.Error(err) {
		assert.Contains(err.Error(), fileName)
		assert.NotContains(fmt.Sprintf("%+v", err), "hunter22")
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

	// Initialize the microservice under test
	svc := NewService()
	err := svc.loadYAML(`
all:
  Shared: all
  Overridden: all
client:
  Domain: client
  Overridden: client
tester.client:
  Own: tester
  Overridden: tester
other.client:
  Own: other
  Private: other
sub.tester.client:
  Private: sub
`)
	testarossa.NoError(t, err)

	// Initialize the tester clients
	tester := connector.New("tester.client")
	client := configuratorapi.NewClient(tester)
	other := connector.New("other.client")

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
		other,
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

	t.Run("each_caller_gets_only_its_own_values", func(t *testing.T) {
		assert := testarossa.For(t)

		names := []string{"Shared", "Domain", "Own", "Overridden", "Private", "Missing"}
		values, err := client.Values(ctx, names)
		assert.Expect(
			values, map[string]string{"Shared": "all", "Domain": "client", "Own": "tester", "Overridden": "tester"},
			err, nil,
		)
		values, err = configuratorapi.NewClient(other).Values(ctx, names)
		assert.Expect(
			values, map[string]string{"Shared": "all", "Domain": "client", "Own": "other", "Overridden": "client", "Private": "other"},
			err, nil,
		)
	})

	t.Run("only_the_names_asked_for", func(t *testing.T) {
		assert := testarossa.For(t)

		values, err := client.Values(ctx, []string{"Own"})
		assert.Expect(
			values, map[string]string{"Own": "tester"},
			err, nil,
		)
		values, err = client.Values(ctx, nil)
		assert.Expect(
			len(values), 0,
			err, nil,
		)
	})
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

	// Initialize the tester client, named as a configurator peer since the port of SyncRepo is private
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
		svc.repo = cfg.NewConfigStore(repoOf(foo))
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

func TestConfigurator_PeriodicRefreshRetriesFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	configSvc := NewService()
	configSvc.SetDeployment(connector.LAB)
	configSvc.SetPlane(plane)
	load := func(value string) {
		err := configSvc.loadYAML("periodic.configurator:\n  Foo: " + value + "\n")
		assert.NoError(err)
	}
	load("v1")
	err := configSvc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer configSvc.Shutdown(ctx)

	// A microservice whose callback fails until told otherwise, and one whose callback works
	var fails atomic.Bool
	fails.Store(true)
	var failingCalls, workingCalls atomic.Int32
	var timeLeft atomic.Int64
	failing := connector.New("failing.periodic.configurator")
	failing.DefineConfig("Foo", cfg.OnChanged(func(ctx context.Context) error {
		failingCalls.Add(1)
		if fails.Load() {
			return errors.New("cannot apply")
		}
		return nil
	}))
	working := connector.New("working.periodic.configurator")
	working.DefineConfig("Foo", cfg.OnChanged(func(ctx context.Context) error {
		workingCalls.Add(1)
		deadline, _ := ctx.Deadline()
		timeLeft.Store(int64(time.Until(deadline)))
		return nil
	}))
	for _, con := range []*connector.Connector{failing, working} {
		con.SetDeployment(connector.LAB)
		con.SetPlane(plane)
		err = con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}

	// A tick brings every microservice the current values, and returns the error of the one that failed
	load("v2")
	err = configSvc.PeriodicRefresh(ctx)
	assert.Error(err)
	assert.Expect(
		failing.Config("Foo"), "v2",
		working.Config("Foo"), "v2",
		failingCalls.Load(), int32(1),
		workingCalls.Load(), int32(1),
	)
	// A callback that hangs cannot hold up the next tick
	assert.True(time.Duration(timeLeft.Load()) > 0)
	assert.True(time.Duration(timeLeft.Load()) <= periodicRefreshTimeout)

	// The next ticks call only the callback that failed, until it succeeds
	err = configSvc.PeriodicRefresh(ctx)
	assert.Error(err)
	fails.Store(false)
	for range 2 {
		err = configSvc.PeriodicRefresh(ctx)
		assert.NoError(err)
	}
	assert.Expect(
		failingCalls.Load(), int32(3),
		workingCalls.Load(), int32(1),
	)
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
		svc.repo = cfg.NewConfigStore(map[string]map[string]string{"www.example.com": {"Foo": value}})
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

func TestConfigurator_StartupAdoptsNewerRepo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)
	create := func(value string, timestamp time.Time) *Service {
		svc := NewService()
		svc.SetDeployment(connector.LAB)
		svc.SetPlane(plane)
		svc.repo = cfg.NewConfigStore(map[string]map[string]string{"www.example.com": {"Foo": value}})
		svc.repoTimestamp = timestamp
		return svc
	}
	now := time.Now()
	newer := create("new", now)
	err := newer.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer newer.Shutdown(ctx)

	// A replica with an older repo hears back from its peer before its OnStartup returns
	older := create("old", now.Add(-time.Minute))
	adopted := ""
	older.SetOnStartup(func(ctx context.Context) error {
		err := older.OnStartup(ctx)
		older.lock.RLock()
		adopted, _ = older.repo.Value("www.example.com", "Foo")
		older.lock.RUnlock()
		return err
	})
	err = older.Startup(ctx)
	if assert.NoError(err) {
		defer older.Shutdown(ctx)
	}
	assert.Equal("new", adopted)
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
		sub.At("POST", ":127/sync-repo"),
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

func TestConfigurator_RepoText(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	text := func(y string) string {
		store, err := cfg.LoadConfigStore([]byte(y))
		assert.NoError(err)
		return string(repoText(store))
	}

	// The order of the file does not matter, and any difference in the values does
	assert.Equal(text("all:\n  A: 1\n  B: 2\na.example:\n  C: 3\n"), text("a.example:\n  C: 3\nall:\n  B: 2\n  A: 1\n"))
	assert.NotEqual(text("all:\n  A: 1\n"), text("all:\n  A: 2\n"))
	assert.NotEqual(text("all:\n  A: 1\n"), text("all:\n  a: 1\n"))
	assert.NotEqual(text("all:\n  A: 1\n"), text("example:\n  A: 1\n"))
	assert.Equal(text(""), string(repoText(nil)))
}
