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

package connector

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/microbus-io/testarossa"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type exporter struct {
	Callback func(ctx context.Context, spans []sdktrace.ReadOnlySpan) error
}

func (e *exporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if e.Callback != nil {
		return e.Callback(ctx, spans)
	}
	return nil
}

func (e *exporter) Shutdown(ctx context.Context) error {
	return nil
}

func TestConnector_TracingExport(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := context.Background()

	countExported := 0
	exportedSpans := map[string]bool{}
	ts := newSelectiveProcessor(&exporter{
		Callback: func(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
			countExported += len(spans)
			for _, span := range spans {
				exportedSpans[span.SpanContext().SpanID().String()] = true
			}
			return nil
		},
	}, 16)

	traceProvider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(ts),
	)
	tracer := traceProvider.Tracer("")

	// Nothing traced yet
	assert.Zero(int(ts.insertionPoint.Load()))
	assert.Zero(countExported)
	assert.Zero(len(ts.selected1) + len(ts.selected2))
	assert.Zero(ts.lockCount)

	_, span := tracer.Start(ctx, "1")
	span.End()
	_, span = tracer.Start(ctx, "2")
	span.End()

	subCtx, span := tracer.Start(ctx, "3")
	_, subSpan1 := tracer.Start(subCtx, "3.1")
	assert.Equal(span.SpanContext().TraceID(), subSpan1.SpanContext().TraceID())
	subSpan1.End()

	// The spans should be buffered but not yet exported
	assert.Equal(3, int(ts.insertionPoint.Load()))
	assert.Zero(countExported)
	assert.Zero(ts.lockCount)

	// Select the parent span's trace ID for exporting
	ts.Select(span.SpanContext().TraceID().String())
	ts.ForceFlush(ctx) // Flush the queue
	assert.Equal(1, len(ts.selected1)+len(ts.selected2))

	// The closed subspan should have gotten immediately exported
	assert.Equal(3, int(ts.insertionPoint.Load()))
	assert.Equal(1, countExported)
	assert.True(exportedSpans[subSpan1.SpanContext().SpanID().String()])
	assert.Equal(1, ts.lockCount)

	// Add a second subspan
	_, subSpan2 := tracer.Start(subCtx, "3.2")
	assert.Equal(span.SpanContext().TraceID(), subSpan2.SpanContext().TraceID())
	subSpan2.End()
	ts.ForceFlush(ctx) // Flush the queue

	// The new subspan should have gotten immediately exported and not buffered
	assert.Equal(3, int(ts.insertionPoint.Load()))
	assert.Equal(2, countExported)
	assert.True(exportedSpans[subSpan2.SpanContext().SpanID().String()])
	assert.Equal(2, ts.lockCount)

	span.End()
	ts.ForceFlush(ctx) // Flush the queue

	// The parent span should have gotten immediately exported and not buffered
	assert.Equal(3, int(ts.insertionPoint.Load()))
	assert.Equal(3, countExported)
	assert.True(exportedSpans[span.SpanContext().SpanID().String()])
	assert.Equal(3, ts.lockCount)

	// Select the same trace ID a second time
	ts.Select(span.SpanContext().TraceID().String())
	ts.ForceFlush(ctx) // Flush the queue
	assert.Equal(1, len(ts.selected1)+len(ts.selected2))
	assert.Equal(3, int(ts.insertionPoint.Load()))
	assert.Equal(3, countExported)
	assert.Equal(4, ts.lockCount)
}

func TestConnector_TracingTTLClearMaps(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ts := newSelectiveProcessor(&exporter{}, 16)

	ts.Select("1")
	assert.Equal(1, len(ts.selected1)+len(ts.selected2))
	assert.Equal(1, ts.lockCount)
	ts.Select("2")
	assert.Equal(2, len(ts.selected1)+len(ts.selected2))
	assert.Equal(2, ts.lockCount)
	ts.Select("2")
	assert.Equal(2, len(ts.selected1)+len(ts.selected2))
	assert.Equal(3, ts.lockCount)
	ts.Select("3")
	assert.Equal(3, len(ts.selected1)+len(ts.selected2))
	assert.Equal(4, ts.lockCount)

	// Selection maps should be cleared after TTL
	ts.clockOffset += time.Second * (maxTTLSeconds + 1)
	ts.Select("4")
	assert.Equal(1, len(ts.selected1)+len(ts.selected2))
	assert.Equal(5, ts.lockCount)

	traceProvider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(ts),
	)
	tracer := traceProvider.Tracer("")

	ctx := context.Background()
	_, span := tracer.Start(ctx, "1")
	span.End()

}

func TestConnector_TracingTTLNoLock(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := context.Background()

	ts := newSelectiveProcessor(&exporter{}, 16)

	traceProvider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(ts),
	)
	tracer := traceProvider.Tracer("")

	// First span should not lock because the selector maps are empty
	_, span := tracer.Start(ctx, "A")
	span.End()

	assert.Zero(ts.lockCount)

	// Add a random selection
	ts.Select("123")
	assert.Equal(1, len(ts.selected1)+len(ts.selected2))
	assert.Equal(1, ts.lockCount)

	// Span should lock because there's a valid selector
	_, span = tracer.Start(ctx, "B")
	span.End()
	assert.Equal(2, ts.lockCount)

	_, span = tracer.Start(ctx, "C")
	span.End()
	assert.Equal(3, ts.lockCount)

	// After TTL passed, the selectors should be ignored so there should be no lock
	ts.clockOffset += time.Second * (maxTTLSeconds + 1)
	_, span = tracer.Start(ctx, "D")
	span.End()
	assert.Equal(3, ts.lockCount)
}

func TestConnector_TracingSelectorCapacityRollover(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ts := newSelectiveProcessor(&exporter{}, 16)

	for i := range maxSelected / 2 {
		ts.Select(strconv.Itoa(i))
	}
	assert.Len(ts.selected1, maxSelected/2)

	ts.Select(strconv.Itoa(maxSelected / 2))
	assert.Len(ts.selected1, 1)
	assert.Len(ts.selected2, maxSelected/2)

	for i := 1; i < maxSelected/2; i++ {
		ts.Select(strconv.Itoa(maxSelected/2 + i))
	}
	assert.Len(ts.selected1, maxSelected/2)
	assert.Len(ts.selected2, maxSelected/2)

	ts.Select(strconv.Itoa(maxSelected))
	assert.Len(ts.selected1, 1)
	assert.Len(ts.selected2, maxSelected/2)
}

func TestConnector_TracingBufferCapacityRollover(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := context.Background()

	n := 16
	ts := newSelectiveProcessor(&exporter{}, n)

	traceProvider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(ts),
	)
	tracer := traceProvider.Tracer("")

	// Fill in the buffer
	assert.Zero(ts.insertionPoint.Load())
	for i := range n {
		assert.Equal(uint64(i), ts.insertionPoint.Load())
		assert.Nil(ts.buffer[i].Load())
		_, span := tracer.Start(ctx, "A")
		span.End()
		assert.NotNil(ts.buffer[i].Load())
		assert.Equal(uint64(i+1), ts.insertionPoint.Load())
	}

	// Second pass should overwrite in the buffer
	for i := range n {
		assert.Equal(uint64(n+i), ts.insertionPoint.Load())
		before := ts.buffer[i].Load()
		assert.NotNil(before)
		_, span := tracer.Start(ctx, "A")
		span.End()
		after := ts.buffer[i].Load()
		assert.NotNil(after)
		assert.NotEqual(before, after)
		assert.Equal(uint64(n+i+1), ts.insertionPoint.Load())
	}
}

func TestConnector_TracingConcurrentRollover(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	const capacity, workers, spansPerWorker = 17, 8, 128
	processor := newSelectiveProcessor(&exporter{}, capacity)
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(processor))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	tracer := provider.Tracer("")

	var writers sync.WaitGroup
	for range workers {
		writers.Go(func() {
			for range spansPerWorker {
				_, span := tracer.Start(ctx, "buffered")
				span.End()
			}
		})
	}
	writers.Wait()

	assert.Equal(uint64(workers*spansPerWorker), processor.insertionPoint.Load())
	for i := range processor.buffer {
		assert.NotNil(processor.buffer[i].Load())
	}
}

func BenchmarkConnector_TracingOnEnd(b *testing.B) {
	ctx := context.Background()

	ts := newSelectiveProcessor(&exporter{}, 8192)

	traceProvider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(ts),
	)
	tracer := traceProvider.Tracer("")

	arr := make([]trace.Span, b.N)
	for i := range b.N {
		_, arr[i] = tracer.Start(ctx, "A")
	}

	b.ResetTimer()
	for i := range b.N {
		arr[i].End()
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_TracingOnEnd-10    	 5657827	       277.3 ns/op	     432 B/op	       2 allocs/op
}

func TestConnector_DuplicateSelect(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := context.Background()

	countExported := 0
	exportedSpans := map[string]bool{}
	ts := newSelectiveProcessor(&exporter{
		Callback: func(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
			countExported += len(spans)
			for _, span := range spans {
				exportedSpans[span.SpanContext().SpanID().String()] = true
			}
			return nil
		},
	}, 16)

	traceProvider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(ts),
	)
	tracer := traceProvider.Tracer("")

	// Nothing traced yet
	assert.Zero(int(ts.insertionPoint.Load()))
	assert.Zero(countExported)
	assert.Zero(len(ts.selected1) + len(ts.selected2))
	assert.Zero(ts.lockCount)

	_, span := tracer.Start(ctx, "1")
	span.End()

	ok := ts.Select(span.SpanContext().TraceID().String())
	assert.True(ok)
	assert.Equal(1, len(ts.selected1)+len(ts.selected2))
	assert.Equal(1, ts.lockCount)
	ts.ForceFlush(ctx) // Flush the queue
	assert.Equal(1, countExported)

	ok = ts.Select(span.SpanContext().TraceID().String())
	assert.False(ok)
	assert.Equal(1, len(ts.selected1)+len(ts.selected2))
	assert.Equal(2, ts.lockCount)
	ts.ForceFlush(ctx) // Flush the queue
	assert.Equal(1, countExported)
}

// TestConnector_SelectAgainAfterTTL checks that a trace that is selected again after its selection expired exports the
// spans that were buffered in between.
func TestConnector_SelectAgainAfterTTL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	var exported []string
	ts := newSelectiveProcessor(&exporter{
		Callback: func(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
			for _, span := range spans {
				exported = append(exported, span.Name())
			}
			return nil
		},
	}, 16)
	traceProvider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(ts),
	)
	tracer := traceProvider.Tracer("")

	parentCtx, parent := tracer.Start(ctx, "parent")
	traceID := parent.SpanContext().TraceID().String()
	assert.True(ts.Select(traceID))

	ts.clockOffset += time.Second * (maxTTLSeconds + 1)
	_, child := tracer.Start(parentCtx, "child")
	child.End()
	ts.ForceFlush(ctx)
	assert.Len(exported, 0)

	assert.True(ts.Select(traceID))
	ts.ForceFlush(ctx)
	assert.Equal([]string{"child"}, exported)

	parent.End()
	ts.ForceFlush(ctx)
	assert.Equal([]string{"child", "parent"}, exported)
}
