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

package cfg

import (
	"context"

	"github.com/microbus-io/errors"
)

// Config is a property used to configure a microservice. It is meant for the framework. To define a property of a
// microservice, call Connector.DefineConfig rather than construct a Config.
type Config struct {
	Name         string
	Description  string
	DefaultValue string
	Validation   string
	Validator    func(ctx context.Context, value string) error
	Secret       bool
	OnChanged    func(ctx context.Context) error

	Value string
}

// NewConfig creates a new config property. It is meant for the framework, which calls it from Connector.DefineConfig. An
// empty name is an error, and so is one that YAML reads as null: null, Null, NULL or ~.
func NewConfig(name string, options ...Option) (*Config, error) {
	if name == "" {
		return nil, errors.New("config name is required")
	}
	switch name {
	case "null", "Null", "NULL", "~":
		return nil, errors.New("config name '%s' is reserved", name)
	}
	c := &Config{
		Name:       name,
		Validation: "str",
	}
	err := c.Apply(options...)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Validate returns an error if the value does not pass the config's validation rule, or its validator if it has one. The
// validator is not called for the empty value of a config whose rule is optional. The error of a secret config's validator
// is replaced by a generic one with the same status code, since it may quote the value.
func (c *Config) Validate(ctx context.Context, value string) error {
	_, optional := cutOptional(c.Validation)
	if optional && value == "" {
		return nil
	}
	if !Validate(c.Validation, value) {
		return errors.New("value doesn't validate against rule '%s'", c.Validation)
	}
	if c.Validator == nil {
		return nil
	}
	err := errors.CatchPanic(func() error {
		return c.Validator(ctx, value)
	})
	if err != nil && c.Secret {
		return errors.New("secret config value rejected by its custom validator", errors.StatusCode(err))
	}
	return errors.Trace(err)
}

// Apply applies the options to the config, in order, and stops at the first that returns an error.
func (c *Config) Apply(options ...Option) error {
	for _, opt := range options {
		err := opt(c)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}
