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
}

func newSocketCatalog() *socketCatalog {
	return &socketCatalog{
		entries:  make(map[string]*socket),
		index:    make(map[socketLabel]map[string]bool),
		reserved: lru.New[string, map[string][]string](socketReservedMax, socketReserveTimeout),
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

// clients returns the connections whose labels match the selector, other than those that take no new calls, grouped by
// client, each client's newest first. A client is known by the clientKey and the sub of its connections, so that a page that
// gives the clientKey of another user's client is not taken for that client.
func (c *socketCatalog) clients(selector map[string][]string) (clients [][]*socket, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	matched, err := c.matchLocked(selector)
	if err != nil {
		return nil, errors.Trace(err)
	}
	slices.SortFunc(matched, func(a, b *socket) int {
		return b.connectedAt.Compare(a.connectedAt)
	})
	index := map[[2]string]int{}
	for _, s := range matched {
		s.mu.Lock()
		retired := s.retired
		s.mu.Unlock()
		if retired {
			continue
		}
		key := [2]string{strings.Join(s.labels[labelClientKey], " "), strings.Join(s.labels[labelSub], " ")}
		i, ok := index[key]
		if !ok {
			i = len(clients)
			index[key] = i
			clients = append(clients, nil)
		}
		clients[i] = append(clients[i], s)
	}
	return clients, nil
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

// relabel changes the values of labels, of the connections whose labels match the selector.
func (c *socketCatalog) relabel(selector, labels map[string][]string, change func(values, given []string) []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	matched, err := c.matchLocked(selector)
	if err != nil {
		return errors.Trace(err)
	}
	for _, s := range matched {
		c.relabelLocked(s, labels, change)
	}
	return nil
}

// relabelLocked changes the values of labels of a connection, and tells its client if a public one changed. The caller holds c.mu.
func (c *socketCatalog) relabelLocked(s *socket, labels map[string][]string, change func(values, given []string) []string) {
	isPublic := false
	for name, given := range labels {
		if len(given) == 0 {
			continue
		}
		before := s.labels[name]
		after := change(slices.Clone(before), given)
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
	if isPublic {
		s.postLabels(publicLabels(s.labels)) // Before any event that the new labels match
	}
}

// label sets the values of labels of a connection that takes calls, for the actor with the given sub, which is empty if there is
// none. A connection that has a sub is labeled for that one only.
func (c *socketCatalog) label(id string, sub string, labels map[string][]string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.entries[id]
	if s == nil || s.closing.Load() {
		return socketGone(id)
	}
	s.mu.Lock()
	retired := s.retired
	s.mu.Unlock()
	if retired {
		return socketGone(id) // Its client has another one
	}
	if owner := s.labels[labelSub]; len(owner) > 0 && !slices.Contains(owner, sub) {
		return errors.New("the WebSocket connection is of another user", http.StatusForbidden)
	}
	c.relabelLocked(s, labels, setValues)
	return nil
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
