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
	"slices"
	"sync"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/cfg"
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
	repoPreloaded bool // loadYAML set the repo, which the config files do not replace
	lock          sync.RWMutex

	lastRefreshTime time.Time       // When the last refresh of every microservice began, or zero to run one at the next tick
	failedHostnames map[string]bool // The microservices that failed to refresh their configs since
	lastRefreshLock sync.Mutex
}

// fullRefreshInterval is how often the periodic refresh refreshes every microservice.
const fullRefreshInterval = 20 * time.Minute

// fullRefreshSlack is how much earlier than fullRefreshInterval a tick may come and still refresh every microservice.
const fullRefreshSlack = time.Minute

// syncTimeout bounds how long a sync waits for the peers to answer.
const syncTimeout = 5 * time.Second

// OnStartup is called when the microservice is started up.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	// Load values from config.yaml or config.local.yaml, in the working directory or an ancestor directory
	wd, err := os.Getwd()
	if err != nil {
		return errors.Trace(err)
	}
	deployment := svc.Deployment()
	store, err := cfg.ReadConfigStore(wd, deployment == connector.LAB || deployment == connector.PROD)
	if err != nil {
		return errors.Trace(err)
	}
	svc.lock.Lock()
	switch {
	case svc.repoPreloaded:
	case store != nil:
		svc.repo = &repository{store: store}
		svc.repoTimestamp = time.Now()
	default:
		svc.repo = &repository{}
		svc.repoTimestamp = time.Time{}
	}
	svc.lock.Unlock()

	// Go live, so that peers can sync back and microservices can pull the new config
	err = svc.ActivateAutomaticSubscriptions()
	if err != nil {
		return errors.Trace(err)
	}

	// Sync the current repo to peers before microservices pull the new config
	svc.publishSync(ctx)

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
		store: cfg.NewConfigStore(values),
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
	svc.publishSync(ctx)
	return nil
}

/*
PeriodicRefresh tells all microservices to contact the configurator and refresh their configs every 20 minutes, and in
between, tells those that failed to refresh their configs to try again. An error is returned if any of the
microservices fails to refresh its configs.
*/
func (svc *Service) PeriodicRefresh(ctx context.Context) (err error) {
	svc.lastRefreshLock.Lock()
	full := time.Since(svc.lastRefreshTime) >= fullRefreshInterval-fullRefreshSlack
	hostnames := slices.Sorted(maps.Keys(svc.failedHostnames))
	svc.lastRefreshLock.Unlock()
	if full {
		err = svc.refreshAll(ctx)
		return errors.Trace(err)
	}
	errs := make([]error, len(hostnames))
	jobs := make([]func(ctx context.Context) error, len(hostnames))
	for i, hostname := range hostnames {
		jobs[i] = func(ctx context.Context) (err error) {
			_, _, replied, err := svc.refreshHost(ctx, hostname)
			svc.recordRetry(hostname, replied, err)
			errs[i] = err
			return nil // An error would cancel the other retries
		}
	}
	err = svc.Parallel(ctx, jobs...)
	if err != nil {
		return errors.Trace(err)
	}
	return errors.Trace(errors.Join(errs...))
}

// refreshAll syncs the current repo with peers, tells all microservices to contact the configurator and refresh their
// configs, and records those that failed to.
func (svc *Service) refreshAll(ctx context.Context) (err error) {
	svc.publishSync(ctx)
	startTime := time.Now()
	failed, unnamed, _, err := svc.refreshHost(ctx, "all")
	svc.lastRefreshLock.Lock()
	svc.lastRefreshTime = startTime
	if unnamed {
		svc.lastRefreshTime = time.Time{}
	}
	svc.failedHostnames = failed
	svc.lastRefreshLock.Unlock()
	return errors.Trace(err)
}

// recordRetry records the outcome of a retry of the hostname, given whether any microservice at it replied that it
// refreshed its configs, and the error of those that failed to. The hostname stays queued unless one replied and none
// failed.
func (svc *Service) recordRetry(hostname string, replied bool, err error) {
	svc.lastRefreshLock.Lock()
	defer svc.lastRefreshLock.Unlock()
	if err != nil {
		svc.failedHostnames[hostname] = true
	} else if replied {
		delete(svc.failedHostnames, hostname)
	}
}

// refreshHost tells the microservices at the hostname, or all of them for "all", to contact the configurator and refresh
// their configs. It returns the hostnames of those that failed to, whether a failure did not name its microservice,
// whether any microservice replied that it did, and the errors of those that failed, joined.
func (svc *Service) refreshHost(ctx context.Context, hostname string) (failed map[string]bool, unnamed bool, replied bool, err error) {
	failed = map[string]bool{}
	var errs []error
	ch := controlapi.NewMulticastClient(svc).ForHost(hostname).ConfigRefresh(ctx)
	for i := range ch {
		err := i.Get()
		if err == nil {
			replied = true
			continue
		}
		err = errors.Trace(err)
		svc.LogError(ctx, "Updating config", "error", err)
		errs = append(errs, err)
		failedHostname := frame.Of(i.HTTPResponse).FromHost()
		if failedHostname != "" {
			failed[failedHostname] = true
		} else {
			unnamed = true
		}
	}
	return failed, unnamed, replied, errors.Join(errs...)
}

// publishSync syncs the current repo with peers, and adopts that of a peer that has a newer one. It logs the peers that
// fail to answer.
func (svc *Service) publishSync(ctx context.Context) {
	svc.lock.RLock()
	timestamp := svc.repoTimestamp
	values := svc.repo.values()
	svc.lock.RUnlock()

	// Broadcast to peers
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	ch := configuratorapi.NewMulticastClient(svc).SyncRepo(ctx, timestamp, values)
	for i := range ch {
		err := i.Get()
		if err != nil {
			svc.LogWarn(ctx, "Syncing configs with peers",
				"error", err,
			)
		}
	}
}

// loadYAML loads a config.yaml into the repo. For testing purposes only.
func (svc *Service) loadYAML(configYAML string) error {
	if svc.Deployment() == connector.PROD {
		return errors.New("disallowed in %s deployment", connector.PROD)
	}
	store, err := cfg.LoadConfigStore([]byte(configYAML))
	if err != nil {
		return errors.Trace(err)
	}
	svc.lock.Lock()
	svc.repo = &repository{store: store}
	svc.repoTimestamp = time.Now()
	svc.repoPreloaded = true
	svc.lock.Unlock()
	return nil
}
