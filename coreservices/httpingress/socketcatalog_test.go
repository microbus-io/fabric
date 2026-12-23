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
	"net/http"
	"slices"
	"testing"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
)

func testWebSocketCatalog(t *testing.T, operation string) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	other, _, otherID := f.dial()
	selector := httpingressapi.SocketSelector{"audience": "fixture"}
	one := httpingressapi.SocketSelector{"audience": "fixture", "clientKey": f.labelsOf(id)["clientKey"]}
	switch operation {
	case "list":
		seen := 0
		for result := range httpingressapi.NewMulticastClient(f.gateway).FindSockets(f.ctx, one) {
			list, err := result.Get()
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 1 || list[0].ID != id {
				t.Fatalf("catalog: %+v", list)
			}
			if list[0].Host != host || list[0].Host != "ext-"+id+"."+f.svc.ID()+"."+httpingressapi.Hostname {
				t.Fatalf("connection host: %s", list[0].Host)
			}
			if !slices.Equal(list[0].Labels.Values("audience"), []string{"fixture"}) {
				t.Fatalf("labels: %v", list[0].Labels)
			}
			seen++
		}
		if seen != 1 {
			t.Fatalf("got %d catalog responses", seen)
		}
		// A selector that names no label would match every connection
		for result := range httpingressapi.NewMulticastClient(f.gateway).FindSockets(f.ctx, httpingressapi.SocketSelector{}) {
			_, err := result.Get()
			if errors.StatusCode(err) != http.StatusBadRequest {
				t.Fatalf("empty selector: %v", err)
			}
		}
	case "add":
		err := f.api.AddSocketLabels(f.ctx, one, httpingressapi.SocketLabels{"room": []string{"lobby", "annex"}})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.labelsOf(id)["room"], []string{"annex", "lobby"}) || f.labelsOf(otherID)["room"] != nil {
			t.Fatalf("labels after the add: %v, %v", f.labelsOf(id), f.labelsOf(otherID))
		}
		// The labels that the ingress sets cannot be added
		for _, name := range []string{"clientKey", "sub"} {
			err = f.api.AddSocketLabels(f.ctx, one, httpingressapi.SocketLabels{name: "other"})
			if errors.StatusCode(err) != http.StatusBadRequest {
				t.Fatalf("adding %s: %v", name, err)
			}
		}
	case "remove":
		err := f.api.AddSocketLabels(f.ctx, selector, httpingressapi.SocketLabels{"room": []string{"lobby", "annex"}})
		if err != nil {
			t.Fatal(err)
		}
		err = f.api.RemoveSocketLabels(f.ctx, one, httpingressapi.SocketLabels{"room": "lobby", "audience": "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		labels := f.labelsOf(id)
		if !slices.Equal(labels["room"], []string{"annex"}) || labels["audience"] != nil {
			t.Fatalf("labels after the removal: %v", labels)
		}
		if !slices.Equal(f.labelsOf(otherID)["room"], []string{"annex", "lobby"}) {
			t.Fatalf("labels of the other connection: %v", f.labelsOf(otherID))
		}
		for _, name := range []string{"clientKey", "sub"} {
			err = f.api.RemoveSocketLabels(f.ctx, one, httpingressapi.SocketLabels{name: "other"})
			if errors.StatusCode(err) != http.StatusBadRequest {
				t.Fatalf("removing %s: %v", name, err)
			}
		}
	case "close":
		err := f.api.CloseSockets(f.ctx, one)
		if err != nil {
			t.Fatal(err)
		}
		if f.isListed(id) || !f.isListed(otherID) {
			t.Fatal("closed the wrong connections")
		}
		// A deliberate close tells the client so, with a normal closure rather than a dropped connection
		_, _, err = conn.Read(f.ctx)
		if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			t.Fatalf("client's view of the close: %v", err)
		}
		other.CloseNow()
	}
}

// labelsOf returns the labels of a connection that takes calls, by its ID.
func (f *socketFixture) labelsOf(id string) map[string][]string {
	f.t.Helper()
	s, err := f.svc.socketPeer(id)
	if err != nil {
		f.t.Fatal(err)
	}
	catalog := f.svc.sockets.Load()
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	labels := map[string][]string{}
	for key, values := range s.labels {
		labels[key] = slices.Clone(values)
	}
	return labels
}
