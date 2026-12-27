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

package mtr

import (
	"context"
)

// Metric holds the options of a metric.
// Although technically public, it is used internally and should not be constructed by microservices directly.
type Metric struct {
	OnObserve func(ctx context.Context) error
}

// Option is used to describe a metric.
type Option func(m *Metric) error

// Apply the provided options to the metric.
func (m *Metric) Apply(options ...Option) error {
	for _, opt := range options {
		err := opt(m)
		if err != nil {
			return err
		}
	}
	return nil
}

/*
OnObserve sets the function that records the value of the metric just before the metrics are collected, such as a gauge
of the size of a queue. The functions of the metrics run in parallel, and one that fails is logged and called again at
the next collection. They are called a last time as the microservice shuts down, before OnShutdown. It is typically wired by code-generated intermediates rather than by hand.
*/
func OnObserve(fn func(ctx context.Context) error) Option {
	return func(m *Metric) error {
		m.OnObserve = fn
		return nil
	}
}
