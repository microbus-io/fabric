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
	"embed"
	"io/fs"
	"slices"
	"sort"
	"strings"

	"github.com/microbus-io/errors"
)

//go:embed *.py
var pythonSources embed.FS

//go:embed requirements.txt
var pythonRequirements []byte

// StartPyVenv starts the Python venv, and returns when the Python code is loaded and ready for calls, or with an error.
// The first start installs the requirements, which can take minutes. Later ones skip the installation if it succeeded.
// Call StartPyVenv in a test that needs to run the real Python code.
func (svc *Service) StartPyVenv(ctx context.Context) error {
	return errors.Trace(svc.venv.Start(ctx))
}

// activatePythonSubs brings every "python"-tagged subscription onto the bus. Called from the
// pyvenv.LivenessCallback when the venv reaches StateReady.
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
// Non-Python endpoints, such as /demo, stay reachable while the venv recovers.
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
