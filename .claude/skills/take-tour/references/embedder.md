# Embedder

The `embedder.example` microservice demonstrates how a Go microservice can use a real Python library (here, `sentence-transformers`) for its core compute. It loads the `all-MiniLM-L6-v2` model in a local subprocess, in a Python virtual environment of its own, via the [`github.com/microbus-io/pyvenv`](https://github.com/microbus-io/pyvenv) module and exposes typed Go endpoints that delegate to it via `svc.venv.CallAndAwait`.

The microservice is already running as part of the example app. The Python venv is *not* started at OnStartup; the user explicitly triggers it from the demo page so the multi-second cost of `pip install sentence-transformers` and the model download is obvious rather than hidden. Skip this step if the user does not have `python3` on `$PATH` or does not want to download ~80MB on first run.

Present the demo link:

- http://localhost:8080/embedder.example/demo - interactive UI; click "Initialize Python VM" to start the venv (20-60 seconds on first run; the venv is in a temp directory that is deleted at shutdown, so it is built again after each restart of the app). Once the status flips to "ready", the page exposes Embed and Similarity action cards.

Once the venv is ready, these direct REST calls also work:

- http://localhost:8080/embedder.example/similarity?a=cat&b=feline - cosine similarity between two strings
- http://localhost:8080/embedder.example/embed?text=hello - returns the 384-dimensional embedding

Explain the lifecycle to the user:

- The microservice's `OnStartup` constructs the `*pyvenv.Venv` but does not start it. The bus accepts the microservice for control-plane traffic immediately; the Python subprocess is not spawned until the user clicks Initialize.
- `Embed` and `Similarity` are subscribed with `sub.Manual()` and `sub.Tag("python")` so they stay off-bus until pyvenv's `LivenessCallback` fires `StateReady`. The microservice's `onVenvLiveness` handler activates the python-tagged subs at that point. Before that, calls to `/embed` or `/similarity` get a 404 `undelivered`.
- `Demo`, `DemoInit`, and `DemoStatus` are *not* manual and are reachable immediately. The page long-polls `DemoStatus` to surface tailed `pip install` and Python stdout/stderr while the venv warms up.
- If the Python subprocess dies unexpectedly after going Ready, the `LivenessCallback` fires `StateDied`; the microservice deactivates Python subs and schedules a fresh `Start` in the background. Recovery is fast since the on-disk venv is reused.
- `OnShutdown` first takes the python-tagged subs off the bus and lets their calls in flight complete, then calls `svc.venv.Close(ctx)` to kill the subprocess and clean up the on-disk venv.

**Explore more** (offer, optional): walk through `service.go`, `python.go`, and `service.py` (at the microservice's root, alongside the Go files) to show how the Go side delegates to Python via `svc.venv.CallAndAwait` and how the manual-subscription pattern is wired.

Return to the Example Menu.
