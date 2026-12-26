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
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"sort"
	"strings"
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

	replaced   map[*socket]bool   // The connections that gave their labels to another one
	inheriting map[*socket]string // The connections that wait for the labels of another one, with the ID of the replica that holds it
	revision   int                // Of the last change by a selector that this replica got itself
}

func newSocketCatalog() *socketCatalog {
	return &socketCatalog{
		entries:  make(map[string]*socket),
		index:    make(map[socketLabel]map[string]bool),
		reserved: lru.New[string, map[string][]string](socketReservedMax, socketReserveTimeout),

		replaced:   make(map[*socket]bool),
		inheriting: make(map[*socket]string),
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

func (c *socketCatalog) add(s *socket) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping {
		return false
	}
	c.entries[s.id] = s
	c.indexLabels(s.id, s.labels, true)
	return true
}

func (c *socketCatalog) remove(s *socket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, s.id)
	delete(c.replaced, s)
	delete(c.inheriting, s)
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

// relabel makes a change to the connections that match the selector, for this replica, which has the ID. It returns the number of the
// change, by which the labels that a connection gives to another one tell whether they include it.
func (c *socketCatalog) relabel(selector, labels map[string][]string, change string, replicaID string) (revision int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.revision++
	err = c.relabelMatchedLocked(selector, labels, change, replicaID, c.revision)
	return c.revision, errors.Trace(err)
}

// relabelFor makes a change to the connections that match the selector, for another replica, which gave it the revision.
func (c *socketCatalog) relabelFor(selector, labels map[string][]string, change string, replicaID string, revision int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return errors.Trace(c.relabelMatchedLocked(selector, labels, change, replicaID, revision))
}

// relabelMatchedLocked makes a change to the connections that match the selector. A connection that waits for the labels of the one
// that it replaces has none to change yet. It keeps the change if it comes from the replica that holds that one, and makes it once it
// has the labels, unless they include it. A change from elsewhere reaches that replica too. The caller holds c.mu.
func (c *socketCatalog) relabelMatchedLocked(selector, labels map[string][]string, change string, replicaID string, revision int) error {
	matched, err := c.matchLocked(selector)
	if err != nil {
		return errors.Trace(err)
	}
	for _, s := range matched {
		if _, ok := c.inheriting[s]; !ok {
			c.relabelLocked(s, labels, change)
		}
	}
	for s, from := range c.inheriting {
		if from == replicaID {
			s.deferred = append(s.deferred, deferredChange{selector, labels, change, revision})
		}
	}
	return nil
}

// successors returns the addresses of the connections that are taking the place of those that take calls still.
func (c *socketCatalog) successors() (addresses []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for s := range c.replaced {
		if !s.closing.Load() && !s.isRetired() {
			addresses = append(addresses, s.successor)
		}
	}
	return addresses
}

// relabelLocked changes labels of a connection, and tells its client if a public one changed. The caller holds c.mu.
func (c *socketCatalog) relabelLocked(s *socket, labels map[string][]string, change string) {
	isPublic := false
	for name, given := range labels {
		if len(given) == 0 {
			continue
		}
		before := s.labels[name]
		after := changes[change](slices.Clone(before), given)
		if slices.Equal(before, after) {
			continue
		}
		c.indexLabels(s.id, map[string][]string{name: before}, false)
		c.indexLabels(s.id, map[string][]string{name: after}, true)
		s.labels[name] = after
		if len(after) == 0 {
			delete(s.labels, name)
		}
		isPublic = isPublic || strings.HasSuffix(name, publicLabelSuffix)
	}
	if isPublic && s.isIntroduced {
		s.postLabels(publicLabels(s.labels)) // Before any event that the new labels match
	}
}

// introduce returns the labels that the client is told of as its connection opens. It is told of each change from then on.
func (c *socketCatalog) introduce(s *socket) (labels map[string][]string, isSuccessor bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s.isIntroduced = true
	return publicLabels(s.labels), s.hasInherited
}

// label sets labels of a connection that takes calls, for the actor with the given sub, which is empty if there is none. A
// connection that has a sub is labeled for that one only. It returns the address of the connection that is taking its place, if any.
func (c *socketCatalog) label(id string, sub string, labels map[string][]string) (successor string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.takingCallsLocked(id)
	if err != nil {
		return "", errors.Trace(err)
	}
	if owner := s.labels[labelSub]; len(owner) > 0 && !slices.Contains(owner, sub) {
		return "", errors.New("the WebSocket connection is of another user", http.StatusForbidden)
	}
	if _, ok := c.inheriting[s]; ok {
		// Only the connection that it replaces knows its address, and only since it gave its labels
		s.deferred = append(s.deferred, deferredChange{nil, labels, changeSet, math.MaxInt})
		return s.successor, nil
	}
	c.relabelLocked(s, labels, changeSet)
	return s.successor, nil
}

// takingCallsLocked returns a connection that takes calls, other than one that its client replaced. The caller holds c.mu.
func (c *socketCatalog) takingCallsLocked(id string) (*socket, error) {
	s := c.entries[id]
	if s == nil || s.closing.Load() || s.isRetired() {
		return nil, socketGone(id)
	}
	return s, nil
}

// handOver returns the labels that the application gave to a connection, for the one at the successor address that its client is
// opening in its place, and whose reserved labels are those of the owner. The successor is to get later changes too. An attempt to
// replace a connection can fail, and the next one names another successor.
func (c *socketCatalog) handOver(
	id string, successor string, owner map[string][]string,
) (labels httpingressapi.SocketLabels, revision int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.takingCallsLocked(id)
	if err != nil {
		return nil, 0, errors.Trace(err)
	}
	labels = httpingressapi.SocketLabels{}
	for name, values := range s.labels {
		labels[name] = slices.Clone(values)
	}
	for _, name := range reservedLabels {
		if !slices.Equal(s.labels[name], owner[name]) {
			return nil, 0, errors.New("the WebSocket connection is of another client", http.StatusForbidden)
		}
		delete(labels, name)
	}
	s.successor = successor
	c.replaced[s] = true
	return labels, c.revision, nil
}

// beginInheriting has a connection that is yet to open wait for the labels of the one that its client replaces, which the replica
// holds. It returns the reserved labels of the connection.
func (c *socketCatalog) beginInheriting(s *socket, replicaID string) (owner httpingressapi.SocketLabels) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inheriting[s] = replicaID
	owner = httpingressapi.SocketLabels{}
	for _, name := range reservedLabels {
		if len(s.labels[name]) > 0 {
			owner[name] = slices.Clone(s.labels[name])
		}
	}
	return owner
}

// inherit gives a connection the labels of the one that its client replaces, if it could have them, and then makes the changes that
// came after these, those by a selector if its labels match.
func (c *socketCatalog) inherit(s *socket, labels map[string][]string, revision int, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.inheriting, s)
	s.hasInherited = ok
	if ok {
		c.relabelLocked(s, labels, changeSet)
		for _, d := range s.deferred {
			if d.revision > revision && matchesSelector(s.labels, d.selector) {
				c.relabelLocked(s, d.labels, d.change)
			}
		}
	}
	s.deferred = nil
}

// close closes the connections whose labels match the selector, with a normal closure.
func (c *socketCatalog) close(selector map[string][]string) error {
	c.mu.Lock()
	matched, err := c.matchLocked(selector)
	c.mu.Unlock()
	if err != nil {
		return errors.Trace(err)
	}
	for _, s := range matched {
		s.closeWith("closed_by_gateway", websocket.StatusNormalClosure)
	}
	return nil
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
