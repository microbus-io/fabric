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
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/cfg"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"go.yaml.in/yaml/v3"
)

// DefineConfig defines a property used to configure the microservice.
// Properties must be defined before the service starts.
// Config property names are case sensitive.
func (c *Connector) DefineConfig(name string, options ...cfg.Option) error {
	if !c.isPhase(shutDown) {
		return c.captureInitErr(errors.New("already started"))
	}

	config, err := cfg.NewConfig(name, options...)
	if err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	config.Value = config.DefaultValue

	c.configLock.Lock()
	defer c.configLock.Unlock()

	if _, ok := c.configs[name]; ok {
		return c.captureInitErr(errors.New("config '%s' is already defined", name))
	}
	c.configs[name] = config
	return nil
}

// Config returns the value of a previously defined property.
// The value of the property is available after the microservice has started
// after being obtained from the configurator microservice.
// Config property names are case sensitive.
func (c *Connector) Config(name string) (value string) {
	c.configLock.Lock()
	config, ok := c.configs[name]
	if ok {
		value = config.Value
	}
	c.configLock.Unlock()
	return value
}

// refuseInsecureSecrets returns an error when the connector holds secret configs but the transport
// is not secure in a deployed environment (PROD or LAB), and nil otherwise. Secrets travel from the
// configurator over the bus, so without an encrypted transport they would cross the network in the
// clear. The transport's Secure result is passed in so the policy is decidable without a live
// connection.
func (c *Connector) refuseInsecureSecrets(secure bool) error {
	if secure {
		return nil
	}
	if c.deployment != PROD && c.deployment != LAB {
		return nil
	}
	c.configLock.Lock()
	hasSecret := false
	for _, config := range c.configs {
		if config.Secret {
			hasSecret = true
			break
		}
	}
	c.configLock.Unlock()
	if !hasSecret {
		return nil
	}
	return errors.New("refusing to start with secret configs over an insecure transport", "deployment", c.deployment)
}

// validateConfigValue checks a raw config value against the config's validation rule
// and validator function, if set. It must be called without holding configLock because
// the validator function may execute user code.
func (c *Connector) validateConfigValue(ctx context.Context, config *cfg.Config, value string) error {
	if !cfg.Validate(config.Validation, value) {
		return errors.New("value doesn't validate against rule '%s'", config.Validation)
	}
	if config.Validator != nil {
		err := errors.CatchPanic(func() error {
			return config.Validator(ctx, value)
		})
		if err != nil {
			if config.Secret {
				status := http.StatusInternalServerError
				if traced, ok := err.(*errors.TracedError); ok && traced != nil && traced.StatusCode != 0 {
					status = traced.StatusCode
				}
				return errors.New("secret config value rejected by its custom validator", status)
			}
			return errors.Trace(err)
		}
	}
	return nil
}

// SetConfig sets the value of a previously defined configuration property.
// This action is restricted to the TESTING deployment in which the fetching of values from the configurator is disabled.
// Config property names are case sensitive.
func (c *Connector) SetConfig(name string, value any) error {
	if !c.isPhase(shutDown) && c.Deployment() != TESTING {
		return errors.New("setting value of config property '%s' is not allowed outside %s deployment", name, TESTING)
	}
	c.configLock.Lock()
	config, ok := c.configs[name]
	c.configLock.Unlock()
	if !ok {
		return nil
	}
	v := utils.AnyToString(value)
	err := c.validateConfigValue(context.Background(), config, v)
	if err != nil {
		if config.Secret {
			v = c.printableConfigValue(v, true)
		}
		return c.captureInitErr(errors.New("invalid value '%s' for config property '%s'", v, name, err))
	}
	c.configLock.Lock()
	changed := config.Value != v
	config.Value = v
	config.Set = true
	c.configLock.Unlock()

	// Call the config's callback, if it has one
	if c.isPhase(startedUp) && changed && config.OnChanged != nil {
		err := c.callOnChanged(c.Lifetime(), config)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

// ResetConfig resets the value of a previously defined configuration property to its default value.
// This action is restricted to the TESTING deployment in which the fetching of values from the configurator is disabled.
// Config property names are case sensitive.
func (c *Connector) ResetConfig(name string) error {
	c.configLock.Lock()
	config, ok := c.configs[name]
	c.configLock.Unlock()
	if !ok {
		return nil
	}
	err := c.SetConfig(name, config.DefaultValue)
	return errors.Trace(err)
}

// logConfigs prints the config properties to the log.
func (c *Connector) logConfigs(ctx context.Context) {
	c.configLock.Lock()
	defer c.configLock.Unlock()
	for _, config := range c.configs {
		c.LogInfo(ctx, "Config",
			"name", config.Name,
			"value", c.printableConfigValue(config.Value, config.Secret),
		)
	}
}

// refreshConfig fetches the values of the config properties, validates every one of them before it commits any, and,
// when callback is true, calls the callbacks of the configs that changed and of those whose callback failed before.
// One refresh runs at a time. A refresh is live while the runtime context it began under is not done, and once it is
// not, the refresh commits nothing and calls no further callback.
func (c *Connector) refreshConfig(ctx context.Context, callback bool) (err error) {
	if !c.isPhase(startedUp, startingUp) {
		return errors.New("not started")
	}
	runtimeCtx := c.runtime()
	live := func() bool {
		return runtimeCtx.Err() == nil
	}

	// Run one refresh at a time
	select {
	case c.refreshLock <- struct{}{}:
	case <-ctx.Done():
		return errors.New("config refresh of '%s' replica '%s' gave up waiting for a refresh that is still running",
			c.hostname, c.id,
			http.StatusInternalServerError,
		)
	}
	defer func() { <-c.refreshLock }()
	err = ctx.Err()
	if err != nil {
		return errors.Trace(err)
	}
	if !live() {
		return errors.New("not started")
	}
	if !callback {
		// The startup applies every value, so no callback is pending
		c.configLock.Lock()
		clear(c.configDirty)
		c.configLock.Unlock()
	}

	fetchedValues, err := c.fetchConfigValues(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	if fetchedValues == nil {
		return nil
	}

	// Validate every value before committing any. Validation runs outside the lock because the validator function
	// may execute user code. All fields of a config except Value and Set are immutable once the connector starts.
	c.configLock.Lock()
	configs := slices.SortedFunc(maps.Values(c.configs), func(a, b *cfg.Config) int {
		return strings.Compare(a.Name, b.Name)
	})
	c.configLock.Unlock()
	values := make(map[string]string, len(configs))
	var rejections []string
	for _, config := range configs {
		value := config.DefaultValue
		if fetchedValue, ok := fetchedValues[config.Name]; ok {
			value = fetchedValue
		}
		err := c.validateConfigValue(ctx, config, value)
		if err != nil {
			rejections = append(rejections, fmt.Sprintf("invalid value '%s' of config '%s': %s",
				c.printableConfigValue(value, config.Secret), config.Name, err.Error()))
			_ = c.IncrementCounter(ctx, "microbus_config_rejections", 1, "config", config.Name)
			continue
		}
		values[config.Name] = value
	}
	if len(rejections) > 0 && !callback {
		return errors.New("%s", strings.Join(rejections, "; "))
	}

	// Commit the revision whole, or not at all
	var changed []string
	if len(rejections) == 0 {
		c.configLock.Lock()
		if !live() {
			c.configLock.Unlock()
			return errors.New("not started")
		}
		for _, config := range configs {
			if config.Value != values[config.Name] {
				config.Value = values[config.Name]
				changed = append(changed, config.Name)
				c.LogInfo(ctx, "Config updated",
					"name", config.Name,
					"value", c.printableConfigValue(config.Value, config.Secret),
				)
			}
		}
		c.configLock.Unlock()
	}
	if !callback {
		return nil
	}

	// Call the callbacks of the configs that changed and of those whose callback failed before
	dispatch := map[string]bool{}
	c.configLock.Lock()
	maps.Copy(dispatch, c.configDirty)
	c.configLock.Unlock()
	for _, name := range changed {
		dispatch[name] = true
	}
	var failures, skipped []string
	for _, config := range configs {
		if !dispatch[config.Name] || config.OnChanged == nil {
			continue
		}
		if !live() {
			skipped = append(skipped, config.Name)
			continue
		}
		err := c.callOnChanged(ctx, config)
		if err != nil {
			failures = append(failures, fmt.Sprintf("callback of config '%s' failed: %s", config.Name, err.Error()))
		}
		c.configLock.Lock()
		if live() {
			if err != nil {
				c.configDirty[config.Name] = true
			} else {
				delete(c.configDirty, config.Name)
			}
		}
		c.configLock.Unlock()
	}

	// Report every problem in one error
	if len(rejections) == 0 && len(failures) == 0 && len(skipped) == 0 {
		return nil
	}
	problems := slices.Concat(rejections, failures)
	if len(skipped) > 0 {
		problems = append(problems, fmt.Sprintf("callbacks of configs '%s' skipped while shutting down",
			strings.Join(skipped, "', '")))
	}
	return errors.New("refreshing the configs of '%s' replica '%s': %s",
		c.hostname, c.id, strings.Join(problems, "; "),
		http.StatusInternalServerError,
	)
}

// callOnChanged calls the callback of the config and records its duration.
func (c *Connector) callOnChanged(ctx context.Context, config *cfg.Config) (err error) {
	startTime := time.Now()
	err = errors.CatchPanic(func() error {
		return config.OnChanged(ctx)
	})
	_ = c.RecordHistogram(
		ctx,
		"microbus_callback_duration_seconds",
		time.Since(startTime).Seconds(),
		"name", "OnChanged"+config.Name,
		"type", "config",
		"error", func() string {
			if err != nil {
				return "ERROR"
			}
			return "OK"
		}(),
	)
	return err // No trace
}

// fetchConfigValues fetches the values of the config properties from the configurator, or from the values set in
// TESTING. It returns nil when the microservice defines no config properties.
func (c *Connector) fetchConfigValues(ctx context.Context) (values map[string]string, err error) {
	if c.deployment == TESTING {
		c.LogDebug(ctx, "Configurator disabled while testing")
		c.configLock.Lock()
		defer c.configLock.Unlock()
		if len(c.configs) == 0 {
			return nil, nil
		}
		values = map[string]string{} // Do not read configs from files
		for _, config := range c.configs {
			values[config.Name] = config.Value
		}
		return values, nil
	}

	values, err = c.readConfigFile(ctx)
	if err != nil {
		return nil, errors.Trace(err)
	}
	c.configLock.Lock()
	var req struct {
		Names []string `json:"names"`
	}
	for _, config := range c.configs {
		req.Names = append(req.Names, config.Name)
	}
	c.configLock.Unlock()
	if len(req.Names) == 0 {
		return nil, nil
	}
	c.LogDebug(ctx, "Requesting config values",
		"names", strings.Join(req.Names, " "),
	)
	response, err := c.Request(
		ctx,
		pub.POST("https://configurator.core:888/values"),
		pub.Body(req),
	)
	if errors.FaultCode(err) == "ack_timeout" && errors.Hop(err) == 0 {
		return nil, errors.New("no response from configurator", err, http.StatusServiceUnavailable)
	}
	if err != nil {
		return nil, errors.New("fetching config", err)
	}
	var responseObj struct {
		Values map[string]string `json:"values"`
	}
	err = json.NewDecoder(response.Body).Decode(&responseObj)
	if err != nil {
		return nil, errors.New("decoding config", err)
	}
	maps.Copy(values, responseObj.Values)
	return values, nil
}

// printableConfigValue prints up to 40 returns up to 40 characters of the value of the config.
// Secret config values are replaced with asterisks.
func (c *Connector) printableConfigValue(value string, secret bool) string {
	if secret {
		n := len(value)
		if n > 16 {
			n = 16
		}
		value = strings.Repeat("*", n)
	}
	if len([]rune(value)) > 40 {
		value = string([]rune(value)[:39]) + "\u2026"
	}
	return value
}

// readConfigFile looks for configuration properties in config.yaml and config.local.yaml in ancestor directories.
// Properties in nested directories take precedence over ancestor directories.
// Within each directory, config.local.yaml takes precedence over config.yaml.
func (c *Connector) readConfigFile(ctx context.Context) (values map[string]string, err error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, errors.Trace(err)
	}
	amalgamated := map[string]map[string]string{}
	dir := ""
	split := strings.Split(wd, string(os.PathSeparator))
	for p := range split {
		dir = string(os.PathSeparator) + path.Join(split[:p+1]...) // Subdirectories take priority over ancestors
		for _, fileName := range []string{
			path.Join(dir, "config.yaml"),
			path.Join(dir, "config.local.yaml"), // Local file takes priority
		} {
			data, err := os.ReadFile(fileName)
			if err == nil {
				var single map[string]map[string]string
				err = yaml.Unmarshal(data, &single)
				if err != nil {
					c.LogError(ctx, "Parsing config file",
						"error", err,
						"file", fileName,
					)
				} else {
					for d := range single {
						if amalgamated[d] == nil {
							amalgamated[d] = map[string]string{}
						}
						maps.Copy(amalgamated[d], single[d])
					}
					c.LogDebug(ctx, "Read config file",
						"file", fileName,
					)
				}
			}
		}
	}
	values = map[string]string{}
	hostname := strings.ToLower(c.Hostname())
	c.configLock.Lock()
	for _, config := range c.configs {
		name := config.Name
		var value string
		var ok bool
		if amalgamated["all"] != nil {
			value, ok = amalgamated["all"][name]
		}
		segments := strings.Split(hostname, ".")
		for i := len(segments) - 1; i >= 0; i-- {
			domain := strings.Join(segments[i:], ".")
			if amalgamated[domain] != nil {
				if v, found := amalgamated[domain][name]; found {
					value, ok = v, true
				}
			}
		}
		if ok {
			values[name] = value
		}
	}
	c.configLock.Unlock()
	return values, nil
}
