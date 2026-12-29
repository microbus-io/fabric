package myservice

import (
	"context"
	"embed"
	"io/fs"
	"slices"
	"sort"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/pyvenv"
)

//go:embed *.py
var pythonSources embed.FS

//go:embed requirements.txt
var pythonRequirements []byte

// StartPyVenv synchronously starts the Python venv: pip install (skipped if requirements
// haven't changed), spawn the worker, load the embedded sources. Returns when the worker
// is Ready or on error. Production startup launches this in the background from OnStartup;
// tests opt in by calling it directly when they want to exercise the real Python path.
func (svc *Service) StartPyVenv(ctx context.Context) error {
	err := svc.venv.Start(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// onVenvLiveness reacts to async venv lifecycle transitions. StateReady activates the
// python-tagged subscriptions so calls into the venv accept traffic. StateDied deactivates
// them so callers get a 404 undelivered until recovery completes.
func (svc *Service) onVenvLiveness(state pyvenv.State, err error) {
	ctx := svc.Lifetime()
	switch state {
	case pyvenv.StateReady:
		err = svc.activatePythonSubs()
		if err != nil {
			svc.LogError(ctx, "Activating python subs", "error", err)
		}
	case pyvenv.StateDied:
		svc.LogWarn(ctx, "Python venv died", "error", err)
		err = svc.deactivatePythonSubs(ctx)
		if err != nil {
			svc.LogError(ctx, "Deactivating python subs", "error", err)
		}
		// Recover: restart the venv in the background. svc.venv.Start reuses the on-disk
		// venv and skips pip install if requirements are unchanged.
		svc.Go(ctx, func(ctx context.Context) error {
			err := svc.venv.Start(ctx)
			if err != nil {
				svc.LogError(ctx, "Restarting python venv failed", "error", err)
			}
			return nil
		})
	}
}

// activatePythonSubs brings every "python"-tagged subscription onto the bus.
func (svc *Service) activatePythonSubs() error {
	err := svc.ActivateSubscription(svc.pythonSubs()...)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// deactivatePythonSubs takes every "python"-tagged subscription off the bus, and waits for the calls in flight to
// complete: for as long as ctx allows, or during shutdown for up to half of the time left of its budget, after which
// they are cancelled.
// Non-Python subs stay reachable so the microservice can keep serving control-plane and UI traffic while the venv
// recovers.
func (svc *Service) deactivatePythonSubs(ctx context.Context) error {
	err := svc.DeactivateSubscription(ctx, svc.pythonSubs()...)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// pythonSubs returns the names of the "python"-tagged subscriptions. Matching the tag keeps Python endpoints
// separate from any other manual subscriptions the microservice may own.
func (svc *Service) pythonSubs() []string {
	var names []string
	for _, s := range svc.Subscriptions() {
		if slices.Contains(s.Tags, "python") {
			names = append(names, s.Name)
		}
	}
	return names
}

// parseRequirements splits requirements.txt into a list of pip packages, skipping blank lines
// and comments.
func parseRequirements(data []byte) []string {
	var pkgs []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pkgs = append(pkgs, line)
	}
	return pkgs
}

// readPythonSources walks the embedded *.py files and returns their contents in the order they
// should be Define-loaded into the venv: all helpers alphabetically first, then service.py
// last so service.py can reference names from earlier modules.
func readPythonSources() ([]string, error) {
	entries, err := fs.ReadDir(pythonSources, ".")
	if err != nil {
		return nil, errors.Trace(err)
	}
	var names []string
	hasServicePy := false
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".py") {
			continue
		}
		if e.Name() == "service.py" {
			hasServicePy = true
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if hasServicePy {
		names = append(names, "service.py")
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		data, err := fs.ReadFile(pythonSources, name)
		if err != nil {
			return nil, errors.Trace(err)
		}
		out = append(out, string(data))
	}
	return out, nil
}
