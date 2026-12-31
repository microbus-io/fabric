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

// Package env loads environment variables from env.yaml and env.local.yaml files into the OS environment when the process
// starts, following the conventions of dotenv: a variable that is already set is not overridden.
package env

import (
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

// pushEntry records the OS env state captured by a Push so that Pop can restore it.
type pushEntry struct {
	priorValue string
	priorSet   bool
}

var (
	pushed  = map[string][]pushEntry{}
	skipped []string // Files, by the last Load
	mux     sync.Mutex
)

func init() {
	Load()
}

// Load sets the environment variables of the env.yaml and env.local.yaml files in the current working directory and its
// ancestors, up to the root of the file system. If several files set a variable, the one in the directory closest to the
// working directory wins, and within a directory, env.local.yaml wins over env.yaml.
//
// A variable that is already set in the OS environment always wins over the files, even if it is empty. Values that
// operators set with systemd, Kubernetes or Docker therefore take effect, and the files are a fallback for variables that
// are otherwise unset.
//
// Load is called automatically when the package is initialized. Calling it again only adds variables that are not set: a
// value set by an earlier call is neither updated when a file changes nor unset when its key is removed.
//
// A file that is not a map of names to single values is skipped whole, and [SkippedFiles] returns its path.
func Load() {
	wd, err := os.Getwd()
	if err != nil {
		return
	}

	// Build the priority order: closer directories override more distant ancestors;
	// .local overrides non-local within a directory. We collect *paths* in priority
	// order (highest priority first), then merge in *reverse* so highest-priority
	// values stick.
	split := strings.Split(wd, string(os.PathSeparator))
	pathsHighToLow := []string{}
	for p := 0; p < len(split); p++ {
		dir := string(os.PathSeparator) + path.Join(split[:len(split)-p]...)
		// Within a directory: local overrides non-local.
		pathsHighToLow = append(pathsHighToLow,
			path.Join(dir, "env.local.yaml"),
			path.Join(dir, "env.yaml"),
		)
	}

	var unreadable []string
	merged := map[string]string{}
	// Iterate low-to-high so high-priority writes overwrite earlier ones.
	for i := len(pathsHighToLow) - 1; i >= 0; i-- {
		file, err := os.Open(pathsHighToLow[i])
		if err != nil {
			continue
		}
		var kv map[string]string
		err = yaml.NewDecoder(file).Decode(&kv)
		file.Close()
		if err != nil {
			if !errors.Is(err, io.EOF) { // An empty file
				unreadable = append(unreadable, pathsHighToLow[i])
			}
			continue
		}
		for k, v := range kv {
			merged[k] = v
		}
	}

	// Apply to the OS environment, but never override values already present.
	// Real OS env wins (dotenv convention).
	for k, v := range merged {
		if _, present := os.LookupEnv(k); !present {
			os.Setenv(k, v)
		}
	}

	mux.Lock()
	skipped = unreadable
	mux.Unlock()
}

// SkippedFiles returns the path of each env.yaml or env.local.yaml file that the last call of [Load] skipped because it could
// not read it as a map of names to single values. A microservice logs a warning of each when it starts.
func SkippedFiles() []string {
	mux.Lock()
	defer mux.Unlock()
	return slices.Clone(skipped)
}

// Lookup returns the value of the environment variable, and whether it is set. It is the same as [os.LookupEnv], which also
// sees the values of the env.yaml files. Keys are case-sensitive.
func Lookup(key string) (string, bool) {
	return os.LookupEnv(key)
}

// Get returns the value of the environment variable, or an empty string if it is not set. It is the same as [os.Getenv],
// which also sees the values of the env.yaml files. Keys are case-sensitive.
func Get(key string) string {
	return os.Getenv(key)
}

// Push sets an environment variable in a test, and remembers its prior state so that [Pop] can restore it. Follow it with a
// deferred Pop, so that the value does not leak into other tests.
//
// The OS environment is shared by the whole process, so a test that uses Push must not run with t.Parallel. Pushed values
// are visible to any code that reads the OS environment, including third-party libraries.
func Push(key string, value string) {
	mux.Lock()
	defer mux.Unlock()
	prior, set := os.LookupEnv(key)
	pushed[key] = append(pushed[key], pushEntry{priorValue: prior, priorSet: set})
	os.Setenv(key, value)
}

// Pop restores the environment variable to its state before the most recent [Push] of it, unsetting the variable if it was
// not set. Calling Pop without a matching Push panics.
func Pop(key string) {
	mux.Lock()
	defer mux.Unlock()
	entries := pushed[key]
	last := entries[len(entries)-1] // panics on underflow, matching prior behavior
	pushed[key] = entries[:len(entries)-1]
	if last.priorSet {
		os.Setenv(key, last.priorValue)
	} else {
		os.Unsetenv(key)
	}
}
