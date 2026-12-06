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
	"net/netip"
	"testing"

	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestClientIP_Resolve(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	proxies := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/24"),
		netip.MustParsePrefix("203.0.113.7/32"),
		netip.MustParsePrefix("2001:db8:1::/48"),
	}
	resolve := func(remoteAddr string, trusted []netip.Prefix, xff ...string) string {
		r, _ := http.NewRequest("GET", "http://app.example/svc/path", nil)
		r.RemoteAddr = remoteAddr
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		addr := resolveClientIP(r, trusted)
		if !addr.IsValid() {
			return ""
		}
		return addr.String()
	}

	// With no trusted proxies, the client is the peer and X-Forwarded-For is ignored
	assert.Equal("198.51.100.1", resolve("198.51.100.1:52345", nil, "192.0.2.66"))
	assert.Equal("2001:db8::1", resolve("[2001:db8::1]:52345", nil))

	// An untrusted peer is the client, whatever it sends
	assert.Equal("198.51.100.1", resolve("198.51.100.1:52345", proxies, "192.0.2.66"))

	// A trusted peer: the first untrusted address from the right
	assert.Equal("192.0.2.1", resolve("10.0.0.5:4000", proxies, "192.0.2.1"))
	assert.Equal("192.0.2.1", resolve("10.0.0.5:4000", proxies, "192.0.2.1, 203.0.113.7"))
	assert.Equal("192.0.2.1", resolve("10.0.0.5:4000", proxies, "192.0.2.1", "203.0.113.7"))

	// Entries the client padded on the left are ignored, malformed or not
	assert.Equal("192.0.2.1", resolve("10.0.0.5:4000", proxies, "1.1.1.1, 192.0.2.1, 203.0.113.7"))
	assert.Equal("192.0.2.1", resolve("10.0.0.5:4000", proxies, "junk,, 192.0.2.1"))

	// A blank header value adds no entries
	assert.Equal("192.0.2.1", resolve("10.0.0.5:4000", proxies, "192.0.2.1", " "))

	// Ports and brackets in entries, and IPv4 mapped to IPv6
	assert.Equal("192.0.2.1", resolve("10.0.0.5:4000", proxies, "192.0.2.1:52345"))
	assert.Equal("2001:db8::9", resolve("[2001:db8:1::5]:4000", proxies, "[2001:db8::9]:52345"))
	assert.Equal("192.0.2.1", resolve("[::ffff:10.0.0.5]:4000", proxies, "::ffff:192.0.2.1"))

	// Unknown: no header, every entry trusted, or an entry that is not an IP address, is empty, or has a bad port
	assert.Equal("", resolve("10.0.0.5:4000", proxies))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "192.0.2.1,, 203.0.113.7"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "192.0.2.1, 203.0.113.7, "))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "192.0.2.1:abc"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "192.0.2.1:70000"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "[2001:db8::9]:x"))

	// Unknown: unpaired brackets, brackets around IPv4, or an IPv6 zone
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "[2001:db8::9"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "2001:db8::9]"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "[192.0.2.1]"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "fe80::1%en0"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "[fe80::1%en0]:80"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "fe80::1%en0:x"))

	// A link-local peer's zone is dropped
	assert.Equal("fe80::1", resolve("[fe80::1%en0]:52345", proxies))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "10.0.0.9, 203.0.113.7"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "192.0.2.1, unknown"))
	assert.Equal("", resolve("10.0.0.5:4000", proxies, "_hidden"))

	// A peer that is not an IP address
	assert.Equal("", resolve("", proxies))
}

func TestClientIP_SetsHeader(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}
	mw := ClientIP(func() []netip.Prefix { return proxies })
	var seen string
	handler := mw(func(w http.ResponseWriter, r *http.Request) error {
		seen = frame.Of(r).ClientIP()
		return nil
	})

	// A client found through a trusted proxy
	r, _ := http.NewRequest("GET", "http://app.example/svc/path", nil)
	r.RemoteAddr = "10.0.0.5:4000"
	r.Header.Set("X-Forwarded-For", "192.0.2.1")
	err := handler(httpx.NewResponseRecorder(), r)
	assert.NoError(err)
	assert.Equal("192.0.2.1", seen)
	assert.Equal("10.0.0.5:4000", r.RemoteAddr)

	// The peer of a direct request
	r, _ = http.NewRequest("GET", "http://app.example/svc/path", nil)
	r.RemoteAddr = "198.51.100.1:52345"
	err = handler(httpx.NewResponseRecorder(), r)
	assert.NoError(err)
	assert.Equal("198.51.100.1", seen)

	// An unknown client sets nothing
	r, _ = http.NewRequest("GET", "http://app.example/svc/path", nil)
	r.RemoteAddr = "10.0.0.5:4000"
	err = handler(httpx.NewResponseRecorder(), r)
	assert.NoError(err)
	assert.Equal("", seen)
}

func TestClientIP_RecordsSpanAttribute(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}
	attributes := func(remoteAddr string, xff string) map[string]string {
		recorder := tracetest.NewSpanRecorder()
		tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
		ctx, span := tracer.Start(context.Background(), "request")
		r, _ := http.NewRequestWithContext(ctx, "GET", "http://app.example/svc/path", nil)
		r.RemoteAddr = remoteAddr
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		mw := ClientIP(func() []netip.Prefix { return proxies })
		err := mw(func(w http.ResponseWriter, r *http.Request) error { return nil })(httpx.NewResponseRecorder(), r)
		assert.NoError(err)
		span.End()
		attrs := map[string]string{}
		for _, kv := range recorder.Ended()[0].Attributes() {
			attrs[string(kv.Key)] = kv.Value.Emit()
		}
		return attrs
	}

	// The peer of a direct request, with no port
	attrs := attributes("198.51.100.1:52345", "")
	assert.Equal("198.51.100.1", attrs["client.address"])
	_, hasPort := attrs["client.port"]
	assert.False(hasPort)

	// The client behind a trusted proxy
	attrs = attributes("10.0.0.5:4000", "192.0.2.1")
	assert.Equal("192.0.2.1", attrs["client.address"])
	_, hasPort = attrs["client.port"]
	assert.False(hasPort)

	// An unknown client sets nothing
	attrs = attributes("10.0.0.5:4000", "")
	_, hasAddress := attrs["client.address"]
	assert.False(hasAddress)
}
