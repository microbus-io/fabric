# embedder.example

## Design Rationale

### Purpose

Embedder is the worked example for the framework's Python integration via
[`github.com/microbus-io/pyvenv`](https://github.com/microbus-io/pyvenv). It shows the full
Go-Python bridge end-to-end: a real sentence-transformers model loaded in a Python venv that
the microservice owns directly, two typed Go endpoints (`Embed`, `Similarity`) that delegate
via `pyvenv.Venv.CallAndAwait`, and a demo HTML page that exercises both endpoints from a browser.

It exists primarily as documentation and as a smoke test that the manual-subscription pattern
works in practice. It is bundled in `main/main.go`, which has no effect on an environment without
Python, since the virtual environment starts only when a user asks for it on the demo page.

### Why sentence-transformers

The MiniLM all-MiniLM-L6-v2 model is the lightest realistic AI workload that demonstrates the
framework's value proposition: there is no good Go equivalent for sentence embeddings, and the
model is ~80MB on disk and runs on CPU. It exercises pip install (a non-trivial install), Python
module-level model loading (loads on import inside the worker), and JSON-frame call/response
without requiring a GPU or any external API key.

### Why the microservice owns the Python subprocess

The microservice owns its Python subprocess the same way it owns its SQL connection (compare
`microbus-io/sequel`). Local pipe, no bus round-trip per call, no envID/callID indirection,
no idle eviction or keep-alive heartbeats: `pyvenv.Venv.CallAndAwait` returns synchronously and the
operational surface is "a library import." This is the right shape because the relationship
is 1:1 in practice: one upstream replica owns one venv, identical seeding across replicas,
load balancing distributes requests. Bus-level multi-tenancy buys nothing the canonical
pattern uses.

### How the lifecycle works

The flow is:

1. `OnStartup` reads embedded `*.py` sources and `requirements.txt`, constructs a
   `pyvenv.Venv` with `MaxWorkers` and a `LivenessCallback`, and returns. The venv is
   **not** started yet. The demo page surfaces an "Initialize Python VM" button that
   triggers the actual start. This is intentional: it makes the multi-second cost of
   `pip install sentence-transformers` and the model download obvious, and surfaces the
   pip output in the UI's tailed-log pane.
2. `OnStartup` sets `initStatus = "not_started"`.
3. The user opens `/demo`. The page calls `GET /demo/status`, sees `"not_started"`, and
   shows the Initialize button.
4. The user clicks Initialize. `POST /demo/init` flips `initStatus` to `"pending"` and
   launches `svc.venv.Start(ctx)` with `startVenvInBackground`. The endpoint returns immediately.
5. The page polls `GET /demo/status` (long-polled, ETag-driven). Each response includes the
   current status plus the most recent stdout+stderr from the venv (via
   `svc.venv.TailStdOut()` / `TailStdErr()`).
6. When `pyvenv.Venv.Start` finishes successfully, having bootstrapped, run pip install
   (skipped once it succeeded, until the venv is closed), defined the embedded sources and
   seen the worker ready, the `LivenessCallback` fires `StateReady`. That handler activates
   the python-tagged subscriptions via `svc.ActivateSubscription` and flips `initStatus` to
   `"ready"`.
7. On failure (pip install fails, model import fails, ctx expires before ready) `Start`
   returns an error to the goroutine of `startVenvInBackground`, which flips `initStatus` to `"error"`
   with the message, and the user can retry. The `LivenessCallback` does **not** fire `StateDied` in this case,
   since pyvenv's contract is that StateDied only follows StateReady.
8. If the worker dies post-Ready (subprocess crash), the `LivenessCallback` fires
   `StateDied`. The handler deactivates the python-tagged subscriptions, flips `initStatus` back
   to `"pending"` and starts the venv again. Only the first start waits for the user: from then
   on the microservice recovers on its own, as one that starts its venv in `OnStartup` does.

`Embed` and `Similarity` are subscribed with `sub.Manual()` and `sub.Tag("python")` so they
don't accept traffic until `activatePythonSubs` brings them online from inside the
LivenessCallback. The 503 guard on `!svc.venv.Ready()` inside each handler is defense-in-depth.
The `/demo` web endpoints are untagged and activate normally during startup, so the UI stays
reachable even while the venv is starting or recovering.

`OnShutdown` first takes the python-tagged subscriptions off with `deactivatePythonSubs`, which waits for their
calls in flight to complete, then calls `svc.venv.Close(ctx)`, which kills the subprocess, drains pending calls with
`ErrClosed`, and removes the on-disk venv directory. The subscriptions are manual, so they take requests through
`OnShutdown` until the microservice takes them off, and the venv must outlive them.

### Why the demo page is one HTML file

Same convention as `chatbox.example` and the other tour examples. One self-contained HTML file
with vanilla JS that drives three endpoints: `POST /demo/init` to kick off venv start, `GET
/demo/status` to poll progress and pull tailed logs, and `GET /embed` + `GET /similarity` to
run the action endpoints once the venv is ready. The page hides the action cards behind a
setup card until `status == "ready"`, then swaps them in.

The JS has to switch between the setup and the action states reactively as the polling reports
transitions, so `.hidden` toggles on one page are simpler than two templates plus client-side
navigation.

### Result handling in Go

`pyvenv.Venv.CallAndAwait` unmarshals the JSON returned by the Python function into its `result`
argument. So `Embed` passes a pointer to an `embedderapi.EmbedOut` and returns `out.Vector`,
with no `map[string]any` in between. The Python functions still return dicts (`{"vector":
[...]}`, `{"score": float}`), which map to the `json:"vector"` / `json:"score"` tags on
`EmbedOut` / `SimilarityOut`.

### Testing

The tests never install packages or load the model. `TestEmbedder_DemoInit` covers the lifecycle
that this microservice wires, including the recovery from a crash, by swapping `svc.venv` for one
whose Python source has stand-ins for `embed` and `similarity`. It skips where `python3` has no
`venv` module. What `service.py` computes has no test here, and pip-install is covered by
pyvenv's own integration tests.

### When not to use as a template

If you are writing a non-AI Python microservice (data-frame transforms, pandas pipelines,
scientific computing), copy the structure of this example but write your own `service.py` and
`requirements.txt`. The pyvenv module is generic; only the Python side is domain-specific.

If you need sub-millisecond latency, pyvenv is not the right primitive: a local pipe and JSON
round-trip adds a cost of its own to every call, however fast the workload.
