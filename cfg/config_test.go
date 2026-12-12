/*
Copyright (c) 2023-2025 Microbus LLC and various contributors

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
	"fmt"
	"net/http"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/testarossa"
)

func TestCfg_Options(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	c, err := NewConfig(
		"int",
		Description("int config"),
		Validation("int [6,7]"),
		DefaultValue("7"),
		Secret(),
	)
	assert.NoError(err)
	assert.Equal(c.Name, "int")
	assert.Equal(c.Description, "int config")
	assert.Equal(c.Validation, "int [6,7]")
	assert.Equal(c.DefaultValue, "7")
	assert.Equal(c.Secret, true)
}

func TestCfg_BadValidation(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	_, err := NewConfig(
		"bad",
		Validation("invalid rule here"),
	)
	assert.Error(err)
}

func TestCfg_Validate(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	called := 0
	validator := Validator(func(ctx context.Context, value string) error {
		called++
		switch value {
		case "panic":
			panic("oops")
		case "bad":
			return errors.New("bad value '%s'", value, http.StatusTeapot)
		}
		return nil
	})

	c, err := NewConfig("Plain", Validation("str ^[a-z]*$"), validator)
	assert.NoError(err)
	assert.NoError(c.Validate(ctx, "good"))
	assert.NoError(c.Validate(ctx, ""))
	assert.Equal(2, called)
	err = c.Validate(ctx, "bad")
	if assert.Error(err) {
		assert.Contains(err.Error(), "bad value 'bad'")
		assert.Equal(http.StatusTeapot, errors.StatusCode(err))
	}
	assert.Error(c.Validate(ctx, "panic"))

	// The validator is not asked about a value that the rule rejects
	called = 0
	assert.Error(c.Validate(ctx, "123"))
	assert.Zero(called)

	// Nor about the empty value of an optional config
	c, err = NewConfig("Optional", Validation("optional str"), validator)
	assert.NoError(err)
	assert.NoError(c.Validate(ctx, ""))
	assert.Zero(called)
	assert.NoError(c.Validate(ctx, "good"))
	assert.Equal(1, called)

	// The error of a secret's validator does not quote the value
	c, err = NewConfig("Secret", validator, Secret())
	assert.NoError(err)
	err = c.Validate(ctx, "bad")
	if assert.Error(err) {
		assert.NotContains(fmt.Sprintf("%+v", err), "bad")
		assert.Equal(http.StatusTeapot, errors.StatusCode(err))
	}
}

func TestCfg_NullName(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, name := range []string{"null", "Null", "NULL", "~"} {
		_, err := NewConfig(name)
		assert.Error(err, name)
	}
	_, err := NewConfig("Nullable")
	assert.NoError(err)
}

func TestCfg_DefaultValueValidation(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Empty default values are tolerated
	_, err := NewConfig(
		"int",
		Validation("int [6,7]"),
	)
	assert.NoError(err)

	// Order of setting default value and validation shouldn't matter
	_, err = NewConfig(
		"int",
		DefaultValue("8"),
		Validation("int [6,7]"),
	)
	assert.Error(err)

	_, err = NewConfig(
		"int",
		Validation("int [6,7]"),
		DefaultValue("8"),
	)
	assert.Error(err)
}
