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
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/mtr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// metricInstrument holds the defined metric instruments.
type metricInstrument struct {
	Counter   metric.Float64Counter
	Gauge     metric.Float64Gauge
	Histogram metric.Float64Histogram

	// Just-in-time instantiation
	Kind        string // counter, gauge, histogram
	OnObserve   func(ctx context.Context) error
	Unit        string
	Description string
	Buckets     []float64
}

// initMeter initializes the OpenTelemetry meter.
func (c *Connector) initMeter(ctx context.Context) (err error) {
	// Use the OTLP endpoint
	// https://opentelemetry.io/docs/languages/sdk-configuration/otlp-exporter/
	// https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/
	// https://opentelemetry.io/docs/specs/otel/protocol/exporter/
	endpoint := resolveOTLPEndpoint("METRICS")
	var exp sdkmetric.Exporter
	if endpoint != "" {
		var conn *otlpConn
		conn, c.meterOTLPKey, err = acquireOTLPConn("METRICS", endpoint)
		if err != nil {
			return errors.Trace(err)
		}
		if conn.protocol() == "grpc" {
			exp, err = otlpmetricgrpc.New(ctx,
				otlpmetricgrpc.WithGRPCConn(conn.grpc),
				otlpmetricgrpc.WithRetry(otlpmetricgrpc.RetryConfig{Enabled: false}),
			)
		} else {
			exp, err = otlpmetrichttp.New(ctx,
				otlpmetrichttp.WithEndpointURL(otlpHTTPSignalURL("METRICS", endpoint)),
				otlpmetrichttp.WithHTTPClient(conn.http),
				otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig{Enabled: false}),
			)
		}
		if err != nil {
			return errors.Trace(err)
		}
	}

	// Create a second exporter for Prometheus handler in order to support pull model
	var promExp *otelprom.Exporter
	if v := env.Get("MICROBUS_PROMETHEUS_EXPORTER"); v == "1" || strings.EqualFold(v, "true") {
		metricsRegistry := prometheus.NewRegistry()
		promExp, _ = otelprom.New(otelprom.WithRegisterer(metricsRegistry))
		c.metricsHandler = promhttp.HandlerFor(metricsRegistry, promhttp.HandlerOpts{})
	}

	if exp == nil && promExp == nil {
		return nil
	}

	intervalMillis, _ := strconv.Atoi(env.Get("OTEL_METRIC_EXPORT_INTERVAL"))
	if intervalMillis <= 0 {
		if c.Deployment() == LOCAL || c.Deployment() == TESTING {
			intervalMillis = 15000
		} else {
			intervalMillis = 60000
		}
	}

	options := []sdkmetric.Option{
		sdkmetric.WithResource(c.otelResource()),
	}
	if exp != nil {
		// exportMetrics times the exports, rather than the reader
		options = append(options, sdkmetric.WithReader(
			sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(math.MaxInt64)),
		))
	}
	if promExp != nil {
		options = append(options, sdkmetric.WithReader(promExp))
	}
	c.metricLock.Lock()
	c.meterProvider = sdkmetric.NewMeterProvider(options...)
	// Build the meter from the identity-injecting decorator so the connector's own microbus_* metrics pick up
	// the common attributes through the same single mechanism as third-party (sequel/dwarf) metrics.
	c.meter = c.decoratedMeterProvider().Meter("microbus")
	provider := c.meterProvider
	c.metricLock.Unlock()
	if exp != nil {
		var exportCtx context.Context
		exportCtx, c.stopMetricsExport = context.WithCancel(context.Background())
		go c.exportMetrics(exportCtx, provider, time.Duration(intervalMillis)*time.Millisecond)
	}
	return nil
}

// metricsObserveTimeout is the time allotted to the observers of the metrics before an export.
const metricsObserveTimeout = 30 * time.Second

// exportMetrics observes the metrics and then exports them, once every interval, until ctx is done.
func (c *Connector) exportMetrics(ctx context.Context, provider *sdkmetric.MeterProvider, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		// Observers run on the runtime context and are counted in its drain, so that none runs during OnShutdown
		c.runtimeOps.Add(1)
		observeCtx, cancel := context.WithTimeout(c.runtime(), metricsObserveTimeout)
		_ = c.observeMetricsJustInTime(observeCtx)
		cancel()
		c.runtimeOps.Add(-1)

		err := provider.ForceFlush(ctx)
		if err != nil && ctx.Err() == nil {
			otel.Handle(err)
		}
	}
}

// defineCommonMetrics describes the metrics that the connector records for every microservice.
func (c *Connector) defineCommonMetrics() {
	c.DescribeHistogram(
		"microbus_callback_duration_seconds",
		"Handler processing duration [seconds]",
		[]float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10},
	)
	c.DescribeHistogram(
		"microbus_server_request_duration_seconds",
		"Request processing duration [seconds]",
		[]float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10},
	)
	c.DescribeHistogram(
		"microbus_server_response_body_bytes",
		"Response body size [bytes]",
		[]float64{1 << 10, 4 << 10, 16 << 10, 64 << 10, 256 << 10, 1 << 20, 4 << 20, 16 << 20},
	)
	c.DescribeCounter(
		"microbus_client_timeout_requests",
		"Number of requests downstream that timed out",
	)
	c.DescribeHistogram(
		"microbus_client_ack_roundtrip_latency_seconds",
		"Downstream ack roundtrip latency [seconds]",
		[]float64{0.001, 0.0025, 0.005, 0.0075, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5},
	)
	c.DescribeCounter(
		"microbus_log_messages",
		"Number of log messages recorded",
	)
	c.DescribeGauge(
		"microbus_uptime_duration_seconds",
		"Duration since connector was established [seconds]",
	)
	c.DescribeGauge(
		"microbus_cache_memory_bytes",
		"Total size of the elements in the local shard of a distributed cache [bytes]",
	)
	c.DescribeGauge(
		"microbus_cache_elements",
		"Total number of elements in the local shard of a distributed cache",
	)
	c.DescribeCounter(
		"microbus_cache_operations",
		"Number of operations performed on the local shard of a distributed cache",
	)
	c.DescribeCounter(
		"microbus_config_rejections",
		"Number of config values that failed validation",
	)
	c.DescribeGauge(
		"microbus_config_pending_callbacks",
		"Number of configs whose committed value its callback failed to apply",
	)
}

// termMeter flushes and shuts down the meter collector.
func (c *Connector) termMeter(ctx context.Context) (err error) {
	if c.stopMetricsExport != nil {
		c.stopMetricsExport()
	}
	c.metricLock.Lock()
	provider := c.meterProvider
	c.meterProvider = nil
	c.meter = nil
	key := c.meterOTLPKey
	c.meterOTLPKey = ""
	c.metricLock.Unlock()
	if provider != nil {
		// Flush pending metrics through the exporter before releasing the shared connection. This takes time, so it
		// runs outside the lock that recording a metric takes.
		err = provider.Shutdown(ctx)
	}
	releaseOTLPConn(key)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
MeterProvider returns the OpenTelemetry meter provider of the microservice, or a no-op provider when metrics are not
configured. Use it to instrument third-party libraries against the same pipeline and resource as the framework. Call it
in OnStartup or later, since it returns a no-op provider before the microservice starts up.

The instruments of the provider stamp the microservice's identity attributes (service, deployment, plane, ver, id) onto
each measurement, so a library's metrics carry the same labels as the framework's own microbus_* metrics and are
filterable by service and deployment without a target_info join. The exception is an observable instrument whose
callback is given as an option when it is created, rather than to RegisterCallback: its measurements lack these
attributes.
*/
func (c *Connector) MeterProvider() metric.MeterProvider {
	c.metricLock.RLock()
	defer c.metricLock.RUnlock()
	if c.meterProvider == nil {
		return metricnoop.NewMeterProvider()
	}
	return c.decoratedMeterProvider()
}

// decoratedMeterProvider wraps the live SDK meter provider so every instrument it vends injects the
// microservice's identity attributes (service, deployment, plane, ver, id) into each measurement. It is the
// single mechanism that stamps those onto both the connector's own microbus_* metrics and third-party
// (sequel/dwarf) metrics. The identity is immutable once the connector starts, so it is derived from the
// accessors on each call rather than cached. The caller must hold metricLock and have a non-nil meterProvider.
func (c *Connector) decoratedMeterProvider() metric.MeterProvider {
	return attributedMeterProvider{
		inner: c.meterProvider,
		opt: metric.WithAttributes(
			attribute.String("plane", c.Plane()),
			attribute.String("service", c.Hostname()),
			attribute.Int("ver", c.Version()),
			attribute.String("id", c.ID()),
			attribute.String("deployment", c.Deployment()),
		),
	}
}

// observeMetricsJustInTime calls the observers of the metrics. It is called just before the metrics are collected.
func (c *Connector) observeMetricsJustInTime(ctx context.Context) error {
	if !c.isPhase(startedUp) {
		return nil
	}
	return errors.Trace(c.observeMetrics(ctx))
}

// observeLastMetrics calls the observers of the metrics during the shutdown, for the last export. It returns by the deadline, and
// an observer that still runs then is cancelled along with the runtime context.
func (c *Connector) observeLastMetrics(ctx context.Context, deadline time.Time) {
	done := make(chan struct{})
	c.runtimeOps.Add(1)
	go func() {
		defer close(done)
		defer c.runtimeOps.Add(-1)
		_ = c.observeMetrics(c.runtime())
	}()
	select {
	case <-done:
	case <-ctx.Done():
	case <-time.After(time.Until(deadline)):
	}
}

// observeMetrics calls the observers of the metrics, if metrics are collected.
func (c *Connector) observeMetrics(ctx context.Context) error {
	c.metricLock.RLock()
	meter := c.meter
	c.metricLock.RUnlock()
	if meter == nil {
		return nil
	}

	uptime := max(time.Since(c.startupTime), 0)
	_ = c.RecordGauge(ctx, "microbus_uptime_duration_seconds", uptime.Seconds())
	c.configLock.Lock()
	pending := len(c.configDirty)
	c.configLock.Unlock()
	_ = c.RecordGauge(ctx, "microbus_config_pending_callbacks", float64(pending))

	// Call the observers of the metrics, in parallel
	var jobs []func(ctx context.Context) error
	c.metricLock.RLock()
	for name, m := range c.metricInstruments {
		if m.OnObserve == nil {
			continue
		}
		observe := m.OnObserve
		jobs = append(jobs, func(ctx context.Context) error {
			startTime := time.Now()
			err := errors.CatchPanic(func() error {
				return observe(ctx)
			})
			if err != nil {
				c.LogError(ctx, "Observing metric",
					"metric", name,
					"error", err,
				)
			}
			_ = c.RecordHistogram(
				ctx,
				"microbus_callback_duration_seconds",
				time.Since(startTime).Seconds(),
				"name", name,
				"type", "metric",
				"error", func() string {
					if err != nil {
						return "ERROR"
					}
					return "OK"
				}(),
			)
			return nil
		})
	}
	c.metricLock.RUnlock()
	_ = c.Parallel(ctx, jobs...)
	return nil
}

/*
DescribeHistogram defines a new histogram metric. A name that is already defined is an error. The bucket bounds are the
boundaries between the buckets, in any order. Having none, or the same one twice, is an error.

The unit of the metric is taken from the end of the description if it is a lowercase word in brackets, such as
"Processing time [seconds]", or else from a unit of time or bytes in the name, such as myapp_processing_seconds. Use
[mtr.OnObserve] to record the metric just before the metrics are collected.
*/
func (c *Connector) DescribeHistogram(name string, desc string, bucketBounds []float64, options ...mtr.Option) (err error) {
	if len(bucketBounds) < 1 {
		return c.captureInitErr(errors.New("empty buckets"))
	}
	bucketBounds = slices.Clone(bucketBounds) // Generated code passes the slice that its definition.go declares
	sort.Float64s(bucketBounds)
	for i := range len(bucketBounds) - 1 {
		if bucketBounds[i+1] <= bucketBounds[i] {
			return c.captureInitErr(errors.New("buckets must be defined in ascending order"))
		}
	}
	var opts mtr.Metric
	err = opts.Apply(options...)
	if err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	c.metricLock.Lock()
	defer c.metricLock.Unlock()
	if _, ok := c.metricInstruments[name]; ok {
		return c.captureInitErr(errors.New("metric '%s' already defined", name))
	}
	c.metricInstruments[name] = &metricInstrument{
		Kind:        "histogram",
		OnObserve:   opts.OnObserve,
		Unit:        c.inferMetricUnit(name, desc),
		Description: desc,
		Buckets:     bucketBounds,
	}
	return nil
}

/*
DescribeCounter defines a new counter metric. A name that is already defined is an error.

The unit of the metric is taken from the end of the description if it is a lowercase word in brackets, such as
"Processing time [seconds]", or else from a unit of time or bytes in the name, such as myapp_processing_seconds. Use
[mtr.OnObserve] to record the metric just before the metrics are collected.
*/
func (c *Connector) DescribeCounter(name string, desc string, options ...mtr.Option) (err error) {
	var opts mtr.Metric
	err = opts.Apply(options...)
	if err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	c.metricLock.Lock()
	defer c.metricLock.Unlock()
	if _, ok := c.metricInstruments[name]; ok {
		return c.captureInitErr(errors.New("metric '%s' already defined", name))
	}
	c.metricInstruments[name] = &metricInstrument{
		Kind:        "counter",
		OnObserve:   opts.OnObserve,
		Unit:        c.inferMetricUnit(name, desc),
		Description: desc,
	}
	return nil
}

/*
DescribeGauge defines a new gauge metric. A name that is already defined is an error.

The unit of the metric is taken from the end of the description if it is a lowercase word in brackets, such as
"Processing time [seconds]", or else from a unit of time or bytes in the name, such as myapp_processing_seconds. Use
[mtr.OnObserve] to record the metric just before the metrics are collected.
*/
func (c *Connector) DescribeGauge(name string, desc string, options ...mtr.Option) (err error) {
	var opts mtr.Metric
	err = opts.Apply(options...)
	if err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	c.metricLock.Lock()
	defer c.metricLock.Unlock()
	if _, ok := c.metricInstruments[name]; ok {
		return c.captureInitErr(errors.New("metric '%s' already defined", name))
	}
	c.metricInstruments[name] = &metricInstrument{
		Kind:        "gauge",
		OnObserve:   opts.OnObserve,
		Unit:        c.inferMetricUnit(name, desc),
		Description: desc,
	}
	return nil
}

// inferMetricUnit deduces the metric's unit from its name or description.
func (c *Connector) inferMetricUnit(name string, desc string) (unit string) {
	if strings.HasSuffix(desc, "]") {
		p := strings.LastIndex(desc, "[")
		if p > 0 {
			u := desc[p+1 : len(desc)-1]
			if matched, _ := regexp.MatchString("^[a-z]+$", u); matched {
				return u
			}
		}
	}
	common := []string{
		"nanosecond", "microsecond", "millisecond", "second",
		"minute", "hour", "day", "week",
		"byte",
		"kibibyte", "mebibyte", "gibibyte", "tebibyte",
		"kilobyte", "megabyte", "gigabyte", "terabyte",
	}
	for _, u := range common {
		if strings.HasSuffix(name, "_"+u) || strings.Contains(name, "_"+u+"_") {
			return u // Singular
		}
		if strings.HasSuffix(name, "_"+u+"s") || strings.Contains(name, "_"+u+"s_") {
			return u + "s" // Plural
		}
	}
	return ""
}

// IncrementCounter adds a value to a counter metric that was defined with [Connector.DescribeCounter]. A negative value
// is an error. If metrics are not configured, nothing is recorded.
//
// Attributes are pairs of a name and a value. A value that is not a string, number, bool or a slice of these is recorded as
// its text, and a nil value is left out.
func (c *Connector) IncrementCounter(ctx context.Context, name string, val float64, attributes ...any) (err error) {
	if val < 0 {
		return errors.New("counter '%s' can't be subtracted from", name)
	}
	var counter metric.Float64Counter
	c.metricLock.RLock()
	meter := c.meter
	m, ok := c.metricInstruments[name]
	if ok {
		counter = m.Counter
	}
	c.metricLock.RUnlock()
	if meter == nil {
		return nil
	}
	if !ok {
		return errors.New("unknown metric '%s'", name)
	}
	if counter == nil && m.Kind == "counter" {
		// Lazy instantiation
		counter, err = meter.Float64Counter(
			name,
			metric.WithUnit(m.Unit),
			metric.WithDescription(m.Description),
		)
		if err != nil {
			return errors.Trace(err)
		}
		c.metricLock.Lock()
		if m.Counter == nil {
			m.Counter = counter
		} else {
			counter = m.Counter
		}
		c.metricLock.Unlock()
	}
	if counter == nil {
		return errors.New("metric '%s' is not a counter", name)
	}
	opt, err := c.makeAttributeSetOption(attributes)
	if err != nil {
		return errors.Trace(err)
	}
	counter.Add(ctx, val, opt)
	return nil
}

// RecordGauge sets the current value of a gauge metric that was defined with [Connector.DescribeGauge]. If metrics
// are not configured, nothing is recorded.
//
// Attributes are pairs of a name and a value. A value that is not a string, number, bool or a slice of these is recorded as
// its text, and a nil value is left out.
func (c *Connector) RecordGauge(ctx context.Context, name string, val float64, attributes ...any) (err error) {
	var gauge metric.Float64Gauge
	c.metricLock.RLock()
	meter := c.meter
	m, ok := c.metricInstruments[name]
	if ok {
		gauge = m.Gauge
	}
	c.metricLock.RUnlock()
	if meter == nil {
		return nil
	}
	if !ok {
		return errors.New("unknown metric '%s'", name)
	}
	if gauge == nil && m.Kind == "gauge" {
		// Lazy instantiation
		gauge, err = meter.Float64Gauge(
			name,
			metric.WithUnit(m.Unit),
			metric.WithDescription(m.Description),
		)
		if err != nil {
			return errors.Trace(err)
		}
		c.metricLock.Lock()
		if m.Gauge == nil {
			m.Gauge = gauge
		} else {
			gauge = m.Gauge
		}
		c.metricLock.Unlock()
	}
	if gauge == nil {
		return errors.New("metric '%s' is not a gauge", name)
	}
	opt, err := c.makeAttributeSetOption(attributes)
	if err != nil {
		return errors.Trace(err)
	}
	gauge.Record(ctx, val, opt)
	return nil
}

// RecordHistogram adds a value to the distribution of a histogram metric that was defined with
// [Connector.DescribeHistogram]. If metrics are not configured, nothing is recorded.
//
// Attributes are pairs of a name and a value. A value that is not a string, number, bool or a slice of these is recorded as
// its text, and a nil value is left out.
func (c *Connector) RecordHistogram(ctx context.Context, name string, val float64, attributes ...any) (err error) {
	var histogram metric.Float64Histogram
	c.metricLock.RLock()
	meter := c.meter
	m, ok := c.metricInstruments[name]
	if ok {
		histogram = m.Histogram
	}
	c.metricLock.RUnlock()
	if meter == nil {
		return nil
	}
	if !ok {
		return errors.New("unknown metric '%s'", name)
	}
	if histogram == nil && m.Kind == "histogram" {
		// Lazy instantiation
		histogram, err = meter.Float64Histogram(
			name,
			metric.WithUnit(m.Unit),
			metric.WithDescription(m.Description),
			metric.WithExplicitBucketBoundaries(m.Buckets...),
		)
		if err != nil {
			return errors.Trace(err)
		}
		c.metricLock.Lock()
		if m.Histogram == nil {
			m.Histogram = histogram
		} else {
			histogram = m.Histogram
		}
		c.metricLock.Unlock()
	}
	if histogram == nil {
		return errors.New("metric '%s' is not a histogram", name)
	}
	opt, err := c.makeAttributeSetOption(attributes)
	if err != nil {
		return errors.Trace(err)
	}
	histogram.Record(ctx, val, opt)
	return nil
}

// attributeValueOfKind returns the value of an attribute by the kind of its type: a named type or another size of number
// is recorded as its basic type is, a slice as the texts of its elements, and anything else as its text.
func attributeValueOfKind(v any) attribute.Value {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		return attribute.StringValue(rv.String())
	case reflect.Bool:
		return attribute.BoolValue(rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return attribute.Int64Value(rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if rv.Uint() <= math.MaxInt64 {
			return attribute.Int64Value(int64(rv.Uint()))
		}
	case reflect.Float32:
		// By its shortest text, so that 0.1 is not recorded as 0.10000000149011612
		f, _ := strconv.ParseFloat(strconv.FormatFloat(rv.Float(), 'g', -1, 32), 64)
		return attribute.Float64Value(f)
	case reflect.Float64:
		return attribute.Float64Value(rv.Float())
	case reflect.Slice, reflect.Array:
		// By element, since the text of a slice does not tell where each one ends
		texts := make([]string, rv.Len())
		for i := range texts {
			texts[i] = fmt.Sprint(rv.Index(i))
		}
		return attribute.StringSliceValue(texts)
	}
	return attribute.StringValue(fmt.Sprint(v))
}

var kvPool = sync.Pool{
	New: func() any {
		b := make([]attribute.KeyValue, 0, 20)
		return &b
	},
}

// makeAttributeSetOption prepares a the metric option wrapping the attributes.
// The arguments are expected in the standard slog name=value pairs pattern.
func (c *Connector) makeAttributeSetOption(attributes []any) (metric.MeasurementOption, error) {
	ptrSlice := kvPool.Get().(*[]attribute.KeyValue)
	defer kvPool.Put(ptrSlice)
	// The common identity attributes are injected by the decorated meter (decoratedMeterProvider), so only the
	// per-call attributes are assembled here.
	attrSet := attribute.NewSet(makeAttributes((*ptrSlice)[:0], attributes)...)
	return metric.WithAttributeSet(attrSet), nil
}

// makeAttributes appends the attributes, in the standard slog name=value pairs pattern, to a slice.
func makeAttributes(kvAttributes []attribute.KeyValue, attributes []any) []attribute.KeyValue {
	for i := 0; i < len(attributes); i++ {
		var v any
		k, ok := attributes[i].(string)
		if !ok {
			k = "!BADKEY"
			v = attributes[i]
		} else {
			if i+1 < len(attributes) {
				v = attributes[i+1]
			}
			i++
		}
		switch vv := v.(type) {
		case nil:
			// Left out
		case string:
			kvAttributes = append(kvAttributes, attribute.String(k, vv))
		case int:
			kvAttributes = append(kvAttributes, attribute.Int(k, vv))
		case int64:
			kvAttributes = append(kvAttributes, attribute.Int64(k, vv))
		case float64:
			kvAttributes = append(kvAttributes, attribute.Float64(k, vv))
		case bool:
			kvAttributes = append(kvAttributes, attribute.Bool(k, vv))
		case []string:
			kvAttributes = append(kvAttributes, attribute.StringSlice(k, vv))
		case []int:
			kvAttributes = append(kvAttributes, attribute.IntSlice(k, vv))
		case []int64:
			kvAttributes = append(kvAttributes, attribute.Int64Slice(k, vv))
		case []float64:
			kvAttributes = append(kvAttributes, attribute.Float64Slice(k, vv))
		case []bool:
			kvAttributes = append(kvAttributes, attribute.BoolSlice(k, vv))
		case error, fmt.Stringer:
			kvAttributes = append(kvAttributes, attribute.String(k, fmt.Sprint(vv)))
		default:
			kvAttributes = append(kvAttributes, attribute.KeyValue{Key: attribute.Key(k), Value: attributeValueOfKind(vv)})
		}
	}
	return kvAttributes
}
