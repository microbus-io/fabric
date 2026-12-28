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

package application

import (
	"context"
	"sync"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/service"
)

// group is a collection of microservices that share the same lifecycle.
// Microservices in a group are started and shutdown in parallel.
type group []service.Service

// Startup starts up a group of microservices in parallel, and waits for every one of them to return.
// The context deadline is used to limit the time allotted to the operation.
// It returns the microservices that this call left running, which excludes those that were running before it, and
// includes one whose Startup started it and then failed.
func (grp group) Startup(ctx context.Context) (started group, err error) {
	// Start the microservices in parallel
	startErrs := make([]error, len(grp))
	startedByUs := make([]bool, len(grp))
	var wg sync.WaitGroup
	var delay time.Duration
	for i, s := range grp {
		if s.IsStarted() {
			continue
		}
		wg.Add(1)
		go func(s service.Service, delay time.Duration) {
			defer wg.Done()
			select {
			case <-time.After(delay):
			case <-ctx.Done():
			}
			err := ctx.Err()
			if err == nil {
				err = errors.CatchPanic(func() error {
					return s.Startup(ctx)
				})
			}
			if err != nil {
				startErrs[i] = errors.New("starting '%s': %w", s.Hostname(), err)
			}
			startedByUs[i] = s.IsStarted()
		}(s, delay)
		delay += time.Millisecond
	}
	wg.Wait()
	for i, s := range grp {
		if startedByUs[i] {
			started = append(started, s)
		}
	}
	return started, errors.Join(startErrs...)
}

// Shutdown shuts down a group of microservices in parallel.
// The context deadline is used to limit the time allotted to the operation.
// It waits for every microservice to return, even past the deadline.
func (grp group) Shutdown(ctx context.Context) error {
	// Shutdown the microservices in parallel
	shutdownErrs := make([]error, len(grp))
	var wg sync.WaitGroup
	var delay time.Duration
	for i, s := range grp {
		if !s.IsStarted() {
			continue
		}
		wg.Add(1)
		go func(s service.Service, delay time.Duration) {
			defer wg.Done()
			select {
			case <-time.After(delay):
			case <-ctx.Done():
			}
			err := errors.CatchPanic(func() error {
				return s.Shutdown(ctx)
			})
			if err != nil {
				shutdownErrs[i] = errors.New("shutting down '%s': %w", s.Hostname(), err)
			}
		}(s, delay)
		delay += time.Millisecond
	}
	wg.Wait()
	return errors.Join(shutdownErrs...)
}
