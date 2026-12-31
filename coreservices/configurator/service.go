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
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"os"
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

The configurator holds the config values of the application, which it reads from the config files when it starts, and gives
each microservice the values that are set for it.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	repo          *cfg.ConfigStore
	repoTimestamp time.Time
	lock          sync.RWMutex
}

// syncTimeout bounds how long a sync waits for the peers to answer.
const syncTimeout = 5 * time.Second

// periodicRefreshTimeout bounds how long a periodic refresh waits for the microservices to answer, which each does once it
// has run its config callbacks. It is shorter than the interval of the ticker.
const periodicRefreshTimeout = time.Minute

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
	if svc.repo == nil && store != nil { // A test may have set the repo already
		svc.repo = store
		svc.repoTimestamp = time.Now()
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
Values returns the values that are set for the caller's hostname, of the config properties with the given names. A
property with no value set is left out. A microservice fetches its configs by itself, when it starts up and whenever it is
told to refresh them, so there is normally no need to call Values.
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
Refresh tells all microservices to contact the configurator and refresh their configs, and waits for them to apply the
values that changed. An error is returned if any of the microservices fails to refresh its configs, such as because a
value is not valid. Refresh does not read the config files again: restart the configurator for an edit to take effect.
*/
func (svc *Service) Refresh(ctx context.Context) (err error) {
	// Agree with the peers on the repo first, since any of them may serve the microservices
	svc.publishSync(ctx)

	var errs []error
	ch := controlapi.NewMulticastClient(svc).ForHost("all").ConfigRefresh(ctx)
	for i := range ch {
		err := i.Get()
		if err != nil {
			err = errors.Trace(err)
			svc.LogError(ctx, "Updating config",
				"error", err,
			)
			errs = append(errs, err)
		}
	}
	return errors.Trace(errors.Join(errs...))
}

/*
SyncRepo is used by the replicas of the configurator to agree on one set of values, that of the replica that loaded its
config files last.
*/
func (svc *Service) SyncRepo(ctx context.Context, timestamp time.Time, values map[string]map[string]string) (err error) {
	// Only respond to peers, and not to self
	if frame.Of(ctx).FromID() == svc.ID() {
		return nil
	}

	// Compare and install under one lock
	incoming := cfg.NewConfigStore(values)
	incomingText := repoText(incoming)
	svc.lock.Lock()
	order := bytes.Compare(incomingText, repoText(svc.repo))
	if order == 0 {
		// Keep the later timestamp of the same repo
		if timestamp.After(svc.repoTimestamp) {
			svc.repoTimestamp = timestamp
		}
		svc.lock.Unlock()
		return nil
	}
	// The later timestamp wins, and the higher text breaks a tie
	if timestamp.After(svc.repoTimestamp) || (timestamp.Equal(svc.repoTimestamp) && order > 0) {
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
PeriodicRefresh tells all microservices to contact the configurator and refresh their configs, in case they missed a
refresh or failed one. An error is returned if any of the microservices fails to refresh its configs.
*/
func (svc *Service) PeriodicRefresh(ctx context.Context) (err error) {
	ctx, cancel := context.WithTimeout(ctx, periodicRefreshTimeout)
	defer cancel()
	err = svc.Refresh(ctx)
	return errors.Trace(err)
}

// repoText returns the values of the repo as JSON text in the canonical form of RFC 8785, which is the same for two
// repos only if their values are, also on replicas of different builds. The values are valid UTF-8, since the YAML of
// the config files and the JSON of the peers' repos refuse anything else, so the text cannot fail to encode.
func repoText(repo *cfg.ConfigStore) []byte {
	text, _ := json.Marshal(repo.Values())
	value := jsontext.Value(text)
	_ = value.Canonicalize()
	return value
}

// publishSync syncs the current repo with peers, and adopts that of a peer that has a newer one. It logs the peers that
// fail to answer.
func (svc *Service) publishSync(ctx context.Context) {
	svc.lock.RLock()
	timestamp := svc.repoTimestamp
	values := svc.repo.Values()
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
