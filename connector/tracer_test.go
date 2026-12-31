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
	"errors"
	"github.com/microbus-io/fabric/pub"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/fabric/trc"
	"github.com/microbus-io/testarossa"
)

func TestConnector_TraceRequestAttributes(t *testing.T) {
	// No parallel - Setting envars
	env.Push("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "nil")
	defer env.Pop("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")

	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.test.request.attributes.connector")

	var span trc.Span
	beta := New("beta.test.request.attributes.connector")
	beta.Subscribe("Handle",
		func(w http.ResponseWriter, r *http.Request) error {
			span = beta.Span(r.Context())

			// The structural request attributes are attached at span creation
			attributes := spanAttributes(span)
			assert.Equal("GET", attributes["http.method"])
			assert.Equal("https", attributes["url.scheme"])
			assert.Equal("beta.test.request.attributes.connector", attributes["server.address"])
			assert.Equal("443", attributes["server.port"])
			assert.Equal("/handle", attributes["url.path"])

			// Headers and query arguments must never be recorded: they routinely carry credentials
			for k := range attributes {
				assert.False(strings.HasPrefix(k, "http.request.header."), "header attribute %s leaked", k)
				assert.NotEqual("url.query", k)
			}

			assert.Equal(0, spanStatus(span))

			if r.URL.Query().Get("err") != "" {
				return errors.New("oops")
			}
			return nil
		},
		sub.At("GET", "handle"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// A request that returns with an error
	_, err = alpha.GET(ctx, "https://beta.test.request.attributes.connector/handle?err=1")
	if assert.Error(err) {
		// The query argument must not be recorded even on the error path
		attributes := spanAttributes(span)
		assert.Equal("/handle", attributes["url.path"])
		assert.Zero(len(attributes["url.query"]))

		assert.Equal(1, spanStatus(span))
	}

	// A request that returns OK
	_, err = alpha.GET(ctx, "https://beta.test.request.attributes.connector/handle")
	if assert.NoError(err) {
		attributes := spanAttributes(span)
		assert.Equal("/handle", attributes["url.path"])

		assert.Equal(2, spanStatus(span))
	}
}

func TestConnector_GoTracingSpan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	alpha := New("go.tracing.span.connector")
	var topSpan trc.Span
	var goSpan trc.Span
	var wg sync.WaitGroup
	wg.Add(1)
	alpha.SetOnStartup(func(ctx context.Context) error {
		topSpan = alpha.Span(ctx)
		alpha.Go(ctx, func(ctx context.Context) (err error) {
			goSpan = alpha.Span(ctx)
			wg.Done()
			return nil
		})
		return nil
	})

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)

	wg.Wait()
	assert.Equal(topSpan.TraceID(), goSpan.TraceID())
}

// spanAttributes returns the attributes set on the span.
func spanAttributes(s trc.Span) map[string]string {
	m := map[string]string{}
	attributes := reflect.ValueOf(s).FieldByName("internal").Elem().Elem().FieldByName("attributes")
	for i := range attributes.Len() {
		k := attributes.Index(i).FieldByName("Key").String()
		v := attributes.Index(i).FieldByName("Value").FieldByName("stringly").String()
		if v == "" {
			i := attributes.Index(i).FieldByName("Value").FieldByName("numeric").Uint()
			if i != 0 {
				v = strconv.Itoa(int(i))
			}
		}
		if v == "" {
			slice := attributes.Index(i).FieldByName("Value").FieldByName("slice").Elem()
			if slice.Len() == 1 {
				v = slice.Index(0).String()
			}
		}
		m[k] = v
	}
	return m
}

// Status returns the status of the span: 0=unset; 1=error; 2=OK.
func spanStatus(s trc.Span) int {
	status := reflect.ValueOf(s).FieldByName("internal").Elem().Elem().FieldByName("status")
	return int(status.FieldByName("Code").Uint())
}

// TestConnector_ForceTraceLeavesNoSpans checks that the requests that ask the other microservices to export a trace do
// not add spans of their own to it.
func TestConnector_ForceTraceLeavesNoSpans(t *testing.T) {
	// No parallel - Setting envars
	env.Push("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "nil")
	defer env.Pop("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")

	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("force.trace.leaves.no.spans.connector")
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	ended := make(chan string, 16)
	(*con.traceProvider.Load()).RegisterSpanProcessor(&endedSpans{names: ended})

	spanCtx, span := con.StartSpan(ctx, "operation")
	for _, host := range []string{con.Hostname(), "all"} {
		for e := range con.Publish(spanCtx, pub.GET("https://"+host+":888/trace?id="+span.TraceID())) {
			_, err := e.Get()
			assert.NoError(err)
		}
	}
	span.End()
	assert.Equal("operation", <-ended)
	assert.Len(ended, 0)
}

// TestConnector_GoErrorOnSpan checks that the span of a goroutine records the error that it returns.
func TestConnector_GoErrorOnSpan(t *testing.T) {
	// No parallel - Setting envars
	env.Push("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "nil")
	defer env.Pop("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")

	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("go.error.on.span.connector")
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	var failed, succeeded trc.Span
	con.Go(ctx, func(ctx context.Context) (err error) {
		failed = con.Span(ctx)
		return errors.New("oops")
	})
	con.Go(ctx, func(ctx context.Context) (err error) {
		succeeded = con.Span(ctx)
		return nil
	})
	err = con.Shutdown(ctx) // Waits for the goroutines
	assert.NoError(err)
	assert.Equal(1, spanStatus(failed))
	assert.NotEqual(1, spanStatus(succeeded))
}

// endedSpans is a span processor that reports the names of the spans that end.
type endedSpans struct {
	names chan string
}

func (p *endedSpans) OnStart(parent context.Context, s sdktrace.ReadWriteSpan) {}
func (p *endedSpans) OnEnd(s sdktrace.ReadOnlySpan)                            { p.names <- s.Name() }
func (p *endedSpans) Shutdown(ctx context.Context) error                       { return nil }
func (p *endedSpans) ForceFlush(ctx context.Context) error                     { return nil }
