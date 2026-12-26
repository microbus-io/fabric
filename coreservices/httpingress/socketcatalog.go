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
	"math/rand/v2"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/lru"
)

// socketNotFound is the error of a catalog operation on a connection this replica does not hold.
func socketNotFound(conn string) error {
	return errors.New("WebSocket connection '%s' not found", conn, http.StatusNotFound)
}

// socketLabel is a label's key and value, which key the catalog's index.
type socketLabel struct {
	key   string
	value string
}

// socketCatalog holds the connections of this ingress replica and indexes them by label.
type socketCatalog struct {
	mu       sync.Mutex
	stopping bool
	entries  map[string]*socket
	index    map[socketLabel]map[string]bool
	reserved *lru.Cache[string, map[string][]string] // The labels of connections yet to open, by key

	replaced map[*socket]bool   // The connections that gave their labels to another one
	awaiting map[string]*socket // The connections that are about to have the labels of another one, which no one else knows of, by ID
}

func newSocketCatalog() *socketCatalog {
	return &socketCatalog{
		entries:  make(map[string]*socket),
		index:    make(map[socketLabel]map[string]bool),
		reserved: lru.New[string, map[string][]string](socketReservedMax, socketReserveTimeout),

		replaced: make(map[*socket]bool),
		awaiting: make(map[string]*socket),
	}
}

// claim returns the labels of the connection that a key reserves, which are nil if there is none, and forgets them.
func (c *socketCatalog) claim(key string) (labels map[string][]string) {
	c.mu.Lock() // So that two claims do not both load it
	defer c.mu.Unlock()
	labels, _ = c.reserved.Load(key)
	c.reserved.Delete(key)
	return labels
}

// isStopping reports whether the catalog is draining and refuses new connections.
func (c *socketCatalog) isStopping() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopping
}

// add catalogs a connection, from which on it can be found, and returns false if the catalog takes no more. One that gives no
// clientKey is a client of its own.
//
// One that was to take over the labels of another, and could not, has none, and has another ID from then on. That one may pass
// changes on to it all the same, which its client did not ask for.
func (c *socketCatalog) add(s *socket, hasTakenOver bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.awaiting[s.id] == s {
		delete(c.awaiting, s.id)
		if !hasTakenOver {
			c.clearLocked(s)
			s.labelsFrom = ""
			s.name()
		}
	}
	if c.stopping {
		return false
	}
	if s.labels[labelClientKey] == nil {
		s.labels[labelClientKey] = []string{s.id}
	}
	c.entries[s.id] = s
	c.indexLabels(s.id, s.labels, true)
	return true
}

func (c *socketCatalog) remove(s *socket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.awaiting, s.id)
	delete(c.entries, s.id)
	delete(c.replaced, s)
	c.indexLabels(s.id, s.labels, false)
}

func (c *socketCatalog) find(id string) (*socket, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.entries[id]
	if s == nil || s.closing.Load() {
		return nil, socketNotFound(id)
	}
	return s, nil
}

func (c *socketCatalog) indexLabels(id string, labels map[string][]string, add bool) {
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
		if s.closing.Load() {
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
		s.mu.Lock()
		draining, retired := s.goAwayID != "", s.retired
		s.mu.Unlock()
		if retired {
			continue // Takes no new calls
		}
		labels := make(httpingressapi.SocketLabels, len(s.labels))
		for key, values := range s.labels {
			labels[key] = slices.Clone(values)
		}
		result = append(result, httpingressapi.Socket{
			ID:          s.id,
			Host:        s.host,
			ConnectedAt: s.connectedAt,
			Labels:      labels,
			Draining:    draining,
		})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

// matching returns the connections whose labels match the selector, other than those that take no new calls. A client that is
// replacing its connection has two for a moment, and drops what it gets twice.
func (c *socketCatalog) matching(selector map[string][]string) (sockets []*socket, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	matched, err := c.matchLocked(selector)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return slices.DeleteFunc(matched, func(s *socket) bool { return s.isRetired() }), nil
}

// The ways to change labels, as RelabelSockets takes them
const (
	changeAdd    = "add"
	changeSet    = "set"
	changeRemove = "remove"
)

// changes are the functions that change the values that a connection has for a label by those given.
var changes = map[string]func(values, given []string) []string{
	changeAdd:    addValues,
	changeSet:    setValues,
	changeRemove: removeValues,
}

// addValues, setValues and removeValues change the values that a connection has for a label by those given.
func addValues(values, given []string) []string {
	return setValues(nil, append(values, given...))
}

func setValues(_, given []string) []string {
	values := slices.Clone(given)
	slices.Sort(values)
	return slices.Compact(values)
}

func removeValues(values, given []string) []string {
	return slices.DeleteFunc(values, func(value string) bool { return slices.Contains(given, value) })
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

// successors returns the addresses of the connections that are taking the place of those that take calls still.
func (c *socketCatalog) successors() (addresses []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.successorsLocked()
}

func (c *socketCatalog) successorsLocked() (addresses []string) {
	for s := range c.replaced {
		if !s.closing.Load() && !s.isRetired() {
			addresses = append(addresses, s.successors...)
		}
	}
	return addresses
}

// relabelLocked changes labels of a connection. The caller holds c.mu.
func (c *socketCatalog) relabelLocked(s *socket, labels map[string][]string, change string) {
	for name, given := range labels {
		if len(given) == 0 {
			continue
		}
		before := s.labels[name]
		after := changes[change](slices.Clone(before), given)
		if slices.Equal(before, after) {
			continue
		}
		if c.entries[s.id] == s {
			c.indexLabels(s.id, map[string][]string{name: before}, false)
			c.indexLabels(s.id, map[string][]string{name: after}, true)
		}
		s.version++
		s.labels[name] = after
		if len(after) == 0 {
			delete(s.labels, name)
		}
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
func (c *socketCatalog) label(id string, sub string, labels map[string][]string) (successors []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.awaiting[id] // Only the one that it replaces knows its address
	if s == nil {
		s, err = c.takingCallsLocked(id)
		if err != nil {
			return nil, errors.Trace(err)
		}
	}
	if owner := s.labels[labelSub]; len(owner) > 0 && !slices.Contains(owner, sub) {
		return nil, errors.New("the WebSocket connection is of another user", http.StatusForbidden)
	}
	c.relabelLocked(s, labels, changeSet)
	return slices.Clone(s.successors), nil
}

// takingCallsLocked returns a connection that takes calls, other than one that its client replaced. The caller holds c.mu.
func (c *socketCatalog) takingCallsLocked(id string) (*socket, error) {
	s := c.entries[id]
	if s == nil || s.closing.Load() || s.isRetired() {
		return nil, socketGone(id)
	}
	return s, nil
}

// replaceableLocked returns a connection that another one can take the place of. If the application closed it, the error has the fault
// code socket_closed. The caller holds c.mu.
func (c *socketCatalog) replaceableLocked(id string) (*socket, error) {
	s := c.entries[id]
	if s != nil && s.isClosedOnPurpose() {
		return nil, errors.New("the WebSocket connection was closed", http.StatusGone, "["+faultCodeSocketClosed+"]")
	}
	return c.takingCallsLocked(id)
}

// splitLabels returns the labels that the ingress sets itself, and those that the application gave.
func splitLabels(labels map[string][]string) (reserved, given httpingressapi.SocketLabels) {
	reserved, given = httpingressapi.SocketLabels{}, httpingressapi.SocketLabels{}
	for name, values := range labels {
		if slices.Contains(reservedLabels, name) {
			reserved[name] = slices.Clone(values)
		} else {
			given[name] = slices.Clone(values)
		}
	}
	return reserved, given
}

// labelsFor returns the labels that the application gave to a connection, for one that is to take its place, and whose reserved labels
// are those of the owner. The version tells whether they change later.
func (c *socketCatalog) labelsFor(id string, owner map[string][]string) (labels httpingressapi.SocketLabels, version int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.replaceableLocked(id)
	if err != nil {
		return nil, 0, errors.Trace(err)
	}
	for _, name := range reservedLabels {
		if !slices.Equal(s.labels[name], owner[name]) {
			return nil, 0, errors.New("the WebSocket connection is of another client", http.StatusForbidden)
		}
	}
	_, labels = splitLabels(s.labels)
	return labels, s.version, nil
}

// handOver has the successor of a connection, which has its labels of the given version, get later changes too. It does nothing and
// returns false if they changed since. An attempt to replace a connection can fail, or end after a later one, so a connection has
// several successors. The one that its client chose is among them.
func (c *socketCatalog) handOver(id string, successor string, version int) (ok bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.replaceableLocked(id)
	if err != nil {
		return false, errors.Trace(err)
	}
	if s.version != version {
		return false, nil
	}
	s.successors = append(s.successors, successor)
	c.replaced[s] = true
	return true, nil
}

// awaitLabels has a connection that is yet to be cataloged take the labels of one that the replica holds. It returns its reserved
// labels.
func (c *socketCatalog) awaitLabels(s *socket, replicaID string) (owner httpingressapi.SocketLabels) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.awaiting[s.id] = s
	s.labelsFrom = replicaID
	owner, _ = splitLabels(s.labels)
	return owner
}

// inherit gives a connection that awaits them the labels of the one that it replaces, which the replica holds, in place of those that
// it got before.
func (c *socketCatalog) inherit(id string, labels map[string][]string, replicaID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.awaiting[id]
	if s == nil || s.closing.Load() || s.labelsFrom != replicaID {
		return socketGone(id)
	}
	c.clearLocked(s)
	c.relabelLocked(s, labels, changeSet)
	return nil
}

// clearLocked removes the labels that the application gave to a connection. The caller holds c.mu.
func (c *socketCatalog) clearLocked(s *socket) {
	_, given := splitLabels(s.labels)
	c.relabelLocked(s, socketLabelsOf(given), changeRemove)
}

// close closes the connections whose labels match the selector, with a normal closure, and cancels their reservations. If it is for
// another replica, it closes those alone that have the labels of a connection to that one, or are about to. It judges those that are
// yet to be cataloged by the labels that the ingress set, since they have those of another connection, which can change. It returns the
// addresses of the connections that are taking the place of others, as they were before it closed any.
func (c *socketCatalog) close(selector map[string][]string, replicaID string) (successors []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock() // Until all are marked, so that none is handed over meanwhile
	matched, err := c.matchLocked(selector)
	if err != nil {
		return nil, errors.Trace(err)
	}
	successors = c.successorsLocked()
	for _, s := range c.awaiting {
		reserved, _ := splitLabels(s.labels)
		if matchesSelector(socketLabelsOf(reserved), selector) {
			matched = append(matched, s)
		}
	}
	for _, s := range matched {
		if replicaID == "" || s.labelsFrom == replicaID {
			s.closeWith("closed_by_gateway", websocket.StatusNormalClosure)
		}
	}
	if replicaID == "" {
		for key, labels := range c.reserved.ToMap() {
			if matchesSelector(labels, selector) {
				c.reserved.Delete(key)
			}
		}
	}
	return successors, nil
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
				s.terminate("drain")
			}
			return
		}
	}
}
