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

// Option is an option of Connector.DefineConfig.
type Option func(c *Config) error

// Description sets the description of the config property. It is intended for humans, and should explain the purpose of the
// config property and how it impacts the microservice.
func Description(description string) Option {
	return func(c *Config) error {
		c.Description = description
		return nil
	}
}

// DefaultValue sets the value of the config property when no other value is set. A default value that is not empty and does
// not pass the validation rule of the property is an error.
func DefaultValue(defaultValue string) Option {
	return func(c *Config) error {
		if c.Validation != "" && defaultValue != "" && !Validate(c.Validation, defaultValue) {
			return errors.New("default value '%s' of config '%s' doesn't validate against rule '%s'", defaultValue, c.Name, c.Validation)
		}
		c.DefaultValue = defaultValue
		return nil
	}
}

/*
Validation sets the validation rule of the config property. A rule that is not valid is an error, and so is one that a
default value other than an empty one does not pass.

Valid rules are:

	str ^[a-zA-Z0-9]+$
	bool
	int [0,60]
	float [0.0,1.0)
	dur (0s,24h]
	set Red|Green|Blue
	url
	email
	json

The regular expression of str can match any part of the value, unless it is anchored with ^ and $. In a range, a square
bracket includes the bound and a parenthesis excludes it. Leave out a bound for an open-ended range, as in int [1,]. The
values of set are case-sensitive. A url must have a hostname.

Any rule may be prefixed with optional, as in optional url, to admit the empty value too, which then skips the
custom validator as well. Without the prefix, a rule that rejects the empty value makes the config required: the
microservice fails to start if the config has neither a value nor a default. The generated getter of an int, float, dur or
bool config reads the empty value as zero, and that of a struct config as {}.

The following types are synonymous:

	str, string, text, (empty)
	bool, boolean
	int, integer, long
	float, double, decimal, number
	dur, duration
*/
func Validation(validation string) Option {
	return func(c *Config) error {
		if !checkRule(validation) {
			return errors.New("invalid validation rule '%s' for config '%s'", validation, c.Name)
		}
		if c.DefaultValue != "" && !Validate(validation, c.DefaultValue) {
			return errors.New("default value '%s' of config '%s' doesn't validate against rule '%s'", c.DefaultValue, c.Name, validation)
		}
		c.Validation = validation
		return nil
	}
}

// Secret marks the value of the config property as a secret, which the connector masks with asterisks when it logs it.
func Secret() Option {
	return func(c *Config) error {
		c.Secret = true
		return nil
	}
}

// Validator sets a function that checks the string value of the config property once the value passes the validation rule.
// A value is rejected if the function returns an error. The function is not called for the empty value of a config whose
// rule is optional. It must be a pure check of its input, without I/O or downstream calls. The generated code of a
// microservice normally sets it, rather than you.
func Validator(fn func(ctx context.Context, value string) error) Option {
	return func(c *Config) error {
		c.Validator = fn
		return nil
	}
}

/*
OnChanged sets the function to call when the value of the config property changes after the microservice goes live, which
is normally once OnStartup returns. It is not called for the initial value.

The function applies the new value, which it reads with the config's getter, and returns an error if it fails to
apply it, such as when a port is in use. The value has passed validation by then, so the function does not judge it.
If the function fails, the property keeps the new value, and the function is called again on every refresh of the configs
until it succeeds. One function may be set on several config properties, in which case it is called once for each of them
that changes. The generated code of a microservice normally sets it, rather than you.
*/
func OnChanged(fn func(ctx context.Context) error) Option {
	return func(c *Config) error {
		c.OnChanged = fn
		return nil
	}
}
