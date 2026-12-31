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
	"net/url"
	"sync/atomic"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/trc"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	prototrace "go.opentelemetry.io/proto/otlp/trace/v1"
)

var nilSpan = trc.NewSpan(nil)

// initTracer initializes an OpenTelemetry tracer
func (c *Connector) initTracer(ctx context.Context) (err error) {
	// Use the OTLP endpoint
	// https://opentelemetry.io/docs/languages/sdk-configuration/otlp-exporter/
	// https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/
	// https://opentelemetry.io/docs/specs/otel/protocol/exporter/
	var exp *otlptrace.Exporter
	endpoint := resolveOTLPEndpoint("TRACES")
	if endpoint == "nil" {
		// The nil client is used for testing of span creation
		exp, err = otlptrace.New(ctx, &nilTraceClient{})
		if err != nil {
			return errors.Trace(err)
		}
	} else if endpoint != "" {
		var conn *otlpConn
		conn, c.traceOTLPKey, err = acquireOTLPConn("TRACES", endpoint)
		if err != nil {
			return errors.Trace(err)
		}
		if conn.protocol() == "grpc" {
			exp, err = otlptracegrpc.New(ctx,
				otlptracegrpc.WithGRPCConn(conn.grpc),
				otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{Enabled: false}),
			)
		} else {
			exp, err = otlptracehttp.New(ctx,
				otlptracehttp.WithEndpointURL(otlpHTTPSignalURL("TRACES", endpoint)),
				otlptracehttp.WithHTTPClient(conn.http),
				otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
			)
		}
		if err != nil {
			return errors.Trace(err)
		}
	}
	if exp == nil {
		return nil // Disables tracing without overhead
	}

	c.spanExporter = &discardingSpanExporter{SpanExporter: exp}
	var sp sdktrace.SpanProcessor
	switch c.deployment {
	case LOCAL, TESTING, LAB:
		sp = sdktrace.NewBatchSpanProcessor(c.spanExporter)
	default: // PROD
		// Trace only explicitly selected transactions
		c.traceProcessor = newSelectiveProcessor(c.spanExporter, 8192) // Spans buffered per microservice
		sp = c.traceProcessor
	}
	c.spanProcessor = sp
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.ParentBased(newMuffler())),
		sdktrace.WithSpanProcessor(sp),
		sdktrace.WithResource(c.otelResource()),
	)
	c.traceProvider.Store(provider)
	tracer := provider.Tracer("")
	c.tracer.Store(&tracer)
	return nil
}

// termTracer shuts down the OpenTelemetry tracer
func (c *Connector) termTracer(ctx context.Context) (err error) {
	provider := c.traceProvider.Swap(nil)
	c.tracer.Store(nil)
	if provider != nil {
		// Flush pending spans through the exporter before releasing the shared connection. The processor
		// drains its queue on a context of its own, so spans it exports after the provider's shutdown are dropped.
		err = provider.Shutdown(ctx)
		c.spanExporter.discard.Store(true)
		// Stop the processor's worker, which the provider skips when ctx is done
		_ = c.spanProcessor.Shutdown(ctx)
		c.spanProcessor = nil
		c.spanExporter = nil
	}
	releaseOTLPConn(c.traceOTLPKey)
	c.traceOTLPKey = ""
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
StartSpan creates a tracing span and a context containing the newly-created span. If ctx already contains a span, the
new span is its child, otherwise it is a root span. If tracing is not configured, the methods of the returned span do
nothing.

You must end the span with its End method, or it may leak memory or other resources.
*/
func (c *Connector) StartSpan(ctx context.Context, spanName string, opts ...trc.Option) (context.Context, trc.Span) {
	tracer := c.tracer.Load()
	if tracer != nil {
		options := make([]trace.SpanStartOption, len(opts))
		for i := range opts {
			options[i] = opts[i]
		}
		ctx, span := (*tracer).Start(ctx, spanName, options...)
		return ctx, trc.NewSpan(span)
	} else {
		return ctx, nilSpan
	}
}

// Span returns the tracing span stored in the context. If there is none, the methods of the returned span do nothing.
func (c *Connector) Span(ctx context.Context) trc.Span {
	span := trace.SpanFromContext(ctx)
	return trc.NewSpan(span)
}

// TracerProvider returns the OpenTelemetry tracer provider of the microservice, or a no-op provider when tracing is not
// configured. Use it to instrument third-party libraries against the same pipeline and resource as the framework. Call
// it in OnStartup or later, since it returns a no-op provider before the microservice starts up.
func (c *Connector) TracerProvider() trace.TracerProvider {
	provider := c.traceProvider.Load()
	if provider == nil {
		return tracenoop.NewTracerProvider()
	}
	return provider
}

/*
ForceTrace exports the trace that contains the span of ctx, and asks the other microservices to export the spans of it
that they still hold. It has an effect only in the PROD deployment, in which a trace is otherwise exported only on
certain errors, such as when an endpoint fails with a 5xx other than 503. Other deployments export every trace.

The trace can be incomplete. The other microservices are asked on a best effort basis, and each one holds only a limited
number of its recent spans. A span of the trace that ends after the call is normally exported if it ends within about 20
seconds of the last time that its microservice was asked to export any trace. Call ForceTrace as the operation of
interest ends, when most of its spans are still held.
*/
func (c *Connector) ForceTrace(ctx context.Context) {
	if c.traceProcessor != nil {
		traceID := c.Span(ctx).TraceID()
		if traceID != "" {
			if c.traceProcessor.Select(traceID) {
				// Broadcast to all microservices to export all spans belonging to this trace
				c.goLifetime(ctx, func(ctx context.Context) error {
					traceID := c.Span(ctx).TraceID()
					for range c.Publish(ctx, pub.GET("https://all:888/trace?id="+url.QueryEscape(traceID))) {
					}
					return nil
				})
			}
		}
	}
}

type nilTraceClient struct{}

func (nc *nilTraceClient) Start(ctx context.Context) error {
	return nil
}
func (nc *nilTraceClient) Stop(ctx context.Context) error {
	return nil
}
func (nc *nilTraceClient) UploadTraces(ctx context.Context, protoSpans []*prototrace.ResourceSpans) error {
	return nil
}

// discardingSpanExporter passes spans through to its exporter until discard is set, and drops them after that.
type discardingSpanExporter struct {
	sdktrace.SpanExporter
	discard atomic.Bool
}

// ExportSpans exports the spans, or drops them if discard is set.
func (e *discardingSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if e.discard.Load() {
		return nil
	}
	return e.SpanExporter.ExportSpans(ctx, spans)
}
