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
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/mtr"
	"github.com/microbus-io/testarossa"
	"go.opentelemetry.io/otel/metric"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

// TestConnector_HistogramBucketsNotModified pins that describing a histogram leaves the caller's buckets as they are,
// since the replicas of a microservice all pass the slice that its definition.go declares.
func TestConnector_HistogramBucketsNotModified(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	buckets := []float64{3, 1, 2}
	con := New("histogram.buckets.not.modified.metrics.connector")
	err := con.DescribeHistogram("my_histogram", "my histogram", buckets)
	assert.Expect(
		buckets, []float64{3, 1, 2},
		err, nil,
	)
}

func TestConnector_DefineMetrics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("define.metrics.connector")
	assert.False(con.IsStarted())

	// Define all three collector types before starting up
	err := con.DescribeCounter(
		"my_counter",
		"my counter",
	)
	assert.NoError(err)
	err = con.DescribeHistogram(
		"my_histogram",
		"my historgram",
		[]float64{1, 2, 3, 4, 5},
	)
	assert.NoError(err)
	err = con.DescribeGauge(
		"my_gauge",
		"my gauge",
	)
	assert.NoError(err)

	// Duplicate key
	err = con.DescribeCounter(
		"my_counter",
		"my counter",
	)
	assert.Error(err)

	// Startup
	con.initErr = nil
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Describe all three collector types after starting up
	err = con.DescribeCounter(
		"my_counter_2",
		"my counter 2",
	)
	assert.NoError(err)
	err = con.DescribeHistogram(
		"my_histogram_2",
		"my historgram 2",
		[]float64{1, 2, 3, 4, 5},
	)
	assert.NoError(err)
	err = con.DescribeGauge(
		"my_gauge_2",
		"my gauge 2",
	)
	assert.NoError(err)

	// Duplicate key
	err = con.DescribeCounter(
		"my_counter_2",
		"my counter 2",
	)
	assert.Error(err)
}

func TestConnector_ObserveMetrics(t *testing.T) {
	// No parallel - Setting envars
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")

	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("observe.metrics.connector")
	assert.False(con.IsStarted())

	// Define all three collector types before starting up
	err := con.DescribeCounter(
		"my_counter",
		"my counter",
	)
	assert.NoError(err)
	err = con.DescribeHistogram(
		"my_histogram",
		"my histogram",
		[]float64{1, 2, 3, 4, 5},
	)
	assert.NoError(err)
	err = con.DescribeGauge(
		"my_gauge",
		"my gauge",
	)
	assert.NoError(err)

	// Startup
	con.initErr = nil
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Histogram
	err = con.RecordHistogram(ctx, "my_histogram", 2.5, "a", "1")
	assert.NoError(err)
	err = con.RecordHistogram(ctx, "my_histogram", 0, "a", "1")
	assert.NoError(err)
	err = con.RecordHistogram(ctx, "my_histogram", -2.5, "a", "1")
	assert.NoError(err)

	err = con.IncrementCounter(ctx, "my_histogram", 1.5, "a", "1")
	assert.Error(err)
	err = con.RecordGauge(ctx, "my_histogram", 1.5, "a", "1")
	assert.Error(err)

	// Gauge
	err = con.RecordGauge(ctx, "my_gauge", 2.5, "a", "1")
	assert.NoError(err)
	err = con.RecordGauge(ctx, "my_gauge", -2.5, "a", "1")
	assert.NoError(err)
	err = con.RecordGauge(ctx, "my_gauge", 0, "a", "1")
	assert.NoError(err)

	err = con.IncrementCounter(ctx, "my_gauge", 1.5, "a", "1")
	assert.Error(err)
	err = con.RecordHistogram(ctx, "my_gauge", 2.5, "a", "1")
	assert.Error(err)

	// Counter
	err = con.IncrementCounter(ctx, "my_counter", 1.5, "a", "1")
	assert.NoError(err)
	err = con.IncrementCounter(ctx, "my_counter", 0, "a", "1")
	assert.NoError(err)
	err = con.IncrementCounter(ctx, "my_counter", -1.5, "a", "1")
	assert.Error(err)

	err = con.RecordHistogram(ctx, "my_counter", 2.5, "a", "1")
	assert.Error(err)
	err = con.RecordGauge(ctx, "my_counter", 2.5, "a", "1")
	assert.Error(err)
}

func TestConnector_ObserversRunIndependently(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")

	assert := testarossa.For(t)

	con := New("observers.run.independently.connector")
	var failing, panicking, recording atomic.Int32
	con.DescribeGauge("failing_gauge", "Fails to observe", mtr.OnObserve(func(ctx context.Context) error {
		failing.Add(1)
		return errors.New("cannot observe")
	}))
	con.DescribeGauge("panicking_gauge", "Panics", mtr.OnObserve(func(ctx context.Context) error {
		panicking.Add(1)
		panic("observer panicked")
	}))
	con.DescribeGauge("recording_gauge", "Records", mtr.OnObserve(func(ctx context.Context) error {
		recording.Add(1)
		return con.RecordGauge(ctx, "recording_gauge", 1)
	}))
	con.DescribeCounter("plain_counter", "Not observed")
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	// Every observer runs, though others fail
	err = con.observeMetricsJustInTime(ctx)
	assert.NoError(err)
	assert.Expect(
		failing.Load(), int32(1),
		panicking.Load(), int32(1),
		recording.Load(), int32(1),
	)
}

// startMetricsCollector starts an OTLP collector for the test, and points the metrics export to it every interval.
// It calls onExport with the last value of each gauge in an export, by name.
func startMetricsCollector(t *testing.T, interval time.Duration, onExport func(gauges map[string]float64)) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		var req collectormetrics.ExportMetricsServiceRequest
		err = proto.Unmarshal(body, &req)
		if err != nil {
			return
		}
		gauges := map[string]float64{}
		for _, rm := range req.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					for _, dp := range m.GetGauge().GetDataPoints() {
						gauges[m.Name] = dp.GetAsDouble()
					}
				}
			}
		}
		onExport(gauges)
	}))
	t.Cleanup(server.Close)
	env.Push("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", server.URL)
	env.Push("OTEL_METRIC_EXPORT_INTERVAL", strconv.Itoa(int(interval.Milliseconds())))
	t.Cleanup(func() {
		env.Pop("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT")
		env.Pop("OTEL_METRIC_EXPORT_INTERVAL")
	})
}

// TestConnector_ShutdownCatchesPanicOfMetricCallback pins that a callback registered with the meter provider that
// panics during the final collection of the shutdown fails the shutdown, rather than the process.
func TestConnector_ShutdownCatchesPanicOfMetricCallback(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	startMetricsCollector(t, time.Hour, func(gauges map[string]float64) {})
	con := New("shutdown.catches.panic.of.metric.callback.connector")
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	meter := con.MeterProvider().Meter("test")
	gauge, err := meter.Int64ObservableGauge("panicky_gauge")
	assert.NoError(err)
	var shuttingDown atomic.Bool
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		if shuttingDown.Load() {
			panic("panic in a metric callback")
		}
		o.ObserveInt64(gauge, 1)
		return nil
	}, gauge)
	assert.NoError(err)

	shuttingDown.Store(true)
	err = con.Shutdown(ctx)
	if assert.Error(err) {
		assert.Contains(err.Error(), "panic in a metric callback")
	}
}

// TestConnector_ObservedMetricsExportedAtOnce pins that a value is exported by the export it was observed for, rather
// than by the one after.
func TestConnector_ObservedMetricsExportedAtOnce(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	var observed atomic.Int32
	type export struct{ exported, observed float64 }
	exports := make(chan export, 100)
	startMetricsCollector(t, 100*time.Millisecond, func(gauges map[string]float64) {
		if observed.Load() > 0 { // Observers run once the connector is started
			exports <- export{gauges["my_depth"], float64(observed.Load())}
		}
	})
	con := New("observed.metrics.exported.at.once.connector")
	con.DescribeGauge("my_depth", "Depth", mtr.OnObserve(func(ctx context.Context) error {
		return con.RecordGauge(ctx, "my_depth", float64(observed.Add(1)))
	}))
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	for range 5 {
		select {
		case e := <-exports:
			assert.True(e.exported > 0)
			assert.Equal(e.observed, e.exported)
		case <-time.After(5 * time.Second):
			assert.True(false, "no export")
		}
	}
}

// TestConnector_ObserversDrainBeforeOnShutdown pins that shutdown cancels an observer and waits for it before it calls
// OnShutdown, and that one that ignores its context does not hold up the shutdown.
func TestConnector_ObserversDrainBeforeOnShutdown(t *testing.T) {
	// No parallel - Setting envars
	for _, honorsContext := range []bool{true, false} {
		t.Run(fmt.Sprintf("honors_context_%v", honorsContext), func(t *testing.T) {
			ctx := t.Context()
			assert := testarossa.For(t)

			startMetricsCollector(t, 100*time.Millisecond, func(gauges map[string]float64) {})
			con := New("observers.drain.before.on.shutdown.connector")
			entered := make(chan bool, 1)
			release := make(chan bool)
			var running atomic.Int32
			con.DescribeGauge("my_depth", "Depth", mtr.OnObserve(func(ctx context.Context) error {
				running.Add(1)
				defer running.Add(-1)
				entered <- true
				if honorsContext {
					<-ctx.Done()
					return ctx.Err()
				}
				<-release
				return con.RecordGauge(ctx, "my_depth", 1)
			}))
			var runningInOnShutdown int32
			con.SetOnShutdown(func(ctx context.Context) error {
				runningInOnShutdown = running.Load()
				return nil
			})
			err := con.Startup(ctx)
			if !assert.NoError(err) {
				return
			}
			<-entered

			// The observer that ignores its context is held until the shutdown returns
			defer close(release)
			shutdownCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- con.Shutdown(shutdownCtx)
			}()
			select {
			case err := <-done:
				assert.NoError(err)
			case <-time.After(10 * time.Second):
				t.Fatal("shutdown hangs")
			}
			if honorsContext {
				assert.Zero(runningInOnShutdown)
			}
		})
	}
}

// TestConnector_ObserversRunAtShutdown pins that the last export has what the observers tell after the requests in flight completed
// and before OnShutdown, and that they are not called if the connector failed to start.
func TestConnector_ObserversRunAtShutdown(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()

	var lock sync.Mutex
	exported := map[string]float64{}
	startMetricsCollector(t, time.Hour, func(gauges map[string]float64) {
		lock.Lock()
		defer lock.Unlock()
		maps.Copy(exported, gauges)
	})

	t.Run("started", func(t *testing.T) {
		assert := testarossa.For(t)
		con := New("observers.run.at.shutdown.connector")
		var depth, observations atomic.Int32
		var isReleased atomic.Bool
		con.DescribeGauge("last_depth", "Depth", mtr.OnObserve(func(ctx context.Context) error {
			observations.Add(1)
			assert.False(isReleased.Load())
			assert.NoError(ctx.Err())
			return con.RecordGauge(ctx, "last_depth", float64(depth.Load()))
		}))
		con.SetOnShutdown(func(ctx context.Context) error {
			isReleased.Store(true)
			return nil
		})
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		working := make(chan bool)
		err = con.Go(ctx, func(ctx context.Context) error {
			close(working)
			time.Sleep(100 * time.Millisecond) // Into the shutdown
			depth.Store(7)
			return nil
		})
		assert.NoError(err)
		<-working
		err = con.Shutdown(ctx)
		assert.NoError(err)
		assert.Equal(int32(1), observations.Load())
		lock.Lock()
		defer lock.Unlock()
		assert.Equal(7.0, exported["last_depth"])
	})

	t.Run("still_running", func(t *testing.T) {
		assert := testarossa.For(t)
		con := New("observers.still.running.connector")
		var observations atomic.Int32
		entered, release := make(chan bool, 9), make(chan bool)
		con.DescribeGauge("last_depth", "Depth", mtr.OnObserve(func(ctx context.Context) error {
			observations.Add(1)
			entered <- true
			<-release // It ignores its context
			return nil
		}))
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		con.runtimeOps.Add(1)
		go func() {
			defer con.runtimeOps.Add(-1)
			con.observeMetricsJustInTime(con.runtime())
		}()
		<-entered
		shutdownCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		err = con.Shutdown(shutdownCtx)
		assert.NoError(err)
		assert.Equal(int32(1), observations.Load())
		close(release)
	})

	t.Run("failed_to_start", func(t *testing.T) {
		assert := testarossa.For(t)
		con := New("observers.failed.to.start.connector")
		var observations atomic.Int32
		con.DescribeGauge("last_depth", "Depth", mtr.OnObserve(func(ctx context.Context) error {
			observations.Add(1)
			return nil
		}))
		con.SetOnStartup(func(ctx context.Context) error {
			return errors.New("cannot start")
		})
		err := con.Startup(ctx)
		assert.Error(err)
		assert.Zero(observations.Load())
	})
}

func TestConnector_StandardMetrics(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")

	assert := testarossa.For(t)

	con := New("standard.metrics.connector")
	assert.Len(con.metricInstruments, 12)
	assert.NotNil(con.metricInstruments["microbus_callback_duration_seconds"])
	assert.NotNil(con.metricInstruments["microbus_server_request_duration_seconds"])
	assert.NotNil(con.metricInstruments["microbus_server_response_body_bytes"])
	assert.NotNil(con.metricInstruments["microbus_client_timeout_requests"])
	assert.NotNil(con.metricInstruments["microbus_client_ack_roundtrip_latency_seconds"])
	assert.NotNil(con.metricInstruments["microbus_log_messages"])
	assert.NotNil(con.metricInstruments["microbus_uptime_duration_seconds"])
	assert.NotNil(con.metricInstruments["microbus_cache_memory_bytes"])
	assert.NotNil(con.metricInstruments["microbus_cache_elements"])
	assert.NotNil(con.metricInstruments["microbus_cache_operations"])
	assert.NotNil(con.metricInstruments["microbus_config_rejections"])
	assert.NotNil(con.metricInstruments["microbus_config_pending_callbacks"])

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.Len(con.metricInstruments, 12)
}

func TestConnector_InferUnit(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("infer.unit.connector")
	type testCase struct {
		name string
		desc string
		unit string
	}
	testCases := []testCase{
		{"requests_byte_total", "Requests", "byte"},
		{"requests_byte", "Requests", "byte"},
		{"requests_bytes_total", "Requests", "bytes"},
		{"requests_bytes", "Requests", "bytes"},
		{"requests_megabyte_total", "Requests", "megabyte"},
		{"requests_total", "Requests [byte]", "byte"},
		{"requests_megabyte_total", "Requests [byte]", "byte"},
	}
	for _, tc := range testCases {
		unit := con.inferMetricUnit(tc.name, tc.desc)
		assert.Equal(tc.unit, unit, "Expected %s, got %s, for %s", tc.unit, unit, tc.name)
	}
}

func TestConnector_MetricExporters(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)
	delay := time.Millisecond * 100

	// Create the web server
	var counter atomic.Int32
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counter.Add(1)
		io.ReadAll(r.Body)
		r.Body.Close()
		w.WriteHeader(http.StatusOK)
	}))
	defer httpServer.Close()

	// The generic OTLP endpoint drives all three signals - traces, metrics, and logs - so each connector lifecycle
	// flushes three exports to the collector on shutdown.

	// Both Prometheus and OTel exporters
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	env.Push("OTEL_EXPORTER_OTLP_ENDPOINT", httpServer.URL)

	con := New("metric.exporters.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	time.Sleep(delay)
	err = con.Shutdown(ctx)
	assert.NoError(err)
	time.Sleep(delay)
	assert.Equal(3, int(counter.Load()))

	// Only Prometheus exporter
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	env.Push("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	con = New("metric.exporters.connector")
	err = con.Startup(ctx)
	assert.NoError(err)
	time.Sleep(delay)
	err = con.Shutdown(ctx)
	assert.NoError(err)
	time.Sleep(delay)
	assert.Equal(3, int(counter.Load()))

	// Only OTel exporter
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "0")
	env.Push("OTEL_EXPORTER_OTLP_ENDPOINT", httpServer.URL)

	con = New("metric.exporters.connector")
	err = con.Startup(ctx)
	assert.NoError(err)
	time.Sleep(delay)
	err = con.Shutdown(ctx)
	assert.NoError(err)
	time.Sleep(delay)
	assert.Equal(6, int(counter.Load()))

	// No exporters
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "0")
	env.Push("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	con = New("metric.exporters.connector")
	err = con.Startup(ctx)
	assert.NoError(err)
	time.Sleep(delay)
	err = con.Shutdown(ctx)
	assert.NoError(err)
	time.Sleep(delay)
	assert.Equal(6, int(counter.Load()))

	for range 4 {
		env.Pop("MICROBUS_PROMETHEUS_EXPORTER")
		env.Pop("OTEL_EXPORTER_OTLP_ENDPOINT")
	}
}

// TestConnector_OTLPMetricsUnreachable verifies that a connector can start up and shut down
// promptly even when OTEL_EXPORTER_OTLP_ENDPOINT points to an unreachable collector.
// Companion to TestConnector_OTLPTracesUnreachable; covers the metrics exporter path.
func TestConnector_OTLPMetricsUnreachable(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	// 127.0.0.1:1 refuses connections immediately on loopback - simulates a misconfigured
	// or down collector while keeping the test fast (no TCP connect timeout wait).
	env.Push("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
	env.Push("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	defer env.Pop("OTEL_EXPORTER_OTLP_PROTOCOL")
	defer env.Pop("OTEL_EXPORTER_OTLP_ENDPOINT")

	con := New("otlp.metrics.unreachable.connector")

	startupStart := time.Now()
	err := con.Startup(ctx)
	startupElapsed := time.Since(startupStart)
	if assert.NoError(err) {
		assert.True(startupElapsed < 5*time.Second, "startup should not block on unreachable OTel collector, took %s", startupElapsed)
	}

	shutdownStart := time.Now()
	err = con.Shutdown(ctx)
	shutdownElapsed := time.Since(shutdownStart)
	if assert.NoError(err) {
		// Connector's normal pre-shutdown drain is 8s + 4s = 12s. Allow generous headroom
		// for OTel exporter cleanup but bound it well under any reasonable hang.
		assert.True(shutdownElapsed < 20*time.Second, "shutdown should not block on unreachable OTel collector, took %s", shutdownElapsed)
	}
}

// TestConnector_OTLPSlowEndpoint covers the production-critical failure mode where the OTel
// collector endpoint is configured but unreachable in a way that does not produce a fast
// connection-refused (network partition, blackholed cloud LB, mis-routed IP). Without
// `WithRetry(disabled)` and a bounded export timeout, the OTLP gRPC client would retry with
// long internal timeouts and the connector lifecycle would hang for 75+ seconds per export
// attempt.
//
// The export timeout is governed by the OTel spec env var OTEL_EXPORTER_OTLP_TIMEOUT
// (milliseconds). The connector code does not hard-code WithTimeout, so this env var is
// authoritative - operators tune to taste. The test sets it to 1s to keep test runtime
// short; the default in absence of the env var is OTel's spec-defined 10s.
//
// 192.0.2.0/24 is RFC 5737 TEST-NET-1, reliably unroutable. Companion to the fast
// connection-refused tests, which cover the easier failure mode but don't exercise the
// timeout path.
func TestConnector_OTLPSlowEndpoint(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	env.Push("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
	env.Push("OTEL_EXPORTER_OTLP_ENDPOINT", "http://192.0.2.1:4317")
	env.Push("OTEL_EXPORTER_OTLP_TIMEOUT", "1000") // 1s - keeps test fast
	defer env.Pop("OTEL_EXPORTER_OTLP_PROTOCOL")
	defer env.Pop("OTEL_EXPORTER_OTLP_ENDPOINT")
	defer env.Pop("OTEL_EXPORTER_OTLP_TIMEOUT")

	con := New("otlp.slow.endpoint.connector")

	startupStart := time.Now()
	err := con.Startup(ctx)
	startupElapsed := time.Since(startupStart)
	if assert.NoError(err) {
		// Lazy-connect default means startup must not wait on the dial - should be near-instant.
		assert.True(startupElapsed < 2*time.Second, "startup must not block on unreachable OTel collector, took %s", startupElapsed)
	}

	shutdownStart := time.Now()
	err = con.Shutdown(ctx)
	shutdownElapsed := time.Since(shutdownStart)
	if assert.NoError(err) {
		// With OTEL_EXPORTER_OTLP_TIMEOUT=1s and WithRetry(disabled), shutdown's final flush
		// bounds at ~1s per exporter. Allow headroom for connector drain and slow CI.
		assert.True(shutdownElapsed < 5*time.Second, "shutdown must not hang on slow OTel collector, took %s", shutdownElapsed)
	}
}

// TestConnector_MetricAttributeTypes checks that an attribute of any type tells the series apart.
func TestConnector_MetricAttributeTypes(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type color string
	type level int
	var nilStringer *url.URL
	con := New("metric.attribute.types.connector")
	for _, tc := range []struct {
		value    any
		expected any
	}{
		{"text", "text"},
		{5, int64(5)},
		{int32(-5), int64(-5)},
		{uint8(5), int64(5)},
		{uint64(math.MaxUint64), "18446744073709551615"},
		{float32(0.1), 0.1},
		{true, true},
		{color("red"), "red"},
		{level(3), int64(3)},
		{time.Second, "1s"},
		{errors.New("oops"), "oops"},
		{struct{ X int }{7}, "{7}"},
		{nilStringer, "<nil>"},
		{[]color{"a b"}, []string{"a b"}},
		{[]color{"a", "b"}, []string{"a", "b"}},
		{[]int32{1, 2}, []string{"1", "2"}},
	} {
		kvs := makeAttributes(nil, []any{"k", tc.value})
		if assert.Len(kvs, 1, "%T", tc.value) {
			assert.Equal(tc.expected, kvs[0].Value.AsInterface(), "%T", tc.value)
		}
	}
	assert.Len(makeAttributes(nil, []any{"k", nil}), 0)
	_, err := con.makeAttributeSetOption([]any{"k", nilStringer})
	assert.NoError(err)
}
