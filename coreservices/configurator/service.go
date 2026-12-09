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

package configurator

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/configurator/configuratorapi"
	"github.com/microbus-io/fabric/coreservices/control/controlapi"
	"github.com/microbus-io/fabric/frame"
)

var (
	_ errors.TracedError
	_ http.Request
)

/*
Service implements the configurator.core microservice.

The Configurator is a core microservice that centralizes the dissemination of configuration values to other microservices.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	repo          *repository
	repoTimestamp time.Time
	lock          sync.RWMutex

	lastRefreshTime time.Time       // When the recorded refresh of every microservice began
	failedHostnames map[string]bool // The microservices that failed to refresh their configs since
	unnamedFailure  bool            // A failure since then did not name its microservice
	refreshGen      uint64          // The number of the last refresh of every microservice that began
	recordedGen     uint64          // The number of the refresh of every microservice whose outcome is recorded
	fullRefreshes   int             // The refreshes of every microservice in flight
	lastRefreshLock sync.Mutex
}

// fullRefreshInterval is how often the periodic refresh refreshes every microservice.
const fullRefreshInterval = 20 * time.Minute

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.repo == nil {
		svc.repo = &repository{}
	}

	// Load values from config.yaml or config.local.yaml, in current working directory or ancestor directory
	exists := func(fileName string) bool {
		_, err := os.Stat(fileName)
		return err == nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return errors.Trace(err)
	}
	dir := ""
	split := strings.Split(wd, string(os.PathSeparator))
	for p := range split {
		dir = string(os.PathSeparator) + path.Join(split[:p+1]...)
		for _, fileName := range []string{
			path.Join(dir, "config.yaml"),
			path.Join(dir, "config.local.yaml"),
		} {
			if !exists(fileName) {
				continue
			}
			data, err := os.ReadFile(fileName)
			if err != nil {
				return errors.Trace(err)
			}
			svc.lock.Lock()
			err = svc.repo.LoadYAML(data)
			svc.repoTimestamp = time.Now()
			svc.lock.Unlock()
			if err != nil {
				svc.LogError(ctx, "Parsing config file",
					"error", err,
					"file", fileName,
				)
			} else {
				svc.LogDebug(ctx, "Read config file",
					"file", fileName,
				)
			}
		}
	}

	// Go live, so that peers can sync back and microservices can pull the new config
	err = svc.ActivateAutomaticSubscriptions()
	if err != nil {
		return errors.Trace(err)
	}

	// Sync the current repo to peers before microservices pull the new config
	err = svc.publishSync(ctx)
	if err != nil {
		return errors.Trace(err)
	}

	// Tell all microservices to refresh their config, without waiting for their answers
	err = svc.Go(ctx, func(ctx context.Context) (err error) {
		err = svc.Refresh(ctx)
		if err != nil {
			svc.LogWarn(ctx, "Refreshing configs at startup",
				"error", err,
			)
		}
		return nil
	})
	if err != nil {
		return errors.Trace(err)
	}

	return nil
}

// OnShutdown is called when the microservice is shut down.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	return nil
}

/*
Values returns the values associated with the specified config property names for the caller microservice.
*/
func (svc *Service) Values(ctx context.Context, names []string) (values map[string]string, err error) {
	host := frame.Of(ctx).FromHost()
	values = map[string]string{}
	svc.lock.RLock()
	for _, name := range names {
		val, ok := svc.repo.Value(host, name)
		if ok {
			values[name] = val
		}
	}
	svc.lock.RUnlock()
	return values, nil
}

/*
Refresh tells all microservices to contact the configurator and refresh their configs.
An error is returned if any of the microservices fails to refresh its configs.
*/
func (svc *Service) Refresh(ctx context.Context) (err error) {
	err = svc.refreshAll(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
SyncRepo is used to synchronize values among replica peers of the configurator.
*/
func (svc *Service) SyncRepo(ctx context.Context, timestamp time.Time, values map[string]map[string]string) (err error) {
	// Only respond to peers, and not to self
	if frame.Of(ctx).FromHost() != svc.Hostname() || frame.Of(ctx).FromID() == svc.ID() {
		return nil
	}

	// Compare and install under one lock
	incoming := &repository{
		values: values,
	}
	svc.lock.Lock()
	if incoming.Equals(svc.repo) {
		// Keep the later timestamp of the same repo
		if timestamp.After(svc.repoTimestamp) {
			svc.repoTimestamp = timestamp
		}
		svc.lock.Unlock()
		return nil
	}
	// The later timestamp wins, and the higher digest breaks a tie
	newer := timestamp.After(svc.repoTimestamp)
	if timestamp.Equal(svc.repoTimestamp) {
		incomingDigest, currentDigest := incoming.digest(), svc.repo.digest()
		newer = bytes.Compare(incomingDigest[:], currentDigest[:]) > 0
	}
	if newer {
		svc.repo = incoming
		svc.repoTimestamp = timestamp
		svc.lock.Unlock()
		return nil
	}
	svc.lock.Unlock()

	// Sync the current repo to peers
	err = svc.publishSync(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
PeriodicRefresh tells all microservices to contact the configurator and refresh their configs every 20 minutes, and in
between, tells those that failed to refresh their configs to try again. An error is returned if any of the
microservices fails to refresh its configs.
*/
func (svc *Service) PeriodicRefresh(ctx context.Context) (err error) {
	svc.lastRefreshLock.Lock()
	full := svc.unnamedFailure || time.Since(svc.lastRefreshTime) >= fullRefreshInterval
	hostnames := slices.Sorted(maps.Keys(svc.failedHostnames))
	gen := svc.refreshGen
	inFlight := svc.fullRefreshes > 0
	svc.lastRefreshLock.Unlock()
	if full {
		err = svc.refreshAll(ctx)
		return errors.Trace(err)
	}
	if inFlight {
		return nil // The refresh of every microservice in flight decides what to retry
	}
	var lastErr error
	for _, hostname := range hostnames {
		failed, unnamed, replied, err := svc.refreshHost(ctx, hostname)
		if err != nil {
			lastErr = errors.Trace(err)
		}
		svc.recordHostRefresh(gen, hostname, failed, unnamed, replied)
	}
	return lastErr
}

// refreshAll tells all microservices to contact the configurator and refresh their configs, and records those that
// failed to.
func (svc *Service) refreshAll(ctx context.Context) (err error) {
	svc.lastRefreshLock.Lock()
	svc.refreshGen++
	gen := svc.refreshGen
	svc.fullRefreshes++
	svc.lastRefreshLock.Unlock()
	startTime := time.Now()
	failed, unnamed, _, err := svc.refreshHost(ctx, "all")
	svc.recordFullRefresh(gen, startTime, failed, unnamed)
	svc.lastRefreshLock.Lock()
	svc.fullRefreshes--
	svc.lastRefreshLock.Unlock()
	return errors.Trace(err)
}

// recordFullRefresh records the outcome of the refresh of every microservice numbered gen, unless that of a later one
// is already recorded.
func (svc *Service) recordFullRefresh(gen uint64, startTime time.Time, failed map[string]bool, unnamed bool) {
	svc.lastRefreshLock.Lock()
	defer svc.lastRefreshLock.Unlock()
	if gen <= svc.recordedGen {
		return
	}
	svc.recordedGen = gen
	svc.lastRefreshTime = startTime
	svc.failedHostnames = failed
	svc.unnamedFailure = unnamed
}

// recordHostRefresh records the outcome of a retry of the hostname that began while gen was the number of the last
// refresh of every microservice, unless another such refresh began since. The hostname stays queued unless a
// microservice at it replied and none failed.
func (svc *Service) recordHostRefresh(gen uint64, hostname string, failed map[string]bool, unnamed bool, replied bool) {
	svc.lastRefreshLock.Lock()
	defer svc.lastRefreshLock.Unlock()
	if gen != svc.refreshGen {
		return
	}
	if replied && !failed[hostname] {
		delete(svc.failedHostnames, hostname)
	}
	maps.Copy(svc.failedHostnames, failed)
	svc.unnamedFailure = svc.unnamedFailure || unnamed
}

// refreshHost tells the microservices at the hostname, or all of them for "all", to contact the configurator and refresh
// their configs. It returns the hostnames of those that failed to, whether a failure did not name its microservice, and
// whether any microservice replied that it did.
func (svc *Service) refreshHost(ctx context.Context, hostname string) (failed map[string]bool, unnamed bool, replied bool, err error) {
	failed = map[string]bool{}
	ch := controlapi.NewMulticastClient(svc).ForHost(hostname).ConfigRefresh(ctx)
	for i := range ch {
		refreshErr := i.Get()
		if refreshErr == nil {
			replied = true
			continue
		}
		err = errors.Trace(refreshErr)
		svc.LogError(ctx, "Updating config", "error", err)
		failedHostname := frame.Of(i.HTTPResponse).FromHost()
		if failedHostname != "" {
			failed[failedHostname] = true
		} else {
			unnamed = true
		}
	}
	return failed, unnamed, replied, err
}

// publishSync syncs the current repo with peers.
func (svc *Service) publishSync(ctx context.Context) error {
	svc.lock.RLock()
	timestamp := svc.repoTimestamp
	values := svc.repo.values
	svc.lock.RUnlock()

	// Broadcast to peers
	ch := configuratorapi.NewMulticastClient(svc).SyncRepo(ctx, timestamp, values)
	for range ch {
		// Ignore results
	}
	return nil
}

// loadYAML loads a config.yaml into the repo. For testing purposes only.
func (svc *Service) loadYAML(configYAML string) error {
	if svc.Deployment() == connector.PROD {
		return errors.New("disallowed in %s deployment", connector.PROD)
	}
	svc.lock.Lock()
	if svc.repo == nil {
		svc.repo = &repository{}
	}
	svc.repo.LoadYAML([]byte(configYAML))
	svc.repoTimestamp = time.Now()
	svc.lock.Unlock()
	return nil
}
