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

package embedder

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"

	"github.com/microbus-io/fabric/exampleservices/embedder/embedderapi"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/pyvenv"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ embedderapi.Client
)

/*
Service implements the embedder.example microservice.

It runs a sentence-transformers model in a local Python subprocess, with the [github.com/microbus-io/pyvenv] module.
Its Embed and Similarity endpoints call the model and are available once Python is initialized on the demo page.
The model is loaded when Python starts, and stays in memory for the calls that follow.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	venv *pyvenv.Venv

	initMu     sync.Mutex
	initStatus string // "not_started" | "pending" | "ready" | "error"
	initError  string
}

// OnStartup is called when the microservice is started up. It prepares the Python venv but does not start it, so that you
// can watch the installation on the demo page. A microservice that always needs Python also starts the venv here, in the
// background.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("this example runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	sources, err := readPythonSources()
	if err != nil {
		return errors.Trace(err)
	}
	svc.venv, err = pyvenv.New(pyvenv.Config{
		Sources:          sources,
		Requirements:     parseRequirements(pythonRequirements),
		MaxWorkers:       svc.MaxWorkers(),
		Logger:           svc,
		LivenessCallback: svc.onVenvLiveness,
	})
	if err != nil {
		return errors.Trace(err)
	}
	svc.setInitStatus("not_started", "")
	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	if svc.venv != nil {
		// Take the Python endpoints off the bus, and let their calls in flight complete, before the venv closes
		err := svc.deactivatePythonSubs(ctx)
		if err != nil {
			svc.LogError(ctx, "Deactivating python subs", "error", err)
		}
		err = svc.venv.Close(ctx)
		if err != nil {
			svc.LogError(ctx, "Closing python venv failed", "error", err)
		}
	}
	return nil
}

// onVenvLiveness reacts to async venv lifecycle transitions. StateReady activates the
// python-tagged subscriptions and flips initStatus to "ready"; StateDied deactivates them
// and starts the venv again. Start failures (no StateReady, so no StateDied) are handled by
// startVenvInBackground.
func (svc *Service) onVenvLiveness(state pyvenv.State, err error) {
	ctx := svc.Lifetime()
	switch state {
	case pyvenv.StateReady:
		err = svc.activatePythonSubs()
		if err != nil {
			svc.LogError(ctx, "Activating python subs", "error", err)
		}
		svc.setInitStatus("ready", "")
	case pyvenv.StateDied:
		svc.LogWarn(ctx, "Python venv died", "error", err)
		err = svc.deactivatePythonSubs(ctx)
		if err != nil {
			svc.LogError(ctx, "Deactivating python subs", "error", err)
		}
		svc.setInitStatus("pending", "")
		err = svc.startVenvInBackground(ctx)
		if err != nil {
			svc.LogWarn(ctx, "Python venv not restarted", "error", err)
		}
	}
}

// startVenvInBackground launches the start of the venv, which can take minutes. The caller sets initStatus to
// "pending" first. If the start succeeds, onVenvLiveness flips it to "ready".
func (svc *Service) startVenvInBackground(ctx context.Context) error {
	err := svc.Go(ctx, func(ctx context.Context) error {
		err := svc.StartPyVenv(ctx)
		if err != nil {
			svc.LogError(ctx, "Starting python venv failed", "error", err)
			svc.setInitStatus("error", err.Error())
		}
		return nil
	})
	return errors.Trace(err)
}

func (svc *Service) setInitStatus(status, msg string) {
	svc.initMu.Lock()
	svc.initStatus = status
	svc.initError = msg
	svc.initMu.Unlock()
}

/*
Embed returns the sentence embedding of a text, a vector that represents its meaning. Use it to search or group texts
by meaning. To compare two texts, use Similarity instead. Embed is available once Python is initialized on the demo
page.
*/
func (svc *Service) Embed(ctx context.Context, text string) (vector []float64, err error) { // MARKER: Embed
	if svc.venv == nil || !svc.venv.Ready() {
		return nil, errors.New("venv not ready", http.StatusServiceUnavailable)
	}
	in := embedderapi.EmbedIn{
		Text: text,
	}
	var out embedderapi.EmbedOut
	err = svc.venv.CallAndAwait(ctx, "embed", in, &out)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return out.Vector, nil
}

/*
Similarity returns how close two texts are in meaning, as the cosine similarity of their embeddings. A higher score
means that they are closer. Similarity is available once Python is initialized on the demo page.
*/
func (svc *Service) Similarity(ctx context.Context, a string, b string) (score float64, err error) { // MARKER: Similarity
	if svc.venv == nil || !svc.venv.Ready() {
		return 0, errors.New("venv not ready", http.StatusServiceUnavailable)
	}
	in := embedderapi.SimilarityIn{
		A: a,
		B: b,
	}
	var out embedderapi.SimilarityOut
	err = svc.venv.CallAndAwait(ctx, "similarity", in, &out)
	if err != nil {
		return 0, errors.Trace(err)
	}
	return out.Score, nil
}

/*
Demo serves a web page on which to initialize Python and try out Embed and Similarity.
*/
func (svc *Service) Demo(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Demo
	err = svc.WriteResTemplate(w, "demo.html", nil)
	return errors.Trace(err)
}

/*
DemoInit starts Python in the background and responds with the status, without waiting for Python to be ready. If
Python is starting or ready already, DemoInit only responds with the status. Call it again to retry a start that
failed.
*/
func (svc *Service) DemoInit(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: DemoInit
	svc.initMu.Lock()
	switch svc.initStatus {
	case "pending", "ready":
		status := svc.initStatus
		svc.initMu.Unlock()
		return writeJSON(w, map[string]any{"status": status})
	}
	svc.initStatus = "pending"
	svc.initError = ""
	svc.initMu.Unlock()

	err = svc.startVenvInBackground(r.Context())
	if err != nil {
		return errors.Trace(err)
	}
	return writeJSON(w, map[string]any{"status": "pending"})
}

/*
DemoStatus reports the status of Python and its latest output, as a long poll. Send the ETag of the last response in
the If-None-Match header, and DemoStatus waits for a change before it responds. If nothing changes, it responds with
a 204 shortly before the request times out, and the client can ask again. Without the header, it responds at once.
*/
func (svc *Service) DemoStatus(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: DemoStatus
	clientETag := r.Header.Get("If-None-Match")
	deadline, hasDeadline := r.Context().Deadline()

	const tickInterval = 500 * time.Millisecond
	const safetyMargin = 1 * time.Second

	for {
		snap := svc.demoStatusSnapshot()
		if snap.etag != clientETag {
			w.Header().Set("ETag", snap.etag)
			return writeJSON(w, map[string]any{
				"status":  snap.status,
				"message": snap.message,
				"logs":    snap.logs,
			})
		}

		if hasDeadline && time.Until(deadline) <= safetyMargin {
			w.Header().Set("ETag", snap.etag)
			w.WriteHeader(http.StatusNoContent)
			return nil
		}

		err := svc.Sleep(r.Context(), tickInterval)
		if err != nil {
			return errors.Trace(err)
		}
	}
}

// demoSnapshot captures the current status, error message, and tailed log buffer, plus a
// SHA-1 ETag over the combination. ETag changes when any of the three changes.
type demoSnapshot struct {
	status, message, logs, etag string
}

func (svc *Service) demoStatusSnapshot() demoSnapshot {
	svc.initMu.Lock()
	status := svc.initStatus
	if status == "" {
		status = "not_started"
	}
	msg := svc.initError
	svc.initMu.Unlock()

	logs := ""
	if svc.venv != nil {
		logs = string(svc.venv.TailStdOut()) + string(svc.venv.TailStdErr())
	}

	h := sha1.New()
	h.Write([]byte(status))
	h.Write([]byte{0})
	h.Write([]byte(msg))
	h.Write([]byte{0})
	h.Write([]byte(logs))
	etag := `"` + hex.EncodeToString(h.Sum(nil)) + `"`

	return demoSnapshot{status: status, message: msg, logs: logs, etag: etag}
}

func writeJSON(w http.ResponseWriter, body any) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	err := httpx.MarshalPayload(w, body)
	return errors.Trace(err)
}
