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

// Metric holds the options of a metric. It is meant for the framework, and microservices should not construct it.
type Metric struct {
	OnObserve func(ctx context.Context) error
}

// Option is an option of Connector.DescribeCounter, Connector.DescribeGauge and Connector.DescribeHistogram.
type Option func(m *Metric) error

// Apply applies the options to the metric, in order, and stops at the first that returns an error.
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
OnObserve sets a function that is called just before the metrics are collected, to record the current value of the metric,
such as the size of a queue. If metrics are not configured, the function is not called.

The functions of different metrics run in parallel. An error of the function is logged, and the function is called again
at the next collection. It is normally called one last time as the microservice shuts down, before OnShutdown, unless the
work in flight takes up the time that the shutdown allots to it. The generated code of a microservice normally sets the
function, rather than you.
*/
func OnObserve(fn func(ctx context.Context) error) Option {
	return func(m *Metric) error {
		m.OnObserve = fn
		return nil
	}
}
