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

// Startup starts up a group of microservices in parallel, retrying a failed microservice every second.
// The context deadline is used to limit the time allotted to the operation.
// It waits for every attempt to return, even past the deadline.
// It returns the microservices that this call started, which excludes those already started by another.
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
			time.Sleep(delay)
			var err error
			var tryAfter time.Duration
			for {
				select {
				case <-ctx.Done():
				case <-time.After(tryAfter):
				}
				// Check again, since select picks at random when both are ready
				if ctx.Err() != nil {
					if err == nil {
						err = ctx.Err()
					}
					startErrs[i] = errors.New("starting '%s'", s.Hostname(), err)
					return
				}
				if s.IsStarted() {
					return // Started by another caller
				}
				err = s.Startup(ctx)
				if err == nil {
					startedByUs[i] = true
					return
				}
				tryAfter = time.Second // Try again a second later
			}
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
			time.Sleep(delay)
			err := s.Shutdown(ctx)
			if err != nil {
				shutdownErrs[i] = errors.New("shutting down '%s'", s.Hostname(), err)
			}
		}(s, delay)
		delay += time.Millisecond
	}
	wg.Wait()
	return errors.Join(shutdownErrs...)
}
