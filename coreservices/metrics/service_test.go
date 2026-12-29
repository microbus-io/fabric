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

package metrics

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"google.golang.org/protobuf/proto"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/mtr"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/metrics/metricsapi"
)

var (
	_ context.Context
	_ *testing.T
	_ *application.Application
	_ *connector.Connector
	_ pub.Option
	_ testarossa.TestingT
	_ metricsapi.Client
)

// MARKER: Collect

func TestMetrics_Collect(t *testing.T) {
	// No parallel - Setting envars
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")

	ctx := t.Context()
	assert := testarossa.For(t)

	// Initialize the microservice under test
	svc := NewService()
	// svc.SetSecretKey(secretKey)

	con1 := connector.New("one.collect")
	con1.SetOnStartup(func(ctx context.Context) error {
		time.Sleep(100 * time.Millisecond)
		return nil
	})
	con1.Subscribe("Ten",
		func(w http.ResponseWriter, r *http.Request) error {
			time.Sleep(100 * time.Millisecond)
			w.Write([]byte("1234567890"))
			return nil
		},
		sub.At("GET", "/ten"),
		sub.Web(),
	)
	con2 := connector.New("two.collect")

	// Initialize the testers
	tester := connector.New("tester.client")
	client := metricsapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
		con1,
		con2,
	)
	app.RunInTest(t)

	// Make a request to the service
	_, err := con1.GET(ctx, "https://one.collect/ten")
	assert.NoError(err)

	// Interact with a cache
	cache, err := con1.NewDistribCache(ctx, "Test", 1<<20, time.Minute)
	assert.NoError(err)
	defer cache.Close(ctx)
	cache.Set(ctx, "A", []byte("1234567890"))
	var val []byte
	cache.Get(ctx, "A", &val)
	cache.Get(ctx, "B", &val)

	findLine := func(body []byte, name string, value string, attrs ...string) bool {
		var sb strings.Builder
		if name != "" {
			sb.WriteString(regexp.QuoteMeta(name))
			sb.WriteString(regexp.QuoteMeta("{"))
		}
		for i := 0; i < len(attrs); i += 2 {
			sb.WriteString(".*")
			sb.WriteString(regexp.QuoteMeta(attrs[i]))
			sb.WriteString(regexp.QuoteMeta(`="`))
			sb.WriteString(regexp.QuoteMeta(attrs[i+1]))
			sb.WriteString(regexp.QuoteMeta(`"`))
		}
		sb.WriteString(".*")
		if value != "" {
			sb.WriteString(regexp.QuoteMeta("} "))
			sb.WriteString(regexp.QuoteMeta(value))
		}
		re := regexp.MustCompile(sb.String())
		return re.Match(body)
	}

	var body []byte
	res, err := client.Collect(ctx, "")
	if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
		body, _ = io.ReadAll(res.Body)
	}

	t.Run("valid_exposition", func(t *testing.T) {
		assert := testarossa.For(t)

		// Each family must appear once, holding the series of every replica
		parser := expfmt.NewTextParser(model.LegacyValidation)
		families, err := parser.TextToMetricFamilies(bytes.NewReader(body))
		if !assert.NoError(err) {
			return
		}
		uptime := families["microbus_uptime_duration_seconds"]
		if assert.NotNil(uptime) {
			ids := map[string]bool{}
			for _, m := range uptime.GetMetric() {
				for _, l := range m.GetLabel() {
					if l.GetName() == "id" {
						ids[l.GetValue()] = true
					}
				}
			}
			assert.True(ids[svc.ID()], ids)
			assert.True(ids[con1.ID()], ids)
			assert.True(ids[con2.ID()], ids)
		}
	})

	t.Run("detect_all_services", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.Contains(body, svc.Hostname())
		assert.Contains(body, con1.Hostname())
		assert.Contains(body, con2.Hostname())
	})

	t.Run("con1_startup_callback_duration", func(t *testing.T) {
		assert := testarossa.For(t)

		// The startup callback should take between 100ms and 500ms
		assert.True(findLine(body, "microbus_callback_duration_seconds_bucket", "0",
			"error", "OK",
			"id", con1.ID(),
			"name", "OnStartup",
			"service", con1.Hostname(),
			"type", "lifecycle",
			"le", "0.1",
		))
		assert.True(findLine(body, "microbus_callback_duration_seconds_bucket", "1",
			"error", "OK",
			"id", con1.ID(),
			"name", "OnStartup",
			"service", con1.Hostname(),
			"type", "lifecycle",
			"le", "0.5",
		))
		assert.True(findLine(body, "microbus_log_messages_total", "1",
			"id", con1.ID(),
			"message", "Startup",
			"service", con1.Hostname(),
			"severity", "INFO",
		))
		assert.True(findLine(body, "microbus_uptime_duration_seconds", "",
			"id", con1.ID(),
			"service", con1.Hostname(),
		))
	})

	t.Run("cache_elements", func(t *testing.T) {
		assert := testarossa.For(t)

		assert.True(findLine(body, "microbus_cache_operations_total", "1",
			"hit", "miss",
			"id", con1.ID(),
			"op", "load",
			"service", con1.Hostname(),
		))
		assert.True(findLine(body, "microbus_cache_operations_total", "1",
			"hit", "local",
			"id", con1.ID(),
			"op", "load",
			"service", con1.Hostname(),
		))
		// Cache routes each key to its single HRW owner and serves a local owner without a broadcast, so
		// the only request reaching this replica's DcacheTestAll handler is its own startup announce.
		assert.True(findLine(body, "microbus_server_request_duration_seconds_count", "1",
			"code", "200",
			"error", "OK",
			"id", con1.ID(),
			"method", "POST",
			"name", "DcacheTestAll",
			"port", "127",
			"service", con1.Hostname(),
			"type", "web",
		))
	})

	t.Run("response", func(t *testing.T) {
		assert := testarossa.For(t)

		// The response size is 10 bytes
		assert.True(findLine(body, "microbus_server_response_body_bytes_sum", "10",
			"code", "200",
			"error", "OK",
			"id", con1.ID(),
			"method", "GET",
			"name", "Ten",
			"port", "443",
			"service", con1.Hostname(),
			"type", "web",
		))
		assert.True(findLine(body, "microbus_server_response_body_bytes_count", "1",
			"code", "200",
			"error", "OK",
			"id", con1.ID(),
			"method", "GET",
			"name", "Ten",
			"port", "443",
			"service", con1.Hostname(),
			"type", "web",
		))
	})

	t.Run("request", func(t *testing.T) {
		assert := testarossa.For(t)

		// The request should take between 100ms and 500ms
		assert.True(findLine(body, "microbus_server_request_duration_seconds_bucket", "0",
			"code", "200",
			"error", "OK",
			"id", con1.ID(),
			"method", "GET",
			"name", "Ten",
			"port", "443",
			"service", con1.Hostname(),
			"type", "web",
			"le", "0.1",
		))
		assert.True(findLine(body, "microbus_server_request_duration_seconds_bucket", "1",
			"code", "200",
			"error", "OK",
			"id", con1.ID(),
			"method", "GET",
			"name", "Ten",
			"port", "443",
			"service", con1.Hostname(),
			"type", "web",
			"le", "0.5",
		))
	})

	t.Run("acks", func(t *testing.T) {
		assert := testarossa.For(t)

		// Acks should be logged
		assert.Contains(body, "microbus_client_ack_roundtrip_latency_seconds_bucket")
	})
}

func TestMetrics_MergeFamilies(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	decode := func(text string) []*dto.MetricFamily {
		families, err := decodeFamilies(strings.NewReader(text), expfmt.FmtText)
		assert.NoError(err)
		return families
	}

	merged := map[string]*dto.MetricFamily{}
	conflicts := mergeFamilies(merged, decode(`# HELP requests Requests
# TYPE requests counter
requests{id="a"} 1
# HELP up Up
# TYPE up gauge
up{id="a"} 1
`))
	assert.Len(conflicts, 0)
	conflicts = mergeFamilies(merged, decode(`# HELP requests Requests served
# TYPE requests counter
requests{id="b"} 2
# HELP up Up
# TYPE up counter
up{id="b"} 1
`))

	// The family of the same type is merged, keeping the first help text
	assert.Len(merged["requests"].GetMetric(), 2)
	assert.Equal("Requests", merged["requests"].GetHelp())
	// The family of a conflicting type is left out
	assert.Equal([]string{"up"}, conflicts)
	assert.Len(merged["up"].GetMetric(), 1)

	// A response that cannot be decoded is rejected whole
	_, err := decodeFamilies(strings.NewReader("# TYPE x counter\nx{id=\"a\" 1\n"), expfmt.FmtText)
	assert.Error(err)

	// So is one that decodes but holds a family that cannot be rendered as text
	var buf bytes.Buffer
	encoder := expfmt.NewEncoder(&buf, expfmt.NewFormat(expfmt.TypeProtoDelim))
	err = encoder.Encode(&dto.MetricFamily{
		Name:   proto.String("healthy"),
		Type:   dto.MetricType_GAUGE.Enum(),
		Metric: []*dto.Metric{{Gauge: &dto.Gauge{Value: proto.Float64(1)}}},
	})
	assert.NoError(err)
	err = encoder.Encode(&dto.MetricFamily{
		Name:   proto.String("mislabeled"),
		Type:   dto.MetricType_GAUGE.Enum(),
		Metric: []*dto.Metric{{Counter: &dto.Counter{Value: proto.Float64(1)}}},
	})
	assert.NoError(err)
	_, err = decodeFamilies(&buf, expfmt.NewFormat(expfmt.TypeProtoDelim))
	assert.Error(err)
}

func TestMetrics_Gzip(t *testing.T) {
	// No parallel - Setting envars
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")

	ctx := t.Context()
	assert := testarossa.For(t)

	// Initialize the microservice under test
	svc := NewService()
	// svc.SetSecretKey(secretKey)

	// Initialize the testers
	tester := connector.New("tester.client")
	client := metricsapi.NewClient(tester).WithOptions(
		// Add options as required
		pub.Header("Accept-Encoding", "gzip"),
	)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	res, err := client.Collect(ctx, "")
	if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
		assert.Equal("gzip", res.Header.Get("Content-Encoding"))
		unzipper, err := gzip.NewReader(res.Body)
		assert.NoError(err)
		body, err := io.ReadAll(unzipper)
		unzipper.Close()
		assert.NoError(err)
		assert.Contains(body, "microbus_log_messages")
	}
}

func TestMetrics_SecretKey(t *testing.T) {
	// No parallel - Setting envars
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")

	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()
	// svc.SetSecretKey(secretKey)

	// Initialize the testers
	tester := connector.New("tester.client")
	client := metricsapi.NewClient(tester).WithOptions(
		// Add options as required
		pub.Header("Accept-Encoding", "gzip"),
	)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	t.Run("no_key_provided", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.SetSecretKey(utils.RandomIdentifier(16))

		_, err := client.Collect(ctx, "")
		assert.Contains(err, "incorrect secret key")
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	})

	t.Run("key_in_query_is_ignored", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.SetSecretKey(utils.RandomIdentifier(16))

		_, err := client.Collect(ctx, "?secretKey="+svc.SecretKey())
		assert.Contains(err, "incorrect secret key")
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	})

	t.Run("key_of_another_scheme_is_ignored", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.SetSecretKey(utils.RandomIdentifier(16))

		basicClient := metricsapi.NewClient(tester).WithOptions(
			pub.Header("Authorization", "Basic "+svc.SecretKey()),
		)
		_, err := basicClient.Collect(ctx, "")
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	})

	t.Run("correct_key_in_bearer_header", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.SetSecretKey(utils.RandomIdentifier(16))

		bearerClient := metricsapi.NewClient(tester).WithOptions(
			pub.Header("Authorization", "Bearer "+svc.SecretKey()),
		)
		_, err := bearerClient.Collect(ctx, "")
		assert.NoError(err)

		// The scheme is not case-sensitive
		bearerClient = metricsapi.NewClient(tester).WithOptions(
			pub.Header("Authorization", "bearer "+svc.SecretKey()),
		)
		_, err = bearerClient.Collect(ctx, "")
		assert.NoError(err)
	})

	t.Run("incorrect_key_in_bearer_header", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.SetSecretKey(utils.RandomIdentifier(16))

		bearerClient := metricsapi.NewClient(tester).WithOptions(
			pub.Header("Authorization", "Bearer "+utils.RandomIdentifier(16)),
		)
		_, err := bearerClient.Collect(ctx, "")
		assert.Contains(err, "incorrect secret key")
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	})

	t.Run("no_key_required", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.SetSecretKey("")

		_, err := client.Collect(ctx, "")
		assert.NoError(err)
	})

	t.Run("no_key_required_but_still_provided", func(t *testing.T) {
		assert := testarossa.For(t)

		svc.SetSecretKey("")

		bearerClient := metricsapi.NewClient(tester).WithOptions(
			pub.Header("Authorization", "Bearer "+utils.RandomIdentifier(16)),
		)
		_, err := bearerClient.Collect(ctx, "")
		assert.NoError(err)
	})
}

func TestMetrics_SecretKeyRequired(t *testing.T) {
	t.Parallel()

	for _, deployment := range []string{connector.PROD, connector.LAB} {
		t.Run(deployment, func(t *testing.T) {
			assert := testarossa.For(t)

			// The testing app sets the deployment to TESTING, so call the handler directly
			svc := NewService()
			svc.SetDeployment(deployment)
			w := httptest.NewRecorder()
			err := svc.Collect(w, httptest.NewRequest("GET", "https://metrics.core/collect", nil))
			assert.Contains(err, "secret key required")
			assert.Equal(0, w.Body.Len())
		})
	}
}

func TestMetrics_CollectWindow(t *testing.T) {
	t.Parallel()

	window := func(ctx context.Context, header string) time.Duration {
		r, _ := http.NewRequestWithContext(ctx, "GET", "https://metrics.core/collect", nil)
		if header != "" {
			r.Header.Set("X-Prometheus-Scrape-Timeout-Seconds", header)
		}
		return collectWindow(r)
	}

	t.Run("scraper_timeout", func(t *testing.T) {
		assert := testarossa.For(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()

		assert.Equal(8*time.Second, window(ctx, "10"))
		assert.Equal(2*time.Second, window(ctx, "2.5"))
		assert.Equal(400*time.Millisecond, window(ctx, "0.5"))
		assert.Equal(8*time.Second, window(t.Context(), "10"))
	})

	t.Run("time_budget", func(t *testing.T) {
		assert := testarossa.For(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()

		// The time budget applies when the header is missing, unusable or longer
		for _, header := range []string{"", "0", "-1", "x", "NaN", "Inf", "1e300", "7200"} {
			w := window(ctx, header)
			assert.True(w > 47*time.Minute && w <= 48*time.Minute, header, w)
		}
	})
}

func TestMetrics_SlowReplica(t *testing.T) {
	// No parallel - Setting envars
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")

	ctx := t.Context()
	assert := testarossa.For(t)

	// A microservice logs to the stderr of when it starts
	logPath := filepath.Join(t.TempDir(), "stderr")
	logFile, err := os.Create(logPath)
	if !assert.NoError(err) {
		return
	}
	stderr := os.Stderr
	os.Stderr = logFile
	t.Cleanup(func() {
		os.Stderr = stderr
		logFile.Close()
	})

	// Initialize the microservice under test
	svc := NewService()

	// The observer of the slow replica holds up its response until the end of the test
	release := make(chan struct{})
	slow := connector.New("slow.replica")
	slow.DescribeGauge("slow_gauge", "Slow to observe", mtr.OnObserve(func(ctx context.Context) error {
		<-release
		return nil
	}))
	healthy := connector.New("healthy.replica")

	// Initialize the testers
	tester := connector.New("tester.client")
	client := metricsapi.NewClient(tester).WithOptions(
		pub.Header("X-Prometheus-Scrape-Timeout-Seconds", "2.5"),
	)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
		slow,
		healthy,
	)
	app.RunInTest(t)
	defer close(release)

	// The metrics of the healthy replica arrive before the scraper gives up
	startTime := time.Now()
	res, err := client.Collect(ctx, "")
	elapsed := time.Since(startTime)
	if assert.NoError(err) {
		assert.True(elapsed < 2500*time.Millisecond, elapsed)
		body, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Contains(body, healthy.ID())
		assert.NotContains(body, slow.ID())
	}

	// The log names the replica that was left out
	logged, err := os.ReadFile(logPath)
	assert.NoError(err)
	fetchLine := ""
	for line := range strings.Lines(string(logged)) {
		if strings.Contains(line, "Fetching metrics") {
			fetchLine = line
		}
	}
	assert.Contains(fetchLine, slow.Hostname())
	assert.Contains(fetchLine, slow.ID())
}

func TestMetrics_NoUsableReplica(t *testing.T) {
	// No parallel - Setting envars
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "0")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")

	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the testers
	tester := connector.New("tester.client")
	client := metricsapi.NewClient(tester).WithOptions(
		pub.Header("Accept-Encoding", "gzip"),
	)

	// Respond to the scrape in place of the replicas of other microservices
	targets := connector.New("targets.collect")
	respond := func(name string, body string) {
		targets.Subscribe(name,
			func(w http.ResponseWriter, r *http.Request) error {
				w.Header().Set("Content-Type", string(expfmt.FmtText))
				w.Write([]byte(body))
				return nil
			},
			sub.At("GET", "//"+strings.ToLower(name)+".collect:888/metrics"),
			sub.NoQueue(),
			sub.Web(),
		)
	}
	respond("Empty", "")
	respond("Garbled", "# TYPE x counter\nx{id=\"a\" 1\n")

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
		targets,
	)
	app.RunInTest(t)

	t.Run("no_replicas", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := client.Collect(ctx, "?service=missing.collect")
		assert.Error(err)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	})

	t.Run("exporter_disabled", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := client.Collect(ctx, "")
		assert.Error(err)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	})

	t.Run("garbled_metrics", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := client.Collect(ctx, "?service=garbled.collect")
		assert.Error(err)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	})

	t.Run("empty_metrics", func(t *testing.T) {
		assert := testarossa.For(t)
		res, err := client.Collect(ctx, "?service=empty.collect")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
		}
	})
}
