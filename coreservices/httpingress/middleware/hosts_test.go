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

package middleware

import (
	"context"
	"net/http"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHosts_RefusesDisallowedHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var seen string
	mw := Hosts(func(host string) bool {
		seen = host
		return host == "app.example"
	})
	reached := false
	next := func(w http.ResponseWriter, r *http.Request) error {
		reached = true
		return nil
	}

	r, _ := http.NewRequest("GET", "http://app.example/svc/path", nil)
	r.Host = "app.example"
	err := mw(next)(httpx.NewResponseRecorder(), r)
	assert.NoError(err)
	assert.True(reached)
	assert.Equal("app.example", seen)

	reached = false
	r.Host = "evil.example"
	err = mw(next)(httpx.NewResponseRecorder(), r)
	assert.Error(err)
	assert.False(reached)
	assert.Equal(http.StatusMisdirectedRequest, errors.StatusCode(err))
}

func TestHosts_IgnoresForwardedHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var seen string
	mw := Hosts(func(host string) bool {
		seen = host
		return true
	})
	r, _ := http.NewRequest("GET", "http://internal.example/svc/path", nil)
	r.Host = "internal.example:8080"
	r.Header.Set("X-Forwarded-Host", "app.example")
	err := mw(func(w http.ResponseWriter, r *http.Request) error { return nil })(httpx.NewResponseRecorder(), r)
	assert.NoError(err)
	assert.Equal("internal.example:8080", seen)
}

func TestHosts_RecordsServerAddress(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	serverAddress := func(host string) (address string, recorded bool) {
		recorder := tracetest.NewSpanRecorder()
		tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
		ctx, span := tracer.Start(context.Background(), "request")
		r, _ := http.NewRequestWithContext(ctx, "GET", "http://app.example/svc/path", nil)
		r.Host = host
		mw := Hosts(func(host string) bool { return host != "evil.example" })
		_ = mw(func(w http.ResponseWriter, r *http.Request) error { return nil })(httpx.NewResponseRecorder(), r)
		span.End()
		for _, kv := range recorder.Ended()[0].Attributes() {
			if kv.Key == "server.address" {
				return kv.Value.Emit(), true
			}
		}
		return "", false
	}

	address, recorded := serverAddress("app.example")
	assert.True(recorded)
	assert.Equal("app.example", address)

	// The trailing dot and the port are dropped
	address, _ = serverAddress("app.example.:8080")
	assert.Equal("app.example", address)
	address, _ = serverAddress("[::1]:8080")
	assert.Equal("::1", address)

	// Nothing is recorded for a refused host or an empty one
	_, recorded = serverAddress("evil.example")
	assert.False(recorded)
	_, recorded = serverAddress("")
	assert.False(recorded)
}
