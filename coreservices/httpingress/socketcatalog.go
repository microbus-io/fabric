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

package httpingress

import (
	"context"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/lru"
)

// The labels that the ingress gives a connection: the hostname that its client acts as, the key that the client gives, and the
// subject of the actor
const (
	labelHostname  = "hostname"
	labelClientKey = "clientKey"
)

// reservedLabels are the labels that an application cannot give.
var reservedLabels = []string{labelHostname, labelClientKey}

// socketLabelsOf returns the values of each label as text, as validated input has them. An invalid value has none, so
// that a selector with one matches nothing.
func socketLabelsOf(labels map[string]any) map[string][]string {
	result := make(map[string][]string, len(labels))
	for name := range labels {
		result[name] = httpingressapi.SocketLabels(labels).Values(name)
	}
	return result
}

// apiLabelsOf returns the labels of a connection as the API has them.
func apiLabelsOf(labels map[string][]string) httpingressapi.SocketLabels {
	result := make(httpingressapi.SocketLabels, len(labels))
	for name, values := range labels {
		result[name] = slices.Clone(values)
	}
	return result
}

// checkReservedLabels returns an error if an application gives a label that the ingress sets itself.
func checkReservedLabels(labels httpingressapi.SocketLabels) error {
	for _, name := range reservedLabels {
		if _, ok := labels[name]; ok {
			return errors.New("the WebSocket label '%s' is set by the ingress", name, http.StatusBadRequest)
		}
	}
	return nil
}

// socketLabel is a label's key and value, which key the catalog's index.
type socketLabel struct {
	key   string
	value string
}

// socketAllocation is a connection that a client may open.
type socketAllocation struct {
	labels httpingressapi.SocketLabels
	sub    string
}

// socketCatalog holds the connections of this ingress replica and indexes them by label. It is empty until it is opened.
type socketCatalog struct {
	mu        sync.Mutex
	stopping  bool
	entries   map[string]*socket
	index     map[socketLabel]map[string]bool
	allocated *lru.Cache[string, socketAllocation] // The connections yet to open, by the allocation that the client has

	handedTo map[string]time.Time // When a replica, by ID, last got a connection with the labels of one of this replica
	awaiting map[string]*socket   // The connections that are about to have the labels of another one, which no one else knows of, by ID
	counts   map[string]int       // The last result of countByHostname
}

// open readies the catalog for connections and allocations. It is called once, as the microservice starts up.
func (c *socketCatalog) open() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]*socket)
	c.index = make(map[socketLabel]map[string]bool)
	c.allocated = lru.New[string, socketAllocation](socketAllocationsMax, socketAllocationTimeout)
	c.handedTo = make(map[string]time.Time)
	c.awaiting = make(map[string]*socket)
	c.counts = make(map[string]int)
}

// claim returns the connection of an allocation, and forgets it. It returns false if there is none.
func (c *socketCatalog) claim(allocation string) (allocated socketAllocation, ok bool) {
	c.mu.Lock() // So that two claims do not both load it
	defer c.mu.Unlock()
	allocated, ok = c.allocated.Load(allocation)
	c.allocated.Delete(allocation)
	return allocated, ok
}

// isStopping reports whether the catalog is draining and refuses new connections.
func (c *socketCatalog) isStopping() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopping
}

// add catalogs a connection, from which on it can be found, and returns false if the catalog takes no more. One that gives no
// clientKey is a client of its own.
func (c *socketCatalog) add(s *socket) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.awaiting, s.id)
	if c.stopping {
		return false
	}
	if s.labels[labelClientKey] == nil {
		s.labels[labelClientKey] = []string{s.id}
	}
	c.entries[s.id] = s
	c.indexLabelsLocked(s.id, s.labels, true)
	return true
}

// remove takes a connection that ended, or that failed to open, out of the catalog.
func (c *socketCatalog) remove(s *socket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.awaiting, s.id)
	delete(c.entries, s.id)
	c.indexLabelsLocked(s.id, s.labels, false)
}

// find returns a connection of this replica that is not closing.
func (c *socketCatalog) find(id string) (*socket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.entries[id]
	if s == nil || s.phase.Load() == phaseClosing {
		return nil, errSocketGone(id)
	}
	return s, nil
}

// indexLabelsLocked adds labels of a connection to the index, or removes them from it. The caller holds c.mu.
func (c *socketCatalog) indexLabelsLocked(id string, labels map[string][]string, add bool) {
	for key, values := range labels {
		for _, value := range values {
			label := socketLabel{key, value}
			ids := c.index[label]
			if add {
				if ids == nil {
					ids = make(map[string]bool)
					c.index[label] = ids
				}
				ids[id] = true
			} else {
				delete(ids, id)
				if len(ids) == 0 {
					delete(c.index, label)
				}
			}
		}
	}
}

// matchLocked returns the connections whose labels match the selector, other than those that are closing. The caller
// holds c.mu.
func (c *socketCatalog) matchLocked(selector map[string][]string) ([]*socket, error) {
	if len(selector) == 0 {
		// Every connection would match
		return nil, errors.New("a WebSocket selector must name at least one label", http.StatusBadRequest)
	}
	bestKey, bestSize := "", -1
	for key, values := range selector {
		size := 0
		for _, value := range values {
			size += len(c.index[socketLabel{key, value}])
		}
		if bestSize < 0 || size < bestSize {
			bestKey, bestSize = key, size
		}
	}
	found := make(map[string]bool)
	for _, value := range selector[bestKey] {
		for id := range c.index[socketLabel{bestKey, value}] {
			found[id] = true
		}
	}
	var matched []*socket
	for id := range found {
		s := c.entries[id]
		if s.phase.Load() == phaseClosing {
			continue
		}
		if matchesSelector(s.labels, selector) {
			matched = append(matched, s)
		}
	}
	return matched, nil
}

// matchesSelector reports whether the labels have every name of the selector, with one of the values given for it.
func matchesSelector(labels, selector map[string][]string) bool {
	for key, values := range selector {
		if !slices.ContainsFunc(values, func(value string) bool { return slices.Contains(labels[key], value) }) {
			return false
		}
	}
	return true
}

// list returns the connections whose labels match the selector, other than those that take no new calls.
func (c *socketCatalog) list(selector map[string][]string) ([]httpingressapi.Socket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	matched, err := c.matchLocked(selector)
	if err != nil {
		return nil, errors.Trace(err)
	}
	result := make([]httpingressapi.Socket, 0, len(matched))
	for _, s := range matched {
		phase := s.phase.Load()
		if phase >= phaseRetired {
			continue
		}
		result = append(result, httpingressapi.Socket{
			ID:          s.id,
			Address:     s.address,
			ConnectedAt: s.connectedAt,
			Labels:      apiLabelsOf(s.labels),
			Draining:    phase != phaseOpen,
		})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

// match returns the connections whose labels match the selector, other than those that are closing.
func (c *socketCatalog) match(selector map[string][]string) ([]*socket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	matched, err := c.matchLocked(selector)
	return matched, errors.Trace(err)
}

// The ways to change labels, as RelabelSockets takes them
const (
	changeAdd    = "add"
	changeSet    = "set"
	changeRemove = "remove"
)

// changeValues returns the values that a connection has for a label after a change by those given, sorted.
func changeValues(values, given []string, change string) []string {
	var changed []string
	switch change {
	case changeAdd:
		changed = slices.Concat(values, given)
	case changeSet:
		changed = slices.Clone(given)
	case changeRemove:
		changed = slices.DeleteFunc(slices.Clone(values), func(value string) bool { return slices.Contains(given, value) })
	}
	slices.Sort(changed)
	return slices.Compact(changed)
}

// relabel makes a change to the connections that match the selector, for a replica. If that is another one, the change is for those
// alone that have the labels of a connection to that one. The others get it themselves. A connection that is about to have the labels
// gets changes from the replica that gives them only.
func (c *socketCatalog) relabel(selector, labels map[string][]string, change string, replicaID string, isPassedOn bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	matched, err := c.matchLocked(selector)
	if err != nil {
		return errors.Trace(err)
	}
	for _, s := range matched {
		if !isPassedOn || s.labelsFrom == replicaID {
			c.relabelLocked(s, labels, change)
		}
	}
	for _, s := range c.awaiting {
		if s.labelsFrom == replicaID && matchesSelector(s.labels, selector) {
			c.relabelLocked(s, labels, change)
		}
	}
	return nil
}

// successorReplicas returns the IDs of the replicas that lately got a connection with the labels of one of this replica, whatever became
// of that one. It forgets a replica once that holds the connection, and every replica had the time to handle a change made before.
func (c *socketCatalog) successorReplicas() (replicaIDs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.handedTo, func(_ string, at time.Time) bool { return time.Since(at) > socketHandshakeTimeout+socketOverlap })
	return slices.Collect(maps.Keys(c.handedTo))
}

// relabelLocked changes labels of a connection. The caller holds c.mu.
func (c *socketCatalog) relabelLocked(s *socket, labels map[string][]string, change string) {
	for name, given := range labels {
		c.setLabelLocked(s, name, changeValues(s.labels[name], given, change))
	}
}

// clearLocked removes the labels that the application gave to a connection. The caller holds c.mu.
func (c *socketCatalog) clearLocked(s *socket) {
	for name := range s.labels {
		if !slices.Contains(reservedLabels, name) {
			c.setLabelLocked(s, name, nil)
		}
	}
}

// setLabelLocked gives a connection the values of a label, which it does not have if there are none. The caller holds c.mu.
func (c *socketCatalog) setLabelLocked(s *socket, name string, values []string) {
	before := s.labels[name]
	if slices.Equal(before, values) {
		return
	}
	if c.entries[s.id] == s {
		c.indexLabelsLocked(s.id, map[string][]string{name: before}, false)
		c.indexLabelsLocked(s.id, map[string][]string{name: values}, true)
	}
	s.version++
	s.labels[name] = values
	if len(values) == 0 {
		delete(s.labels, name)
	}
}

// hasTakenOver reports whether a connection has the labels of the one that it replaces.
func (c *socketCatalog) hasTakenOver(s *socket) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return s.labelsFrom != ""
}

// label sets labels of a connection that takes calls, for the actor with the given sub, which is empty if there is none. A
// connection that has a sub is labeled for that one only. It returns the addresses of the connections that are taking its place.
func (c *socketCatalog) label(id string, hostname string, sub string, labels map[string][]string) (successors []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.awaiting[id] // Only the one that it replaces knows its address
	if s == nil {
		s, err = c.takingCallsLocked(id)
		if err != nil {
			return nil, errors.Trace(err)
		}
	}
	if hostname != s.hostname {
		return nil, errors.New("the client of the WebSocket connection does not act as '%s'", hostname, http.StatusForbidden)
	}
	if s.sub != "" && s.sub != sub {
		return nil, errors.New("the WebSocket connection is of another user", http.StatusForbidden)
	}
	c.relabelLocked(s, labels, changeSet)
	return slices.Clone(s.successors), nil
}

// takingCallsLocked returns a connection that takes calls, as one does for a while after its client replaced it. The caller holds c.mu.
func (c *socketCatalog) takingCallsLocked(id string) (*socket, error) {
	s := c.entries[id]
	if s == nil || s.phase.Load() >= phaseRetired {
		return nil, errSocketGone(id)
	}
	return s, nil
}

// labelsFor returns the labels that the application gave to a connection, for one that is to take its place, and whose reserved labels
// are those of the owner. The version tells whether they change later.
func (c *socketCatalog) labelsFor(
	id string, owner map[string][]string, sub string,
) (labels httpingressapi.SocketLabels, version int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.takingCallsLocked(id)
	if err != nil {
		return nil, 0, errors.Trace(err)
	}
	if s.sub != sub {
		return nil, 0, errors.New("the WebSocket connection is of another user", http.StatusForbidden)
	}
	labels = apiLabelsOf(s.labels)
	for _, name := range reservedLabels {
		if !slices.Equal(s.labels[name], owner[name]) {
			return nil, 0, errors.New("the WebSocket connection is of another client", http.StatusForbidden)
		}
		delete(labels, name)
	}
	return labels, s.version, nil
}

// handOver has the successor of a connection, which is held by the replica and has the labels of the given version, get later changes too.
// It does nothing and returns false if they changed since. An attempt to replace a connection can fail, or end after a later one, so a
// connection can have several successors. The one that its client chose is among them.
func (c *socketCatalog) handOver(id string, successor string, replicaID string, version int) (ok bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.takingCallsLocked(id)
	if err != nil {
		return false, errors.Trace(err)
	}
	if s.version != version {
		return false, nil
	}
	s.successors = append(s.successors, successor)
	c.handedTo[replicaID] = time.Now()
	return true, nil
}

// awaitLabels has a connection that is yet to be cataloged take the labels of one that the replica holds. It returns those that it has
// already, which the ingress set.
func (c *socketCatalog) awaitLabels(s *socket, replicaID string) (owner httpingressapi.SocketLabels) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.awaiting[s.id] = s
	s.labelsFrom = replicaID
	return apiLabelsOf(s.labels)
}

// giveUpLabels has a connection that could not take the labels of another go without them. It has another ID from then on, since that
// one may pass changes on to it all the same, which its client did not ask for.
func (c *socketCatalog) giveUpLabels(s *socket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.awaiting, s.id)
	c.clearLocked(s)
	s.labelsFrom = ""
	s.assignID()
}

// inherit gives a connection that awaits them the labels of the one that it replaces, which the replica holds, in place of those that
// it got before.
func (c *socketCatalog) inherit(id string, labels map[string][]string, replicaID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.awaiting[id]
	if s == nil || s.phase.Load() == phaseClosing || s.labelsFrom != replicaID {
		return errSocketGone(id)
	}
	c.clearLocked(s)
	c.relabelLocked(s, labels, changeSet)
	return nil
}

// kill drops the connections whose labels match the selector.
func (c *socketCatalog) kill(selector map[string][]string) error {
	matched, err := c.match(selector)
	if err != nil {
		return errors.Trace(err)
	}
	for _, s := range matched {
		s.terminate("killed")
	}
	return nil
}

// countByHostname returns the number of open connections of the clients of each hostname, which is 0 for one that had some before.
func (c *socketCatalog) countByHostname() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for hostname := range c.counts {
		c.counts[hostname] = 0
	}
	for _, s := range c.entries {
		if s.phase.Load() != phaseClosing { // Such as one that the drain just dropped at its deadline
			c.counts[s.hostname]++
		}
	}
	return maps.Clone(c.counts)
}

// all returns the cataloged connections.
func (c *socketCatalog) all() []*socket {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries := make([]*socket, 0, len(c.entries))
	for _, s := range c.entries {
		entries = append(entries, s)
	}
	return entries
}

// drain drains every connection, at a random moment of the first half of the time that ctx leaves before the overlap, so
// that the clients do not all reconnect at once, and those told last still have time to complete their calls. It closes
// the connections still open when ctx is done.
func (c *socketCatalog) drain(ctx context.Context) {
	c.mu.Lock()
	c.stopping = true
	c.mu.Unlock()
	var spread time.Duration
	deadline, ok := ctx.Deadline()
	if ok {
		spread = max(time.Until(deadline)-socketOverlap, 0) / 2
	}
	entries := c.all()
	for _, s := range entries {
		goAway := time.AfterFunc(time.Duration(rand.Int64N(int64(spread)+1)), s.drain)
		defer goAway.Stop()
	}
	for _, s := range entries {
		select {
		case <-s.done:
		case <-ctx.Done():
			for _, s := range entries {
				s.terminate("shutdown")
			}
			return
		}
	}
}
