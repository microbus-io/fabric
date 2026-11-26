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

package dlru

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/microbus-io/fabric/lru"
	"github.com/microbus-io/seamster"
)

func TestDLRU_BroadcastTombstoneWithoutMembershipChange(t *testing.T) {
	t.Parallel()
	c := &Cache{
		localCache:      lru.New[string, []byte](1024, time.Hour),
		offloadDuration: time.Hour,
		seams:           seamster.New(false),
	}
	c.localCache.Store("moved", []byte("V1"))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/all?do=invalidateKey&key=moved", nil)
	err := c.handleInvalidateKey(r)
	if err != nil {
		t.Fatal(err)
	}
	c.mux.Lock()
	c.deleteLocalLocked("other", false)
	c.mux.Unlock()

	c.storeSoft(t.Context(), "moved", []byte("V1"))
	c.storeSoft(t.Context(), "other", []byte("unrelated"))
	if value, ok := c.localCache.Load("moved"); ok {
		t.Errorf("soft store restored %q after a broadcast invalidation", value)
	}
	if value, ok := c.localCache.Load("other"); !ok || string(value) != "unrelated" {
		t.Errorf("unrelated soft store = %q, %t, want unrelated", value, ok)
	}
}
