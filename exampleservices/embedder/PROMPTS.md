## Prompt: Worked example for `add-python-microservice`

Build the canonical example that proves the Go-Python bridge works end-to-end. It should:

- Load a real sentence-transformers model (`all-MiniLM-L6-v2`) in a local subprocess, in a Python virtual environment of its own, via [`github.com/microbus-io/pyvenv`](https://github.com/microbus-io/pyvenv).
- Expose two typed Go endpoints: `Embed(text) -> []float64` returns the embedding vector, and `Similarity(a, b) -> float64` returns the cosine similarity between two strings.
- Serve a small `/demo` HTML page styled like the other tour examples (chatbox, calculator) that exercises both endpoints from a browser.
- Use the manual-subscription pattern: `OnStartup` constructs the `*pyvenv.Venv` but does not start it. The demo page has an "Initialize Python VM" button whose endpoint launches `svc.venv.Start(ctx)` in the background via `svc.Go`, and long-polls an endpoint for the status and the latest output of Python; `Embed` and `Similarity` are subscribed with `sub.Manual()` and `sub.Tag("python")` so callers get a 404 `undelivered` until the venv reaches `StateReady` and the LivenessCallback brings the python-tagged subs onto the bus.
- If the Python process dies, take the python-tagged subs off the bus and start the venv again in the background.
- Be bundled in `main/main.go`. Environments without Python are unaffected, since the venv starts only when a user asks for it.

The example serves both as documentation for the `add-python-microservice` skill and as a smoke test for the manual-subscription primitive in a realistic Python-backed microservice.
