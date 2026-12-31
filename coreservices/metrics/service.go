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
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/control/controlapi"
	"github.com/microbus-io/fabric/coreservices/metrics/metricsapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
)

var (
	_ errors.TracedError
	_ http.Request
	_ metricsapi.Client
)

/*
Service implements the metrics.core microservice.

The metrics microservice collects the metrics of the other microservices into a single target for Prometheus to scrape. An
application that pushes its metrics over OpenTelemetry does not need it.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove
}

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	return
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return
}

/*
Collect returns the latest metrics of all microservices in the Prometheus text exposition format, for a Prometheus server
to scrape, merging each metric family across replicas. The "service" query argument limits it to the microservice with
that hostname. The secret key must be provided in an "Authorization: Bearer" header if one is configured, and a wrong key
is a 401.

Only the replicas that run with the environment variable MICROBUS_PROMETHEUS_EXPORTER set to 1 have metrics to collect. A
replica that fails to respond within 80% of the scrape timeout, or whose metrics cannot be read, is left out of the
aggregate. If no replica is left, as when the microservice named by the "service" query argument has none running, it
fails with a 503.
*/
func (svc *Service) Collect(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Collect
	configuredKey := svc.SecretKey()
	if configuredKey == "" && svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("secret key required")
	}
	if configuredKey != "" {
		scheme, secretKey, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			secretKey = ""
		}
		secretKey = strings.TrimSpace(secretKey)
		// Compare digests in constant time to avoid leaking the key or its length
		provided := sha256.Sum256([]byte(secretKey))
		expected := sha256.Sum256([]byte(configuredKey))
		if subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
			return errors.New("incorrect secret key", http.StatusUnauthorized)
		}
	}

	host := r.URL.Query().Get("service")
	if host == "" {
		host = "all"
	}
	// The client refuses a malformed hostname. Do not validate it as the hostname of a microservice, which "all" is not.

	// Timeout
	ctx, cancel := context.WithTimeout(r.Context(), collectWindow(r))
	defer cancel()

	// Ask for the binary format, except on local to avoid special characters when running NATS in debug mode
	accept := expfmt.NewFormat(expfmt.TypeProtoDelim)
	if svc.Deployment() == connector.LOCAL {
		accept = expfmt.NewFormat(expfmt.TypeTextPlain)
	}

	// A single multicast reaches all replicas of the target host at once, each returning its own metrics
	ch := controlapi.NewMulticastClient(svc).ForHost(host).WithOptions(
		pub.Header("Accept", string(accept)),
		pub.Header("Accept-Encoding", "gzip"),
	).Metrics(ctx, "GET", "", nil)
	families := map[string]*dto.MetricFamily{}
	usable := false
	for i := range ch {
		res, err := i.Get()
		// The response of a replica that failed identifies it too
		targetService := frame.Of(res).FromHost()
		targetID := frame.Of(res).FromID()
		if err != nil {
			svc.LogWarn(ctx, "Fetching metrics",
				"error", err,
				"targetService", targetService,
				"targetID", targetID,
			)
			continue
		}
		if res.StatusCode != http.StatusOK {
			// Error 501 Status Not Implemented indicates that Prometheus metric collection is disabled.
			// Set the MICROBUS_PROMETHEUS_EXPORTER environment variable to enable.
			svc.LogWarn(ctx, "Fetching metrics",
				"statusCode", res.StatusCode,
				"targetService", targetService,
				"targetID", targetID,
			)
			continue
		}

		var reader io.Reader = res.Body
		if res.Header.Get("Content-Encoding") == "gzip" {
			unzipper, err := gzip.NewReader(res.Body)
			if err != nil {
				svc.LogWarn(ctx, "Unzipping metrics",
					"error", err,
					"targetService", targetService,
					"targetID", targetID,
				)
				continue
			}
			reader = unzipper
		}

		replicaFamilies, err := decodeFamilies(reader, expfmt.ResponseFormat(res.Header))
		if err != nil {
			svc.LogWarn(ctx, "Decoding metrics",
				"error", err,
				"targetService", targetService,
				"targetID", targetID,
			)
			continue
		}
		usable = true
		for _, name := range mergeFamilies(families, replicaFamilies) {
			svc.LogWarn(ctx, "Conflicting metric type",
				"metric", name,
				"targetService", targetService,
				"targetID", targetID,
			)
		}
	}

	if !usable {
		return errors.New("no replica returned usable metrics", http.StatusServiceUnavailable, "service", host)
	}

	w.Header().Set("Content-Type", string(expfmt.FmtText))

	// Compress, except on local to avoid special characters when running NATS in debug mode
	var writer io.Writer
	var wCloser io.Closer
	writer = w
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") && svc.Deployment() != connector.LOCAL {
		zipper, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		if zipper != nil {
			w.Header().Set("Content-Encoding", "gzip")
			writer = zipper
			wCloser = zipper // Gzip writer must be closed to flush buffer
		}
	}

	encoder := expfmt.NewEncoder(writer, expfmt.FmtText)
	for _, name := range slices.Sorted(maps.Keys(families)) {
		err = encoder.Encode(families[name])
		if err != nil {
			return errors.Trace(err)
		}
	}
	if wCloser != nil {
		wCloser.Close()
	}

	return nil
}

// collectWindowFraction is the share of the time available to a scrape that is spent waiting for the replicas,
// leaving the rest to return the aggregate before the scraper gives up.
const collectWindowFraction = 4.0 / 5.0

// collectWindow returns how long to wait for the replicas to respond to a scrape. It is a share of the scraper's
// timeout or of the request's time budget, whichever is shorter.
func collectWindow(r *http.Request) time.Duration {
	available := time.Duration(math.MaxInt64)
	if deadline, ok := r.Context().Deadline(); ok {
		available = time.Until(deadline)
	}
	// Prometheus sends its timeout as a decimal
	secs, err := strconv.ParseFloat(r.Header.Get("X-Prometheus-Scrape-Timeout-Seconds"), 64)
	if err == nil && secs > 0 && secs < available.Seconds() {
		available = time.Duration(secs * float64(time.Second))
	}
	return time.Duration(float64(available) * collectWindowFraction)
}

// decodeFamilies reads all the metric families in a replica's metrics response.
// It rejects the response if any of its families cannot be rendered as text.
func decodeFamilies(r io.Reader, format expfmt.Format) (families []*dto.MetricFamily, err error) {
	decoder := expfmt.NewDecoder(r, format)
	for {
		mf := &dto.MetricFamily{}
		err = decoder.Decode(mf)
		if errors.Is(err, io.EOF) {
			return families, nil
		}
		if err != nil {
			return nil, errors.Trace(err)
		}
		if len(mf.GetMetric()) == 0 {
			continue
		}
		_, err = expfmt.MetricFamilyToText(io.Discard, mf)
		if err != nil {
			return nil, errors.Trace(err)
		}
		families = append(families, mf)
	}
}

// mergeFamilies adds a replica's metric families to the merged set, appending their series to the merged family of
// the same name. It returns the names of the families it skipped because their type conflicts with the merged family.
func mergeFamilies(merged map[string]*dto.MetricFamily, families []*dto.MetricFamily) (conflicts []string) {
	for _, mf := range families {
		existing, ok := merged[mf.GetName()]
		if !ok {
			merged[mf.GetName()] = mf
			continue
		}
		if existing.GetType() != mf.GetType() {
			conflicts = append(conflicts, mf.GetName())
			continue
		}
		existing.Metric = append(existing.Metric, mf.Metric...)
	}
	return conflicts
}
