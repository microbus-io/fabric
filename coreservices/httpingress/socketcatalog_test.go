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
	"slices"
	"testing"

	"github.com/coder/websocket"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
)

func testWebSocketCatalog(t *testing.T, operation string) {
	f := newSocketFixture(t, true)
	conn, host, id := f.dial()
	selector := map[string][]string{"audience": {"fixture"}}
	switch operation {
	case "list", "labels":
		if operation == "labels" {
			selector = map[string][]string{"example": {"value"}}
			remove := map[string][]string{"audience": {"fixture"}}
			err := f.api.ForHost(host).WSUpdateLabels(f.ctx, id, selector, remove)
			if err != nil {
				t.Fatal(err)
			}
		}
		seen := 0
		for result := range httpingressapi.NewMulticastClient(f.gateway).WSFind(f.ctx, selector) {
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
			labels := list[0].Labels
			if operation == "labels" {
				if !slices.Equal(labels["example"], []string{"value"}) || labels["audience"] != nil {
					t.Fatalf("labels after the update: %v", labels)
				}
			} else if !slices.Equal(labels["audience"], []string{"fixture"}) {
				t.Fatalf("labels: %v", labels)
			}
			seen++
		}
		if seen != 1 {
			t.Fatalf("got %d catalog responses", seen)
		}
	case "close":
		err := f.api.ForHost(host).WSClose(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if f.isListed(id) {
			t.Fatal("closed connection still listed")
		}
		// A deliberate close tells the client so, with a normal closure rather than a dropped connection
		_, _, err = conn.Read(f.ctx)
		if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			t.Fatalf("client's view of the close: %v", err)
		}
	}
}
