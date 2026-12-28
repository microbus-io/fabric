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
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/cfg"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

func TestConnector_SetConfig(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	// Mock config service
	mockCfg := New("configurator.core")
	mockCfg.SetDeployment(LAB) // Configs are disabled in TESTING
	mockCfg.SetPlane(plane)
	mockCfg.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte("{}"))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)

	err := mockCfg.Startup(ctx)
	assert.NoError(err)
	defer mockCfg.Shutdown(ctx)

	// Connector
	con := New("set.config.connector")
	con.SetDeployment(LAB) // Configs are disabled in TESTING
	con.SetPlane(plane)

	err = con.DefineConfig("s", cfg.DefaultValue("default"))
	assert.NoError(err)
	assert.Equal("default", con.Config("s"))

	// Before startup, when the deployment may not be known yet, a value can be set, and the startup then fails
	// outside TESTING
	err = con.SetConfig("s", "changed")
	assert.NoError(err)
	assert.Equal("changed", con.Config("s"))
	err = con.Startup(ctx)
	assert.Error(err)

	con = New("set.config.connector")
	con.SetDeployment(LAB) // Configs are disabled in TESTING
	con.SetPlane(plane)
	err = con.DefineConfig("s", cfg.DefaultValue("default"))
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.Equal("default", con.Config("s"))

	// Once started, setting a value outside TESTING is refused

	err = con.SetConfig("s", "something")
	assert.Error(err)
	assert.Equal("default", con.Config("s"))

	err = con.ResetConfig("s")
	assert.Error(err)
}

func TestConnector_FetchConfigFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// mockConfigurator starts a configurator whose values handler at route replies as given
	mockConfigurator := func(plane string, route string, handler sub.HTTPHandler) {
		mockCfg := New("configurator.core")
		mockCfg.SetDeployment(LAB) // Configs are disabled in TESTING
		mockCfg.SetPlane(plane)
		mockCfg.Subscribe("Values", handler, sub.At("POST", route), sub.Web())
		err := mockCfg.Startup(ctx)
		assert.NoError(err)
		t.Cleanup(func() { mockCfg.Shutdown(ctx) })
	}
	// startup starts a connector with a config and returns its startup error
	startup := func(plane string) error {
		con := New("fetch.config.failures.connector")
		con.SetDeployment(LAB) // Configs are disabled in TESTING
		con.SetPlane(plane)
		con.DefineConfig("s", cfg.DefaultValue("default"))
		err := con.Startup(ctx)
		if err == nil {
			con.Shutdown(ctx)
		}
		return err
	}

	t.Run("no_configurator", func(t *testing.T) {
		assert := testarossa.For(t)
		err := startup(utils.RandomIdentifier(12))
		if assert.Error(err) {
			assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
			assert.Contains(err.Error(), "no response from configurator")
		}
	})

	t.Run("configurator_error", func(t *testing.T) {
		assert := testarossa.For(t)
		plane := utils.RandomIdentifier(12)
		mockConfigurator(plane, ":888/values", func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("no values", http.StatusNotFound)
		})
		err := startup(plane)
		if assert.Error(err) {
			assert.Equal(http.StatusNotFound, errors.StatusCode(err))
			assert.Contains(err.Error(), "fetching config")
		}
	})

	t.Run("undecodable_reply", func(t *testing.T) {
		assert := testarossa.For(t)
		plane := utils.RandomIdentifier(12)
		mockConfigurator(plane, ":888/values", func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("not json"))
			return nil
		})
		err := startup(plane)
		if assert.Error(err) {
			assert.Contains(err.Error(), "decoding config")
		}
	})

	t.Run("legacy_route_is_not_asked", func(t *testing.T) {
		assert := testarossa.For(t)
		plane := utils.RandomIdentifier(12)
		mockConfigurator(plane, "/values", func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"values":{"s":"legacy"}}`))
			return nil
		})
		err := startup(plane)
		if assert.Error(err) {
			assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
		}
	})
}

func TestConnector_FetchConfig(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	// Mock a config service
	mockCfg := New("configurator.core")
	mockCfg.SetDeployment(LAB) // Configs are disabled in TESTING
	mockCfg.SetPlane(plane)
	fooValue := "baz"
	intValue := "6"
	mockCfg.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"values":{"foo":"` + fooValue + `","int":"` + intValue + `"}}`))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)

	err := mockCfg.Startup(ctx)
	assert.NoError(err)
	defer mockCfg.Shutdown(ctx)

	// Connector
	con := New("fetch.config.connector")
	con.SetDeployment(LAB) // Configs are disabled in TESTING
	con.SetPlane(plane)
	var fooCalled, intCalled atomic.Int32
	err = con.DefineConfig("foo",
		cfg.DefaultValue("bar"),
		cfg.OnChanged(func(ctx context.Context) error {
			fooCalled.Add(1)
			return nil
		}),
	)
	assert.NoError(err)
	err = con.DefineConfig("int",
		cfg.Validation("int"),
		cfg.DefaultValue("5"),
		cfg.OnChanged(func(ctx context.Context) error {
			intCalled.Add(1)
			return nil
		}),
	)
	assert.NoError(err)

	assert.Equal("bar", con.Config("foo"))
	assert.Equal("5", con.Config("int"))

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Equal("baz", con.Config("foo"), "New value should be read from configurator")
	assert.Equal("6", con.Config("int"))
	assert.Zero(fooCalled.Load())
	assert.Zero(intCalled.Load())

	fooValue = "bam"
	intValue = "8"
	_, err = mockCfg.GET(ctx, "https://fetch.config.connector:888/config-refresh")
	assert.NoError(err)

	assert.Equal("bam", con.Config("foo"))
	assert.Equal("8", con.Config("int"))
	assert.Equal(int32(1), fooCalled.Load())
	assert.Equal(int32(1), intCalled.Load())

	// A refresh that changes only one config calls only its callback
	intValue = "9"
	_, err = mockCfg.GET(ctx, "https://fetch.config.connector:888/config-refresh")
	assert.NoError(err)
	assert.Equal(int32(1), fooCalled.Load())
	assert.Equal(int32(2), intCalled.Load())
}

func TestConnector_ValidatorConfig(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	// Mock a config service
	mockCfg := New("configurator.core")
	mockCfg.SetDeployment(LAB) // Configs are disabled in TESTING
	mockCfg.SetPlane(plane)
	jValue := `{"n":5}`
	mockCfg.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"values":{"j":` + strconv.Quote(jValue) + `}}`))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)

	err := mockCfg.Startup(ctx)
	assert.NoError(err)
	defer mockCfg.Shutdown(ctx)

	// Connector
	con := New("validator.config.connector")
	con.SetDeployment(LAB) // Configs are disabled in TESTING
	con.SetPlane(plane)
	err = con.DefineConfig("j",
		cfg.Validation("json"),
		cfg.DefaultValue(`{"n":1}`),
		cfg.Validator(func(ctx context.Context, value string) error {
			var v struct {
				N int `json:"n"`
			}
			err := json.Unmarshal([]byte(value), &v)
			if err != nil {
				return err
			}
			if v.N >= 10 {
				return errors.New("n must be less than 10")
			}
			return nil
		}),
	)
	assert.NoError(err)

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Equal(`{"n":5}`, con.Config("j"), "Valid value should be accepted")

	// A value passing the rule but failing the validator is rejected, and the current value kept
	jValue = `{"n":50}`
	_, err = mockCfg.GET(ctx, "https://validator.config.connector:888/config-refresh")
	if assert.Error(err) {
		assert.Contains(err.Error(), "n must be less than 10")
	}
	assert.Equal(`{"n":5}`, con.Config("j"))

	jValue = `{"n":8}`
	_, err = mockCfg.GET(ctx, "https://validator.config.connector:888/config-refresh")
	assert.NoError(err)
	assert.Equal(`{"n":8}`, con.Config("j"))
}

func TestConnector_ValidatorSetConfig(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("validator.set.config.connector")
	err := con.DefineConfig("j",
		cfg.Validation("json"),
		cfg.DefaultValue(`{"n":1}`),
		cfg.Validator(func(ctx context.Context, value string) error {
			var v struct {
				N int `json:"n"`
			}
			err := json.Unmarshal([]byte(value), &v)
			if err != nil {
				return err
			}
			if v.N >= 10 {
				return errors.New("n must be less than 10")
			}
			return nil
		}),
	)
	assert.NoError(err)

	err = con.SetConfig("j", `{"n":5}`)
	assert.NoError(err)
	assert.Equal(`{"n":5}`, con.Config("j"))

	// A rejected value leaves the current value in place
	err = con.SetConfig("j", `{"n":50}`)
	assert.Error(err)
	assert.Equal(`{"n":5}`, con.Config("j"))
	con.initErr = nil // Clear the captured init error

	// A panicking validator is captured as an error
	err = con.DefineConfig("p",
		cfg.Validator(func(ctx context.Context, value string) error {
			panic("boom")
		}),
	)
	assert.NoError(err)
	err = con.SetConfig("p", "x")
	assert.Error(err)
	con.initErr = nil // Clear the captured init error
}

func TestConnector_OptionalConfig(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// An optional config starts empty, without its custom validator being asked about the empty value
	var asked atomic.Int32
	con := New("optional.config.connector")
	err := con.DefineConfig("Endpoint",
		cfg.Validation("optional url"),
		cfg.Validator(func(ctx context.Context, value string) error {
			asked.Add(1)
			if strings.HasPrefix(value, "http://") {
				return errors.New("insecure")
			}
			return nil
		}),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)
	assert.Expect(
		con.Config("Endpoint"), "",
		asked.Load(), int32(0),
	)

	// A value that is set must pass the rule and the validator, and can be emptied again
	err = con.SetConfig("Endpoint", "https://example.com")
	assert.NoError(err)
	assert.Equal(int32(1), asked.Load())
	err = con.SetConfig("Endpoint", "not a url")
	assert.Error(err)
	err = con.SetConfig("Endpoint", "http://example.com")
	assert.Error(err)
	con.initErr = nil // Clear the captured init error
	err = con.SetConfig("Endpoint", "")
	assert.NoError(err)
	assert.Equal("", con.Config("Endpoint"))
}

func TestConnector_SetConfigRedactsSecretValidation(t *testing.T) {
	t.Parallel()
	const secret = "fixture-secret-value"
	for _, test := range []struct {
		name   string
		option cfg.Option
		reason string
	}{
		{"rule", cfg.Validation("int"), "rule 'int'"},
		{"error", cfg.Validator(func(_ context.Context, v string) error {
			return errors.New("rejecting %s", v, "detail", v, http.StatusBadRequest)
		}), "secret config value"},
		{"panic", cfg.Validator(func(_ context.Context, v string) error {
			panic(v)
		}), "secret config value"},
		{"typed-nil error", cfg.Validator(func(_ context.Context, _ string) error {
			return (*errors.TracedError)(nil)
		}), "secret config value"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := testarossa.For(t)
			c := New("redact.secret.config.connector")
			assert.NoError(c.DefineConfig("Token", cfg.Secret(), test.option))
			err := c.SetConfig("Token", secret)
			if !assert.Error(err) {
				return
			}
			assert.Contains(err.Error(), "Token")
			assert.Contains(err.Error(), test.reason)
			for _, diagnostic := range []error{err, c.initErr} {
				assert.False(strings.Contains(fmt.Sprintf("%+v", diagnostic), secret))
				encoded, marshalErr := json.Marshal(diagnostic)
				assert.NoError(marshalErr)
				assert.False(strings.Contains(string(encoded), secret))
			}
			if test.name == "error" {
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
			}
		})
	}
}

func TestConnector_NoFetchInTestingApp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	// Mock a config service
	mockCfg := New("configurator.core")
	mockCfg.SetPlane(plane)
	mockCfg.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"values":{"foo":"baz"}}`))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)

	err := mockCfg.Startup(ctx)
	assert.NoError(err)
	defer mockCfg.Shutdown(ctx)

	// Connector
	con := New("no.fetch.in.testing.app.config.connector")
	con.SetPlane(plane)
	var callbackCalled atomic.Bool
	err = con.DefineConfig("foo",
		cfg.DefaultValue("bar"),
		cfg.OnChanged(func(ctx context.Context) error {
			callbackCalled.Store(true)
			return nil
		}),
	)
	assert.NoError(err)

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Equal("bar", con.Config("foo"))
	assert.False(callbackCalled.Load())
}

func TestConnector_CallbackWhenStarted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Connector
	con := New("callback.when.started.config.connector")
	callbackCalled := 0
	err := con.DefineConfig("foo",
		cfg.DefaultValue("bar"),
		cfg.OnChanged(func(ctx context.Context) error {
			callbackCalled++
			return nil
		}),
	)
	assert.NoError(err)

	con.SetConfig("foo", "baz")
	assert.Equal("baz", con.Config("foo"))
	assert.Zero(callbackCalled)

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.Zero(callbackCalled)

	con.SetConfig("foo", "bam")
	assert.Equal("bam", con.Config("foo"))
	assert.Equal(1, callbackCalled)

	// A callback that fails is called again by the next refresh, until it succeeds
	var fails atomic.Bool
	var failingCalls atomic.Int32
	failing := New("callback.when.started.failing.connector")
	err = failing.DefineConfig("foo",
		cfg.DefaultValue("bar"),
		cfg.OnChanged(func(ctx context.Context) error {
			failingCalls.Add(1)
			if fails.Load() {
				return errors.New("port in use")
			}
			return nil
		}),
	)
	assert.NoError(err)
	err = failing.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer failing.Shutdown(ctx)
	fails.Store(true)
	err = failing.SetConfig("foo", "baz")
	assert.Error(err)
	assert.Equal(int32(1), failingCalls.Load())
	fails.Store(false)
	err = failing.refreshConfig(ctx, true)
	assert.NoError(err)
	assert.Equal(int32(2), failingCalls.Load())
	err = failing.refreshConfig(ctx, true)
	assert.NoError(err)
	assert.Equal(int32(2), failingCalls.Load())
}

func TestConnector_CaseSensitiveConfig(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	// Mock a config service
	mockCfg := New("configurator.core")
	mockCfg.SetDeployment(LAB) // Configs are disabled in TESTING
	mockCfg.SetPlane(plane)
	configValue := "bar"
	mockCfg.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"values":{"foo-config_":"` + configValue + `"}}`))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)

	err := mockCfg.Startup(ctx)
	assert.NoError(err)
	defer mockCfg.Shutdown(ctx)

	// Connector
	con := New("case.sensitive.config.connector")
	con.SetDeployment(LAB) // Configs are disabled in TESTING
	con.SetPlane(plane)
	var callbackCalled atomic.Bool
	err = con.DefineConfig("foo-config_",
		cfg.DefaultValue("bar"),
		cfg.OnChanged(func(ctx context.Context) error {
			callbackCalled.Store(true)
			return nil
		}),
	)
	assert.Expect(
		err, nil,
		con.Config("foo-config_"), configValue,
		con.Config("FOO-CONFIG_"), "",
	)

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.False(callbackCalled.Load())

	configValue = "baz"
	_, err = mockCfg.GET(ctx, "https://case.sensitive.config.connector:888/config-refresh")
	assert.Expect(
		err, nil,
		callbackCalled.Load(), true,
		con.Config("foo-config_"), configValue,
		con.Config("FOO-CONFIG_"), "",
	)
}

func TestConnector_ReadFromFile(t *testing.T) {
	// No parallel
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	os.Chdir("testdata/subdir")
	defer os.Chdir("..")
	defer os.Chdir("..")

	// Mock a config service
	mockCfg := New("configurator.core")
	mockCfg.SetDeployment(LAB) // Configs are disabled in TESTING
	mockCfg.SetPlane(plane)
	mockCfg.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"values":{"Provider":"Configurator"}}`))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)

	err := mockCfg.Startup(ctx)
	assert.NoError(err)
	defer mockCfg.Shutdown(ctx)

	// Connector
	con := New("read.from.file.config.connector")
	con.SetDeployment(LAB) // Configs are disabled in TESTING
	con.SetPlane(plane)
	err = con.DefineConfig("SubDir")
	assert.NoError(err)
	err = con.DefineConfig("case")
	assert.NoError(err)
	err = con.DefineConfig("CASE")
	assert.NoError(err)
	err = con.DefineConfig("Domain")
	assert.NoError(err)
	err = con.DefineConfig("Provider")
	assert.NoError(err)
	err = con.DefineConfig("Empty")
	assert.NoError(err)
	err = con.DefineConfig("List")
	assert.NoError(err)
	err = con.DefineConfig("Capitals")
	assert.NoError(err)
	err = con.DefineConfig("Emptied", cfg.DefaultValue("Default"))
	assert.NoError(err)
	err = con.DefineConfig("Explicit", cfg.DefaultValue("Default"))
	assert.NoError(err)

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Expect(
		con.Config("SubDir"), "Child Subdomain",
		con.Config("case"), "lowercase",
		con.Config("CASE"), "UPPERCASE",
		con.Config("Domain"), "Subdomain",
		con.Config("Provider"), "Configurator",
		con.Config("Empty"), "",
		con.Config("Undefined"), "",
		con.Config("List"), "[1,2]", // A list is JSON text, as the configurator serves it
		con.Config("Capitals"), "Domain", // A domain key in capitals is lowercased
		con.Config("Emptied"), "Default", // A null falls back to the default
		con.Config("Explicit"), "", // An empty string is a value
	)
}

func TestConnector_BadConfigFile(t *testing.T) {
	// No parallel
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	dir := t.TempDir()
	err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("not: [valid"), 0o600)
	if !assert.NoError(err) {
		return
	}
	t.Chdir(dir)

	// A microservice without configs reads no config file
	con := New("without.configs.bad.config.file.connector")
	con.SetDeployment(LAB) // Configs are disabled in TESTING
	con.SetPlane(plane)
	err = con.Startup(ctx)
	if assert.NoError(err) {
		con.Shutdown(ctx)
	}

	// A microservice with configs fails to start, naming the file
	con = New("with.configs.bad.config.file.connector")
	con.SetDeployment(LAB)
	con.SetPlane(plane)
	err = con.DefineConfig("Foo")
	assert.NoError(err)
	err = con.Startup(ctx)
	if assert.Error(err) {
		assert.Contains(err.Error(), filepath.Join(dir, "config.yaml"))
		con.Shutdown(ctx)
	}

	// The error quotes the file in LOCAL, and not in LAB or PROD
	err = os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("Password: hunter22"), 0o600)
	assert.NoError(err)
	for _, deployment := range []string{LOCAL, LAB, PROD} {
		con = New("with.configs.bad.config.file.connector")
		con.SetDeployment(deployment)
		con.SetPlane(plane)
		con.DefineConfig("Foo")
		err = con.Startup(ctx)
		if assert.Error(err) {
			assert.Equal(deployment == LOCAL, strings.Contains(err.Error(), "hunter22"))
		}
	}
}

func TestConnector_ConfigFileReadOnce(t *testing.T) {
	// No parallel
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	dir := t.TempDir()
	write := func(content string) {
		err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600)
		assert.NoError(err)
	}
	write("all:\n  Foo: one\n")
	t.Chdir(dir)

	mockCfg := New("configurator.core")
	mockCfg.SetDeployment(LAB) // Configs are disabled in TESTING
	mockCfg.SetPlane(plane)
	mockCfg.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte("{}"))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)
	err := mockCfg.Startup(ctx)
	assert.NoError(err)
	defer mockCfg.Shutdown(ctx)

	con := New("config.file.read.once.connector")
	con.SetDeployment(LAB)
	con.SetPlane(plane)
	con.DefineConfig("Foo")
	con.DefineConfig("Bar")
	err = con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)
	assert.Equal("one", con.Config("Foo"))

	// An edit of the file, good or bad, does not affect a refresh
	for _, content := range []string{"all:\n  Foo: two\n  Bar: two\n", "not: [valid"} {
		write(content)
		err = con.refreshConfig(ctx, true)
		assert.NoError(err)
		assert.Expect(
			con.Config("Foo"), "one",
			con.Config("Bar"), "",
		)
	}
}

func TestConnector_RefreshMissedDuringStartup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	plane := utils.RandomIdentifier(12)

	var value atomic.Value
	value.Store("old")
	mockCfg := New("configurator.core")
	mockCfg.SetDeployment(LAB) // Configs are disabled in TESTING
	mockCfg.SetPlane(plane)
	mockCfg.Subscribe("Values",
		func(w http.ResponseWriter, r *http.Request) error {
			if value.Load() == "" {
				return errors.New("no values")
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"values":{"Foo":"` + value.Load().(string) + `"}}`))
			return nil
		},
		sub.At("POST", ":888/values"),
		sub.Web(),
	)
	err := mockCfg.Startup(ctx)
	assert.NoError(err)
	defer mockCfg.Shutdown(ctx)

	// start runs a connector during whose OnStartup the value changes
	start := func(during string) (con *Connector, calls *atomic.Int32) {
		value.Store("old")
		calls = &atomic.Int32{}
		con = New("refresh.missed.during.startup.connector")
		con.SetDeployment(LAB)
		con.SetPlane(plane)
		con.DefineConfig("Foo", cfg.OnChanged(func(ctx context.Context) error {
			calls.Add(1)
			return nil
		}))
		con.SetOnStartup(func(ctx context.Context) error {
			assert.Equal("old", con.Config("Foo"))
			value.Store(during)
			return nil
		})
		err := con.Startup(ctx)
		assert.NoError(err)
		t.Cleanup(func() { con.Shutdown(ctx) })
		return con, calls
	}

	// The microservice is on the new value once started
	con, calls := start("new")
	assert.Expect(con.Config("Foo"), "new", calls.Load(), int32(1))

	// An unchanged value calls no callback
	con, calls = start("old")
	assert.Expect(con.Config("Foo"), "old", calls.Load(), int32(0))

	// A configurator that fails by then does not fail the startup
	con, calls = start("")
	assert.Expect(con.Config("Foo"), "old", calls.Load(), int32(0))
}

func TestConnector_SetConfigFromCallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// A config's callback may not set a config, which would otherwise wait for the change in progress to end
	con := New("set.config.from.callback.connector")
	var callbackErr error
	con.DefineConfig("A", cfg.OnChanged(func(ctx context.Context) error {
		callbackErr = con.SetConfig("B", "x")
		return nil
	}))
	con.DefineConfig("B")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	err = con.SetConfig("A", "changed")
	assert.NoError(err)
	assert.Error(callbackErr)
	assert.Equal("", con.Config("B"))
}
