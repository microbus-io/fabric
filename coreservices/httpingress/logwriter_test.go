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

package httpingress

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/microbus-io/testarossa"
)

// levelLogger records the messages of the log by their level, and the texts that are logged with them.
type levelLogger struct {
	mux      sync.Mutex
	messages map[string][]string
	texts    []string
}

func (l *levelLogger) record(level string, msg string, args []any) {
	l.mux.Lock()
	defer l.mux.Unlock()
	if l.messages == nil {
		l.messages = map[string][]string{}
	}
	l.messages[level] = append(l.messages[level], msg)
	l.texts = append(l.texts, fmt.Sprint(args...))
}

// count returns the number of messages of the level, once there are as many as expected, or after a while.
func (l *levelLogger) count(level string, expected int) int {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		l.mux.Lock()
		n := len(l.messages[level])
		l.mux.Unlock()
		if n >= expected || time.Now().After(deadline) {
			return n
		}
	}
}

func (l *levelLogger) Lifetime() context.Context { return context.Background() }
func (l *levelLogger) LogDebug(ctx context.Context, msg string, args ...any) {
	l.record("debug", msg, args)
}
func (l *levelLogger) LogInfo(ctx context.Context, msg string, args ...any) {
	l.record("info", msg, args)
}
func (l *levelLogger) LogWarn(ctx context.Context, msg string, args ...any) {
	l.record("warn", msg, args)
}
func (l *levelLogger) LogError(ctx context.Context, msg string, args ...any) {
	l.record("error", msg, args)
}

// TestHTTPIngress_ClientFaultsAreNotErrors checks that what a client does wrong on a connection is not logged as an error, and
// that a failure of the server is.
func TestHTTPIngress_ClientFaultsAreNotErrors(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	logger := &levelLogger{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("failure of the server")
	}))
	server.Config.ErrorLog = newHTTPLogger(logger)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	address := server.Listener.Addr().String()

	// Not TLS
	conn, err := net.Dial("tcp", address)
	if assert.NoError(err) {
		conn.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		io.ReadAll(conn)
		conn.Close()
	}
	assert.Equal(0, logger.count("info", 0))

	// Not HTTP/2, a first frame that is not SETTINGS, and a GOAWAY with an error
	preface := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	settings := "\x00\x00\x00\x04\x00\x00\x00\x00\x00"
	goAway := "\x00\x00\x08\x07\x00\x00\x00\x00\x00" + "\x00\x00\x00\x00" + "\x00\x00\x00\x02"
	for i, sent := range []string{
		strings.Repeat("x", 40),
		preface + "\x00\x00\x00\x01\x00\x00\x00\x00\x00",
		preface + settings + goAway,
	} {
		conn, err := tls.Dial("tcp", address, &tls.Config{
			InsecureSkipVerify: true,
			NextProtos:         []string{"h2"},
		})
		if !assert.NoError(err) {
			continue
		}
		conn.Write([]byte(sent))
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		io.ReadAll(conn)
		conn.Close()
		assert.Equal(i+1, logger.count("info", i+1))
	}
	assert.Equal(0, logger.count("error", 0))

	// A panic is an error over either protocol
	for i, http2 := range []bool{true, false} {
		client := &http.Client{
			Transport: &http.Transport{
				ForceAttemptHTTP2: http2,
				TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
			},
		}
		_, err := client.Get(server.URL)
		assert.Error(err)
		assert.Equal(i+1, logger.count("error", i+1))
	}

	// The message is a label of a metric, so what differs between clients is logged beside it
	logger.mux.Lock()
	defer logger.mux.Unlock()
	for level, messages := range logger.messages {
		for _, message := range messages {
			assert.Equal("HTTP server", message, level)
		}
	}
	texts := strings.Join(logger.texts, "\n")
	assert.Contains(texts, "127.0.0.1:")
	assert.Contains(texts, "bogus greeting")
	assert.Contains(texts, "failure of the server")
}
