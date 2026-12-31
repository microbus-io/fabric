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

// Package service defines the interfaces of a microservice, which connector.Connector implements. Use them to accept any
// microservice in code of your own.
package service

import (
	"context"
	"io/fs"
	"iter"
	"net/http"
	"time"

	"github.com/microbus-io/fabric/cfg"
	"github.com/microbus-io/fabric/mtr"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/fabric/trc"
)

// Publisher makes requests to other microservices over the bus.
type Publisher interface {
	// Request makes an HTTP request, then waits for a single response and returns it. If the endpoint returns an error, so
	// does Request.
	Request(ctx context.Context, options ...pub.Option) (*http.Response, error)
	// Publish makes an HTTP request and returns an iterator over its responses. By default, it performs a multicast, to
	// which there may be multiple responses, or none at all.
	Publish(ctx context.Context, options ...pub.Option) iter.Seq[*pub.Response]
}

// Subscriber manages the subscriptions through which the microservice receives requests over the bus.
type Subscriber interface {
	// Subscribe registers a handler of the requests to an endpoint under the given name. The subscription is activated when
	// the microservice goes live, normally once OnStartup returns, or at once if it is live already, unless it is marked
	// [sub.Manual].
	Subscribe(name string, handler sub.HTTPHandler, options ...sub.Option) error
	// Unsubscribe removes the subscription of the given name. It does not wait for the requests in flight on it.
	Unsubscribe(name string) error
	// ActivateAutomaticSubscriptions puts the microservice live, activating every subscription not marked [sub.Manual].
	// Call it from OnStartup to go live before OnStartup returns.
	ActivateAutomaticSubscriptions() error
	// ActivateSubscription puts the named subscriptions on the bus, typically [sub.Manual] ones once the resource behind
	// them is ready. It returns an error before OnStartup, and once shutdown begins.
	ActivateSubscription(names ...string) error
	// DeactivateSubscription takes the named subscriptions off the bus and waits for their in-flight requests. The
	// subscriptions remain registered. It returns an error if the wait is interrupted or a subscription is
	// reactivated while it waits. A handler must not call it on its own subscription.
	DeactivateSubscription(ctx context.Context, names ...string) error
}

// PublisherSubscriber is both a publisher and a subscriber.
type PublisherSubscriber interface {
	Publisher
	Subscriber
}

// Logger outputs log messages. The message should be static, since it is a label of a metric. Add variable data as arguments
// in the standard slog name=value pairs pattern.
type Logger interface {
	LogDebug(ctx context.Context, msg string, args ...any)
	LogInfo(ctx context.Context, msg string, args ...any)
	LogWarn(ctx context.Context, msg string, args ...any)
	LogError(ctx context.Context, msg string, args ...any)
}

// MeterDescriber defines the metrics of the microservice. A metric must be defined before it is recorded with [Meter]. A
// name that is already defined is an error.
type MeterDescriber interface {
	DescribeCounter(name string, desc string, options ...mtr.Option) (err error)
	DescribeGauge(name string, desc string, options ...mtr.Option) (err error)
	DescribeHistogram(name string, desc string, buckets []float64, options ...mtr.Option) (err error)
}

// Meter records metrics that were defined with [MeterDescriber]. Attributes are pairs of a name and a value. If metrics are
// not configured, nothing is recorded.
type Meter interface {
	// IncrementCounter adds a value to a counter metric. A negative value is an error.
	IncrementCounter(ctx context.Context, name string, val float64, attributes ...any) (err error)
	// RecordGauge sets the current value of a gauge metric.
	RecordGauge(ctx context.Context, name string, val float64, attributes ...any) (err error)
	// RecordHistogram adds a value to the distribution of a histogram metric.
	RecordHistogram(ctx context.Context, name string, val float64, attributes ...any) (err error)
}

// Tracer creates and accesses distributed tracing spans.
type Tracer interface {
	// StartSpan creates a tracing span, a child of the one in ctx if any, and a context containing it. You must end the span
	// with its End method.
	StartSpan(ctx context.Context, spanName string, opts ...trc.Option) (context.Context, trc.Span)
	// Span returns the tracing span stored in the context. If there is none, the methods of the returned span do nothing.
	Span(ctx context.Context) trc.Span
	// ForceTrace exports the trace that contains the span of ctx, including the spans that other microservices still hold,
	// on a best effort basis. It has an effect only in the PROD deployment, since other deployments export every trace.
	ForceTrace(ctx context.Context)
}

// StartupHandler handles the OnStartup callback. If it returns an error, the microservice fails to start up. It should
// return when ctx ends, since the framework waits for it to return even after that.
type StartupHandler func(ctx context.Context) error

// ShutdownHandler handles the OnShutdown callback. It is also called if the startup fails once OnStartup was called. It
// should return when ctx ends: the framework waits for it to return even after that, and the steps of the shutdown that
// follow it get only what remains of the budget.
type ShutdownHandler func(ctx context.Context) error

// StarterStopper controls the lifecycle of the microservice. Its Set methods must be called before the microservice starts
// up.
type StarterStopper interface {
	// Startup starts up the microservice. The deadline on ctx, if any, applies to the whole operation, but Startup waits for
	// OnStartup to return, even past the deadline. A microservice starts up once: once it has started, or failed to,
	// Startup returns an error.
	Startup(ctx context.Context) (err error)
	// Shutdown shuts down the microservice. The deadline on ctx, if any, applies to the whole operation, but Shutdown waits
	// for OnShutdown to return, even past the deadline. It returns an error if the microservice is not started.
	Shutdown(ctx context.Context) error
	// IsStarted reports whether the microservice has successfully started up and has not begun to shut down.
	IsStarted() bool
	// Lifetime returns a context that is valid until OnShutdown returns, when it is cancelled.
	Lifetime() context.Context

	SetHostname(hostname string) error
	// SetDeployment sets the deployment environment: PROD, LAB, LOCAL or TESTING.
	SetDeployment(deployment string) error
	// SetPlane sets a prefix for all communications of the microservice, which isolates a group of microservices from others
	// on a shared NATS cluster.
	SetPlane(plane string) error

	SetOnStartup(handler StartupHandler) error
	SetOnShutdown(handler ShutdownHandler) error
}

// Identifier returns the properties that identify and address the microservice.
type Identifier interface {
	// ID returns the unique identifier of this replica of the microservice.
	ID() string
	Hostname() string
	Description() string
	Version() int
	// Deployment returns the deployment environment: PROD, LAB, LOCAL or TESTING.
	Deployment() string
	// Plane returns the prefix of all communications of the microservice.
	Plane() string
	// Locality returns the geographic locality of the microservice, with the broadest identifier first, such as
	// "us-west-b-1". It is empty if no locality is set.
	Locality() string
}

// Configurable defines and accesses the configuration properties of the microservice.
type Configurable interface {
	// DefineConfig defines a configuration property. Properties must be defined before the microservice starts up.
	DefineConfig(name string, options ...cfg.Option) error
	// Config returns the value of a configuration property, or an empty string if the property is not defined.
	Config(name string) (value string)
	// SetConfig sets the value of a previously defined configuration property. This action is restricted to the TESTING
	// deployment.
	SetConfig(name string, value any) error
	// ResetConfig resets a previously defined configuration property to its default value. This action is restricted to the
	// TESTING deployment.
	ResetConfig(name string) error
}

// Resourcer provides access to the resource files of the microservice.
type Resourcer interface {
	// SetResFS sets the file system from which the microservice loads its resource files. It must be called before the
	// microservice starts up.
	SetResFS(resFS fs.FS) error
	// ResFS returns the file system from which the microservice loads its resource files.
	ResFS() fs.FS
}

// TickerHandler handles an iteration of a ticker. An error that it returns is logged, and the ticker goes on. It should
// return when ctx ends, which happens during the shutdown of the microservice.
type TickerHandler func(ctx context.Context) error

// Ticker schedules recurring jobs.
type Ticker interface {
	// StartTicker starts a recurring job that calls the handler at a set interval, the first time one interval after the
	// ticker starts. Iterations that a handler overlaps are skipped. Tickers do not run in the TESTING deployment.
	StartTicker(name string, interval time.Duration, handler TickerHandler) error
}

// Executor runs jobs in goroutines.
type Executor interface {
	// Go launches a goroutine that runs f on a context that outlives ctx, but ends during the shutdown of the microservice,
	// before OnShutdown. The errors and panics of f are logged. Go returns an error, and does not run f, before OnStartup
	// and once shutdown cancels that context.
	Go(ctx context.Context, f func(ctx context.Context) (err error)) error
	// Parallel executes multiple jobs in parallel, waits for all of them to complete, and returns the first error it
	// encounters. The context of the jobs is canceled when any of them errors.
	Parallel(ctx context.Context, jobs ...func(ctx context.Context) (err error)) error
}

// Timer pauses the execution of code.
type Timer interface {
	// Sleep pauses the current goroutine for the specified duration. If ctx or the lifetime of the microservice ends sooner,
	// Sleep returns early with the error of the context that ended.
	Sleep(ctx context.Context, duration time.Duration) error
}

// Service combines the interfaces of this package. Any microservice implements it, since connector.Connector does.
type Service interface {
	Publisher
	Subscriber
	Logger
	MeterDescriber
	Meter
	Tracer
	StarterStopper
	Identifier
	Configurable
	Resourcer
	Ticker
	Timer
	Executor
}
