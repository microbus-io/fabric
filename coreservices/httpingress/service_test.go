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

package httpingress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/keystore"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/accesstoken"
	"github.com/microbus-io/fabric/coreservices/bearertoken"
	"github.com/microbus-io/fabric/coreservices/bearertoken/bearertokenapi"
	"github.com/microbus-io/fabric/coreservices/configurator"
	"github.com/microbus-io/fabric/coreservices/control/controlapi"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/coreservices/httpingress/middleware"
	"github.com/microbus-io/fabric/coreservices/metrics/metricsapi"
	"github.com/microbus-io/fabric/env"
)

// Each test listens on ports of its own, from 22000 to 22099, which no other package's tests use. They are below the
// ranges of ephemeral ports (32768 and up on Linux, 49152 and up on macOS), so that no process of the test run can be
// given one of them while the test is not listening on it.

func TestHttpingress_Incoming(t *testing.T) {
	// No t.Parallel: starting a web server
	ctx := t.Context()

	entered := make(chan bool)
	done := make(chan bool)
	callCount := 0
	var request *http.Request
	countActors := 0

	// Initialize the microservice under test
	svc := NewService()
	svc.SetTimeBudget(time.Second * 2)
	svc.SetPorts("22000,22001")
	svc.SetAllowedCredentialedOrigins("https://allowed.origin")
	// Internal :443 is implicit; :5555 is needed by several downstream test services below.
	svc.SetAllowedInternalPorts("5500, 5555")
	svc.Middleware().Append("HelloGoodbye", middleware.OnRoutePrefix("/greeting:5555/", middleware.Group(
		func(next connector.HTTPHandler) connector.HTTPHandler {
			return func(w http.ResponseWriter, r *http.Request) (err error) {
				r.Header.Add("Middleware", "Hello")
				return next(w, r) // No trace
			}
		},
		func(next connector.HTTPHandler) connector.HTTPHandler {
			return func(w http.ResponseWriter, r *http.Request) (err error) {
				err = next(w, r)
				w.Header().Add("Middleware", "Goodbye")
				return err // No trace
			}
		},
	)))
	svc.Middleware().Append("401Redirect", middleware.ErrorPageRedirect(http.StatusUnauthorized, "/login-page"))

	// Initialize the testers
	tester := connector.New("tester.client")
	client := metricsapi.NewClient(tester)
	_ = client
	httpClient := http.Client{Timeout: time.Second * 4}

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
		connector.New("ports").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("request.memory.limit").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					b, _ := io.ReadAll(r.Body)
					w.Write(b)
					return nil
				},
				sub.At("POST", "ok"),
				sub.Web(),
			)
			c.Subscribe("Hold",
				func(w http.ResponseWriter, r *http.Request) error {
					entered <- true
					<-done
					w.Write([]byte("done"))
					return nil
				},
				sub.At("POST", "hold"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("compression").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Header().Set("Content-Type", "text/plain")
					w.Write(bytes.Repeat([]byte("Hello123"), 1024)) // 8KB
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("port.mapping").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok443",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "ok443"),
				sub.Web(),
			)
			c.Subscribe("Ok555",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", ":5555/ok555"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("forwarded.headers").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					var sb strings.Builder
					headers := []string{
						"X-Forwarded-Host", "X-Forwarded-Prefix", "X-Forwarded-Proto", "X-Forwarded-For",
						"X-Forwarded-Path", "Forwarded", "X-Real-Ip", frame.HeaderClientIP,
					}
					for _, h := range headers {
						if r.Header.Get(h) != "" {
							sb.WriteString(h)
							sb.WriteString(": ")
							sb.WriteString(r.Header.Get(h))
							sb.WriteString("\n")
						}
					}
					fmt.Fprintf(&sb, "Host: %s\nURL: %s\n", r.Host, r.URL)
					w.Write([]byte(sb.String()))
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("root").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Root",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("Root"))
					return nil
				},
				sub.At("GET", "/"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("cors").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					callCount++
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("parse.form").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					err := r.ParseForm()
					if err != nil {
						return errors.Trace(err)
					}
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("POST", "ok"),
				sub.Web(),
			)
			c.Subscribe("More",
				func(w http.ResponseWriter, r *http.Request) error {
					r.Body = http.MaxBytesReader(w, r.Body, 12*1024*1024)
					err := r.ParseForm()
					if err != nil {
						return errors.Trace(err)
					}
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("POST", "more"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("internal.headers").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					request = r
					w.Header().Set(frame.HeaderPrefix+"In-Response", "STOP")
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", ":5555/ok"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("greeting").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok555",
				func(w http.ResponseWriter, r *http.Request) error {
					request = r
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", ":5555/ok"),
				sub.Web(),
			)
			c.Subscribe("Ok5500",
				func(w http.ResponseWriter, r *http.Request) error {
					request = r
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", ":5500/ok"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("blocked.paths").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("AdminPhp",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "admin.php"),
				sub.Web(),
			)
			c.Subscribe("AdminPpp",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "admin.ppp"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("no.cache").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("auth.token.entry").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					var actor struct {
						Issuer string `json:"iss"`
					}
					_, _ = frame.Of(r).ParseActor(&actor)
					if actor.Issuer != "" {
						countActors++
					}
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("authorization").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Protected",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("Access Granted"))
					return nil
				},
				sub.At("GET", "protected"),
				sub.Web(),
				sub.RequiredClaims("role=='major'"),
			)
			c.Subscribe("LoginPage",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("Login"))
					return nil
				},
				sub.At("GET", "//login-page"),
				sub.Web(),
			)
			return nil
		}),
		connector.New("multi.value.headers").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					request = r
					w.Header()["Multi-Value"] = []string{
						"Return 1",
						"Return 2",
					}
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	t.Run("ports", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := httpClient.Get("http://localhost:22000/ports/ok")
		if assert.NoError(err) {
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal("ok", string(b))
			}
		}
		res, err = httpClient.Get("http://localhost:22001/ports/ok")
		if assert.NoError(err) {
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal("ok", string(b))
			}
		}
	})

	t.Run("uri_too_long", func(t *testing.T) {
		assert := testarossa.For(t)

		// The hostname and path map to a NATS subject, capped at 1024 by the connector
		res, err := httpClient.Get("http://localhost:22000/ports/" + strings.Repeat("x", 1100))
		if assert.NoError(err) {
			assert.Equal(http.StatusRequestURITooLong, res.StatusCode)
		}
	})

	t.Run("private_trust_root_and_control_ports_blocked", func(t *testing.T) {
		assert := testarossa.For(t)

		// Ports :127 (private), :666 (trust-root) and :888 (control plane) are unconditionally
		// blocked at the ingress.
		// Even if a service registered an endpoint on these ports, the ingress
		// must return 404 before routing.
		for _, blocked := range []int{127, 666, 888} {
			url := fmt.Sprintf("http://localhost:22000/ports:%d/ok", blocked)
			res, err := httpClient.Get(url)
			if assert.NoError(err) {
				assert.Equal(http.StatusNotFound, res.StatusCode, "port :%d should be blocked at ingress", blocked)
			}
		}
	})

	t.Run("request_memory_limit", func(t *testing.T) {
		assert := testarossa.For(t)

		origLimit := svc.RequestMemoryLimit()
		svc.SetRequestMemoryLimit(1) // 1MB
		defer svc.SetRequestMemoryLimit(origLimit)

		// Small request at 12.5% of capacity
		payload := utils.RandomIdentifier(svc.RequestMemoryLimit() * 1024 * 1024 / 8)
		res, err := httpClient.Post("http://localhost:22000/request.memory.limit/ok", "text/plain", strings.NewReader(payload))
		if assert.NoError(err) {
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal(payload, string(b))
			}
		}

		// Big request at 30% of capacity
		payload = utils.RandomIdentifier(svc.RequestMemoryLimit() * 1024 * 1024 * 30 / 100)
		res, err = httpClient.Post("http://localhost:22000/request.memory.limit/ok", "text/plain", strings.NewReader(payload))
		if assert.NoError(err) {
			assert.Equal(http.StatusRequestEntityTooLarge, res.StatusCode)
		}

		// Two small requests that together are over 25% of capacity
		payload = utils.RandomIdentifier(svc.RequestMemoryLimit() * 1024 * 1024 / 6)
		returned := make(chan bool)
		go func() {
			res, err = httpClient.Post("http://localhost:22000/request.memory.limit/hold", "text/plain", strings.NewReader(payload))
			returned <- true
		}()
		<-entered
		res, err = httpClient.Post("http://localhost:22000/request.memory.limit/ok", "text/plain", strings.NewReader(payload))
		if assert.NoError(err) {
			assert.Equal(http.StatusRequestEntityTooLarge, res.StatusCode)
		}
		done <- true
		<-returned
		if assert.NoError(err) {
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal("done", string(b))
			}
		}

		// The memory is released once the requests are done
		payload = utils.RandomIdentifier(svc.RequestMemoryLimit() * 1024 * 1024 * 22 / 100)
		res, err = httpClient.Post("http://localhost:22000/request.memory.limit/ok", "text/plain", strings.NewReader(payload))
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
		}
	})

	t.Run("compression", func(t *testing.T) {
		assert := testarossa.For(t)

		req, err := http.NewRequest("GET", "http://localhost:22000/compression/ok", nil)
		assert.NoError(err)
		req.Header.Set("Accept-Encoding", "gzip")
		res, err := httpClient.Do(req)
		if assert.NoError(err) {
			assert.Equal("gzip", res.Header.Get("Content-Encoding"))
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.True(len(b) < 8*1024)
			}
			assert.Equal(strconv.Itoa(len(b)), res.Header.Get("Content-Length"))
		}
	})

	t.Run("internal_ports_firewall", func(t *testing.T) {
		assert := testarossa.For(t)

		// :443 is the implicit default; the path with no port goes there.
		res, err := httpClient.Get("http://localhost:22000/port.mapping/ok443")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
		}
		// :5555 is in AllowedInternalPorts and routes without rewriting.
		res, err = httpClient.Get("http://localhost:22000/port.mapping:5555/ok555")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
		}
		// :5555 is allowed but the requested handler does not exist there.
		res, err = httpClient.Get("http://localhost:22000/port.mapping:5555/ok443")
		if assert.NoError(err) {
			assert.Equal(http.StatusNotFound, res.StatusCode)
		}

		// Same behavior via the second external listener; no port rewriting happens here either.
		res, err = httpClient.Get("http://localhost:22001/port.mapping/ok443")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
		}
		res, err = httpClient.Get("http://localhost:22001/port.mapping:5555/ok555")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
		}
		res, err = httpClient.Get("http://localhost:22001/port.mapping:5555/ok443")
		if assert.NoError(err) {
			assert.Equal(http.StatusNotFound, res.StatusCode)
		}

		// A port not in AllowedInternalPorts is rejected by the firewall with a 404.
		res, err = httpClient.Get("http://localhost:22000/port.mapping:556/ok555")
		if assert.NoError(err) {
			assert.Equal(http.StatusNotFound, res.StatusCode)
		}
	})

	t.Run("forwarded_headers", func(t *testing.T) {
		assert := testarossa.For(t)

		get := func(path string, headers ...string) string {
			req, err := http.NewRequest("GET", "http://localhost:22000"+path, nil)
			if !assert.NoError(err) {
				return ""
			}
			for i := 0; i+1 < len(headers); i += 2 {
				req.Header.Set(headers[i], headers[i+1])
			}
			res, err := httpClient.Do(req)
			if !assert.NoError(err) {
				return ""
			}
			b, err := io.ReadAll(res.Body)
			assert.NoError(err)
			return string(b)
		}

		// The forwarding headers do not reach the microservice, and the client is the peer, replacing any client IP
		// the client claimed
		body := get("/forwarded.headers/ok",
			"X-Forwarded-Host", "www.spoofed.example",
			"X-Forwarded-Prefix", "/app",
			"X-Forwarded-For", "1.2.3.4",
			"X-Forwarded-Proto", "https",
			"Forwarded", "for=1.2.3.4",
			"X-Real-IP", "1.2.3.4",
			frame.HeaderClientIP, "1.2.3.4",
		)
		assert.NotContains(body, "X-Forwarded-")
		assert.NotContains(body, "Forwarded:")
		assert.NotContains(body, "X-Real-Ip:")
		assert.NotContains(body, "1.2.3.4")
		assert.True(
			strings.Contains(body, frame.HeaderClientIP+": 127.0.0.1\n") ||
				strings.Contains(body, frame.HeaderClientIP+": ::1\n"),
			body,
		)
		assert.Contains(body, "Host: forwarded.headers\n")
		assert.Contains(body, "URL: https://forwarded.headers/ok\n")

		// The default internal port is left out of the internal host and URL when the external path names it
		body = get("/forwarded.headers:443/ok")
		assert.Contains(body, "Host: forwarded.headers\n")
		assert.Contains(body, "URL: https://forwarded.headers/ok\n")
	})

	t.Run("root", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := httpClient.Get("http://localhost:22000/")
		if assert.NoError(err) && assert.Expect(res.StatusCode, http.StatusOK) {
			body, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Expect(body, []byte("Root"))
			}
		}
	})

	t.Run("cors", func(t *testing.T) {
		assert := testarossa.For(t)

		// Request with no origin header
		count := callCount
		req, err := http.NewRequest("GET", "http://localhost:22000/cors/ok", nil)
		assert.NoError(err)
		res, err := httpClient.Do(req)
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
			assert.Equal(count+1, callCount)
		}

		// Request with disallowed origin header
		count = callCount
		req, err = http.NewRequest("GET", "http://localhost:22000/cors/ok", nil)
		assert.NoError(err)
		req.Header.Set("Origin", "https://disallowed.origin")
		res, err = httpClient.Do(req)
		if assert.NoError(err) {
			assert.Equal(http.StatusForbidden, res.StatusCode)
			assert.Equal(count, callCount)
		}

		// Request with allowed origin header
		count = callCount
		req, err = http.NewRequest("GET", "http://localhost:22000/cors/ok", nil)
		assert.NoError(err)
		req.Header.Set("Origin", "https://allowed.origin")
		res, err = httpClient.Do(req)
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
			assert.Equal("https://allowed.origin", res.Header.Get("Access-Control-Allow-Origin"))
			assert.Equal(count+1, callCount)
		}

		// Preflight request with allowed origin header
		count = callCount
		req, err = http.NewRequest("OPTIONS", "http://localhost:22000/cors/ok", nil)
		assert.NoError(err)
		req.Header.Set("Origin", "https://allowed.origin")
		req.Header.Set("Access-Control-Request-Method", "GET")
		res, err = httpClient.Do(req)
		if assert.NoError(err) {
			assert.Equal(http.StatusNoContent, res.StatusCode)
			assert.Equal(count, callCount)
		}
	})

	t.Run("parse_form", func(t *testing.T) {
		assert := testarossa.For(t)

		// Under 10MB
		var buf bytes.Buffer
		buf.WriteString("x=")
		buf.WriteString(utils.RandomIdentifier(9 * 1024 * 1024))
		res, err := httpClient.Post("http://localhost:22000/parse.form/ok", "application/x-www-form-urlencoded", bytes.NewReader(buf.Bytes()))
		if assert.NoError(err) {
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal("ok", string(b))
			}
		}

		// Go sets a 10MB limit on forms by default
		// https://go.dev/src/net/http/request.go#L1258
		buf.WriteString(utils.RandomIdentifier(2 * 1024 * 1024)) // Now 11MB
		res, err = httpClient.Post("http://localhost:22000/parse.form/ok", "application/x-www-form-urlencoded", bytes.NewReader(buf.Bytes()))
		if assert.NoError(err) {
			assert.Equal(http.StatusRequestEntityTooLarge, res.StatusCode)
		}

		// MaxBytesReader can be used to extend the limit
		res, err = httpClient.Post("http://localhost:22000/parse.form/more", "application/x-www-form-urlencoded", bytes.NewReader(buf.Bytes()))
		if assert.NoError(err) {
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal("ok", string(b))
			}
		}

		// Going above the MaxBytesReader limit
		buf.WriteString(utils.RandomIdentifier(2 * 1024 * 1024)) // Now 13MB
		res, err = httpClient.Post("http://localhost:22000/parse.form/more", "application/x-www-form-urlencoded", bytes.NewReader(buf.Bytes()))
		if assert.NoError(err) {
			assert.Equal(http.StatusRequestEntityTooLarge, res.StatusCode)
		}
	})

	t.Run("block_internal_headers", func(t *testing.T) {
		assert := testarossa.For(t)

		req, err := http.NewRequest("GET", "http://localhost:22000/internal.headers:5555/ok", nil)
		assert.NoError(err)
		req.Header.Set(frame.HeaderPrefix+"In-Request", "STOP")
		req.Header.Set(strings.ToUpper(frame.HeaderPrefix)+"In-Request-Upper", "STOP")
		res, err := httpClient.Do(req)
		if assert.NoError(err) {
			// No Microbus headers should be accepted from client
			assert.Equal("", request.Header.Get(frame.HeaderPrefix+"In-Request"))
			assert.Equal("", request.Header.Get(strings.ToUpper(frame.HeaderPrefix+"In-Request-Upper")))
			// Microbus headers generated internally should pass through the middleware chain
			assert.Equal(Hostname, frame.Of(request).FromHost())

			// No Microbus headers should leak outside
			assert.Equal("", res.Header.Get(frame.HeaderPrefix+"In-Response"))
			assert.Equal("", res.Header.Get(strings.ToUpper(frame.HeaderPrefix+"In-Request-Upper")))
			for h := range res.Header {
				assert.False(strings.HasPrefix(h, frame.HeaderPrefix))
			}
		}
	})

	t.Run("on_route", func(t *testing.T) {
		assert := testarossa.For(t)

		req, err := http.NewRequest("GET", "http://localhost:22000/greeting:5555/ok", nil)
		assert.NoError(err)
		req.Header.Set("Authorization", "Bearer 123456")
		res, err := httpClient.Do(req)
		if assert.NoError(err) {
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal("ok", string(b))
				// Headers should pass through
				assert.Equal("Bearer 123456", request.Header.Get("Authorization"))
				// Middleware added a request header
				assert.Equal("Hello", request.Header.Get("Middleware"))
				// Middleware added a response header
				assert.Equal("Goodbye", res.Header.Get("Middleware"))
			}
		}

		req, err = http.NewRequest("GET", "http://localhost:22000/greeting:5500/ok", nil)
		assert.NoError(err)
		req.Header.Set("Authorization", "Bearer 123456")
		res, err = httpClient.Do(req)
		if assert.NoError(err) {
			b, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.Equal("ok", string(b))
				// Headers should pass through
				assert.Equal("Bearer 123456", request.Header.Get("Authorization"))
				// Middleware did not run on this route
				assert.Equal("", request.Header.Get("Middleware"))
				assert.Equal("", res.Header.Get("Middleware"))
			}
		}
	})

	t.Run("blocked_paths", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := httpClient.Get("http://localhost:22000/blocked.paths/admin.php")
		if assert.NoError(err) {
			assert.Equal(http.StatusNotFound, res.StatusCode)
		}
		res, err = httpClient.Get("http://localhost:22000/blocked.paths/admin.ppp")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
		}
	})

	t.Run("default_fav_icon", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := httpClient.Get("http://localhost:22000/favicon.ico")
		if assert.NoError(err) {
			assert.Equal(http.StatusOK, res.StatusCode)
			assert.Equal("image/x-icon", res.Header.Get("Content-Type"))
			icon, err := io.ReadAll(res.Body)
			if assert.NoError(err) {
				assert.NotZero(len(icon))
			}
		}
	})

	t.Run("no_cache_response_headers", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := httpClient.Get("http://localhost:22000/no.cache/ok")
		if assert.NoError(err) {
			assert.Contains(res.Header.Get("Cache-Control"), "no-cache")
			assert.Contains(res.Header.Get("Cache-Control"), "no-store")
			assert.Contains(res.Header.Get("Cache-Control"), "max-age=0")
		}
	})

	t.Run("auth_token_entry", func(t *testing.T) {
		assert := testarossa.For(t)

		now := time.Now().Truncate(time.Second)

		req, err := http.NewRequest("GET", "http://localhost:22000/auth.token.entry/ok", nil)
		assert.NoError(err)

		// No token
		_, err = httpClient.Do(req)
		assert.NoError(err)
		assert.Equal(0, countActors)

		// Token by unknown issuer
		jwtToken := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"iss": "my.issuer",
			"iat": now.Unix(),
			"exp": now.Add(time.Hour).Unix(),
		})
		signedJWT, err := jwtToken.SignedString([]byte("some-key"))
		assert.NoError(err)
		req.Header.Set("Authorization", "Bearer "+signedJWT)

		_, err = httpClient.Do(req)
		assert.NoError(err)
		assert.Equal(0, countActors)

		// Attempt to impersonate issuer (wrong key, no kid)
		jwtToken = jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"iss": "https://" + bearertokenapi.Hostname,
			"iat": now.Unix(),
			"exp": now.Add(time.Hour).Unix(),
		})
		signedJWT, err = jwtToken.SignedString([]byte("wrong-key"))
		assert.NoError(err)
		req.Header.Set("Authorization", "Bearer "+signedJWT)

		res, err := httpClient.Do(req)
		if assert.NoError(err) {
			assert.Equal(http.StatusUnauthorized, res.StatusCode)
			assert.Equal(`Bearer error="invalid_token"`, res.Header.Get("WWW-Authenticate"))
		}
		assert.Equal(0, countActors)

		// Do not accept incoming Microbus-Actor header
		req.Header.Del("Authorization")
		req.Header.Set(frame.HeaderActor, `{"iss":"https://`+bearertokenapi.Hostname+`"}`)

		_, err = httpClient.Do(req)
		assert.NoError(err)
		assert.Equal(0, countActors)

		// Valid as Authorization Bearer header
		signedJWT, err = bearertokenapi.NewClient(tester).Mint(ctx, nil)
		assert.NoError(err)
		req.Header.Del(frame.HeaderActor)
		req.Header.Set("Authorization", "Bearer "+signedJWT)

		_, err = httpClient.Do(req)
		assert.NoError(err)
		assert.Equal(1, countActors)

		// Also in Authorization cookie
		req.Header.Del("Authorization")
		req.AddCookie(&http.Cookie{
			Name:     "Authorization",
			Value:    signedJWT,
			MaxAge:   60,
			HttpOnly: true,
			Secure:   false,
			Path:     "/",
		})

		_, err = httpClient.Do(req)
		assert.NoError(err)
		assert.Equal(2, countActors)
	})

	t.Run("authorization", func(t *testing.T) {
		assert := testarossa.For(t)

		req, err := http.NewRequest("GET", "http://localhost:22000/authorization/protected", nil)
		assert.NoError(err)

		// Request not originating from a browser should be denied
		res, err := httpClient.Do(req)
		if assert.NoError(err) {
			assert.Equal(http.StatusUnauthorized, res.StatusCode)
		}

		// Request origination from a browser should be redirected to the login page
		req.Header.Set("User-Agent", "Mozilla/5.0")
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		req.Header.Set("Sec-Fetch-Dest", "document")
		res, err = httpClient.Do(req)
		if assert.NoError(err) {
			body, _ := io.ReadAll(res.Body)
			assert.Equal("Login", string(body))
		}

		// Request with insufficient auth token should be rejected
		signedToken, err := bearertokenapi.NewClient(tester).Mint(ctx, map[string]any{
			"role": "minor",
		})
		assert.NoError(err)
		req.AddCookie(&http.Cookie{
			Name:     "Authorization",
			Value:    signedToken,
			MaxAge:   60,
			HttpOnly: true,
			Secure:   false,
			Path:     "/",
		})
		assert.Len(req.Cookies(), 1)
		res, err = httpClient.Do(req)
		if assert.NoError(err) {
			assert.Equal(http.StatusForbidden, res.StatusCode)
		}

		// Request with valid auth token should be served
		signedToken, err = bearertokenapi.NewClient(tester).Mint(ctx, map[string]any{
			"role": "major",
		})
		assert.NoError(err)
		req.Header.Del("Cookie")
		req.AddCookie(&http.Cookie{
			Name:     "Authorization",
			Value:    signedToken,
			MaxAge:   60,
			HttpOnly: true,
			Secure:   false,
			Path:     "/",
		})
		assert.Len(req.Cookies(), 1)
		res, err = httpClient.Do(req)
		if assert.NoError(err) {
			body, _ := io.ReadAll(res.Body)
			assert.Equal("Access Granted", string(body))
		}
	})

	t.Run("multi_value_headers", func(t *testing.T) {
		assert := testarossa.For(t)

		req, err := http.NewRequest("GET", "http://localhost:22000/multi.value.headers/ok", nil)
		assert.NoError(err)
		req.Header["Multi-Value"] = []string{
			"Send 1",
			"Send 2",
			"Send 3",
		}
		res, err := httpClient.Do(req)
		if assert.NoError(err) {
			if assert.Len(request.Header["Multi-Value"], 3) {
				assert.Equal("Send 1", request.Header["Multi-Value"][0])
				assert.Equal("Send 2", request.Header["Multi-Value"][1])
				assert.Equal("Send 3", request.Header["Multi-Value"][2])
			}
			if assert.Len(res.Header["Multi-Value"], 2) {
				assert.Equal("Return 1", res.Header["Multi-Value"][0])
				assert.Equal("Return 2", res.Header["Multi-Value"][1])
			}
		}
	})
}

func TestHttpingress_ResolveInternalURL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// The port in the path is kept as it is. Whether it is allowed is decided by isInternalPortAllowed.
	testCases := []string{
		"https://proxy:8080/service:5555/path?arg=val",
		"https://service:5555/path?arg=val",

		"https://proxy:8080/service:443/path",
		"https://service/path",

		"https://proxy:8080/service:80/path",
		"https://service:80/path",

		"https://proxy:8080/service/path",
		"https://service/path",

		"http://proxy:8080/service:5555/path",
		"https://service:5555/path",

		"https://proxy:443/service:5555/path",
		"https://service:5555/path",

		"https://proxy:443/service:443/path",
		"https://service/path",

		"https://proxy:443/service/path",
		"https://service/path",

		"https://proxy:80/service/path",
		"https://service/path",
	}
	for i := 0; i < len(testCases); i += 2 {
		x, err := url.Parse(testCases[i])
		assert.NoError(err)
		u, err := url.Parse(testCases[i+1])
		assert.NoError(err)
		ru, err := resolveInternalURL(x)
		assert.NoError(err)
		assert.Equal(u, ru)
	}
}

func TestHTTPIngress_OnChangedPorts(t *testing.T) { // MARKER: Ports
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22014") // Avoid contention on the default port with parallel tests

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		connector.New("reload.ports").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	// Each request dials anew, so it reaches whichever server listens on the port at the time
	httpClient := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	serves := func(port int) bool {
		res, err := httpClient.Get(fmt.Sprintf("http://localhost:%d/reload.ports/ok", port))
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == http.StatusOK
	}
	serverOn := func(port int) *http.Server {
		svc.mux.Lock()
		defer svc.mux.Unlock()
		if l := svc.listeners[port]; l != nil {
			return l.server
		}
		return nil
	}

	t.Run("add_and_remove_ports", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetPorts("22014, 22031")
		assert.NoError(err)
		assert.True(serves(22014))
		assert.True(serves(22031))

		err = svc.SetPorts("22031")
		assert.NoError(err)
		assert.False(serves(22014))
		assert.True(serves(22031))
	})

	t.Run("unchanged_port_keeps_its_server", func(t *testing.T) {
		assert := testarossa.For(t)

		before := serverOn(22031)
		err := svc.SetPorts("22031, 22032")
		assert.NoError(err)
		assert.True(before != nil && before == serverOn(22031))
		assert.True(serves(22032))
	})

	t.Run("invalid_value_is_rejected", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetPorts("22031")
		assert.NoError(err)
		for _, value := range []httpingressapi.PortsStr{"22031, 99999", "22031, 22031", "040931"} {
			err = svc.SetPorts(value)
			assert.Error(err, string(value))
		}
		assert.Equal("22031", svc.Ports().String())
		assert.True(serves(22031))
		assert.False(serves(22032))
	})

	t.Run("busy_port_does_not_block_the_others", func(t *testing.T) {
		assert := testarossa.For(t)

		blocker, err := net.Listen("tcp", ":22033")
		if !assert.NoError(err) {
			return
		}
		err = svc.SetPorts("22032, 22033")
		if assert.Error(err) {
			assert.Contains(err.Error(), "22033")
		}
		assert.True(serves(22032))
		assert.False(serves(22031))
		assert.Nil(serverOn(22033))

		// The port is retried in the background once it is free
		blocker.Close()
		bound := false
		for deadline := time.Now().Add(10 * time.Second); !bound && time.Now().Before(deadline); {
			bound = serverOn(22033) != nil
			if !bound {
				time.Sleep(50 * time.Millisecond)
			}
		}
		assert.True(bound)
		assert.True(serves(22033))
		assert.True(serves(22032))
	})
}

func TestHTTPIngress_ConfigValidation(t *testing.T) { // MARKER: AllowedOrigins, PortMappings
	t.Parallel()
	ctx := t.Context()

	// Each config's named type rejects an invalid value with a message that names the problem
	invalid := []struct {
		name    string
		set     func(svc *Service) error
		message string
	}{
		{"AllowedOrigins", func(svc *Service) error { return svc.SetAllowedOrigins("https://app.example") }, "AllowedOrigins has been split"},
		{"PortMappings", func(svc *Service) error { return svc.SetPortMappings("8080:443") }, "PortMappings has been removed"},
		{"AllowedCredentialedOrigins", func(svc *Service) error { return svc.SetAllowedCredentialedOrigins("https://a.example, *") }, "wildcard origin cannot be credentialed"},
		{"AllowedInternalPorts", func(svc *Service) error { return svc.SetAllowedInternalPorts("80") }, "out of range [1024,65535]"},
		{"Ports", func(svc *Service) error { return svc.SetPorts("80 tls") }, "port 80 cannot be TLS"},
	}

	// Set before startup, the value fails the startup
	for _, tc := range invalid {
		t.Run("startup_"+tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			svc := NewService()
			svc.SetPorts("22064")
			err := tc.set(svc)
			if assert.Error(err) {
				assert.Contains(err.Error(), tc.message)
			}
			err = svc.Startup(ctx)
			if assert.Error(err) {
				assert.Contains(err.Error(), tc.message)
				return
			}
			svc.Shutdown(ctx)
		})
	}

	// Set while running, the value is rejected and the current one kept
	svc := NewService()
	svc.SetPorts("22065") // Avoid contention on the default port with parallel tests
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)
	for _, tc := range invalid {
		t.Run("running_"+tc.name, func(t *testing.T) {
			assert := testarossa.For(t)
			err := tc.set(svc)
			if assert.Error(err) {
				assert.Contains(err.Error(), tc.message)
			}
		})
	}
	assert := testarossa.For(t)
	assert.Expect(
		svc.AllowedOrigins().String(), "",
		svc.PortMappings().String(), "",
		svc.AllowedCredentialedOrigins().String(), "",
		svc.AllowedInternalPorts().String(), "",
		svc.Ports().String(), "22065",
	)
}

func TestHTTPIngress_OnChangedAllowedInternalPorts(t *testing.T) { // MARKER: AllowedInternalPorts
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22016") // Avoid contention on the default port with parallel tests

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	t.Run("ports_and_ranges_allowed", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedInternalPorts("1234, 10000-10002")
		assert.NoError(err)
		assert.True(svc.isInternalPortAllowed(443))
		assert.True(svc.isInternalPortAllowed(1234))
		assert.True(svc.isInternalPortAllowed(10000))
		assert.True(svc.isInternalPortAllowed(10002))
		assert.False(svc.isInternalPortAllowed(1235))
		assert.False(svc.isInternalPortAllowed(10003))
		assert.False(svc.isInternalPortAllowed(127))
		assert.False(svc.isInternalPortAllowed(666))
		assert.False(svc.isInternalPortAllowed(888))
	})

	t.Run("change_while_serving", func(t *testing.T) {
		assert := testarossa.For(t)

		// Run with -race to detect unsynchronized access
		var wg sync.WaitGroup
		wg.Go(func() {
			for i := range 200 {
				svc.SetAllowedInternalPorts(httpingressapi.AllowedInternalPortsStr(strconv.Itoa(2000 + i%2)))
			}
		})
		wg.Go(func() {
			for range 2000 {
				svc.isInternalPortAllowed(2000)
			}
		})
		wg.Wait()
		assert.True(svc.isInternalPortAllowed(2001))
		assert.False(svc.isInternalPortAllowed(2000))
	})
}

// TestHTTPIngress_Deployment verifies what differs by the deployment: which internal ports are reachable, and whether errors
// are redacted.
func TestHTTPIngress_Deployment(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, deployment := range []string{connector.LOCAL, connector.TESTING, connector.LAB, connector.PROD} {
		svc := NewService()
		err := svc.SetDeployment(deployment)
		assert.NoError(err)
		assert.True(svc.isInternalPortAllowed(443), deployment)
		assert.Equal(deployment == connector.LOCAL, svc.isInternalPortAllowed(444), deployment)
		assert.False(svc.isInternalPortAllowed(127), deployment)
		assert.False(svc.isInternalPortAllowed(666), deployment)
		assert.False(svc.isInternalPortAllowed(888), deployment)
		assert.Equal(deployment == connector.LAB || deployment == connector.PROD, svc.redactErrors(), deployment)
	}
}

// TestHTTPIngress_SecureRedirectNeedsTLS verifies that port 80 redirects to port 443 only if that serves TLS, and not if it
// is behind a proxy that decrypts.
func TestHTTPIngress_SecureRedirectNeedsTLS(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for ports, secure := range map[httpingressapi.PortsStr]bool{
		"443":     false,
		"443 tls": true,
	} {
		svc := NewService()
		err := svc.SetPorts(ports)
		assert.NoError(err)
		// A listener that is already as the config has it is left alone, so that the test does not listen on port 443
		svc.listeners = map[int]*httpListener{
			443: {
				spec: listenerSpec{
					port:              443,
					tls:               secure,
					readHeaderTimeout: svc.ReadHeaderTimeout(),
					readTimeout:       svc.ReadTimeout(),
					writeTimeout:      svc.WriteTimeout(),
				},
			},
		}
		err = svc.applyHTTPServers(t.Context())
		assert.NoError(err)
		assert.Equal(secure, svc.secure443.Load(), string(ports))
	}
}

func TestHTTPIngress_OnChangedReadTimeout(t *testing.T) { // MARKER: ReadTimeout
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22017") // Avoid contention on the default port with parallel tests

	entered := make(chan bool)
	release := make(chan bool)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		connector.New("reload.timeout").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Slow",
				func(w http.ResponseWriter, r *http.Request) error {
					entered <- true
					<-release
					w.Write([]byte("done"))
					return nil
				},
				sub.At("GET", "slow"),
				sub.Web(),
			)
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "ok"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	httpClient := http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}

	t.Run("in_flight_request_completes_on_the_retired_server", func(t *testing.T) {
		assert := testarossa.For(t)

		type result struct {
			body string
			err  error
		}
		done := make(chan result, 1)
		go func() {
			res, err := httpClient.Get("http://localhost:22017/reload.timeout/slow")
			if err != nil {
				done <- result{err: err}
				return
			}
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			done <- result{body: string(b), err: err}
		}()
		<-entered

		// The new timeout replaces the server on the port while the request is in flight
		err := svc.SetReadTimeout(2 * time.Minute)
		assert.NoError(err)
		res, err := httpClient.Get("http://localhost:22017/reload.timeout/ok")
		if assert.NoError(err) {
			res.Body.Close()
			assert.Equal(http.StatusOK, res.StatusCode)
		}

		close(release)
		r := <-done
		assert.NoError(r.err)
		assert.Equal("done", r.body)
	})
}

func TestHTTPIngress_OnChangedWriteTimeout(t *testing.T) { // MARKER: WriteTimeout
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts("22018")
	slow := connector.New("slow.example")
	slow.Subscribe("Slow", func(w http.ResponseWriter, r *http.Request) error {
		time.Sleep(1500 * time.Millisecond)
		return nil
	}, sub.At("GET", "slow"), sub.Web())
	app := application.New()
	app.Add(
		svc,
		slow,
	)
	app.RunInTest(t)

	get := func() error {
		client := http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		res, err := client.Get("http://localhost:22018/slow.example/slow")
		if err == nil {
			res.Body.Close()
		}
		return err
	}
	assert.NoError(get())
	err := svc.SetWriteTimeout(time.Second)
	assert.NoError(err)
	assert.Error(get())
}

func TestHTTPIngress_OnChangedReadHeaderTimeout(t *testing.T) { // MARKER: ReadHeaderTimeout
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts("22019")
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	err := svc.SetReadHeaderTimeout(time.Second)
	assert.NoError(err)
	conn, err := net.Dial("tcp", "localhost:22019")
	if !assert.NoError(err) {
		return
	}
	defer conn.Close()
	_, err = conn.Write([]byte("GET / HTTP/1.1\r\nHost: localhost\r\n")) // Without the empty line that ends the header
	assert.NoError(err)
	conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	_, err = io.ReadAll(conn)
	assert.False(errors.Is(err, os.ErrDeadlineExceeded), "The connection must be closed")
}

func TestHTTPIngress_OnChangedBlockedPaths(t *testing.T) { // MARKER: BlockedPaths
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22020") // Avoid contention on the default port with parallel tests

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	t.Run("default", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, path := range []string{
			"/.env", "/api/.env", "/.git/HEAD", "/geoserver", "/geoserver/web", "/autodiscover/Autodiscover.xml", "/a/wp-login.php",
		} {
			assert.True(svc.isPathBlocked(path), path)
		}
		for _, path := range []string{"/", "/mcp", "/my.service/page", "/my.service/admin.html", "/my.service/geoserver"} {
			assert.False(svc.isPathBlocked(path), path)
		}
	})

	t.Run("paths_prefixes_and_extensions_blocked", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetBlockedPaths("/admin.php\n/private/*\n*.bak")
		assert.NoError(err)
		assert.True(svc.isPathBlocked("/admin.php"))
		assert.True(svc.isPathBlocked("/private/x/y"))
		assert.True(svc.isPathBlocked("/a/b.bak"))
		assert.False(svc.isPathBlocked("/admin.phpx"))
		assert.False(svc.isPathBlocked("/privately"))
		assert.False(svc.isPathBlocked("/a/b.txt"))
	})

	t.Run("everything_blocked", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetBlockedPaths("/*")
		assert.NoError(err)
		for _, path := range []string{"/", "/a", "/a/", "/a/b.html"} {
			assert.True(svc.isPathBlocked(path), path)
		}
		err = svc.SetBlockedPaths("/a/*")
		assert.NoError(err)
		assert.True(svc.isPathBlocked("/a/b/c"))
		assert.False(svc.isPathBlocked("/"))
		assert.False(svc.isPathBlocked("/b"))
	})

	t.Run("change_while_serving", func(t *testing.T) {
		assert := testarossa.For(t)

		// Run with -race to detect unsynchronized access
		var wg sync.WaitGroup
		wg.Go(func() {
			for i := range 200 {
				svc.SetBlockedPaths("/" + strconv.Itoa(i%2))
			}
		})
		wg.Go(func() {
			for range 2000 {
				svc.isPathBlocked("/0")
			}
		})
		wg.Wait()
		assert.True(svc.isPathBlocked("/1"))
		assert.False(svc.isPathBlocked("/0"))
	})
}

func TestHTTPIngress_OnChangedAllowedCredentialedOrigins(t *testing.T) { // MARKER: AllowedCredentialedOrigins
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22012") // Avoid contention on the default port with parallel tests

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	t.Run("named_origins_accepted", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedCredentialedOrigins("https://app.example, https://admin.example")
		assert.NoError(err)
		assert.True(loadSet(&svc.credentialedOrigins)["https://app.example"])
		assert.True(loadSet(&svc.credentialedOrigins)["https://admin.example"])
	})

	t.Run("wildcard_rejected", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedCredentialedOrigins("https://app.example, *")
		assert.Error(err, "cannot be credentialed")
	})

	t.Run("null_and_malformed_rejected", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, value := range []string{
			"null",
			"https://app.example, NULL",
			"app.example",
			"https://*.example.com",
			"https://app.example/path",
			"https://app.example?x=1",
			"ftp://app.example",
			"https://user@app.example",
			"https://",
			// Not as a browser writes them, so that no request would match
			"https://b\u00fccher.example",
			"https://app.example:",
			"https://app.example:0",
			"https://app.example:0443",
			"https://app.example:99999",
		} {
			err := svc.SetAllowedCredentialedOrigins(httpingressapi.AllowedCredentialedOriginsStr(value))
			assert.Error(err, value)
		}
		assert.True(loadSet(&svc.credentialedOrigins)["https://app.example"], "the last valid value stays")
	})

	t.Run("origins_kept_as_browsers_write_them", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedCredentialedOrigins("https://App.Example:443, http://local.example:80, https://dev.example:8443, http://[::1]:8080, http://[::1], https://xn--bcher-kva.example")
		assert.NoError(err)
		assert.True(loadSet(&svc.credentialedOrigins)["http://[::1]:8080"])
		assert.True(loadSet(&svc.credentialedOrigins)["http://[::1]"])
		assert.True(loadSet(&svc.credentialedOrigins)["https://xn--bcher-kva.example"])
		assert.True(loadSet(&svc.credentialedOrigins)["https://app.example"])
		assert.True(loadSet(&svc.credentialedOrigins)["http://local.example"])
		assert.True(loadSet(&svc.credentialedOrigins)["https://dev.example:8443"])
	})
}

func TestHTTPIngress_OnChangedAllowedUncredentialedOrigins(t *testing.T) { // MARKER: AllowedUncredentialedOrigins
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22013") // Avoid contention on the default port with parallel tests

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
	)
	app.RunInTest(t)

	t.Run("wildcard_and_named_origins_accepted", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedUncredentialedOrigins("https://reader.example, *")
		assert.NoError(err)
		assert.True(loadSet(&svc.uncredentialedOrigins)["https://reader.example"])
		assert.True(loadSet(&svc.uncredentialedOrigins)["*"])
	})

	t.Run("malformed_rejected", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, value := range []string{
			"reader.example",
			"https://*.example.com",
			"https://reader.example/path",
			"ftp://reader.example",
			"null",
		} {
			err := svc.SetAllowedUncredentialedOrigins(httpingressapi.AllowedUncredentialedOriginsStr(value))
			assert.Error(err, value)
		}
		assert.True(loadSet(&svc.uncredentialedOrigins)["*"], "the last valid value stays")
	})

	t.Run("credentialed_origin_takes_precedence", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedUncredentialedOrigins("*")
		assert.NoError(err)
		err = svc.SetAllowedCredentialedOrigins("https://app.example")
		assert.NoError(err)
		r := httptest.NewRequest("GET", "/", nil)
		allowed, credentialed, refuse := svc.corsAllowedOrigin(r, "https://app.example")
		assert.Expect(allowed, "https://app.example", credentialed, true, refuse, false)
		allowed, credentialed, refuse = svc.corsAllowedOrigin(r, "https://other.example")
		assert.Expect(allowed, "*", credentialed, false, refuse, false)
	})
}

// TestHTTPIngress_WithdrawnBearerKeyExpires verifies that the ingress trusts a bearer key that the issuer withdrew until
// its max age, and no longer.
func TestHTTPIngress_WithdrawnBearerKeyExpires(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	kidOf := func(pub ed25519.PublicKey) string {
		hash := sha256.Sum256(pub)
		return base64.RawURLEncoding.EncodeToString(hash[:8])
	}

	// Two key pairs: the issuer serves key1 first, then rotates to key2 only.
	pub1, _, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	kid1, kid2 := kidOf(pub1), kidOf(pub2)

	// The mocked bearer token service serves whichever key `served`/`servedKid` point at.
	var mux sync.Mutex
	served, servedKid := pub1, kid1
	bearerMock := bearertoken.NewMock()
	bearerMock.MockJWKS(func(ctx context.Context, kid string) (keys []bearertokenapi.JWK, maxAgeSeconds int, err error) {
		mux.Lock()
		defer mux.Unlock()
		return []bearertokenapi.JWK{{
			KTY: "OKP",
			CRV: "Ed25519",
			X:   base64.RawURLEncoding.EncodeToString(served),
			KID: servedKid,
		}}, 60, nil
	})

	svc := NewService()
	err = svc.SetPorts("") // No listener is needed
	assert.NoError(err)
	tester := connector.New("tester.client")
	_ = tester

	app := application.New()
	app.Add(
		bearerMock,
		svc,
		tester,
	)
	app.RunInTest(t)

	now := time.Now()
	svc.bearerKeys = keystore.New(svc.fetchBearerTokenKeys, svc.Go, keystore.Clock(func() time.Time {
		mux.Lock()
		defer mux.Unlock()
		return now
	}))
	host := bearertokenapi.Hostname

	// The first fetch caches key1
	_, err = svc.bearerKeys.Key(ctx, host, kid1)
	assert.NoError(err, "key1 should be cached after the first fetch")

	// The issuer rotates key1 out, and a token with key2 triggers a fetch
	mux.Lock()
	served, servedKid = pub2, kid2
	now = now.Add(keystore.MinFetchInterval)
	mux.Unlock()
	_, err = svc.bearerKeys.Key(ctx, host, kid2)
	assert.NoError(err, "key2 should be cached after the rotation fetch")

	// A response that omits key1 may only have missed it, so it stays until its max age
	_, err = svc.bearerKeys.Key(ctx, host, kid1)
	assert.NoError(err)
	mux.Lock()
	now = now.Add(time.Minute - keystore.MinFetchInterval)
	mux.Unlock()
	_, err = svc.bearerKeys.Key(ctx, host, kid1)
	assert.True(errors.Is(err, keystore.ErrUnknownKey), "key1 must expire at its max age")
}

// TestHTTPIngress_BearerKeyRollout verifies that one ingress accepts the tokens of both keys while a new key rolls out,
// also when the replica that answers it did not collect the new key yet.
func TestHTTPIngress_BearerKeyRollout(t *testing.T) {
	t.Parallel()

	newKey := func() bearertokenapi.PrivateKeyStr {
		_, key, _ := ed25519.GenerateKey(rand.Reader)
		der, _ := x509.MarshalPKCS8PrivateKey(key)
		return bearertokenapi.PrivateKeyStr(base64.StdEncoding.EncodeToString(der))
	}
	outgoing, incoming := newKey(), newKey()

	type rollout struct {
		before   *bearertoken.Service // On the outgoing key
		after    *bearertoken.Service // Started after it with the incoming key
		oldToken string
		newToken string
		accepts  func(token string)
		advance  func(d time.Duration)
	}
	start := func(t *testing.T) *rollout {
		assert := testarossa.For(t)
		ctx := t.Context()

		before, after := bearertoken.NewService(), bearertoken.NewService()
		before.Init(func(svc *bearertoken.Service) (err error) {
			return svc.SetPrivateKey(outgoing)
		})
		after.Init(func(svc *bearertoken.Service) (err error) {
			err = svc.SetAltPrivateKey(outgoing)
			if err != nil {
				return err
			}
			return svc.SetPrivateKey(incoming)
		})
		svc := NewService()
		err := svc.SetPorts("") // No listener is needed
		assert.NoError(err)

		app := application.New()
		app.Add(before)
		app.Add(
			after,
			accesstoken.NewService(),
			svc,
		)
		app.RunInTest(t)

		oldToken, err := before.Mint(ctx, map[string]any{"sub": "harry@hogwarts.edu"})
		assert.NoError(err)
		newToken, err := after.Mint(ctx, map[string]any{"sub": "ron@hogwarts.edu"})
		assert.NoError(err)

		now := time.Now()
		svc.bearerKeys = keystore.New(
			svc.fetchBearerTokenKeys,
			func(ctx context.Context, f func(ctx context.Context) error) error {
				return f(ctx) // Have a refresh complete before the lookup that starts it returns
			},
			keystore.Clock(func() time.Time { return now }),
		)
		return &rollout{
			before:   before,
			after:    after,
			oldToken: oldToken,
			newToken: newToken,
			accepts: func(token string) {
				accessToken, err := svc.exchangeToken(ctx, token)
				assert.NoError(err)
				assert.NotZero(accessToken)
			},
			advance: func(d time.Duration) {
				now = now.Add(d)
			},
		}
	}

	t.Run("refresh_that_misses_the_new_key", func(t *testing.T) {
		assert := testarossa.For(t)
		ctx := t.Context()
		r := start(t)

		err := r.before.DeactivateSubscription(ctx, bearertokenapi.JWKS.Name)
		assert.NoError(err)
		r.accepts(r.newToken)
		r.accepts(r.oldToken)

		// The replica on the outgoing key answers the refresh of that key
		err = r.before.ActivateSubscription(bearertokenapi.JWKS.Name)
		assert.NoError(err)
		err = r.after.DeactivateSubscription(ctx, bearertokenapi.JWKS.Name)
		assert.NoError(err)
		r.advance(12 * time.Minute)
		r.accepts(r.oldToken)
		keys, _, err := r.before.JWKS(ctx, "")
		assert.NoError(err)
		assert.Len(keys, 1)
		r.accepts(r.newToken)
	})

	t.Run("new_key_right_after_another_fetch", func(t *testing.T) {
		assert := testarossa.For(t)
		ctx := t.Context()
		r := start(t)

		err := r.after.DeactivateSubscription(ctx, bearertokenapi.JWKS.Name)
		assert.NoError(err)
		r.accepts(r.oldToken)
		keys, _, err := r.before.JWKS(ctx, "")
		assert.NoError(err)
		assert.Len(keys, 1)
		r.accepts(r.newToken)
	})
}

// TestHTTPIngress_CompromisedBearerKey verifies that the ingress refuses the tokens of a compromised key from the first token
// of the key that replaces it, also when the replica that answers it is still on the config before.
func TestHTTPIngress_CompromisedBearerKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	newKey := func() bearertokenapi.PrivateKeyStr {
		_, key, _ := ed25519.GenerateKey(rand.Reader)
		der, _ := x509.MarshalPKCS8PrivateKey(key)
		return bearertokenapi.PrivateKeyStr(base64.StdEncoding.EncodeToString(der))
	}
	leaked, replacement := newKey(), newKey()
	before, after := bearertoken.NewService(), bearertoken.NewService()
	before.Init(func(svc *bearertoken.Service) (err error) {
		return svc.SetPrivateKey(leaked)
	})
	after.Init(func(svc *bearertoken.Service) (err error) {
		err = svc.SetCompromisedPrivateKey(leaked)
		if err != nil {
			return err
		}
		return svc.SetPrivateKey(replacement)
	})
	svc := NewService()
	err := svc.SetPorts("") // No listener is needed
	assert.NoError(err)

	app := application.New()
	app.Add(before)
	app.Add(
		after,
		accesstoken.NewService(),
		svc,
	)
	app.RunInTest(t)
	err = after.DeactivateSubscription(ctx, bearertokenapi.JWKS.Name)
	assert.NoError(err)

	forged, err := before.Mint(ctx, map[string]any{"sub": "harry@hogwarts.edu"})
	assert.NoError(err)
	accessToken, err := svc.exchangeToken(ctx, forged)
	assert.NoError(err)
	assert.NotZero(accessToken)

	newToken, err := after.Mint(ctx, map[string]any{"sub": "ron@hogwarts.edu"})
	assert.NoError(err)
	accessToken, err = svc.exchangeToken(ctx, newToken)
	assert.NoError(err)
	assert.NotZero(accessToken)

	accessToken, err = svc.exchangeToken(ctx, forged)
	assert.NoError(err)
	assert.Zero(accessToken)
}

// TestHTTPIngress_BearerKeyOfAnotherReplica verifies that the ingress accepts a token whatever replica of
// bearer.token.core signed it, also when it asks another one for the keys, as during a rollout of a new key.
func TestHTTPIngress_BearerKeyOfAnotherReplica(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// Each replica generates a key of its own in TESTING
	replicas := []*bearertoken.Service{bearertoken.NewService(), bearertoken.NewService(), bearertoken.NewService()}
	svc := NewService()
	err := svc.SetPorts("") // No listener is needed
	testarossa.For(t).NoError(err)

	app := application.New()
	app.Add(
		replicas[0],
		replicas[1],
		replicas[2],
		accesstoken.NewService(),
		svc,
	)
	app.RunInTest(t)

	for i, signer := range replicas {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			assert := testarossa.For(t)

			bearerToken, err := signer.Mint(ctx, map[string]any{"sub": "harry@hogwarts.edu"})
			assert.NoError(err)

			// Have another replica serve the keys
			err = signer.DeactivateSubscription(ctx, bearertokenapi.JWKS.Name)
			assert.NoError(err)
			defer signer.ActivateSubscription(bearertokenapi.JWKS.Name)

			svc.bearerKeys = keystore.New(svc.fetchBearerTokenKeys, svc.Go)
			accessToken, err := svc.exchangeToken(ctx, bearerToken)
			assert.NoError(err)
			assert.NotZero(accessToken)
		})
	}
}

// TestHTTPIngress_ExchangeTokenOutcomes verifies which outcomes of the exchange leave the request anonymous, such as an
// unknown key, an absent bearer.token.core or claims that cannot be minted. Any other failure is returned with its status,
// including that of a claims transformer, and the request's deadline passing while it waits for the keys.
func TestHTTPIngress_ExchangeTokenOutcomes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss": "https://" + bearertokenapi.Hostname,
		"sub": "harry@hogwarts.edu",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	token.Header["kid"] = "kid1"
	bearerToken, err := token.SignedString(privKey)
	assert.NoError(err)

	accessMock := accesstoken.NewMock()
	accessMock.MockMint(func(ctx context.Context, claims any) (token string, err error) {
		return "access-token", nil
	})
	svc := NewService()
	err = svc.SetPorts("") // No listener is needed
	assert.NoError(err)

	app := application.New()
	app.Add(
		accessMock,
		svc,
	)
	app.RunInTest(t)

	// useFetcher replaces the key store with one over a fake fetcher
	useFetcher := func(fetch keystore.Fetcher) {
		svc.bearerKeys = keystore.New(fetch, svc.Go)
	}

	t.Run("valid_key", func(t *testing.T) {
		assert := testarossa.For(t)
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return map[string]ed25519.PublicKey{"kid1": pubKey}, 60, false, nil
		})
		accessToken, err := svc.exchangeToken(ctx, bearerToken)
		assert.NoError(err)
		assert.Equal("access-token", accessToken)
	})

	t.Run("forged_token", func(t *testing.T) {
		assert := testarossa.For(t)
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return map[string]ed25519.PublicKey{"kid1": pubKey}, 60, false, nil
		})
		_, otherKey, err := ed25519.GenerateKey(rand.Reader)
		assert.NoError(err)
		forged, err := token.SignedString(otherKey)
		assert.NoError(err)
		accessToken, err := svc.exchangeToken(ctx, forged)
		assert.NoError(err)
		assert.Zero(accessToken)
	})

	t.Run("claims_that_cannot_be_minted", func(t *testing.T) {
		assert := testarossa.For(t)
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return map[string]ed25519.PublicKey{"kid1": pubKey}, 60, false, nil
		})
		token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
			"iss": "https://" + bearertokenapi.Hostname,
			"uid": 7300000000000000001,
			"exp": time.Now().Add(time.Hour).Unix(),
		})
		token.Header["kid"] = "kid1"
		bearerToken, err := token.SignedString(privKey)
		assert.NoError(err)
		accessToken, err := svc.exchangeToken(ctx, bearerToken)
		assert.NoError(err)
		assert.Zero(accessToken)
	})

	t.Run("failing_claims_transformer", func(t *testing.T) {
		assert := testarossa.For(t)
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return map[string]ed25519.PublicKey{"kid1": pubKey}, 60, false, nil
		})
		defer accessMock.MockMint(func(ctx context.Context, claims any) (token string, err error) {
			return "access-token", nil
		})
		// Only a 401 or a 403 refuses the actor
		for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable} {
			accessMock.MockMint(func(ctx context.Context, claims any) (token string, err error) {
				return "", errors.New("lookup failed", status)
			})
			_, err := svc.exchangeToken(ctx, bearerToken)
			assert.Equal(status, errors.StatusCode(err))
		}
	})

	t.Run("other_issuer", func(t *testing.T) {
		assert := testarossa.For(t)
		fetches := 0
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			fetches++
			return map[string]ed25519.PublicKey{"kid1": pubKey}, 60, false, nil
		})
		// A microservice that publishes keys of its own is not trusted to sign bearer tokens
		for _, issuer := range []string{"https://other.example", "other.example", "https://access.token.core", ""} {
			token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
				"iss": issuer,
				"exp": time.Now().Add(time.Hour).Unix(),
			})
			token.Header["kid"] = "kid1"
			bearerToken, err := token.SignedString(privKey)
			assert.NoError(err)
			accessToken, err := svc.exchangeToken(ctx, bearerToken)
			assert.NoError(err)
			assert.Zero(accessToken, issuer)
		}
		assert.Zero(fetches)
	})

	t.Run("unknown_key", func(t *testing.T) {
		assert := testarossa.For(t)
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return map[string]ed25519.PublicKey{"kid2": pubKey}, 60, false, nil
		})
		accessToken, err := svc.exchangeToken(ctx, bearerToken)
		assert.NoError(err)
		assert.Zero(accessToken)
	})

	t.Run("absent_issuer", func(t *testing.T) {
		assert := testarossa.For(t)
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return nil, 0, false, errors.New("ack timeout", http.StatusNotFound)
		})
		accessToken, err := svc.exchangeToken(ctx, bearerToken)
		assert.NoError(err)
		assert.Zero(accessToken)
	})

	t.Run("failing_issuer", func(t *testing.T) {
		assert := testarossa.For(t)
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return nil, 0, false, errors.New("unavailable", http.StatusServiceUnavailable)
		})
		_, err := svc.exchangeToken(ctx, bearerToken)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	})

	t.Run("deadline_while_waiting", func(t *testing.T) {
		assert := testarossa.For(t)
		release := make(chan struct{})
		defer close(release)
		useFetcher(func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			<-release
			return map[string]ed25519.PublicKey{"kid1": pubKey}, 60, false, nil
		})
		shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		_, err := svc.exchangeToken(shortCtx, bearerToken)
		assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
	})
}

// TestHTTPIngress_DownstreamTimeoutIs504 verifies that a time budget that runs out behind the ingress is answered with
// a 504, whether the ingress's own budget ran out or a microservice returned one that ran out further down, and that a
// 408 a microservice returns as its own answer passes through.
func TestHTTPIngress_DownstreamTimeoutIs504(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22070"

	release := make(chan struct{})
	defer close(release)
	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	svc.SetTimeBudget(time.Second)
	app := application.New()
	app.Add(
		svc,
		connector.New("timeout.example").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Slow", func(w http.ResponseWriter, r *http.Request) error {
				<-release
				return nil
			}, sub.At("GET", "/slow"), sub.Web())
			c.Subscribe("Timeout", func(w http.ResponseWriter, r *http.Request) error {
				return errors.New("timeout", http.StatusRequestTimeout)
			}, sub.At("GET", "/timeout"), sub.Web())
			c.Subscribe("Relay", func(w http.ResponseWriter, r *http.Request) error {
				_, err := c.Request(r.Context(),
					pub.GET("https://timeout.example/slow"),
					pub.Timeout(100*time.Millisecond),
				)
				return errors.Trace(err)
			}, sub.At("GET", "/relay"), sub.Web())
			return nil
		}),
	)
	app.RunInTest(t)

	for path, statusCode := range map[string]int{
		"/slow":    http.StatusGatewayTimeout,
		"/relay":   http.StatusGatewayTimeout,
		"/timeout": http.StatusRequestTimeout,
	} {
		res, err := http.Get("http://127.0.0.1:" + port + "/timeout.example" + path)
		if assert.NoError(err) {
			res.Body.Close()
			assert.Equal(statusCode, res.StatusCode, path)
		}
	}
}

// TestHTTPIngress_MissingMicroservice verifies that a microservice that does not answer is a 404 when it is the one
// that the client addressed, and a 502 when it is one that the addressed microservice, or the token exchange, called.
func TestHTTPIngress_MissingMicroservice(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22084"

	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss": "https://" + bearertokenapi.Hostname,
		"sub": "harry@hogwarts.edu",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	token.Header["kid"] = "kid1"
	bearerToken, err := token.SignedString(privKey)
	assert.NoError(err)

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	app := application.New()
	app.Add(
		svc,
		connector.New("present.example").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("OK", func(w http.ResponseWriter, r *http.Request) error {
				return nil
			}, sub.At("GET", "/ok"), sub.Web())
			c.Subscribe("Relay", func(w http.ResponseWriter, r *http.Request) error {
				_, err := c.Request(r.Context(), pub.GET("https://missing.example/x"))
				return errors.Trace(err)
			}, sub.At("GET", "/relay"), sub.Web())
			return nil
		}),
	)
	app.RunInTest(t)
	svc.bearerKeys = keystore.New(
		func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return map[string]ed25519.PublicKey{"kid1": pubKey}, 60, false, nil
		},
		svc.Go,
	)

	base := "http://127.0.0.1:" + port
	authorization := "Bearer " + bearerToken
	assert.Equal(http.StatusOK, sendWithHost("GET", base+"/present.example/ok", "app.example"))
	assert.Equal(http.StatusNotFound, sendWithHost("GET", base+"/missing.example/x", "app.example"))
	assert.Equal(http.StatusNotFound, sendWithHost("GET", base+"/present.example/typo", "app.example"))
	assert.Equal(http.StatusBadGateway, sendWithHost("GET", base+"/present.example/relay", "app.example"))
	// access.token.core is not running
	assert.Equal(http.StatusBadGateway,
		sendWithHost("GET", base+"/present.example/ok", "app.example", "Authorization", authorization))
}

// TestHTTPIngress_PanicAnswers500 verifies that a panic in the middleware chain is answered with a 500, printed as
// any other error is, rather than with an empty 200.
func TestHTTPIngress_PanicAnswers500(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22071"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	svc.Middleware().Append("Panic", func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			panic("middleware exploded")
		}
	})
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	res, err := http.Get("http://127.0.0.1:" + port + "/panic.example/anything")
	if !assert.NoError(err) {
		return
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	assert.NoError(err)
	assert.Equal(http.StatusInternalServerError, res.StatusCode)
	assert.Contains(res.Header.Get("Content-Type"), "application/json")
	assert.Contains(string(body), "middleware exploded")
}

// TestHTTPIngress_InternalHostSpellings verifies that a middleware applied to a route sees every request to it, however
// the client writes the hostname.
func TestHTTPIngress_InternalHostSpellings(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22086"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	refuse := func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("guarded", http.StatusForbidden)
		}
	}
	svc.Middleware().InsertAfter(Enter, "Guard", middleware.OnRoutePrefix("/Guarded.example/", refuse))
	handler := func(w http.ResponseWriter, r *http.Request) error {
		w.Write([]byte(r.URL.EscapedPath()))
		return nil
	}
	guarded := connector.New("guarded.example")
	guarded.SetLocality("west.us")
	guarded.Subscribe("Any", handler, sub.At("GET", "/any/{p...}"), sub.Web())
	guarded.Subscribe("AnyPort", handler, sub.At("GET", ":0/any-port/{p...}"), sub.Web())
	open := connector.New("open.example")
	open.Subscribe("Any", handler, sub.At("GET", "/any/{p...}"), sub.Web())
	app := application.New()
	app.Add(svc, guarded, open)
	app.RunInTest(t)

	for _, host := range []string{
		"guarded.example",
		"Guarded.Example",
		"guarded.example:443",
		"guarded.example:",
		"GUARDED.example:443",
	} {
		assert.Equal(http.StatusForbidden, sendTarget(port, "/"+host+"/any/x"), host)
		assert.Equal(http.StatusForbidden, sendTarget(port, "/"+host+"/any/a%2Fb"), host)
		assert.Equal(http.StatusForbidden, sendTarget(port, "/"+host+"/any-port/x"), host)
	}
	for _, host := range []string{
		"guarded_example",
		"guarded.example.",
		"guarded.example:0443",
		"guarded.example:00443",
		"u:p@guarded.example",
		"ext-a.guarded.example",
		"Ext-a.guarded.example",
		"loc-us.guarded.example",
		guarded.ID() + ".guarded.example",
		"%47uarded.example",
	} {
		assert.Equal(http.StatusNotFound, sendTarget(port, "/"+host+"/any/x"), host)
		assert.Equal(http.StatusNotFound, sendTarget(port, "/"+host+"/any/a%2Fb"), host)
		assert.Equal(http.StatusNotFound, sendTarget(port, "/"+host+"/any-port/x"), host)
	}

	// The rest of the path is left as the client wrote it
	res, err := http.Get("http://127.0.0.1:" + port + "/Open.Example:443/any/A%2FB:443/")
	if assert.NoError(err) {
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		assert.Equal("/any/A%2FB:443/", string(body))
	}

	// A blocked path is blocked whatever the case of its first segment
	assert.True(svc.isPathBlocked(utils.NormalizeExternalPath("/Autodiscover/Autodiscover.xml")))
	assert.True(svc.isPathBlocked(utils.NormalizeExternalPath("/AUTODISCOVER/Autodiscover.xml")))
}

// TestHTTPIngress_InvalidStatusCode verifies that a status that a final response cannot have is answered with a 500,
// whether it was written or returned with an error.
func TestHTTPIngress_InvalidStatusCode(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22085"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	svc.Middleware().Append("Status1000", func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if strings.HasSuffix(r.URL.Path, "/middleware/1000") {
				w.WriteHeader(1000) // Not a status that a response can have over NATS
				return nil
			}
			return next(w, r) // No trace
		}
	})
	app := application.New()
	app.Add(
		svc,
		connector.New("status.example").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Write", func(w http.ResponseWriter, r *http.Request) error {
				statusCode, _ := strconv.Atoi(r.PathValue("code"))
				w.WriteHeader(statusCode)
				return nil
			}, sub.At("GET", "/write/{code}"), sub.Web())
			c.Subscribe("Error", func(w http.ResponseWriter, r *http.Request) error {
				statusCode, _ := strconv.Atoi(r.PathValue("code"))
				return errors.New("failed", statusCode)
			}, sub.At("GET", "/error/{code}"), sub.Web())
			return nil
		}),
	)
	app.RunInTest(t)

	base := "http://127.0.0.1:" + port + "/status.example"
	assert.Equal(http.StatusInternalServerError, sendWithHost("GET", base+"/middleware/1000", "app.example"))
	for _, code := range []string{"0", "50", "99"} {
		assert.Equal(http.StatusInternalServerError, sendWithHost("GET", base+"/write/"+code, "app.example"), code)
	}
	for _, code := range []string{"50", "99", "100", "103", "199"} {
		assert.Equal(http.StatusInternalServerError, sendWithHost("GET", base+"/error/"+code, "app.example"), code)
	}
	assert.Equal(http.StatusBadRequest, sendWithHost("GET", base+"/write/101", "app.example")) // Not a request to open a WebSocket
	assert.Equal(299, sendWithHost("GET", base+"/write/299", "app.example"))
	assert.Equal(http.StatusConflict, sendWithHost("GET", base+"/error/409", "app.example"))
}

// TestHTTPIngress_EncodedBraces verifies that an external URL with a path segment that publishing the request would
// fill from its query is refused, and that other braces are forwarded as they are.
func TestHTTPIngress_EncodedBraces(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22072"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	echo := func(name string) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte(name + " " + r.URL.RequestURI()))
			return nil
		}
	}
	app := application.New()
	app.Add(
		svc,
		connector.New("braces.example").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Item", echo("Item"), sub.At("GET", "/items/{id}"), sub.Web())
			c.Subscribe("Files", echo("Files"), sub.At("GET", "/files/{p...}"), sub.Web())
			c.Subscribe("Secret", echo("Secret"), sub.At("GET", "/secret"), sub.Web())
			return nil
		}),
	)
	app.RunInTest(t)

	testCases := []struct {
		path   string
		status int
		body   string
	}{
		// A path argument is refused, whether or not the query has its value
		{"/braces.example/items/%7Bid%7D?id=x", http.StatusBadRequest, ""},
		{"/braces.example/items/%7bid%7d?id=x", http.StatusBadRequest, ""},
		{"/braces.example/items/{id}?id=x", http.StatusBadRequest, ""},
		{"/braces.example/items/%7Bid%7D", http.StatusBadRequest, ""},
		{"/braces.example/files/%7Bp...%7D?p=a/../../secret", http.StatusBadRequest, ""},
		{"/braces.example/%7Ba%2Fb%7D?a%252Fb=secret", http.StatusBadRequest, ""},
		{"/braces.example/%7Bp%7D?p=%7Bq%7D&q=secret", http.StatusBadRequest, ""},
		// Other braces are forwarded, and the arguments of the query stay in order
		{"/braces.example/items/a%7Bid%7D?id=x&a=1", http.StatusOK, "Item /items/a%7Bid%7D?id=x&a=1"},
		{"/braces.example/items/%7Bid?id=x&a=1", http.StatusOK, "Item /items/%7Bid?id=x&a=1"},
		{"/braces.example/items/1?id=%7Bx%7D&a=1,2", http.StatusOK, "Item /items/1?id=%7Bx%7D&a=1,2"},
		// A .. stays on the subscription the path names
		{"/braces.example/files/a/../../secret", http.StatusOK, "Files /files/a/../../secret"},
		// The host cannot be filled
		{"/%7Bh%7D/secret?h=braces.example", http.StatusNotFound, ""},
		// A query that cannot be parsed is left to the microservice, with braces or without
		{"/braces.example/secret?q=1;j=2", http.StatusOK, "Secret /secret?q=1;j=2"},
		{"/braces.example/secret?q=1;j={}", http.StatusOK, "Secret /secret?q=1;j={}"},
	}
	for _, tc := range testCases {
		res, err := http.Get("http://127.0.0.1:" + port + tc.path)
		if !assert.NoError(err, tc.path) {
			continue
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		assert.NoError(err)
		assert.Equal(tc.status, res.StatusCode, tc.path)
		if tc.body != "" {
			assert.Equal(tc.body, string(body), tc.path)
		}
	}
}

// TestHTTPIngress_MalformedRequests verifies that a request with a malformed Host or a method that is not standard is
// refused before it is forwarded.
func TestHTTPIngress_MalformedRequests(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22073"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	var mux sync.Mutex
	var methods []string
	app := application.New()
	app.Add(
		svc,
		connector.New("malformed.example").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Any", func(w http.ResponseWriter, r *http.Request) error {
				mux.Lock()
				methods = append(methods, r.Method)
				mux.Unlock()
				return nil
			}, sub.At("ANY", "/any/{p...}"), sub.Web())
			return nil
		}),
	)
	app.RunInTest(t)

	url := "http://127.0.0.1:" + port + "/malformed.example/any/x"
	assert.Equal(http.StatusOK, sendWithHost("GET", url, "app.example"))
	assert.Equal(http.StatusOK, sendWithHost("GET", url, "app.example:"+port))
	assert.Equal(http.StatusOK, sendWithHost("GET", url, "[::1]:"+port))
	for _, host := range []string{
		"app.example:0",
		"app.example:65536",
		"app.example:000000000000443",
		"app.example:abc",
		"::1",
	} {
		assert.Equal(http.StatusBadRequest, sendWithHost("GET", url, host), host)
	}

	// A method that microservices do not accept is refused, and one in lowercase is forwarded in uppercase
	assert.Equal(http.StatusNotImplemented, sendWithHost("FOO123", url, "app.example"))
	assert.Equal(http.StatusNotImplemented, sendWithHost("CONNECT", url, "app.example"))
	assert.Equal(http.StatusOK, sendWithHost("patch", url, "app.example"))

	// A path that is not valid UTF-8, holds a control character or is too long is refused
	base := "http://127.0.0.1:" + port + "/malformed.example/any/"
	assert.Equal(http.StatusOK, sendWithHost("GET", base+"caf%C3%A9", "app.example"))
	for _, path := range []string{"%FF", "caf%C3", "a%00b", "a%0Ab", "a%7Fb", "a%C2%85b"} {
		assert.Equal(http.StatusBadRequest, sendWithHost("GET", base+path, "app.example"), path)
	}
	longest := strings.Repeat("a", maxRequestPathLen-len("/malformed.example/any/"))
	assert.Equal(http.StatusOK, sendWithHost("GET", base+longest, "app.example"))
	assert.Equal(http.StatusRequestURITooLong, sendWithHost("GET", base+longest+"a", "app.example"))
	// The connector refuses a shorter one whose characters take more room in the subject
	assert.Equal(http.StatusRequestURITooLong, sendWithHost("GET", base+strings.Repeat("_", 400), "app.example"))

	// A request target with no slash after its scheme, which hides its path from the middleware, is refused
	for target, statusCode := range map[string]int{
		"/malformed.example/any/x":                   http.StatusOK,
		"http://app.example/malformed.example/any/x": http.StatusOK,
		"x:malformed.example/any/x":                  http.StatusBadRequest,
		"http:malformed.example/any/x":               http.StatusBadRequest,
		"x:malformed.example/any/%0Ax?q=1":           http.StatusBadRequest,
		"x:malformed.example:888/any/x":              http.StatusBadRequest,
	} {
		assert.Equal(statusCode, sendTarget(port, target), target)
	}

	mux.Lock()
	assert.Equal([]string{"GET", "GET", "GET", "PATCH", "GET", "GET", "GET", "GET"}, methods)
	mux.Unlock()
}

// TestHTTPIngress_InvalidInternalHostname verifies that a first segment of the path that cannot name a microservice is
// a 404, as one that names no microservice is, rather than a 500, which forces a trace.
func TestHTTPIngress_InvalidInternalHostname(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22083"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	app := application.New()
	app.Add(
		svc,
		connector.New("hostname.example").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("OK", func(w http.ResponseWriter, r *http.Request) error {
				return nil
			}, sub.At("GET", "/ok"), sub.Web())
			c.Subscribe("Underscore", func(w http.ResponseWriter, r *http.Request) error {
				return nil
			}, sub.At("GET", "//under_score.example/ok"), sub.Web())
			return nil
		}),
	)
	app.RunInTest(t)

	for target, statusCode := range map[string]int{
		"/hostname.example/ok":     http.StatusOK,
		"/Hostname.Example:443/ok": http.StatusOK,
		"/under_score.example/ok":  http.StatusOK,
		"/nosuch.example/ok":       http.StatusNotFound,
		"/%7D@x":                   http.StatusNotFound,
		"/u:p@hostname.example/ok": http.StatusNotFound,
		"/%EF%BF%BD/a":             http.StatusNotFound,
		"/caf%C3%A9.example/ok":    http.StatusNotFound,
		"/hostname..example/ok":    http.StatusNotFound,
		"/host$name.example/ok":    http.StatusNotFound,
		"/[::1]/ok":                http.StatusNotFound,
		"/[hostname.example]/ok":   http.StatusNotFound,
		"/:443/ok":                 http.StatusNotFound,
		"//hostname.example/ok":    http.StatusNotFound,
	} {
		assert.Equal(statusCode, sendTarget(port, target), target)
	}
}

// TestHTTPIngress_RequestBody verifies that the ingress forwards only a complete request body, read within the time
// budget.
func TestHTTPIngress_RequestBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22074"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	svc.SetTimeBudget(time.Second)
	svc.SetReadTimeout(2 * time.Second)
	svc.Middleware().InsertAfter(Ready, "Skip", func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if r.Header.Get("Skip") != "" {
				r.Body.Read(make([]byte, 1))
			}
			return next(w, r) // No trace
		}
	})
	var mux sync.Mutex
	var received []string
	var budgets []time.Duration
	app := application.New()
	app.Add(
		svc,
		connector.New("body.example").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Upload", func(w http.ResponseWriter, r *http.Request) error {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return errors.Trace(err)
				}
				mux.Lock()
				received = append(received, string(body))
				budgets = append(budgets, frame.Of(r).TimeBudget())
				mux.Unlock()
				return nil
			}, sub.At("POST", "/upload"), sub.Web())
			return nil
		}),
	)
	app.RunInTest(t)

	// send writes a request with the header and the parts of its body, pausing between parts, and returns the status
	// code of the response. It closes its side of the connection after the body when closeWrite is set.
	send := func(header string, parts []string, pause time.Duration, closeWrite bool) int {
		conn, err := net.Dial("tcp", "127.0.0.1:"+port)
		if !assert.NoError(err) {
			return 0
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, err = conn.Write([]byte("POST /body.example/upload HTTP/1.1\r\nHost: app.example\r\n" + header + "\r\n"))
		if !assert.NoError(err) {
			return 0
		}
		for i, part := range parts {
			if i > 0 {
				time.Sleep(pause)
			}
			_, err = conn.Write([]byte(part))
			if !assert.NoError(err) {
				return 0
			}
		}
		if closeWrite {
			conn.(*net.TCPConn).CloseWrite()
		}
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if !assert.NoError(err) {
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}

	// A complete body is forwarded whole, even after a middleware read part of it
	assert.Equal(http.StatusOK, send("Content-Length: 5\r\n", []string{"hello"}, 0, false))
	assert.Equal(http.StatusOK, send("Content-Length: 5\r\nSkip: 1\r\n", []string{"hello"}, 0, false))

	// A body cut short is not forwarded, whether before its Content-Length or in the middle of a chunk
	assert.Equal(http.StatusBadRequest, send("Content-Length: 10\r\n", []string{"hello"}, 0, true))
	assert.Equal(http.StatusBadRequest, send("Transfer-Encoding: chunked\r\n", []string{"a\r\nhello"}, 0, true))

	// An upload that takes longer than the time budget is forwarded, with the whole budget left for the microservice
	parts := []string{"ab", "cd", "ef", "gh"}
	assert.Equal(http.StatusOK, send("Content-Length: 8\r\n", parts, 400*time.Millisecond, false))

	// A body that stalls past ReadTimeout is the client's timeout
	assert.Equal(http.StatusRequestTimeout, send("Content-Length: 10\r\n", []string{"hello"}, 0, false))

	// A compressed body is refused before it is read, so a client that expects 100 Continue is not told to send it
	assert.Equal(http.StatusUnsupportedMediaType, send("Content-Length: 5\r\nContent-Encoding: gzip\r\n", []string{"hello"}, 0, false))
	assert.Equal(http.StatusUnsupportedMediaType, send("Content-Length: 5\r\nContent-Encoding: gzip\r\nExpect: 100-continue\r\n", nil, 0, false))

	mux.Lock()
	assert.Equal([]string{"hello", "hello", "abcdefgh"}, received)
	if assert.Len(budgets, 3) {
		assert.True(budgets[2] > 900*time.Millisecond, "budget left after the upload: %v", budgets[2])
	}
	mux.Unlock()
}

func TestHTTPIngress_AdmitRequest(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r := httptest.NewRequest("GET", "/svc.example/path", nil)
	assert.NoError(admitRequest(r))

	// A path that a handler in front rewrote, or that a request built in code holds, is measured too
	r.URL.Path = "/" + strings.Repeat("a", maxRequestPathLen)
	assert.Equal(http.StatusRequestURITooLong, errors.StatusCode(admitRequest(r)))
	r = httptest.NewRequest("GET", "/svc.example/path", nil)
	r.RequestURI = ""
	r.URL.Path = "/" + strings.Repeat("a", maxRequestPathLen)
	assert.Equal(http.StatusRequestURITooLong, errors.StatusCode(admitRequest(r)))

	// Only the path counts against its limit, as it is escaped
	origin := "http://" + strings.Repeat("a", 60) + ".example"
	query := "?q=" + strings.Repeat("x", 4*maxRequestPathLen)
	for path, statusCode := range map[string]int{
		"/svc.example/" + strings.Repeat("a", maxRequestPathLen-13):       http.StatusOK,
		"/svc.example/" + strings.Repeat("a", maxRequestPathLen-12):       http.StatusRequestURITooLong,
		"/svc.example/" + strings.Repeat("%20", (maxRequestPathLen-13)/3): http.StatusOK,
		"/svc.example/" + strings.Repeat("%20", maxRequestPathLen/3):      http.StatusRequestURITooLong,
	} {
		for _, target := range []string{path, path + query, origin + path + query} {
			err := admitRequest(httptest.NewRequest("GET", target, nil))
			if statusCode == http.StatusOK {
				assert.NoError(err)
			} else {
				assert.Equal(statusCode, errors.StatusCode(err))
			}
		}
	}
}

func TestHTTPIngress_ValidPath(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, path := range []string{"/", "/svc.example/path", "/caf\u00e9", "/\U0001F600", "/a b"} {
		assert.True(validPath(path), path)
	}
	for _, path := range []string{"/\xff", "/caf\xc3", "/a\x00b", "/a\nb", "/a\tb", "/a\x7fb", "/a\u0085b"} {
		assert.False(validPath(path), path)
	}
}

func TestHTTPIngress_RequestSpanName(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal(":8080/svc.example/path", requestSpanName(connector.LOCAL, "8080", "/svc.example/path"))
	assert.Equal(":8080/svc.example/path", requestSpanName(connector.TESTING, "8080", "/svc.example/path"))
	assert.Equal(":8080", requestSpanName(connector.LAB, "8080", "/svc.example/path"))
	assert.Equal(":8080", requestSpanName(connector.PROD, "8080", "/svc.example/path"))
}

func TestHTTPIngress_ListenerPort(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	var got int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = listenerPort(r)
	})
	for _, server := range []*httptest.Server{httptest.NewServer(handler), httptest.NewTLSServer(handler)} {
		res, err := server.Client().Get(server.URL)
		if assert.NoError(err) {
			res.Body.Close()
			assert.Equal(server.Listener.Addr().(*net.TCPAddr).Port, got, server.URL)
		}
		server.Close()
	}
	assert.Zero(listenerPort(httptest.NewRequest("GET", "/", nil)))
}

// TestHTTPIngress_ShutdownStopsCertWatch verifies that shutdown stops the certificate watch rather than waiting it out
// in the connector's drain.
func TestHTTPIngress_ShutdownStopsCertWatch(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22075"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	t0 := time.Now()
	err := app.Shutdown(ctx)
	assert.NoError(err)
	assert.True(time.Since(t0) < 2*time.Second, "shutdown took %v", time.Since(t0))
}

// TestHTTPIngress_StopReleasesPorts verifies that stopping the HTTP servers frees their ports at once, even when a
// server has yet to begin serving on its listener.
func TestHTTPIngress_StopReleasesPorts(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	svc := NewService()
	svc.SetPorts("22061")
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	spec := listenerSpec{port: 22062}
	for range 20 {
		// Stop right after starting, before the serving goroutine is likely to have run
		svc.mux.Lock()
		l, err := svc.startHTTPServer(ctx, spec)
		if err == nil {
			if svc.listeners == nil {
				svc.listeners = map[int]*httpListener{}
			}
			svc.listeners[spec.port] = l
		}
		svc.mux.Unlock()
		if !assert.NoError(err) {
			return
		}
		svc.stopHTTPServers(ctx)

		// The port is free as soon as the stop returns
		rebound, err := net.Listen("tcp", ":22062")
		if !assert.NoError(err) {
			return
		}
		rebound.Close()
	}
}

// TestHTTPIngress_ShutdownCompletesRequestsInFlight verifies that shutting down the ingress refuses new connections at
// once and lets the requests in flight complete, on a running server and on one retired by a config change.
func TestHTTPIngress_ShutdownCompletesRequestsInFlight(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		port   string
		retire bool
	}{
		{"running_server", "22025", false},
		{"retired_server", "22026", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)

			svc := NewService()
			svc.SetPorts(httpingressapi.PortsStr(tc.port)) // Avoid contention on the default port with parallel tests
			entered := make(chan bool)
			release := make(chan bool)
			app := application.New()
			app.Add(
				svc,
				connector.New("shutdown.drain").Init(func(c *connector.Connector) (err error) {
					c.Subscribe("Slow",
						func(w http.ResponseWriter, r *http.Request) error {
							entered <- true
							<-release
							w.Write([]byte("done"))
							return nil
						},
						sub.At("GET", "slow"),
						sub.Web(),
					)
					return nil
				}),
			)
			app.RunInTest(t)

			done := getInBackground("http://localhost:" + tc.port + "/shutdown.drain/slow")
			awaitHandler(t, entered, done)
			if tc.retire {
				// The new timeout replaces the server on the port while the request is in flight
				err := svc.SetReadTimeout(2 * time.Minute)
				assert.NoError(err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			stopped := make(chan error, 1)
			go func() {
				stopped <- svc.Shutdown(ctx)
			}()

			// The port refuses new connections while the request is in flight
			refused := false
			for range 100 {
				conn, err := net.Dial("tcp", "localhost:"+tc.port)
				if err != nil {
					refused = true
					break
				}
				conn.Close()
				time.Sleep(20 * time.Millisecond)
			}
			assert.True(refused, "the port still accepts connections")
			var stopErr error
			returned := false
			select {
			case stopErr = <-stopped:
				returned = true
				t.Errorf("shutdown returned before the request in flight completed")
			case <-time.After(100 * time.Millisecond):
			}

			close(release)
			t0 := time.Now()
			r := <-done
			if assert.NoError(r.err) {
				assert.Equal(http.StatusOK, r.res.StatusCode)
				assert.Equal("done", r.body)
				assert.True(r.res.Close, "the response does not ask the client to close the connection")
			}
			if !returned {
				stopErr = <-stopped
			}
			assert.NoError(stopErr)
			// The drain returns once the request completes, well before its deadline
			assert.True(time.Since(t0) < 2*time.Second, "shutdown took %v after the request completed", time.Since(t0))
		})
	}
}

// TestHTTPIngress_ShutdownCutsOffRequestsAtDeadline verifies that shutting down the ingress closes the connections of
// the requests still in flight when the shutdown budget, less its reserve, runs out, on a running server and on one
// retired by a config change.
func TestHTTPIngress_ShutdownCutsOffRequestsAtDeadline(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		port   string
		retire bool
	}{
		{"running_server", "22027", false},
		{"retired_server", "22028", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)

			svc := NewService()
			svc.SetPorts(httpingressapi.PortsStr(tc.port)) // Avoid contention on the default port with parallel tests
			entered := make(chan bool)
			release := make(chan bool)
			defer close(release)
			app := application.New()
			app.Add(
				svc,
				connector.New("shutdown.cutoff").Init(func(c *connector.Connector) (err error) {
					c.Subscribe("Stuck",
						func(w http.ResponseWriter, r *http.Request) error {
							entered <- true
							<-release
							return nil
						},
						sub.At("GET", "stuck"),
						sub.Web(),
					)
					return nil
				}),
			)
			app.RunInTest(t)

			done := getInBackground("http://localhost:" + tc.port + "/shutdown.cutoff/stuck")
			awaitHandler(t, entered, done)
			if tc.retire {
				// The new timeout replaces the server on the port while the request is in flight
				err := svc.SetReadTimeout(2 * time.Minute)
				assert.NoError(err)
			}

			// A short budget leaves half of it to the drain
			const drainBudget = 500 * time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), 2*drainBudget)
			defer cancel()
			t0 := time.Now()
			stopped := make(chan error, 1)
			go func() {
				stopped <- svc.Shutdown(ctx)
			}()
			select {
			case err := <-stopped:
				elapsed := time.Since(t0)
				assert.NoError(err)
				assert.True(elapsed >= drainBudget-100*time.Millisecond, "shutdown took %v", elapsed)
				assert.True(elapsed < drainBudget+time.Second, "shutdown took %v", elapsed)
			case <-time.After(shutdownReserve):
				t.Fatal("shutdown did not cut off the request in flight")
			}
			select {
			case r := <-done:
				assert.Error(r.err, "the request in flight was not cut off")
			case <-time.After(2 * time.Second):
				t.Fatal("the request in flight was not cut off")
			}
		})
	}
}

// TestHTTPIngress_StopCutsRetiredDrainsShort verifies that stopping the HTTP servers cancels the drain of a retired
// server at the drain deadline, rather than waiting for it to end on its own.
func TestHTTPIngress_StopCutsRetiredDrainsShort(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	retiredCtx, cancelRetired := context.WithCancel(context.Background())
	defer cancelRetired()
	svc.retiring = map[*http.Server]context.CancelFunc{
		{}: cancelRetired,
	}
	svc.retiringWG.Go(func() {
		// Stands in for the drain of a retired server, which ends when it is cancelled
		select {
		case <-retiredCtx.Done():
		case <-time.After(5 * time.Second):
		}
	})

	// A short budget leaves half of it to the drain
	const drainBudget = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 2*drainBudget)
	defer cancel()
	t0 := time.Now()
	err := svc.stopHTTPServers(ctx)
	elapsed := time.Since(t0)
	assert.NoError(err)
	assert.Error(retiredCtx.Err(), "the drain of the retired server was not cancelled")
	assert.True(elapsed < drainBudget+time.Second, "stopping took %v", elapsed)
}

// TestHTTPIngress_DrainContext verifies the deadline of the drain of the HTTP servers, with and without a deadline on
// the shutdown context.
func TestHTTPIngress_DrainContext(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	deadline := time.Now().Add(time.Minute)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	drainCtx, drainCancel := drainContext(ctx)
	defer drainCancel()
	got, ok := drainCtx.Deadline()
	if assert.True(ok, "the drain has no deadline") {
		assert.True(got.Equal(deadline.Add(-shutdownReserve)), "the drain ends at %v", got)
	}

	// A short budget leaves half of it to the drain, rather than none
	deadline = time.Now().Add(4 * time.Second)
	ctx, cancel = context.WithDeadline(context.Background(), deadline)
	defer cancel()
	drainCtx, drainCancel = drainContext(ctx)
	defer drainCancel()
	got, ok = drainCtx.Deadline()
	if assert.True(ok, "the drain has no deadline") {
		reserve := deadline.Sub(got)
		assert.True(reserve > 1900*time.Millisecond && reserve <= 2*time.Second, "the reserve is %v", reserve)
	}

	t0 := time.Now()
	drainCtx, drainCancel = drainContext(context.Background())
	defer drainCancel()
	got, ok = drainCtx.Deadline()
	if assert.True(ok, "the drain has no deadline") {
		assert.True(got.Sub(t0) >= drainTimeoutNoDeadline, "the drain ends after %v", got.Sub(t0))
		assert.True(got.Sub(t0) < drainTimeoutNoDeadline+time.Second, "the drain ends after %v", got.Sub(t0))
	}
}

// getResult is the outcome of a request sent by getInBackground.
type getResult struct {
	res  *http.Response
	body string
	err  error
}

// getInBackground sends a GET request on a goroutine of its own, and delivers its outcome on the returned channel.
func getInBackground(url string) <-chan getResult {
	done := make(chan getResult, 1)
	go func() {
		res, err := http.Get(url)
		if err != nil {
			done <- getResult{err: err}
			return
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		done <- getResult{res: res, body: string(b), err: err}
	}()
	return done
}

// awaitHandler waits for a request sent by getInBackground to reach its handler, and fails the test if the request
// ends first or does not arrive in time.
func awaitHandler(t *testing.T, entered <-chan bool, done <-chan getResult) {
	t.Helper()
	select {
	case <-entered:
	case r := <-done:
		if r.err != nil {
			t.Fatalf("the request ended before reaching its handler: %v", r.err)
		}
		t.Fatalf("the request ended before reaching its handler: %d %s", r.res.StatusCode, r.body)
	case <-time.After(8 * time.Second):
		t.Fatal("the request did not reach its handler")
	}
}

// TestHTTPIngress_PortInUse verifies that an ingress whose port is in use fails its startup, rather than report a
// healthy start.
func TestHTTPIngress_PortInUse(t *testing.T) {
	// No t.Parallel: binds a real OS port
	assert := testarossa.For(t)

	// First ingress binds :22081 and keeps serving for the test's lifetime.
	svc1 := NewService()
	svc1.SetPorts("22081")
	app := application.New()
	app.Add(svc1)
	app.RunInTest(t)

	// Second ingress on the same port. Its startup must fail on the bind, not race a timer.
	svc2 := NewService()
	svc2.SetPorts("22081")
	svc2.SetDeployment(connector.TESTING)
	svc2.SetPlane("portinuse")

	startCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := svc2.Startup(startCtx)
	if assert.Error(err, "second ingress must fail to bind an in-use port") {
		assert.Contains(strings.ToLower(err.Error()), "address already in use")
	} else {
		svc2.Shutdown(startCtx)
	}
}

func TestHTTPIngress_OnChangedAllowedHosts(t *testing.T) { // MARKER: AllowedHosts
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22021") // Avoid contention on the default port with parallel tests
	svc.SetAllowedUncredentialedOrigins("https://other.example")

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		connector.New("allowed.hosts").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("ANY", "ok"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.SetAllowedHosts(value)
			assert.NoError(err)
		})
	*/

	send := func(method string, host string, headers ...string) int {
		return sendWithHost(method, "http://localhost:22021/allowed.hosts/ok", host, headers...)
	}

	t.Run("listed_hosts_served", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedHosts("app.example, *.tenants.example")
		assert.NoError(err)
		assert.Equal(http.StatusOK, send("GET", "app.example"))
		assert.Equal(http.StatusOK, send("GET", "APP.example:22021"))
		assert.Equal(http.StatusOK, send("GET", "a.tenants.example"))
		assert.Equal(http.StatusMisdirectedRequest, send("GET", "tenants.example"))
		assert.Equal(http.StatusMisdirectedRequest, send("GET", "evil.example"))
		assert.Equal(http.StatusMisdirectedRequest, send("GET", "localhost:22021"))
	})

	t.Run("ip_addresses_always_served", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedHosts("app.example")
		assert.NoError(err)
		assert.Equal(http.StatusOK, send("GET", "10.0.0.5:22021"))
		assert.Equal(http.StatusOK, send("GET", "127.0.0.1:22021"))
		assert.Equal(http.StatusOK, send("GET", "[::1]:22021"))
	})

	t.Run("forwarded_host_ignored", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedHosts("app.example")
		assert.NoError(err)
		assert.Equal(http.StatusMisdirectedRequest, send("GET", "internal.example", "X-Forwarded-Host", "app.example"))
		assert.Equal(http.StatusOK, send("GET", "app.example", "X-Forwarded-Host", "evil.example"))
	})

	t.Run("no_host_served", func(t *testing.T) {
		assert := testarossa.For(t)

		// An HTTP/1.0 request may come without a Host, as some health checks send it; no browser does
		err := svc.SetAllowedHosts("app.example")
		assert.NoError(err)
		conn, err := net.DialTimeout("tcp", "localhost:22021", 4*time.Second)
		if !assert.NoError(err) {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(4 * time.Second))
		_, err = conn.Write([]byte("GET /allowed.hosts/ok HTTP/1.0\r\n\r\n"))
		assert.NoError(err)
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if assert.NoError(err) {
			res.Body.Close()
			assert.Equal(http.StatusOK, res.StatusCode)
		}
	})

	t.Run("empty_serves_any_host_outside_local", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetAllowedHosts("")
		assert.NoError(err)
		assert.Equal(http.StatusOK, send("GET", "evil.example"))
	})

	t.Run("bad_entry_skipped_on_live_update", func(t *testing.T) {
		assert := testarossa.For(t)

		// Tightening an empty list with a value that has a port and an entry that names no hostname
		err := svc.SetAllowedHosts("")
		assert.NoError(err)
		assert.Equal(http.StatusOK, send("GET", "evil.example"))
		err = svc.SetAllowedHosts("app.example:443, a*b.example")
		assert.NoError(err)
		assert.Equal(http.StatusOK, send("GET", "app.example"))
		assert.Equal(http.StatusMisdirectedRequest, send("GET", "evil.example"))
		assert.Equal(http.StatusMisdirectedRequest, send("GET", "a*b.example"))

		// The active policy is the one a restart would build from the same value
		fresh, _, _ := parseAllowedHosts(svc.AllowedHosts(), svc.Deployment())
		assert.Equal(fresh, svc.allowedHosts.Load())
	})
}

func TestHTTPIngress_SameOrigin(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22022") // Avoid contention on the default port with parallel tests
	svc.SetAllowedUncredentialedOrigins("https://other.example")

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		connector.New("same.origin").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Ok",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("ANY", "ok"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	httpClient := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	send := func(method string, host string, headers ...string) (status int, allowOrigin string) {
		req, err := http.NewRequest(method, "http://localhost:22022/same.origin/ok", nil)
		if !assert.NoError(err) {
			return 0, ""
		}
		req.Host = host
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		res, err := httpClient.Do(req)
		if !assert.NoError(err) {
			return 0, ""
		}
		res.Body.Close()
		return res.StatusCode, res.Header.Get("Access-Control-Allow-Origin")
	}

	// With an origin list, a listed origin is admitted
	status, allowOrigin := send("POST", "app.example", "Origin", "https://other.example")
	assert.Equal(http.StatusOK, status)
	assert.Equal("https://other.example", allowOrigin)

	// The browser's same-origin mark admits the page's own origin, as behind a TLS-terminating proxy, with no CORS
	// headers, which a same-origin read does not need
	status, allowOrigin = send("POST", "app.example", "Origin", "https://app.example", "Sec-Fetch-Site", "same-origin")
	assert.Equal(http.StatusOK, status)
	assert.Equal("", allowOrigin)
	status, _ = send("POST", "app.example", "Origin", "http://app.example", "Sec-Fetch-Site", "cross-site")
	assert.Equal(http.StatusForbidden, status)

	// Without the mark, an https origin naming the host is admitted, as a WebSocket handshake from Chromium, with no
	// CORS headers, so a page of the other scheme admitted by mistake cannot read the response
	status, allowOrigin = send("POST", "app.example", "Origin", "https://app.example")
	assert.Equal(http.StatusOK, status)
	assert.Equal("", allowOrigin)
	status, _ = send("POST", "app.example:8443", "Origin", "https://app.example:8443")
	assert.Equal(http.StatusOK, status)
	status, _ = send("POST", "app.example", "Origin", "https://evil.example")
	assert.Equal(http.StatusForbidden, status)

	// Without the mark, an http origin is not, outside LOCAL, including a rebound page
	status, _ = send("POST", "app.example", "Origin", "http://app.example")
	assert.Equal(http.StatusForbidden, status)
	status, _ = send("POST", "evil.example", "Origin", "http://evil.example")
	assert.Equal(http.StatusForbidden, status)

	// With no origin list, nothing is refused and no Access-Control-Allow-Origin is sent
	err := svc.SetAllowedUncredentialedOrigins("")
	assert.NoError(err)
	status, allowOrigin = send("POST", "app.example", "Origin", "https://evil.example")
	assert.Equal(http.StatusOK, status)
	assert.Equal("", allowOrigin)
	status, allowOrigin = send("POST", "app.example", "Origin", "https://app.example")
	assert.Equal(http.StatusOK, status)
	assert.Equal("", allowOrigin)
}

// sendWithHost sends a request to the URL with the Host header set to host and the headers given as name and value
// pairs, and returns the status code of the response, or 0 if there was none.
func sendWithHost(method string, url string, host string, headers ...string) int {
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		return 0
	}
	req.Host = host
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	httpClient := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := httpClient.Do(req)
	if err != nil {
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}

// sendTarget sends a GET with the request target as is, which http.Client may not, and returns the status code of the
// response, or 0 if there is none.
func sendTarget(port string, target string) int {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 4*time.Second)
	if err != nil {
		return 0
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(4 * time.Second))
	_, err = conn.Write([]byte("GET " + target + " HTTP/1.1\r\nHost: app.example\r\nConnection: close\r\n\r\n"))
	if err != nil {
		return 0
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}

func TestHTTPIngress_OnChangedTrustedProxies(t *testing.T) { // MARKER: TrustedProxies
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22023") // Avoid contention on the default port with parallel tests

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		connector.New("trusted.proxies").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("ClientIP",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte(frame.Of(r).ClientIP()))
					return nil
				},
				sub.At("GET", "client-ip"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	httpClient := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	clientIP := func(xff string, headers ...string) string {
		req, err := http.NewRequest("GET", "http://localhost:22023/trusted.proxies/client-ip", nil)
		if err != nil {
			return "error"
		}
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		res, err := httpClient.Do(req)
		if err != nil {
			return "error"
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	isLoopback := func(ip string) bool {
		return ip == "127.0.0.1" || ip == "::1"
	}

	t.Run("empty_attributes_to_the_peer", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetTrustedProxies("")
		assert.NoError(err)
		assert.True(isLoopback(clientIP("")))
		assert.True(isLoopback(clientIP("192.0.2.1")))
	})

	t.Run("untrusted_peer_is_the_client", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetTrustedProxies("10.0.0.0/8")
		assert.NoError(err)
		assert.True(isLoopback(clientIP("192.0.2.1")))
	})

	t.Run("trusted_peer_reads_x_forwarded_for", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetTrustedProxies("127.0.0.1, ::1, 10.0.0.0/8")
		assert.NoError(err)
		assert.Equal("192.0.2.1", clientIP("192.0.2.1"))
		assert.Equal("192.0.2.1", clientIP("6.6.6.6, 192.0.2.1, 10.0.0.5"))
		assert.Equal("", clientIP(""))
		assert.Equal("", clientIP("10.0.0.5"))
		assert.Equal("", clientIP("unknown"))

		// A client IP the client claims is stripped, even when the walk finds none to replace it
		assert.Equal("", clientIP("", frame.HeaderClientIP, "1.2.3.4"))
	})

	t.Run("bad_entry_skipped_on_live_update", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetTrustedProxies("127.0.0.1, not-an-address, ::1")
		assert.NoError(err)
		assert.Equal("192.0.2.1", clientIP("192.0.2.1"))

		// The active list is the one a restart would build from the same value
		fresh, _ := parseTrustedProxies(svc.TrustedProxies())
		assert.Equal(fresh, svc.trustedProxyPrefixes())
	})
}

func TestHTTPIngress_EnterMiddlewareSetsBaggage(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Initialize the microservice under test, with a project middleware at Enter that sets baggage
	svc := NewService()
	svc.SetPorts("22024") // Avoid contention on the default port with parallel tests
	svc.Middleware().InsertAfter(Enter, "SetBaggage", func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) error {
			frame.Of(r).SetBaggage("Suitcase", "Clothes")
			return next(w, r)
		}
	})

	// Run the testing app
	app := application.New()
	app.Add(
		svc,
		connector.New("enter.baggage").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Baggage",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte(frame.Of(r).Baggage("Suitcase")))
					return nil
				},
				sub.At("GET", "baggage"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	// InternalHeaders runs before Enter, so the baggage reaches the microservice
	httpClient := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := httpClient.Get("http://localhost:22024/enter.baggage/baggage")
	if assert.NoError(err) {
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Equal("Clothes", string(b))
	}
}

// TestHTTPIngress_DeclaredContentLength checks that a response to HEAD keeps the length its handler declares, and that
// a response to another method that has no body is sent with a length of 0, so that the client does not wait for it.
func TestHTTPIngress_DeclaredContentLength(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	port := "22076"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	file := connector.New("declared.length.example")
	file.Subscribe("File",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Length", "1234")
			return nil
		},
		sub.At("ANY", "file"), sub.Web(),
	)
	file.Subscribe("Text",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", "4352")
			if r.Method != http.MethodHead {
				w.Write(bytes.Repeat([]byte("a"), 4352))
			}
			return nil
		},
		sub.At("ANY", "text"), sub.Web(),
	)
	app := application.New()
	app.Add(svc, file)
	app.RunInTest(t)

	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Head("http://127.0.0.1:" + port + "/declared.length.example/file")
	if assert.NoError(err) {
		res.Body.Close()
		assert.Expect(
			res.StatusCode, http.StatusOK,
			res.ContentLength, int64(1234),
		)
	}
	res, err = client.Get("http://127.0.0.1:" + port + "/declared.length.example/file")
	if assert.NoError(err) {
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		assert.Expect(
			err, nil,
			res.StatusCode, http.StatusOK,
			res.ContentLength, int64(0),
			len(body), 0,
		)
	}

	// A HEAD that the GET would answer compressed gets its headers, without the length that only the body can tell
	textURL := "http://127.0.0.1:" + port + "/declared.length.example/text"
	req, _ := http.NewRequest(http.MethodHead, textURL, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err = client.Do(req)
	if assert.NoError(err) {
		res.Body.Close()
		assert.Expect(
			res.Header.Get("Content-Encoding"), "gzip",
			res.Header.Values("Content-Length"), []string(nil),
			res.ContentLength, int64(-1),
		)
		assert.Contains(res.Header.Values("Vary"), "Accept-Encoding")
	}
	req, _ = http.NewRequest(http.MethodGet, textURL, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err = client.Do(req)
	if assert.NoError(err) {
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		assert.Expect(
			err, nil,
			res.Header.Get("Content-Encoding"), "gzip",
			res.ContentLength, int64(len(body)),
		)
		assert.True(len(body) < 4352)
	}
	req, _ = http.NewRequest(http.MethodHead, textURL, nil)
	req.Header.Set("Accept-Encoding", "identity")
	res, err = client.Do(req)
	if assert.NoError(err) {
		res.Body.Close()
		assert.Expect(
			res.Header.Get("Content-Encoding"), "",
			res.ContentLength, int64(4352),
		)
	}
}

// TestHTTPIngress_TLSPortAddedByConfigChange checks that a port that a config change makes TLS serves the pair that
// made it TLS at once, rather than once the certificate store next polls the directory.
func TestHTTPIngress_TLSPortAddedByConfigChange(t *testing.T) {
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)

	port := "22077"
	otherPort := "22078"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	// Write a pair for the port after the store loaded, then change the config so the port becomes TLS
	roots := x509.NewCertPool()
	roots.AddCert(writeTestCert(t, port))
	err := svc.SetPorts(httpingressapi.PortsStr(port + " tls, " + otherPort))
	if !assert.NoError(err) {
		return
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{ServerName: "localhost", RootCAs: roots},
		},
	}
	res, err := client.Get("https://127.0.0.1:" + port + "/anything.example/")
	if assert.NoError(err) {
		res.Body.Close()
	}
}

// TestHTTPIngress_TLSPortNeedsCertificate checks that a TLS port does not open without a certificate to serve.
func TestHTTPIngress_TLSPortNeedsCertificate(t *testing.T) {
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts("22029")
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	err := svc.SetPorts("22029, 22030 tls")
	if assert.Error(err) {
		assert.Contains(err.Error(), "no TLS certificate")
	}
	_, err = net.Dial("tcp", "127.0.0.1:22030")
	assert.Error(err)
}

// TestHTTPIngress_CookieOfUncredentialedOrigin checks that the login cookie that a browser attaches to a form does not count if
// another site posts the form, unless the config trusts it with credentials.
func TestHTTPIngress_CookieOfUncredentialedOrigin(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts("22035")
	tester := connector.New("tester.client")
	pages := connector.New("pages.example")
	pages.Subscribe("Transfer", func(w http.ResponseWriter, r *http.Request) error {
		w.Write([]byte(r.Header.Get("Cookie")))
		return nil
	}, sub.At("POST", "transfer"), sub.Web(), sub.RequiredClaims("sub"))
	app := application.New()
	app.Add(
		accesstoken.NewService(),
		bearertoken.NewService(),
		svc,
		tester,
		pages,
	)
	app.RunInTest(t)

	token, err := bearertokenapi.NewClient(tester).Mint(t.Context(), map[string]any{"sub": "someone@example.com"})
	assert.NoError(err)
	post := func(origin string, fetchSite string, inHeader bool) (statusCode int, body string) {
		req, err := http.NewRequest("POST", "http://127.0.0.1:22035/pages.example/transfer", strings.NewReader("amount=1000"))
		assert.NoError(err)
		req.Host = "app.example"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		if fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", fetchSite)
		}
		if inHeader {
			req.Header.Set("Authorization", "Bearer "+token)
		} else {
			req.Header.Set("Cookie", "theme=dark; Authorization="+token+"; lang=en")
		}
		res, err := http.DefaultClient.Do(req)
		if !assert.NoError(err) {
			return 0, ""
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		assert.NoError(err)
		return res.StatusCode, string(b)
	}

	err = svc.SetAllowedCredentialedOrigins("https://trusted.example")
	assert.NoError(err)
	for _, uncredentialed := range []string{"*", "https://other.example"} {
		err = svc.SetAllowedUncredentialedOrigins(httpingressapi.AllowedUncredentialedOriginsStr(uncredentialed))
		assert.NoError(err)

		statusCode, _ := post("https://other.example", "cross-site", false)
		assert.Equal(http.StatusUnauthorized, statusCode, uncredentialed)
		// Another site cannot send the header unless it has a token itself
		statusCode, _ = post("https://other.example", "cross-site", true)
		assert.Equal(http.StatusOK, statusCode, uncredentialed)
		// The site's own pages, with and without the header of newer browsers, and a trusted origin
		for _, tc := range [][]string{
			{"https://app.example", "same-origin"},
			{"https://app.example", ""},
			{"https://trusted.example", "cross-site"},
		} {
			statusCode, cookies := post(tc[0], tc[1], false)
			assert.Equal(http.StatusOK, statusCode, uncredentialed, tc)
			// The cookie of the token is removed, and no other
			assert.Equal("theme=dark; lang=en", cookies)
		}
	}
}

// TestHTTPIngress_MetricLabels checks that a client cannot add values of its own to the labels of the metrics.
func TestHTTPIngress_MetricLabels(t *testing.T) {
	// No parallel - Setting envars
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")
	assert := testarossa.For(t)

	svc := NewService()
	svc.SetPorts("22034")
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(
		svc,
		tester,
	)
	app.RunInTest(t)

	req, err := http.NewRequest("BREW", "http://127.0.0.1:22034/nosuch.example/x", nil)
	assert.NoError(err)
	req.Host = "app.example:1234"
	res, err := http.DefaultClient.Do(req)
	if assert.NoError(err) {
		res.Body.Close()
		assert.Equal(http.StatusNotImplemented, res.StatusCode)
	}

	res, err = controlapi.NewClient(tester).ForHost(Hostname).Metrics(t.Context(), "GET", "", nil)
	if !assert.NoError(err) {
		return
	}
	body, err := io.ReadAll(res.Body)
	assert.NoError(err)
	requests := ""
	for line := range strings.SplitSeq(string(body), "\n") {
		if strings.HasPrefix(line, "microbus_server_request_duration_seconds_count") && strings.Contains(line, `feature="ingress"`) {
			requests += line
		}
	}
	assert.Contains(requests, `method="OTHER"`)
	assert.Contains(requests, `port="22034"`)
	assert.NotContains(requests, "BREW")
	assert.NotContains(requests, "1234")
}

// TestHTTPIngress_ConnectionHeader checks that the Connection and Keep-Alive headers pass through the ingress neither
// way, nor Upgrade and Proxy-Connection to the client, so that a microservice cannot close the client's connection, over HTTP/1.1 or HTTP/2.
func TestHTTPIngress_ConnectionHeader(t *testing.T) {
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())

	port := "22082"
	roots := x509.NewCertPool()
	roots.AddCert(writeTestCert(t, port))

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port + " tls"))
	received := make(chan []string, 1)
	app := application.New()
	app.Add(
		svc,
		connector.New("connection.header").Init(func(c *connector.Connector) (err error) {
			return c.Subscribe("Close",
				func(w http.ResponseWriter, r *http.Request) error {
					received <- append(r.Header.Values("Connection"), r.Header.Values("Keep-Alive")...)
					w.Header().Set("Connection", "close")
					w.Header().Set("Keep-Alive", "timeout=5")
					w.Header().Set("Upgrade", "h2,h2c") // As Apache sends
					w.Header().Set("Proxy-Connection", "close")
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "close"),
				sub.Web(),
			)
		}),
	)
	app.RunInTest(t)

	for _, proto := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(proto, func(t *testing.T) {
			assert := testarossa.For(t)

			transport := &http.Transport{
				ForceAttemptHTTP2: proto == "HTTP/2.0",
				TLSClientConfig:   &tls.Config{ServerName: "localhost", RootCAs: roots},
			}
			defer transport.CloseIdleConnections()
			client := &http.Client{Timeout: 5 * time.Second, Transport: transport}
			for i := range 3 {
				reused := false
				ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
					GotConn: func(info httptrace.GotConnInfo) {
						reused = info.Reused
					},
				})
				req, err := http.NewRequestWithContext(ctx, "GET", "https://127.0.0.1:"+port+"/connection.header/close", nil)
				assert.NoError(err)
				req.Header.Set("Connection", "keep-alive")
				req.Header.Set("Keep-Alive", "timeout=5")
				res, err := client.Do(req)
				if !assert.NoError(err) {
					return
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				assert.NoError(err)
				assert.Expect(
					res.Proto, proto,
					string(body), "ok",
					res.Close, false,
					len(<-received), 0,
					len(res.Header.Values("Keep-Alive")), 0,
					len(res.Header.Values("Upgrade")), 0, // Go's client drops it over HTTP/2, but others fail the response
					len(res.Header.Values("Proxy-Connection")), 0,
					reused, i > 0,
				)
				time.Sleep(50 * time.Millisecond) // A GOAWAY would follow the response
			}
		})
	}
}

// writeTestCert writes a self-signed certificate for localhost and its key, named for the port, to the working
// directory.
func writeTestCert(t *testing.T, port string) *x509.Certificate {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(port+"-cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(port+"-key.pem", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// TestHTTPIngress_HostsWithoutCert verifies that the hostnames in AllowedHosts that no certificate serves on a TLS port
// are found, and looked up again when the certificates change.
func TestHTTPIngress_HostsWithoutCert(t *testing.T) {
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)

	port := 22088
	writeTestCert(t, "site") // Matched by its name, localhost

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(strconv.Itoa(port) + " tls"))
	svc.SetAllowedHosts("localhost, b.example, a.example, *.wildcard.example, 10.0.0.5")
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	assert.Equal([]string{"a.example", "b.example"}, svc.hostsWithoutCert(port))
	err := svc.SetAllowedHosts("localhost, *.wildcard.example")
	assert.NoError(err)
	assert.Len(svc.hostsWithoutCert(port), 0)
	err = svc.SetAllowedHosts("*")
	assert.NoError(err)
	assert.Len(svc.hostsWithoutCert(port), 0)

	// A default certificate for the port is served whatever the name
	err = svc.SetAllowedHosts("a.example")
	assert.NoError(err)
	assert.Equal([]string{"a.example"}, svc.hostsWithoutCert(port))
	writeTestCert(t, strconv.Itoa(port))
	svc.certs.ReloadIfChanged(t.Context()) // The store's own first check may have reloaded it already
	assert.Len(svc.hostsWithoutCert(port), 0)
}

// TestHTTPIngress_TLSPortStartedByRetry checks that a port the background retry starts serves the pair that arrived
// since the config change, rather than once the certificate store next polls the directory.
func TestHTTPIngress_TLSPortStartedByRetry(t *testing.T) {
	// No parallel - the certificate store reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)

	port := "22079"

	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	app := application.New()
	app.Add(svc)
	app.RunInTest(t)

	// The config change adds a port that is in use, so the retry takes it over
	occupied, err := net.Listen("tcp", ":22080")
	if !assert.NoError(err) {
		return
	}
	retryPort := strconv.Itoa(occupied.Addr().(*net.TCPAddr).Port)
	err = svc.SetPorts(httpingressapi.PortsStr(port + ", " + retryPort + " tls"))
	assert.Error(err)

	// The pair arrives and the port frees up before the retry
	roots := x509.NewCertPool()
	roots.AddCert(writeTestCert(t, retryPort))
	occupied.Close()

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{ServerName: "localhost", RootCAs: roots},
		},
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := client.Get("https://127.0.0.1:" + retryPort + "/anything.example/")
		if err == nil {
			res.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			assert.NoError(err)
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestHttpingress_LargeRequestHeaders checks that a request is refused when its headers do not fit the messages of the
// bus, and that one just below the limit arrives whole, also when its body takes several messages.
func TestHttpingress_LargeRequestHeaders(t *testing.T) {
	t.Parallel()

	svc := NewService()
	svc.SetPorts("22041") // Avoid contention on the default port with parallel tests
	app := application.New()
	app.Add(
		svc,
		connector.New("large.headers").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Echo",
				func(w http.ResponseWriter, r *http.Request) error {
					n, err := io.Copy(io.Discard, r.Body)
					if err != nil {
						return errors.Trace(err)
					}
					fmt.Fprintf(w, "%d %d", len(r.Header.Get("X-Large")), n)
					return nil
				},
				sub.At("POST", "echo"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	httpClient := http.Client{Timeout: 8 * time.Second}
	for _, bodySize := range []int{2, 3 << 20} {
		for headerSize, status := range map[int]int{
			30 << 10: http.StatusOK,
			40 << 10: http.StatusRequestHeaderFieldsTooLarge,
		} {
			t.Run(fmt.Sprintf("%d_%d", headerSize, bodySize), func(t *testing.T) {
				assert := testarossa.For(t)

				// The body is sent only once the headers are accepted
				body := strings.NewReader(strings.Repeat("x", bodySize))
				req, err := http.NewRequest("POST", "http://localhost:22041/large.headers/echo", body)
				assert.NoError(err)
				req.Header.Set("Expect", "100-continue")
				req.Header.Set("X-Large", strings.Repeat("x", headerSize))
				res, err := httpClient.Do(req)
				if !assert.NoError(err) {
					return
				}
				defer res.Body.Close()
				assert.Equal(status, res.StatusCode)
				if status == http.StatusOK {
					received, err := io.ReadAll(res.Body)
					assert.NoError(err)
					assert.Equal(fmt.Sprintf("%d %d", headerSize, bodySize), string(received))
				}
			})
		}
	}
}

// TestHTTPIngress_LongQuery checks that a query is limited only with the headers of the request, and that it reaches the
// microservice at the length it was sent, so that it fits the messages of the bus, also when its body takes several.
func TestHTTPIngress_LongQuery(t *testing.T) {
	t.Parallel()

	port := "22087"
	svc := NewService()
	svc.SetPorts(httpingressapi.PortsStr(port))
	app := application.New()
	app.Add(
		svc,
		connector.New("long.query").Init(func(c *connector.Connector) (err error) {
			c.Subscribe("Echo",
				func(w http.ResponseWriter, r *http.Request) error {
					n, err := io.Copy(io.Discard, r.Body)
					if err != nil {
						return errors.Trace(err)
					}
					fmt.Fprintf(w, "%d %d", len(r.URL.RawQuery), n)
					return nil
				},
				sub.At("POST", "echo"),
				sub.Web(),
			)
			return nil
		}),
	)
	app.RunInTest(t)

	httpClient := http.Client{Timeout: 8 * time.Second}
	for _, bodySize := range []int{2, 3 << 20} {
		for _, tc := range []struct {
			name   string
			query  string
			status int
		}{
			{"plain", "q=" + strings.Repeat("x", 30<<10), http.StatusOK},
			{"braces", "b={}&q=" + strings.Repeat(",", 30<<10), http.StatusOK}, // Three times longer if encoded again
			{"over_limit", "q=" + strings.Repeat("x", 40<<10), http.StatusRequestHeaderFieldsTooLarge},
		} {
			t.Run(fmt.Sprintf("%s_%d", tc.name, bodySize), func(t *testing.T) {
				assert := testarossa.For(t)

				// The body is sent only once the headers are accepted
				body := strings.NewReader(strings.Repeat("x", bodySize))
				req, err := http.NewRequest("POST", "http://127.0.0.1:"+port+"/long.query/echo?"+tc.query, body)
				assert.NoError(err)
				req.Header.Set("Expect", "100-continue")
				res, err := httpClient.Do(req)
				if !assert.NoError(err) {
					return
				}
				defer res.Body.Close()
				assert.Equal(tc.status, res.StatusCode)
				if tc.status == http.StatusOK {
					received, err := io.ReadAll(res.Body)
					assert.NoError(err)
					assert.Equal(fmt.Sprintf("%d %d", len(tc.query), bodySize), string(received))
				}
			})
		}
	}
}

func TestHTTPIngress_RelayToSocket(t *testing.T) { // MARKER: RelayToSocket
	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.RelayToSocket(ctx, "GET", "", nil)
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/
	testWebSocketRoundTrip(t)
}

func TestHTTPIngress_FindSockets(t *testing.T) { // MARKER: FindSockets
	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			connections, err := client.FindSockets(ctx, selector)
			assert.Expect(
				connections, expectedConnections,
				err, nil,
			)
		})
	*/
	testWebSocketCatalog(t, "list")
}

func TestHTTPIngress_AddSocketLabels(t *testing.T) { // MARKER: AddSocketLabels
	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.AddSocketLabels(ctx, selector, labels)
			assert.NoError(err)
		})
	*/
	testWebSocketCatalog(t, "add")
}

func TestHTTPIngress_RemoveSocketLabels(t *testing.T) { // MARKER: RemoveSocketLabels
	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.RemoveSocketLabels(ctx, selector, labels)
			assert.NoError(err)
		})
	*/
	testWebSocketCatalog(t, "remove")
}

func TestHTTPIngress_KillSockets(t *testing.T) { // MARKER: KillSockets
	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.KillSockets(ctx, selector)
			assert.NoError(err)
		})
	*/
	testWebSocketCatalog(t, "kill")
}

func TestHTTPIngress_OnChangedWebSocketsEnabled(t *testing.T) { // MARKER: WebSocketsEnabled
	testWebSocketsDisabled(t)
}

func TestHTTPIngress_ClientJS(t *testing.T) { // MARKER: ClientJS
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()
	svc.SetPorts("22036")

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := httpingressapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.ClientJS(ctx, "")
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/

	t.Run("checked_on_every_load", func(t *testing.T) {
		assert := testarossa.For(t)

		load := func(eTag string) *http.Response {
			req, err := http.NewRequest("GET", "http://localhost:22036/sockets/client.js", nil)
			assert.NoError(err)
			req.Header.Set("If-None-Match", eTag)
			req.Close = true // The shutdown waits for a connection that the client keeps unused
			res, err := http.DefaultClient.Do(req)
			if !assert.NoError(err) {
				t.FailNow()
			}
			defer res.Body.Close()
			return res
		}
		res := load("")
		assert.Equal(http.StatusOK, res.StatusCode)
		assert.True(strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript"))
		assert.Equal("no-cache", res.Header.Get("Cache-Control"))
		assert.Equal(http.StatusNotModified, load(res.Header.Get("Etag")).StatusCode)
	})

	t.Run("web_sockets_disabled", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.SetWebSocketsEnabled(false)
		assert.NoError(err)
		_, err = client.ClientJS(ctx, "")
		assert.Equal(http.StatusNotFound, errors.StatusCode(err))
	})
}

func TestHTTPIngress_SetSocketLabels(t *testing.T) { // MARKER: SetSocketLabels
	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.SetSocketLabels(ctx, selector, labels)
			assert.NoError(err)
		})
	*/
	testWebSocketCatalog(t, "set")
}

func TestHTTPIngress_AllocateSocket(t *testing.T) { // MARKER: AllocateSocket
	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			allocation, err := client.AllocateSocket(ctx, hostname)
			assert.Expect(
				allocation, expectedAllocation,
				err, nil,
			)
		})
	*/
	testSocketAllocation(t, "allocate")
}

func TestHTTPIngress_ClaimSocket(t *testing.T) { // MARKER: ClaimSocket
	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			hostname, sub, err := client.ClaimSocket(ctx, allocation)
			assert.Expect(
				hostname, expectedHostname,
				sub, expectedSub,
				err, nil,
			)
		})
	*/
	testSocketAllocation(t, "claim")
}

func TestHTTPIngress_LabelSocket(t *testing.T) { // MARKER: LabelSocket
	f, replicas, bases := newReplicasFixture(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.LabelSocket(ctx, address, labels)
			assert.NoError(err)
		})
	*/

	as := func(subject any) pub.Option {
		if subject == "" {
			return pub.Options()
		}
		return pub.Actor(map[string]any{"sub": subject})
	}
	// connect opens a connection of the user to the first replica, and returns its address
	connect := func(t *testing.T, subject any) (conn *websocket.Conn, address string) {
		t.Helper()
		allocation, err := f.api.WithOptions(as(subject)).AllocateSocket(f.ctx, chatroomHost)
		if err != nil {
			t.Fatal(err)
		}
		conn, _, err = openSocket(f.ctx, bases[0], allocation)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.CloseNow() })
		return conn, f.readAddress(conn)
	}
	// labeled returns the addresses of the connections that have the label
	labeled := func(t *testing.T, name string, value string) (addresses []string) {
		t.Helper()
		found, err := f.findWebSockets(httpingressapi.SocketSelector{name: {value}})
		if err != nil {
			t.Fatal(err)
		}
		for _, socket := range found {
			addresses = append(addresses, socket.Address)
		}
		return addresses
	}

	t.Run("at_any_replica", func(t *testing.T) {
		assert := testarossa.For(t)

		_, address := connect(t, "")
		_, other := connect(t, "")
		assert.NotEqual(address, other)
		for i, replica := range replicas {
			client := f.api.ForHost(replica.ID() + "." + httpingressapi.Hostname)
			err := client.LabelSocket(f.ctx, address, httpingressapi.SocketLabels{"room": {strconv.Itoa(i)}, "seat" + strconv.Itoa(i): {"taken"}})
			assert.NoError(err)
			assert.Equal([]string{address}, labeled(t, "room", strconv.Itoa(i)))
		}
		assert.Len(labeled(t, "room", "0"), 0) // Replaced
		assert.Equal([]string{address}, labeled(t, "seat0", "taken"))
	})

	t.Run("clears_a_label", func(t *testing.T) {
		assert := testarossa.For(t)
		_, address := connect(t, "")
		for _, none := range [][]string{{}, nil} {
			err := f.api.LabelSocket(f.ctx, address, httpingressapi.SocketLabels{"room": {"den"}, "seat": {"3"}})
			assert.NoError(err)
			err = f.api.LabelSocket(f.ctx, address, httpingressapi.SocketLabels{"room": none})
			assert.NoError(err)
			assert.Len(labeled(t, "room", "den"), 0)
			assert.Equal([]string{address}, labeled(t, "seat", "3"))
			for r := range httpingressapi.NewMulticastClient(f.gateway).
				SetSocketLabels(f.ctx, httpingressapi.SocketSelector{"seat": {"3"}}, httpingressapi.SocketLabels{"seat": none}) {
				assert.NoError(r.Get())
			}
			assert.Len(labeled(t, "seat", "3"), 0)
		}
		err := f.api.AddSocketLabels(f.ctx, httpingressapi.SocketSelector{"room": {}}, httpingressapi.SocketLabels{"seat": {"1"}})
		assert.Error(err) // A selector needs a value
	})

	t.Run("for_its_user_only", func(t *testing.T) {
		assert := testarossa.For(t)

		for _, tc := range []struct {
			owner, caller any
			status        int
		}{
			{12345, 54321, 0},                      // A sub that is not a string counts as none
			{"alice", 12345, http.StatusForbidden}, // So the caller has none
			{"a\nb", "", http.StatusForbidden},
			{"alice", "alice", 0},
			{"alice", "mallory", http.StatusForbidden},
			{"alice", "", http.StatusForbidden},
			{"", "mallory", 0},
			{"", "", 0},
		} {
			_, address := connect(t, tc.owner)
			for _, replica := range replicas {
				room := url.QueryEscape(fmt.Sprintf("of-%v-by-%v-at-%s", tc.owner, tc.caller, replica.ID()))
				client := f.api.ForHost(replica.ID() + "." + httpingressapi.Hostname).WithOptions(as(tc.caller))
				err := client.LabelSocket(f.ctx, address, httpingressapi.SocketLabels{"room": {room}})
				if tc.status != 0 {
					assert.Equal(tc.status, errors.StatusCode(err))
					assert.Len(labeled(t, "room", room), 0)
				} else {
					assert.NoError(err)
					assert.Equal([]string{address}, labeled(t, "room", room))
				}
			}
		}
	})

	t.Run("not_an_address", func(t *testing.T) {
		assert := testarossa.For(t)

		_, address := connect(t, "")
		prefix, _ := strings.CutSuffix(address, "."+httpingressapi.Hostname)
		conn, replica, _ := strings.Cut(prefix, ".")
		for _, invalid := range []string{
			"", conn, prefix, httpingressapi.Hostname, replica + "." + httpingressapi.Hostname, conn + "." + httpingressapi.Hostname,
			prefix + ".chatroom.example", prefix + ".evil." + httpingressapi.Hostname, address + ":888", address + "/x", "https://" + address,
			conn + ".loc-west." + httpingressapi.Hostname, "ext-." + replica + "." + httpingressapi.Hostname, address + "\n",
		} {
			err := f.api.LabelSocket(f.ctx, invalid, httpingressapi.SocketLabels{"room": {"lobby"}})
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err), invalid)
		}
		for _, id := range invalidSocketIDs {
			for _, invalid := range []string{
				"ext-" + id + "." + replica + "." + httpingressapi.Hostname, conn + ".id-" + id + "." + httpingressapi.Hostname,
			} {
				err := f.api.LabelSocket(f.ctx, invalid, httpingressapi.SocketLabels{"room": {"lobby"}})
				assert.Equal(http.StatusBadRequest, errors.StatusCode(err), "%q", invalid)
			}
		}
		assert.Len(labeled(t, "room", "lobby"), 0)
	})

	t.Run("gone", func(t *testing.T) {
		assert := testarossa.For(t)

		label := func(address string) {
			t.Helper()
			for _, replica := range replicas {
				client := f.api.ForHost(replica.ID() + "." + httpingressapi.Hostname)
				err := client.LabelSocket(f.ctx, address, httpingressapi.SocketLabels{"room": {"gone"}})
				assert.Equal(http.StatusGone, errors.StatusCode(err))
				assert.Equal("socket_gone", errors.FaultCode(err))
			}
		}
		// The client dropped it
		conn, address := connect(t, "")
		id, _, _ := strings.Cut(strings.TrimPrefix(address, "ext-"), ".")
		s, err := replicas[0].sockets.find(id)
		assert.NoError(err)
		conn.CloseNow()
		receiveSocketFixture(t, f.ctx, s.done)
		label(address)
		// The client has another one, though a call holds it open
		_, address = connect(t, "")
		id, _, _ = strings.Cut(strings.TrimPrefix(address, "ext-"), ".")
		s, err = replicas[0].sockets.find(id)
		assert.NoError(err)
		f.send(f.ctx, address, "/pending", nil)
		f.waitPending(s, 1)
		s.retire()
		label(address)
		// Its replica is gone
		label("ext-" + id + ".id-anotherreplica." + httpingressapi.Hostname)
	})
}

func TestHTTPIngress_HandOverSocketLabels(t *testing.T) { // MARKER: HandOverSocketLabels
	f, replicas, bases := newReplicasFixture(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.HandOverSocketLabels(ctx, address, successor, sub)
			assert.NoError(err)
		})
	*/

	// tab is a connection of a client, as its first message tells the client of it
	type tab struct {
		conn         *websocket.Conn
		s            *socket
		err          error  // Why it did not open
		Address      string `json:"address"`
		HasTakenOver bool   `json:"hasTakenOver"`
	}
	// start starts to open a connection of a client to a replica, in place of the one at an address, if any
	start := func(t *testing.T, replica int, subject string, replaced string) <-chan *tab {
		t.Helper()
		api := f.api
		if subject != "" {
			api = api.WithOptions(pub.Actor(map[string]any{"sub": subject}))
		}
		allocation, err := api.AllocateSocket(f.ctx, chatroomHost)
		if err != nil {
			t.Fatal(err)
		}
		if replaced != "" {
			allocation += "&replaces=" + replaced
		}
		opened := make(chan *tab, 1)
		go func() {
			tab := &tab{}
			tab.err = func() (err error) {
				tab.conn, _, err = openSocket(f.ctx, bases[replica], allocation)
				if err != nil {
					return err
				}
				_, wire, err := tab.conn.Read(f.ctx)
				if err != nil {
					return err
				}
				connected, err := parseFixtureFrame(wire)
				if err != nil {
					return err
				}
				err = json.Unmarshal(connected.body, tab)
				if err != nil {
					return err
				}
				id, _, _ := strings.Cut(strings.TrimPrefix(tab.Address, "ext-"), ".")
				tab.s, err = replicas[replica].sockets.find(id)
				return err
			}()
			opened <- tab
		}()
		return opened
	}
	// await waits for a connection that start opens
	await := func(t *testing.T, opened <-chan *tab) *tab {
		t.Helper()
		tab := receiveSocketFixture(t, f.ctx, opened)
		if tab.err != nil {
			t.Fatal(tab.err)
		}
		return tab
	}
	open := func(t *testing.T, replica int, subject string, replaced string) *tab {
		t.Helper()
		tab := await(t, start(t, replica, subject, replaced))
		t.Cleanup(func() { tab.conn.CloseNow() })
		return tab
	}
	label := func(t *testing.T, tab *tab, labels httpingressapi.SocketLabels) {
		t.Helper()
		err := f.api.LabelSocket(f.ctx, tab.Address, labels)
		if err != nil {
			t.Fatal(err)
		}
	}
	// labelsOf returns the labels of a connection, other than client, by which some tests select it
	labelsOf := func(tab *tab) map[string][]string {
		tab.s.svc.sockets.mu.Lock()
		defer tab.s.svc.sockets.mu.Unlock()
		labels := maps.Clone(tab.s.labels)
		delete(labels, "client")
		return labels
	}
	// at returns a client that calls one replica alone, as if the others got a multicast earlier or later
	at := func(replica int) httpingressapi.Client {
		return f.api.ForHost(replicas[replica].ID() + "." + httpingressapi.Hostname)
	}
	// giveUp has the client of a connection tell that it has another one
	giveUp := func(tab *tab) {
		tab.s.drain()
		m := f.read(tab.conn)
		for m.path != "/go-away" {
			m = f.read(tab.conn)
		}
		f.reply(tab.conn, m, "")
		f.waitReplaced(tab.s)
	}
	// drop drops connections, and waits until they ended
	drop := func(t *testing.T, tabs ...*tab) {
		t.Helper()
		for _, tab := range tabs {
			tab.conn.CloseNow()
			receiveSocketFixture(t, f.ctx, tab.s.done)
		}
	}
	const key = "Client0123456789"
	// startAndHold starts to open a connection to a replica in place of the old one, which is at the first replica, up to the checkpoint
	startAndHold := func(t *testing.T, replica int, old *tab, checkpoint string) (opened <-chan *tab, resume func()) {
		t.Helper()
		holder := replicas[replica]
		if checkpoint == checkpointSocketHandOver {
			holder = replicas[0]
		}
		reached, resume := holdAt(holder, checkpoint)
		opened = start(t, replica, "", old.Address)
		receiveSocketFixture(t, f.ctx, reached)
		return opened, resume
	}

	t.Run("gives_its_labels", func(t *testing.T) {
		for _, replica := range []int{0, 1} { // The same one, or another
			assert := testarossa.For(t)
			old := open(t, 0, "", "")
			assert.False(old.HasTakenOver)
			label(t, old, httpingressapi.SocketLabels{"room": {"lobby", "annex"}, "plan": {"free"}})
			successor := open(t, replica, "", old.Address)
			assert.True(successor.HasTakenOver)
			assert.Equal(map[string][]string{"room": {"annex", "lobby"}, "plan": {"free"}}, labelsOf(successor))
			assert.Equal(labelsOf(successor), labelsOf(old)) // It goes on as before
			found, err := f.findWebSockets(httpingressapi.SocketSelector{"room": {"lobby"}})
			assert.NoError(err)
			assert.Len(found, 2)
			drop(t, old, successor)
		}
	})

	t.Run("without_labels", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		successor := open(t, 1, "", old.Address)
		assert.True(successor.HasTakenOver) // Though there are none
		assert.Len(labelsOf(successor), 0)
	})

	t.Run("to_its_user_only", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "alice", "")
		err := f.api.WithOptions(pub.Actor(map[string]any{"sub": "alice"})).
			LabelSocket(f.ctx, old.Address, httpingressapi.SocketLabels{"room": {"lobby"}})
		assert.NoError(err)
		for _, subject := range []string{"mallory", ""} {
			other := open(t, 1, subject, old.Address)
			assert.False(other.HasTakenOver)
			assert.Len(labelsOf(other), 0)
		}
		assert.Len(old.s.successors, 0)
		assert.True(open(t, 1, "alice", old.Address).HasTakenOver)
		assert.False(open(t, 1, "alice", open(t, 0, "", "").Address).HasTakenOver) // They signed in since
	})

	t.Run("not_if_it_is_gone", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
		f.send(f.ctx, old.Address, "/pending", nil)
		f.read(old.conn)
		old.s.retire() // It is open for the call
		assert.False(open(t, 1, "", old.Address).HasTakenOver)
		drop(t, old)
		for _, replaced := range []string{
			old.Address, "ext-gone.id-anotherreplica." + httpingressapi.Hostname, "ext-gone.chatroom.example", "x",
		} {
			assert.False(open(t, 1, "", replaced).HasTakenOver)
		}
	})

	t.Run("passes_on_later_changes", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}, "plan": {"free"}})
		successor := open(t, 1, "", old.Address)
		// The client made the call before it heard of the successor
		label(t, old, httpingressapi.SocketLabels{"room": {"hall"}})
		assert.Equal([]string{"hall"}, labelsOf(successor)["room"])
		// The replica of the successor got these before it had the labels
		here := httpingressapi.SocketSelector{"room": {"hall"}}
		err := at(0).AddSocketLabels(f.ctx, here, httpingressapi.SocketLabels{"room": {"attic"}})
		assert.NoError(err)
		assert.Equal([]string{"attic", "hall"}, labelsOf(successor)["room"])
		err = at(0).SetSocketLabels(f.ctx, here, httpingressapi.SocketLabels{"plan": {"pro"}})
		assert.NoError(err)
		err = at(0).RemoveSocketLabels(f.ctx, here, httpingressapi.SocketLabels{"room": {"hall"}})
		assert.NoError(err)
		assert.Equal(map[string][]string{"room": {"attic"}, "plan": {"pro"}}, labelsOf(successor))

		// A selector that matches the old one only is not for the client, which has left that room
		label(t, successor, httpingressapi.SocketLabels{"room": {"cellar"}})
		err = at(0).SetSocketLabels(f.ctx, httpingressapi.SocketSelector{"room": {"attic"}}, httpingressapi.SocketLabels{"room": {"lobby"}})
		assert.NoError(err)
		assert.Equal([]string{"lobby"}, labelsOf(old)["room"])
		assert.Equal([]string{"cellar"}, labelsOf(successor)["room"])
		// But a call of the client is, also once it gave up the old one
		giveUp(old)
		label(t, old, httpingressapi.SocketLabels{"room": {"roof"}})
		assert.Equal([]string{"roof"}, labelsOf(successor)["room"])
	})

	// The replicas get a multicast at different moments
	t.Run("a_selector_reaches_the_old_one_late", func(t *testing.T) {
		assert := testarossa.For(t)
		inLobby, move := httpingressapi.SocketSelector{"room": {"lobby"}}, httpingressapi.SocketLabels{"room": {"hall"}}
		for _, checkpoint := range []string{
			"",                       // The replica of the new one gets it before that is there
			checkpointSocketTakeOver, // Or before it has the labels
			checkpointSocketHandOver, // Or as it has them, and gets changes from the old one only
		} {
			old := open(t, 0, "", "")
			label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
			resume := func() {}
			var opening <-chan *tab
			if checkpoint != "" {
				opening, resume = startAndHold(t, 1, old, checkpoint)
			}
			err := at(1).SetSocketLabels(f.ctx, inLobby, move)
			assert.NoError(err)
			if checkpoint == "" {
				opening = start(t, 1, "", old.Address)
			}
			resume()
			successor := await(t, opening)
			assert.Equal(map[string][]string{"room": {"lobby"}}, labelsOf(successor), checkpoint)
			giveUp(old)
			err = at(0).SetSocketLabels(f.ctx, inLobby, move)
			assert.NoError(err)
			assert.Equal([]string{"hall"}, labelsOf(successor)["room"])
			drop(t, old, successor)
		}
	})

	// The old one is gone by the time that its replica gets a change, which the one of the new one had too early
	t.Run("a_selector_reaches_the_replica_after_the_old_one_dropped", func(t *testing.T) {
		assert := testarossa.For(t)
		inLobby, move := httpingressapi.SocketSelector{"room": {"lobby"}}, httpingressapi.SocketLabels{"room": {"hall"}}
		old := open(t, 0, "", "")
		label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
		err := at(1).SetSocketLabels(f.ctx, inLobby, move)
		assert.NoError(err)
		successor := open(t, 1, "", old.Address)
		drop(t, old)
		assert.Equal(map[string][]string{"room": {"lobby"}}, labelsOf(successor))
		err = at(0).SetSocketLabels(f.ctx, inLobby, move)
		assert.NoError(err)
		assert.Equal(map[string][]string{"room": {"hall"}}, labelsOf(successor))
		drop(t, successor)
	})

	// Changes of which each is made once the one before it was answered take effect in this order, whenever the labels are given
	t.Run("changes_in_order", func(t *testing.T) {
		inRoom := func(room string) httpingressapi.SocketSelector { return httpingressapi.SocketSelector{"room": {room}} }
		ofClient := httpingressapi.SocketSelector{"client": {key}}
		// every makes a change by a selector at each replica, the one that does not hold the old connection first
		every := func(change string, selector httpingressapi.SocketSelector, labels httpingressapi.SocketLabels) error {
			for _, replica := range []int{1, 0} {
				var err error
				switch change {
				case changeAdd:
					err = at(replica).AddSocketLabels(f.ctx, selector, labels)
				case changeSet:
					err = at(replica).SetSocketLabels(f.ctx, selector, labels)
				case changeRemove:
					err = at(replica).RemoveSocketLabels(f.ctx, selector, labels)
				}
				if err != nil {
					return err
				}
			}
			return nil
		}
		for _, tc := range []struct {
			name   string
			change func(old *tab) error
			want   map[string][]string
		}{
			{"a_selector_and_then_a_call", func(old *tab) error {
				return errors.Join(
					every(changeSet, ofClient, httpingressapi.SocketLabels{"plan": {"standard"}}),
					f.api.LabelSocket(f.ctx, old.Address, httpingressapi.SocketLabels{"plan": {"premium"}}),
				)
			}, map[string][]string{"room": {"lobby"}, "plan": {"premium"}}},
			{"a_selector_and_then_a_match", func(old *tab) error {
				return errors.Join(
					every(changeAdd, inRoom("hall"), httpingressapi.SocketLabels{"badge": {"early"}}),
					f.api.LabelSocket(f.ctx, old.Address, httpingressapi.SocketLabels{"room": {"hall"}}),
				)
			}, map[string][]string{"room": {"hall"}}},
			{"a_marker", func(old *tab) error {
				return errors.Join(
					every(changeSet, ofClient, httpingressapi.SocketLabels{"marker": {"x"}}),
					every(changeRemove, inRoom("lobby"), httpingressapi.SocketLabels{"marker": {"x"}}),
					every(changeSet, httpingressapi.SocketSelector{"marker": {"x"}}, httpingressapi.SocketLabels{"badge": {"x"}}),
				)
			}, map[string][]string{"room": {"lobby"}}},
		} {
			for _, replica := range []int{0, 1} { // The new one is held by the same replica, or by another
				for _, checkpoint := range []string{checkpointSocketTakeOver, checkpointSocketHandOver, checkpointSocketTookOver} {
					t.Run(fmt.Sprintf("%s_%d_%s", tc.name, replica, checkpoint), func(t *testing.T) {
						assert := testarossa.For(t)
						// The replicas have another connection that is being replaced, so that one has the other make its changes all along
						other := open(t, 0, "", "")
						open(t, 1, "", other.Address)
						old := open(t, 0, "", "")
						label(t, old, httpingressapi.SocketLabels{"client": {key}, "room": {"lobby"}})
						opening, resume := startAndHold(t, replica, old, checkpoint)
						assert.NoError(tc.change(old))
						resume()
						successor := await(t, opening)
						defer successor.conn.CloseNow()
						assert.Equal(tc.want, labelsOf(old))
						assert.Equal(tc.want, labelsOf(successor))
						drop(t, old)
					})
				}
			}
		}
	})

	t.Run("the_new_one_misses_a_change", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		successor := open(t, 1, "", old.Address)
		hall := httpingressapi.SocketLabels{"room": {"hall"}}
		names := []string{httpingressapi.LabelSocket.Name, httpingressapi.RelabelSockets.Name}
		err := replicas[1].DeactivateSubscription(f.ctx, names...)
		assert.NoError(err)
		err = at(0).LabelSocket(f.ctx, old.Address, hall)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err)) // The caller is to try again
		err = at(0).SetSocketLabels(f.ctx, httpingressapi.SocketSelector{"client": {key}}, hall)
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
		assert.Len(labelsOf(successor), 0)
		err = replicas[1].ActivateSubscription(names...)
		assert.NoError(err)
		label(t, old, hall)
		assert.Equal([]string{"hall"}, labelsOf(successor)["room"])
	})

	t.Run("while_it_gives_its_labels", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		label(t, old, httpingressapi.SocketLabels{"client": {key}, "room": {"lobby"}, "plan": {"free"}, "team": {"red"}})
		opening, resume := startAndHold(t, 1, old, checkpointSocketHandOver)
		here := httpingressapi.SocketSelector{"client": {key}}
		for _, call := range []httpingressapi.Client{at(1), at(0)} {
			for _, err := range []error{
				call.AddSocketLabels(f.ctx, here, httpingressapi.SocketLabels{"team": {"blue"}}),
				call.RemoveSocketLabels(f.ctx, here, httpingressapi.SocketLabels{"plan": {"free"}}),
			} {
				assert.NoError(err)
			}
		}
		label(t, old, httpingressapi.SocketLabels{"room": {"hall"}})
		resume()
		successor := await(t, opening)
		defer successor.conn.CloseNow()
		assert.Equal(map[string][]string{"room": {"hall"}, "team": {"blue", "red"}}, labelsOf(successor))
	})

	t.Run("after_an_attempt_that_failed", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
		failed := open(t, 1, "", old.Address)
		drop(t, failed)
		label(t, old, httpingressapi.SocketLabels{"room": {"hall"}}) // Passed on to the one that is gone
		successor := open(t, 1, "", old.Address)
		assert.Equal(map[string][]string{"room": {"hall"}}, labelsOf(successor))
		label(t, old, httpingressapi.SocketLabels{"room": {"attic"}})
		assert.Equal([]string{"attic"}, labelsOf(successor)["room"])
	})

	t.Run("no_one_else_knows_the_new_one_before", func(t *testing.T) {
		for _, replica := range []int{0, 1} {
			for _, checkpoint := range []string{checkpointSocketTakeOver, checkpointSocketHandOver} {
				assert := testarossa.For(t)
				old := open(t, 0, "", "")
				label(t, old, httpingressapi.SocketLabels{"client": {key}, "room": {"lobby"}})
				opening, resume := startAndHold(t, replica, old, checkpoint)
				found, err := f.findWebSockets(httpingressapi.SocketSelector{"client": {key}})
				assert.NoError(err)
				if assert.Len(found, 1) {
					assert.Equal(old.Address, found[0].Address)
				}
				responses := f.fireOnMessage(httpingressapi.Select("client", key))
				m := f.read(old.conn)
				assert.Equal("/rooms/a%20b/on-message", m.path)
				f.reply(old.conn, m, "old")
				assert.Equal(map[string]string{old.Address: "old"}, repliesOf(t, responses))
				resume()
				successor := await(t, opening)
				found, err = f.findWebSockets(httpingressapi.SocketSelector{"client": {key}, "room": {"lobby"}})
				assert.NoError(err)
				assert.Len(found, 2)
				drop(t, old, successor)
			}
		}
	})

	t.Run("changed_just_before", func(t *testing.T) {
		for _, replica := range []int{0, 1} {
			assert := testarossa.For(t)
			old := open(t, 0, "", "")
			label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
			opening, resume := startAndHold(t, replica, old, checkpointSocketTookOver)
			// The old one handed over, and has the new one get these too
			err := at(0).SetSocketLabels(f.ctx, httpingressapi.SocketSelector{"room": {"lobby"}}, httpingressapi.SocketLabels{"plan": {"pro"}})
			assert.NoError(err)
			label(t, old, httpingressapi.SocketLabels{"room": {"hall"}})
			resume()
			successor := await(t, opening)
			assert.Equal(map[string][]string{"room": {"hall"}, "plan": {"pro"}}, labelsOf(successor))
			found, err := f.findWebSockets(httpingressapi.SocketSelector{"room": {"hall"}})
			assert.NoError(err)
			assert.Len(found, 2)
			drop(t, old, successor)
		}
	})

	t.Run("its_former_room_is_killed", func(t *testing.T) {
		for _, first := range []int{0, 1} {
			assert := testarossa.For(t)
			old := open(t, 0, "", "")
			label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
			opening, resume := startAndHold(t, 1, old, checkpointSocketHandOver) // The new one has the label
			inLobby := httpingressapi.SocketSelector{"room": {"lobby"}}
			for _, replica := range []int{first, 1 - first} {
				err := at(replica).SetSocketLabels(f.ctx, inLobby, httpingressapi.SocketLabels{"room": {"hall"}})
				assert.NoError(err)
			}
			for _, replica := range []int{first, 1 - first} {
				err := at(replica).KillSockets(f.ctx, inLobby)
				assert.NoError(err)
			}
			resume()
			successor := await(t, opening)
			assert.Equal(map[string][]string{"room": {"hall"}}, labelsOf(successor))
			f.send(f.ctx, successor.Address, "/next", nil)
			assert.Equal("/next", f.read(successor.conn).path) // It is open
			drop(t, old, successor)
		}
	})

	t.Run("a_replica_that_is_gone_is_forgotten", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		drop(t, open(t, 1, "", old.Address))
		err := replicas[1].DeactivateSubscription(f.ctx, httpingressapi.RelabelSockets.Name)
		assert.NoError(err)
		defer replicas[1].ActivateSubscription(httpingressapi.RelabelSockets.Name)
		change := func() error {
			return at(0).SetSocketLabels(f.ctx, httpingressapi.SocketSelector{"room": {"lobby"}}, httpingressapi.SocketLabels{"room": {"hall"}})
		}
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(change())) // It may hold the connection that the client moved to
		catalog := &replicas[0].sockets
		catalog.mu.Lock()
		catalog.handedTo[replicas[1].ID()] = time.Now().Add(-socketHandshakeTimeout - socketOverlap - time.Second)
		catalog.mu.Unlock()
		assert.NoError(change())
		drop(t, old)
	})

	t.Run("panics_before_it_is_known", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		replicas[1].seams.InjectN(faultPanicTookOver, 1)
		allocation, err := f.api.AllocateSocket(f.ctx, chatroomHost)
		assert.NoError(err)
		_, _, err = openSocket(f.ctx, bases[1], allocation+"&replaces="+old.Address)
		assert.Error(err)
		assert.Equal(1, replicas[1].seams.Trips(faultPanicTookOver))
		catalog := &replicas[1].sockets
		catalog.mu.Lock()
		defer catalog.mu.Unlock()
		assert.Len(catalog.awaiting, 0)
	})

	t.Run("the_answer_is_lost", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
		trips := replicas[0].seams.Trips(faultHandOverAnswer)
		replicas[0].seams.InjectN(faultHandOverAnswer, 1)
		accepted, resume := holdAt(replicas[1], checkpointSocketAccepted)
		opening := start(t, 1, "", old.Address)
		receiveSocketFixture(t, f.ctx, accepted)
		assert.Equal(trips+1, replicas[0].seams.Trips(faultHandOverAnswer))
		if !assert.Len(old.s.successors, 1) {
			return
		}
		attempted := old.s.successors[0]
		label(t, old, httpingressapi.SocketLabels{"room": {"hall"}}) // The old one passes it on
		resume()
		other := await(t, opening)
		defer other.conn.CloseNow()
		assert.False(other.HasTakenOver)
		assert.Len(labelsOf(other), 0) // Its client starts over
		assert.NotEqual(attempted, other.Address)
	})

	t.Run("the_old_one_ends_halfway", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
		opening, resume := startAndHold(t, 1, old, checkpointSocketHandOver) // The new one has the labels
		drop(t, old)
		resume()
		other := await(t, opening)
		defer other.conn.CloseNow()
		assert.False(other.HasTakenOver)
		assert.Len(labelsOf(other), 0)
	})

	t.Run("an_attempt_that_goes_on_after_the_next", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		label(t, old, httpingressapi.SocketLabels{"room": {"lobby"}})
		// The client gives up an attempt that waits at the other replica, which does not know yet
		reached, resume := holdAt(replicas[1], checkpointSocketTakeOver)
		allocation, err := f.api.AllocateSocket(f.ctx, chatroomHost)
		assert.NoError(err)
		ctx, cancel := context.WithCancel(f.ctx)
		abandoned := make(chan error, 1)
		go func() {
			_, _, err := openSocket(ctx, bases[1], allocation+"&replaces="+old.Address)
			abandoned <- err
		}()
		receiveSocketFixture(t, f.ctx, reached)
		cancel()
		assert.Error(receiveSocketFixture(t, f.ctx, abandoned))
		successor := open(t, 0, "", old.Address)
		resume()
		f.waitUntil("the attempt went on", func() bool {
			replicas[0].sockets.mu.Lock()
			defer replicas[0].sockets.mu.Unlock()
			return len(old.s.successors) == 2
		})
		label(t, old, httpingressapi.SocketLabels{"room": {"hall"}})
		assert.Equal([]string{"hall"}, labelsOf(successor)["room"])
	})

	t.Run("invalid", func(t *testing.T) {
		assert := testarossa.For(t)
		old := open(t, 0, "", "")
		client := httpingressapi.NewClient(replicas[1])
		first, second := client.ForHost(replicas[0].ID()+"."+httpingressapi.Hostname), client.ForHost(replicas[1].ID()+"."+httpingressapi.Hostname)
		err := second.HandOverSocketLabels(f.ctx, old.Address, old.Address, "") // Of another replica
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		err = first.HandOverSocketLabels(f.ctx, old.Address, "x", "")
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		err = first.HandOverSocketLabels(f.ctx, old.Address, old.Address, "mallory")
		assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	})
}

func TestHTTPIngress_RelabelSockets(t *testing.T) { // MARKER: RelabelSockets
	f, replicas, bases := newReplicasFixture(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.RelabelSockets(ctx, selector, change, labels)
			assert.NoError(err)
		})
	*/

	// open opens a connection to a replica, in place of the one at an address, if any
	open := func(replica int, replaced string) (address string) {
		allocation, err := f.api.AllocateSocket(f.ctx, chatroomHost)
		if err != nil {
			t.Fatal(err)
		}
		if replaced != "" {
			allocation += "&replaces=" + replaced
		}
		conn, _, err := openSocket(f.ctx, bases[replica], allocation)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.CloseNow() })
		if replaced == "" {
			f.label(conn, httpingressapi.SocketLabels{"audience": {"here"}})
		}
		return f.readAddress(conn)
	}
	here := httpingressapi.SocketSelector{"audience": {"here"}}
	second := httpingressapi.NewClient(replicas[0]).ForHost(replicas[1].ID() + "." + httpingressapi.Hostname) // For the first replica

	t.Run("of_those_that_it_gave_labels", func(t *testing.T) {
		assert := testarossa.For(t)
		open(1, "")
		successor := open(1, open(0, ""))
		for _, tc := range []struct {
			change string
			value  string
			want   int // Connections in the lobby
		}{
			{"set", "lobby", 1}, {"add", "hall", 1}, {"remove", "lobby", 0}, {"add", "lobby", 1}, {"set", "hall", 0},
		} {
			err := second.RelabelSockets(f.ctx, here, tc.change, httpingressapi.SocketLabels{"room": {tc.value}})
			assert.NoError(err)
			found, err := f.findWebSockets(httpingressapi.SocketSelector{"room": {"lobby"}})
			assert.NoError(err)
			if assert.Len(found, tc.want, "%+v", tc) && tc.want > 0 {
				assert.Equal(successor, found[0].Address) // The other one gets a change by itself
			}
		}
	})

	t.Run("invalid", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, tc := range []struct {
			selector httpingressapi.SocketSelector
			change   string
			labels   httpingressapi.SocketLabels
		}{
			{here, "replace", httpingressapi.SocketLabels{"room": {"lobby"}}},
			{here, "", httpingressapi.SocketLabels{"room": {"lobby"}}},
			{nil, "set", httpingressapi.SocketLabels{"room": {"lobby"}}},
		} {
			err := second.RelabelSockets(f.ctx, tc.selector, tc.change, tc.labels)
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err), "%+v", tc)
		}
	})
}

func TestHTTPIngress_InheritSocketLabels(t *testing.T) { // MARKER: InheritSocketLabels
	f, replicas, bases := newReplicasFixture(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := client.InheritSocketLabels(ctx, address, labels)
			assert.NoError(err)
		})
	*/

	// The replicas give labels in TestHTTPIngress_HandOverSocketLabels
	t.Run("only_to_one_that_awaits_them", func(t *testing.T) {
		assert := testarossa.For(t)
		allocation, err := f.api.AllocateSocket(f.ctx, chatroomHost)
		assert.NoError(err)
		conn, _, err := openSocket(f.ctx, bases[0], allocation)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		address := f.readAddress(conn)
		_, suffix, _ := strings.Cut(address, ".")
		lobby := httpingressapi.SocketLabels{"room": {"lobby"}}
		for _, tc := range []struct {
			replica int
			address string
			labels  httpingressapi.SocketLabels
			status  int
		}{
			{0, address, lobby, http.StatusGone},
			{1, address, lobby, http.StatusBadRequest},
			{0, "ext-gone." + suffix, lobby, http.StatusGone},
		} {
			client := httpingressapi.NewClient(replicas[1]).ForHost(replicas[tc.replica].ID() + "." + httpingressapi.Hostname)
			err := client.InheritSocketLabels(f.ctx, tc.address, tc.labels)
			assert.Equal(tc.status, errors.StatusCode(err), "%+v", tc)
		}
		found, err := f.findWebSockets(httpingressapi.SocketSelector{"room": {"lobby"}})
		assert.NoError(err)
		assert.Len(found, 0)
	})
}

func TestHTTPIngress_OnObserveOpenSockets(t *testing.T) { // MARKER: OpenSockets
	// No parallel - Setting envars
	env.Push("MICROBUS_PROMETHEUS_EXPORTER", "1")
	defer env.Pop("MICROBUS_PROMETHEUS_EXPORTER")
	f := newSocketFixture(t, true)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.OnObserveOpenSockets(ctx)
			assert.NoError(err)
		})
	*/

	// metric returns the value of a metric that has the labels, or "" if there is none
	metric := func(t *testing.T, name string, labels string) string {
		t.Helper()
		res, err := controlapi.NewClient(f.gateway).ForHost(Hostname).Metrics(f.ctx, "GET", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(body), "\n") {
			if strings.HasPrefix(line, name+"{") && strings.Contains(line, `hostname="`+chatroomHost+`"`) && strings.Contains(line, labels) {
				return line[strings.LastIndex(line, " ")+1:]
			}
		}
		return ""
	}
	open := func(t *testing.T) string { return metric(t, "microbus_websocket_open_connections", "") }
	closed := func(t *testing.T, reason string) string {
		return metric(t, "microbus_websocket_closed_connections_total", `reason="`+reason+`"`)
	}

	t.Run("open_and_closed", func(t *testing.T) {
		assert := testarossa.For(t)
		assert.Equal("", open(t))
		conn1, _, id1 := f.dial()
		_, _, id2 := f.dial()
		s1, s2 := f.socket(id1), f.socket(id2)
		assert.Equal("2", open(t))
		for _, reason := range socketCloseReasons {
			assert.Equal("0", closed(t, reason))
		}
		conn1.CloseNow()
		receiveSocketFixture(t, f.ctx, s1.done)
		assert.Equal("1", open(t))
		assert.Equal("1", closed(t, "closed"))
		err := f.kill(id2)
		assert.NoError(err)
		receiveSocketFixture(t, f.ctx, s2.done)
		assert.Equal("0", open(t)) // And not the last value
		assert.Equal("1", closed(t, "killed"))
	})

	t.Run("closing", func(t *testing.T) {
		assert := testarossa.For(t)
		_, _, id := f.dial()
		s := f.socket(id)
		assert.Equal("1", open(t))
		s.mu.Lock()
		s.beginClosingLocked("shutdown") // As one that the drain drops at its deadline, which then does not wait
		s.mu.Unlock()
		assert.Equal("0", open(t))
		s.terminate("shutdown")
		receiveSocketFixture(t, f.ctx, s.done)
		assert.Equal("1", closed(t, "shutdown"))
	})

	t.Run("replaced", func(t *testing.T) {
		assert := testarossa.For(t)
		conn, _, id := f.dial()
		f.readAddress(conn)
		s := f.socket(id)
		s.drain()
		m := f.read(conn)
		f.reply(conn, m, "")
		f.endOverlap(s)
		_, _, err := conn.Read(f.ctx)
		assert.Equal(websocket.StatusGoingAway, websocket.CloseStatus(err))
		receiveSocketFixture(t, f.ctx, s.done)
		assert.Equal("1", closed(t, "replaced"))
		assert.Equal("1", closed(t, "killed"))
	})
}

// TestHTTPIngress_ForcedTraces checks which responses of the ingress force their trace, in PROD, where only the traces
// that are forced are exported.
func TestHTTPIngress_ForcedTraces(t *testing.T) {
	// No parallel - sets environment variables, and the configurator reads the working directory
	t.Chdir(t.TempDir())
	assert := testarossa.For(t)
	ctx := t.Context()

	var mux sync.Mutex
	spans := ""
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/traces") {
			mux.Lock()
			spans += string(body)
			mux.Unlock()
		}
	}))
	defer collector.Close()
	for name, value := range map[string]string{
		"MICROBUS_DEPLOYMENT":         connector.PROD,
		"MICROBUS_PLANE":              utils.RandomIdentifier(12),
		"OTEL_EXPORTER_OTLP_ENDPOINT": collector.URL,
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
	} {
		env.Push(name, value)
		defer env.Pop(name)
	}

	port := "22089"
	err := os.WriteFile("config.yaml", []byte(Hostname+":\n  Ports: "+port+"\n  AllowedHosts: localhost\n"), 0o600)
	assert.NoError(err)
	svc := NewService()
	svc.Middleware().Append("Fail", func(next connector.HTTPHandler) connector.HTTPHandler {
		return func(w http.ResponseWriter, r *http.Request) (err error) {
			statusCode, _ := strconv.Atoi(r.URL.Query().Get("status"))
			return errors.New("failed", statusCode)
		}
	})
	app := application.New() // RunInTest would run it in TESTING, where every trace is exported
	app.Add(configurator.NewService())
	app.Add(svc)
	err = app.Startup(ctx)
	if err != nil && strings.Contains(err.Error(), "insecure transport") {
		t.Skip("PROD does not start over NATS without TLS")
	}
	if !assert.NoError(err) {
		return
	}
	forced := map[int]bool{
		http.StatusBadRequest:          false,
		http.StatusInternalServerError: true,
		http.StatusServiceUnavailable:  false,
		http.StatusGatewayTimeout:      true,
	}
	for statusCode := range forced {
		res, err := http.Get(fmt.Sprintf("http://localhost:%s/any/fail-%d?status=%d", port, statusCode, statusCode))
		if assert.NoError(err) {
			res.Body.Close()
			assert.Equal(statusCode, res.StatusCode)
		}
	}
	err = app.Shutdown(ctx) // Exports the spans
	assert.NoError(err)

	mux.Lock()
	defer mux.Unlock()
	for statusCode, isForced := range forced {
		assert.Equal(isForced, strings.Contains(spans, fmt.Sprintf("/any/fail-%d", statusCode)), statusCode)
	}
}
