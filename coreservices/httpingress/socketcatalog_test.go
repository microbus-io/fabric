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
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
)

// testSocketReservation checks that a connection is reserved under a key of its own on the replica that the key names, with the
// labels that the ingress gives, and that it can be claimed once.
func testSocketReservation(t *testing.T, operation string) {
	f := newSocketFixture(t, true)
	const clientKey = "Client0123456789"
	socketKey, err := f.api.AllocateSocket(f.ctx, "Chatroom.example", clientKey)
	if err != nil {
		t.Fatal(err)
	}
	switch operation {
	case "allocate":
		id, ok := replicaOfSocketKey(socketKey)
		if !ok || id != f.svc.ID() {
			t.Fatalf("key: %s", socketKey)
		}
		another, err := f.api.AllocateSocket(f.ctx, chatroomHost, clientKey)
		if err != nil || another == socketKey {
			t.Fatalf("another key: %s, %v", another, err)
		}
		// A reserved connection is not one yet
		found, err := f.findWebSockets(httpingressapi.SocketSelector{"clientKey": clientKey})
		if err != nil || len(found) != 0 {
			t.Fatalf("connections: %+v, %v", found, err)
		}
		for _, args := range [][2]string{
			{"", clientKey},
			{"id-x.example", clientKey},
			{clientKey, chatroomHost}, // Swapped
			{chatroomHost, strings.Repeat("k", 15)},
			{chatroomHost, strings.Repeat("k", 65)},
			{chatroomHost, "key-0123456789abcdef"},
			{chatroomHost, "key 0123456789abcdef"},
		} {
			_, err = f.api.AllocateSocket(f.ctx, args[0], args[1])
			if errors.StatusCode(err) != http.StatusBadRequest {
				t.Fatalf("allocate for %v: %v", args, err)
			}
		}
	case "claim":
		claimed, err := f.api.ClaimSocket(f.ctx, socketKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(claimed) != 2 || !slices.Equal(claimed.Values("clientKey"), []string{clientKey}) ||
			!slices.Equal(claimed.Values("hostname"), []string{chatroomHost}) {
			t.Fatalf("labels: %v", claimed)
		}
		_, err = f.api.ClaimSocket(f.ctx, socketKey)
		if errors.StatusCode(err) != http.StatusNotFound {
			t.Fatalf("claimed twice: %v", err)
		}
	}
}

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
		for _, name := range reservedLabels {
			err = f.api.AddSocketLabels(f.ctx, one, httpingressapi.SocketLabels{name: "other"})
			if errors.StatusCode(err) != http.StatusBadRequest {
				t.Fatalf("adding %s: %v", name, err)
			}
		}
	case "set":
		err := f.api.AddSocketLabels(f.ctx, selector, httpingressapi.SocketLabels{"room": []string{"lobby", "annex"}, "team": "red"})
		if err != nil {
			t.Fatal(err)
		}
		// It replaces the values that a label has, also the one that selects the connection, and leaves the other labels
		inLobby := httpingressapi.SocketSelector{"room": "lobby", "clientKey": one["clientKey"]}
		err = f.api.SetSocketLabels(f.ctx, inLobby, httpingressapi.SocketLabels{"room": []string{"hall", "attic", "hall"}, "seat": 5})
		if err != nil {
			t.Fatal(err)
		}
		labels := f.labelsOf(id)
		if !slices.Equal(labels["room"], []string{"attic", "hall"}) || !slices.Equal(labels["seat"], []string{"5"}) ||
			!slices.Equal(labels["team"], []string{"red"}) || !slices.Equal(labels["audience"], []string{"fixture"}) {
			t.Fatalf("labels after they were set: %v", labels)
		}
		if !slices.Equal(f.labelsOf(otherID)["room"], []string{"annex", "lobby"}) {
			t.Fatalf("labels of the other connection: %v", f.labelsOf(otherID))
		}
		// The connection is found by its new values and not by the old ones
		for room, count := range map[string]int{"attic": 1, "hall": 1, "lobby": 1, "annex": 1} {
			found, err := f.findWebSockets(httpingressapi.SocketSelector{"room": room})
			if err != nil || len(found) != count || (found[0].ID == id) != (room == "attic" || room == "hall") {
				t.Fatalf("connections in the %s: %+v, %v", room, found, err)
			}
		}
		for _, name := range reservedLabels {
			err = f.api.SetSocketLabels(f.ctx, one, httpingressapi.SocketLabels{name: "other"})
			if errors.StatusCode(err) != http.StatusBadRequest {
				t.Fatalf("setting %s: %v", name, err)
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
		for _, name := range reservedLabels {
			err = f.api.RemoveSocketLabels(f.ctx, one, httpingressapi.SocketLabels{name: "other"})
			if errors.StatusCode(err) != http.StatusBadRequest {
				t.Fatalf("removing %s: %v", name, err)
			}
		}
	case "close":
		f.readAddress(conn)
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
