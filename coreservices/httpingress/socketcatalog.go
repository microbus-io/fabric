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
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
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
}

func newSocketCatalog() *socketCatalog {
	return &socketCatalog{
		entries: make(map[string]*socket),
		index:   make(map[socketLabel]map[string]bool),
	}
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
	c.entries[s.info.ID] = s
	c.indexLabels(s.info.ID, s.info.Labels, true)
	return true
}

func (c *socketCatalog) remove(s *socket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, s.info.ID)
	c.indexLabels(s.info.ID, s.info.Labels, false)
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

func cloneSocketInfo(info httpingressapi.WSConn) httpingressapi.WSConn {
	info.Labels = cloneSocketLabels(info.Labels)
	return info
}

func cloneSocketLabels(labels map[string][]string) map[string][]string {
	clone := make(map[string][]string, len(labels))
	for key, values := range labels {
		clone[key] = slices.Clone(values)
	}
	return clone
}

// get returns a connection that takes calls.
func (c *socketCatalog) get(id string) (httpingressapi.WSConn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.entries[id]
	if s == nil || !s.takesCalls() {
		return httpingressapi.WSConn{}, socketNotFound(id)
	}
	return cloneSocketInfo(s.info), nil
}

func validateSocketLabels(labels map[string][]string) error {
	for key, values := range labels {
		if !validSocketToken(key) || len(values) == 0 {
			return errors.New("invalid WebSocket labels", http.StatusBadRequest)
		}
		for _, value := range values {
			if len(value) == 0 || strings.TrimSpace(value) != value {
				return errors.New("invalid WebSocket label value", http.StatusBadRequest)
			}
			for _, ch := range value {
				if ch < 32 || ch > 126 {
					return errors.New("invalid WebSocket label value", http.StatusBadRequest)
				}
			}
		}
	}
	return nil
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

func (c *socketCatalog) update(id string, add, remove map[string][]string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.entries[id]
	if s == nil || !s.takesCalls() {
		return socketNotFound(id)
	}
	err := validateSocketLabels(add)
	if err != nil {
		return errors.Trace(err)
	}
	err = validateSocketLabels(remove)
	if err != nil {
		return errors.Trace(err)
	}
	labels := cloneSocketLabels(s.info.Labels)
	for key, values := range remove {
		labels[key] = slices.DeleteFunc(labels[key], func(value string) bool { return slices.Contains(values, value) })
		if len(labels[key]) == 0 {
			delete(labels, key)
		}
	}
	for key, values := range add {
		next := append(labels[key], values...)
		slices.Sort(next)
		labels[key] = slices.Compact(next)
	}
	err = validateSocketLabels(labels)
	if err != nil {
		return errors.Trace(err)
	}
	c.indexLabels(id, s.info.Labels, false)
	s.info.Labels = labels
	c.indexLabels(id, labels, true)
	return nil
}

func (c *socketCatalog) list(selector map[string][]string) ([]httpingressapi.WSConn, error) {
	if len(selector) == 0 {
		return nil, errors.New("a WebSocket label selector is required", http.StatusBadRequest)
	}
	err := validateSocketLabels(selector)
	if err != nil {
		return nil, errors.Trace(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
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
	result := make([]httpingressapi.WSConn, 0, len(found))
	for id := range found {
		s := c.entries[id]
		if !s.takesCalls() {
			continue
		}
		match := true
		for key, values := range selector {
			if !slices.ContainsFunc(values, func(value string) bool { return slices.Contains(s.info.Labels[key], value) }) {
				match = false
				break
			}
		}
		if match {
			result = append(result, cloneSocketInfo(s.info))
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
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

// drain drains every connection, and closes those still open when ctx is done.
func (c *socketCatalog) drain(ctx context.Context) {
	c.mu.Lock()
	c.stopping = true
	c.mu.Unlock()
	entries := c.all()
	for _, s := range entries {
		s.drain()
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
