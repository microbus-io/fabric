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

package trc

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestTrc_RequestAttributesExcludeHeadersAndQuery(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r, err := http.NewRequest("GET", "https://www.example.com:8443/path/to/it?city=SF&secretKey=hunter2", nil)
	assert.NoError(err)
	r.Header.Set("Authorization", "Bearer eyJhbGciOi.secret.token")
	r.Header.Set("Cookie", "Authorization=eyJhbGciOi.secret.token")
	r.Header.Set("Content-Type", "application/json")

	attrs := attributesOfRequest(r)
	byKey := map[string]string{}
	for _, kv := range attrs {
		byKey[string(kv.Key)] = kv.Value.String()
	}

	// Structural attributes are recorded
	assert.Equal("GET", byKey["http.method"])
	assert.Equal("https", byKey["url.scheme"])
	assert.Equal("www.example.com", byKey["server.address"])
	assert.Equal("/path/to/it", byKey["url.path"])

	// Headers and query arguments must never be recorded, in any deployment:
	// they routinely carry credentials
	for key, value := range byKey {
		assert.False(strings.HasPrefix(key, "http.request.header."), "header attribute %s leaked", key)
		assert.NotEqual("url.query", key)
		assert.NotContains(value, "secret")
		assert.NotContains(value, "hunter2")
	}
}

func TestTrc_RequestAttributesAreValidUTF8(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r, err := http.NewRequest("GET", "https://%FF.example/items/%FF/caf%C3%A9", nil)
	assert.NoError(err)
	values := map[string]string{}
	for _, kv := range attributesOfRequest(r) {
		values[string(kv.Key)] = kv.Value.Emit()
	}
	assert.Equal("\uFFFD.example", values["server.address"])
	assert.Equal("/items/\uFFFD/caf\u00e9", values["url.path"])
}

func TestTrc_AddressAttributes(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	byKey := func(attrs []attribute.KeyValue) map[string]string {
		m := map[string]string{}
		for _, kv := range attrs {
			m[string(kv.Key)] = kv.Value.Emit()
		}
		return m
	}

	assert.Equal(map[string]string{"client.address": "192.0.2.1"}, byKey(addressAttributes("client", "192.0.2.1")))
	assert.Equal(map[string]string{"client.address": "2001:db8::1"}, byKey(addressAttributes("client", "2001:db8::1")))
	assert.Equal(map[string]string{"client.address": "::1"}, byKey(addressAttributes("client", "[::1]")))
	assert.Equal(
		map[string]string{"client.address": "192.0.2.1", "client.port": "52345"},
		byKey(addressAttributes("client", "192.0.2.1:52345")),
	)
	assert.Equal(
		map[string]string{"network.peer.address": "2001:db8::1", "network.peer.port": "443"},
		byKey(addressAttributes("network.peer", "[2001:db8::1]:443")),
	)
	assert.Len(addressAttributes("client", ""), 0)
}

func TestTrc_PeerAddressAndClientIP(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
	_, span := tracer.Start(context.Background(), "request",
		trace.SpanStartOption(PeerAddress("[2001:db8::1]:52345")),
	)
	NewSpan(span).SetClientIP("192.0.2.1")
	span.End()

	attrs := map[string]string{}
	for _, kv := range recorder.Ended()[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value.Emit()
	}
	assert.Equal("2001:db8::1", attrs["network.peer.address"])
	assert.Equal("52345", attrs["network.peer.port"])
	assert.Equal("192.0.2.1", attrs["client.address"])
	_, hasPort := attrs["client.port"]
	assert.False(hasPort)
}
