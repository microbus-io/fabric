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
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"slices"

	"github.com/microbus-io/fabric/cfg"
)

// repository holds the config values that the configurator serves and syncs with its peers.
type repository struct {
	store *cfg.ConfigStore
}

// Value returns the value of the property most specific to the host.
func (r *repository) Value(host string, name string) (value string, ok bool) {
	if r.store == nil {
		return "", false
	}
	return r.store.Value(host, name)
}

// values returns the values of the repo, by domain and then by property name.
func (r *repository) values() map[string]map[string]string {
	if r.store == nil {
		return map[string]map[string]string{}
	}
	return r.store.Values()
}

// digest returns a hash of the repo's values that does not depend on map order.
// Two repos have the same digest exactly when [repository.Equals] holds, barring a hash collision.
func (r *repository) digest() [sha256.Size]byte {
	h := sha256.New()
	var buf []byte
	writeLen := func(n int) {
		buf = binary.BigEndian.AppendUint64(buf[:0], uint64(n))
		h.Write(buf)
	}
	writeString := func(s string) {
		writeLen(len(s))
		h.Write([]byte(s))
	}
	values := r.values()
	for _, domain := range slices.Sorted(maps.Keys(values)) {
		names := values[domain]
		writeString(domain)
		writeLen(len(names))
		for _, name := range slices.Sorted(maps.Keys(names)) {
			writeString(name)
			writeString(names[name])
		}
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// Equals checks for equality of two repos.
func (r *repository) Equals(rr *repository) bool {
	values, rvalues := r.values(), rr.values()
	if len(values) != len(rvalues) {
		return false
	}

	for k, v := range values {
		vv, ok := rvalues[k]
		if !ok {
			return false
		}
		if len(v) != len(vv) {
			return false
		}
		for x, y := range v {
			yy, ok := vv[x]
			if !ok {
				return false
			}
			if y != yy {
				return false
			}
		}
	}
	return true
}
