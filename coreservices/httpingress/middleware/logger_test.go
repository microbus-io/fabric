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
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

// pathLogger records the level and the path argument of every log call.
type pathLogger struct {
	mux    sync.Mutex
	levels []string
	paths  []string
}

func (l *pathLogger) record(level string, args ...any) {
	l.mux.Lock()
	defer l.mux.Unlock()
	l.levels = append(l.levels, level)
	for i := 0; i+1 < len(args); i += 2 {
		if args[i] == "path" {
			l.paths = append(l.paths, args[i+1].(string))
		}
	}
}

func (l *pathLogger) LogDebug(ctx context.Context, msg string, args ...any) {
	l.record("Debug", args...)
}
func (l *pathLogger) LogInfo(ctx context.Context, msg string, args ...any) { l.record("Info", args...) }
func (l *pathLogger) LogWarn(ctx context.Context, msg string, args ...any) { l.record("Warn", args...) }
func (l *pathLogger) LogError(ctx context.Context, msg string, args ...any) {
	l.record("Error", args...)
}

func TestLogger_PathIsValidAndBounded(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	logger := &pathLogger{}
	mw := Logger(logger)
	r, _ := http.NewRequest("GET", "http://app.example/svc/path", nil)
	// A path rewritten after the ingress's checks, with invalid bytes that each take three bytes once replaced
	r.URL.Path = "/" + strings.Repeat("\xffa", 300)
	_ = mw(func(w http.ResponseWriter, r *http.Request) error {
		return errors.New("failed", http.StatusBadRequest)
	})(httpx.NewResponseRecorder(), r)

	assert.Len(logger.paths, 2)
	for _, path := range logger.paths {
		assert.True(utf8.ValidString(path))
		assert.True(len(path) <= 512, len(path))
		assert.True(strings.HasSuffix(path, "..."))
	}
}

func TestLogger_Level(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for statusCode, level := range map[int]string{
		http.StatusNotFound:            "Info",
		http.StatusBadRequest:          "Info",
		http.StatusInternalServerError: "Error",
		http.StatusServiceUnavailable:  "Error",
	} {
		logger := &pathLogger{}
		r, _ := http.NewRequest("GET", "http://app.example/svc/path", nil)
		_ = Logger(logger)(func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("failed", statusCode)
		})(httpx.NewResponseRecorder(), r)
		assert.Equal([]string{"Info", level}, logger.levels, statusCode)
	}
}
