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
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/microbus-io/fabric/httpx"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Option is an alias for trace.SpanStartOption which are options used to create tracing spans.
type Option trace.SpanStartOption

// Server indicates that the span represents the operation of handling a request from a client.
func Server() Option {
	return trace.WithSpanKind(trace.SpanKindServer)
}

// Timestamp sets the time of the event.
func Timestamp(t time.Time) Option {
	return trace.WithTimestamp(t)
}

// Client indicates that the span represents the operation of client making a request to a server.
func Client() Option {
	return trace.WithSpanKind(trace.SpanKindClient)
}

// Producer represents the operation of a producer sending a message to a message broker.
func Producer() Option {
	return trace.WithSpanKind(trace.SpanKindProducer)
}

// Consumer represents the operation of a consumer receiving a message from a message broker.
func Consumer() Option {
	return trace.WithSpanKind(trace.SpanKindConsumer)
}

// Internal indicates that the span represents an internal operation within an application.
func Internal() Option {
	return trace.WithSpanKind(trace.SpanKindInternal)
}

// String tags the span during its creation.
func String(k string, v string) Option {
	return trace.WithAttributes(attribute.String(k, v))
}

// Strings tags the span during its creation.
func Strings(k string, v []string) Option {
	return trace.WithAttributes(attribute.StringSlice(k, v))
}

// Bool tags the span during its creation.
func Bool(k string, v bool) Option {
	return trace.WithAttributes(attribute.Bool(k, v))
}

// Int tags the span during its creation.
func Int(k string, v int) Option {
	return trace.WithAttributes(attribute.Int(k, v))
}

// Float tags the span during its creation.
func Float(k string, v float64) Option {
	return trace.WithAttributes(attribute.Float64(k, v))
}

// Request tags the span during its creation with the request data.
func Request(r *http.Request) Option {
	return trace.WithAttributes(attributesOfRequest(r)...)
}

// attributesOfRequest populates an attribute array from the HTTP request.
func attributesOfRequest(r *http.Request) []attribute.KeyValue {
	// https://opentelemetry.io/docs/specs/semconv/http/http-spans/#http-server
	portInt, _ := strconv.Atoi(httpx.EffectivePort(r.URL))
	// Decoded values may not be valid UTF-8, which the protobuf encoding of OTLP refuses
	attrs := []attribute.KeyValue{
		attribute.String("http.method", r.Method),
		attribute.String("url.scheme", r.URL.Scheme),
		attribute.String("server.address", strings.ToValidUTF8(r.URL.Hostname(), "\uFFFD")),
		attribute.Int("server.port", portInt),
		attribute.String("url.path", strings.ToValidUTF8(r.URL.Path, "\uFFFD")),
	}
	if r.ContentLength > 0 {
		attrs = append(attrs, attribute.Int("http.request.body.size", int(r.ContentLength)))
	}
	// Headers and query arguments are deliberately not recorded, in any deployment:
	// they routinely carry credentials (Authorization, Cookie, tokens in query arguments)
	// that must never reach the log or span exporters.
	return attrs
}

// ClientIP tags the span during its creation with the IP address of the client, and its port number if given, such as
// 192.0.2.1, 192.0.2.1:52345, 2001:db8::1 or [2001:db8::1]:52345.
func ClientIP(ip string) Option {
	return trace.WithAttributes(addressAttributes("client", ip)...)
}

// PeerAddress tags the span during its creation with the IP address and port number of the peer of the network
// connection, such as 192.0.2.1:52345 or [2001:db8::1]:52345.
func PeerAddress(ipPort string) Option {
	return trace.WithAttributes(addressAttributes("network.peer", ipPort)...)
}

// addressAttributes returns the address and port attributes, under the namespace, of an IP address with an optional
// port. The port attribute is left out when there is no port, and both are left out when the address is empty.
func addressAttributes(namespace string, addr string) []attribute.KeyValue {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		// A bare address, possibly an IPv6 one in brackets
		host = strings.TrimSuffix(strings.TrimPrefix(addr, "["), "]")
		portStr = ""
	}
	if host == "" {
		return nil
	}
	attrs := []attribute.KeyValue{attribute.String(namespace+".address", host)}
	port, err := strconv.Atoi(portStr)
	if err == nil && port > 0 {
		attrs = append(attrs, attribute.Int(namespace+".port", port))
	}
	return attrs
}
