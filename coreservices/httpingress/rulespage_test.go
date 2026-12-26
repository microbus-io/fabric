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
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
)

// TestHTTPIngress_RulesPage runs the example of a page in .claude/rules/websockets.txt, as it is written, against functions such as
// those that the rules describe.
func TestHTTPIngress_RulesPage(t *testing.T) {
	rules, err := os.ReadFile("../../.claude/rules/websockets.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, script, _ := strings.Cut(string(rules), "```js\nimport { connect } from \"/sockets/client.js\"\n")
	script, _, ok := strings.Cut(script, "\n```\n")
	if !ok {
		t.Fatal("no example of a page in the rules")
	}

	type message struct {
		ID   int    `json:"id"`
		Room string `json:"room"`
		User string `json:"user"`
		Text string `json:"text"`
	}
	type arguments struct {
		Address string
		Room    string
		SinceID int
	}
	// heldCall is a call of the page that waits until the test answers it, with the status of an error, or with 0 to carry it out
	type heldCall struct {
		room   string
		answer chan int
	}
	f := newSocketFixture(t, true)
	var mu sync.Mutex
	messages := []message{{1, "general", "ann", "one"}, {2, "random", "bob", "two"}, {3, "general", "cat", "three"}}
	var held atomic.Value // The path of the calls that are held, or an empty string
	held.Store("")
	calls := make(chan heldCall, 99)
	serve := func(name string, path string, handler func(w http.ResponseWriter, r *http.Request, in arguments) error) {
		err := f.gateway.Subscribe(name, func(w http.ResponseWriter, r *http.Request) error {
			var in arguments
			err := json.NewDecoder(r.Body).Decode(&in)
			if err != nil {
				return errors.Trace(err)
			}
			if held.Load() == path {
				call := heldCall{in.Room, make(chan int, 1)}
				calls <- call
				select {
				case status := <-call.answer:
					if status != 0 {
						return errors.New("refused by the test", status)
					}
				case <-r.Context().Done():
					return errors.Trace(r.Context().Err())
				}
			}
			return errors.Trace(handler(w, r, in))
		}, sub.At("POST", "//"+chatroomHost+path), sub.Web())
		if err != nil {
			t.Fatal(err)
		}
	}
	err = f.gateway.Subscribe("RulesConnect", func(w http.ResponseWriter, r *http.Request) error {
		return acceptSocket(f.gateway, w, r)
	}, sub.At("POST", "//"+chatroomHost+"/connect"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	serve("RulesJoinRoom", "/join-room", func(w http.ResponseWriter, r *http.Request, in arguments) error {
		if in.Room == "secret" {
			return errors.New("no access", http.StatusForbidden)
		}
		return httpingressapi.NewClient(f.gateway).LabelSocket(r.Context(), in.Address, httpingressapi.SocketLabels{"room!": in.Room})
	})
	serve("RulesGetMessages", "/get-messages", func(w http.ResponseWriter, r *http.Request, in arguments) error {
		mu.Lock()
		defer mu.Unlock()
		found := slices.DeleteFunc(slices.Clone(messages), func(m message) bool { return m.Room != in.Room || m.ID <= in.SinceID })
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{"messages": found})
	})

	page := newTestPage(t, f.ctx, f.base)
	page.target = func(url string) string {
		if strings.HasPrefix(url, "/") {
			return f.base + url
		}
		return url
	}
	// push sends a message to the page
	push := func(t *testing.T, m message, labels ...any) {
		t.Helper()
		for r := range f.gateway.Publish(f.ctx, pub.POST("https://"+chatroomHost+":435/message"), pub.Body(m), httpingressapi.Select(labels...)) {
			_, err := r.Get()
			if err != nil {
				t.Error(err)
			}
		}
	}
	// hold has the calls to a path wait for the test, until the function that it returns is called
	hold := func(path string) (release func()) {
		held.Store(path)
		return func() { held.Store("") }
	}
	// next returns the next call that is held, which is for the room
	next := func(t *testing.T, room string) heldCall {
		t.Helper()
		call := receiveSocketFixture(t, f.ctx, calls)
		if call.room != room {
			t.Fatalf("a call for %s, want %s", call.room, room)
		}
		return call
	}
	// replace has the page replace its connection. The function that it returns waits until the old one closed.
	replace := func(t *testing.T) (closed func()) {
		t.Helper()
		old := onlySocket(t, f.svc)
		old.drain()
		f.waitReplaced(old)
		return func() {
			t.Helper()
			f.endOverlap(old)
			receiveSocketFixture(t, f.ctx, old.done)
		}
	}
	// reconnect drops the connection of the page, which then opens another one
	reconnect := func(t *testing.T) {
		t.Helper()
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("Offline")
		page.run("advance(1_000)") // Its clock stands still while a call is held
		page.expect("Online")
	}
	// quiet checks that the page shows nothing more once it is done
	quiet := func(t *testing.T) {
		t.Helper()
		page.settle()
		page.expectNothing()
	}
	general, random := []string{"ann: one", "cat: three"}, []string{"bob: two"}
	const noNotice = "notice "

	t.Run("joins", func(t *testing.T) {
		page.run(`
			const appendMessage = (user, text) => record(user + ": " + text)
			const clearMessages = () => record("clear")
			const showStatus = (status) => record(status)
			const showNotice = (notice) => record("notice " + notice)
			const userName = () => "ann"
			AbortSignal.timeout = () => new AbortSignal()
		` + script)
		page.expect("Online", noNotice)
		page.expect(general...)
	})

	t.Run("moves", func(t *testing.T) {
		page.run(`pickRoom("random")`)
		page.expect("clear", noNotice)
		page.expect(random...)
		push(t, message{4, "random", "ann", "four"}, "room!", "random")
		push(t, message{4, "random", "ann", "four"}, "room!", "random") // It is shown once
		push(t, message{5, "general", "ann", "late"}, "hostname", chatroomHost)
		page.expect("ann: four")
		quiet(t)
	})

	t.Run("replaces_its_connection", func(t *testing.T) {
		closed := replace(t)
		push(t, message{6, "random", "cat", "six"}, "room!", "random") // On both
		page.expect("cat: six")
		closed()
		push(t, message{7, "random", "cat", "seven"}, "room!", "random")
		page.expect("cat: seven")
		quiet(t)
	})

	t.Run("loads_what_it_missed", func(t *testing.T) {
		mu.Lock()
		messages = append(messages, message{8, "random", "cat", "missed"})
		mu.Unlock()
		random = append(random, "cat: missed")
		reconnect(t)
		page.expect(noNotice, "cat: missed")
		quiet(t)
	})

	t.Run("pick_is_refused", func(t *testing.T) {
		page.run(`pickRoom("secret")`)
		page.expect("notice Not in secret. Pick it again, or another room")
		reconnect(t)
		page.expect(noNotice) // It is not tried again
		f.waitLabeled("room!", "random", 1)
		quiet(t)
	})

	t.Run("pick_fails_after_a_later_one", func(t *testing.T) {
		defer hold("/join-room")()
		page.run(`pickRoom("general")`)
		first := next(t, "general")
		page.run(`pickRoom("help")`)
		second := next(t, "help")
		page.run(`pickRoom("general")`)
		third := next(t, "general")
		second.answer <- 0
		page.expect("clear", noNotice)
		third.answer <- 0
		page.expect("clear", noNotice)
		page.expect(general...)
		first.answer <- http.StatusInternalServerError
		quiet(t) // The page is there
	})

	t.Run("pick_while_the_connection_is_replaced", func(t *testing.T) {
		release := hold("/join-room")
		page.run(`pickRoom("random")`)
		pick := next(t, "random")
		closed := replace(t)
		pick.answer <- 0 // It is for the old connection, which passes it on
		page.expect("clear", noNotice)
		page.expect(random...)
		release()
		closed()
		f.waitLabeled("room!", "random", 1)
		quiet(t)
	})

	t.Run("history_comes_after_a_notice", func(t *testing.T) {
		release := hold("/get-messages")
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		history := next(t, "general")
		page.run(`pickRoom("secret")`)
		page.expect("notice Not in secret. Pick it again, or another room")
		history.answer <- 0
		page.expect(general...)
		release()
		quiet(t) // The notice stays
	})

	t.Run("rejoin_is_refused_after_a_pick", func(t *testing.T) {
		release := hold("/join-room")
		reconnect(t)
		rejoin := next(t, "general")
		page.run(`pickRoom("random")`)
		next(t, "random").answer <- 0
		page.expect("clear", noNotice)
		page.expect(random...)
		rejoin.answer <- http.StatusForbidden
		release()
		quiet(t) // The page stays where the user moved it
	})

	t.Run("rejoin_is_refused_after_a_drop", func(t *testing.T) {
		release := hold("/join-room")
		reconnect(t)
		first := next(t, "random")
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("Offline")
		first.answer <- http.StatusForbidden
		quiet(t) // It was about a connection that is gone
		release()
		page.expectRetrying("Online", noNotice)
		f.waitLabeled("room!", "random", 1)
		quiet(t)
	})

	t.Run("history_fails_after_a_later_load", func(t *testing.T) {
		release := hold("/get-messages")
		reconnect(t)
		page.expect(noNotice)
		first := next(t, "random")
		reconnect(t)
		page.expect(noNotice)
		next(t, "random").answer <- 0
		first.answer <- http.StatusInternalServerError
		release()
		quiet(t)
	})

	t.Run("moves_while_a_history_is_decoded", func(t *testing.T) {
		page.run(`var beforeBody = () => { beforeBody = null; showRoom("general") }; showRoom("random")`)
		page.expect(noNotice, "clear", noNotice)
		page.expect(general...)
		quiet(t)
		page.run(`pickRoom("general")`) // So that its label says so too
		page.expect(noNotice)
		quiet(t)
	})

	t.Run("moved_by_the_backend", func(t *testing.T) {
		f.label(page.run("client.key").(string), httpingressapi.SocketLabels{"plan": "pro"}) // It does not hear of this
		here := httpingressapi.SocketSelector{"hostname": chatroomHost}
		err := f.api.SetSocketLabels(f.ctx, here, httpingressapi.SocketLabels{"room!": "random"})
		if err != nil {
			t.Fatal(err)
		}
		page.expect("clear", noNotice)
		page.expect(random...)
		err = f.api.RemoveSocketLabels(f.ctx, here, httpingressapi.SocketLabels{"room!": "random"})
		if err != nil {
			t.Fatal(err)
		}
		page.expect("clear", "notice Pick a room")
		reconnect(t)
		page.expect("notice Pick a room") // It joins none
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		page.expect(general...)
	})

	t.Run("pick_while_offline", func(t *testing.T) {
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("Offline")
		for _, name := range []string{"random", "general"} {
			page.run(`pickRoom("` + name + `")`)
			page.expect("notice Offline. Pick " + name + " again later")
		}
		page.expectRetrying("Online", noNotice)
		f.waitLabeled("room!", "general", 1)
		quiet(t)
	})

	t.Run("removed_as_the_connection_drops", func(t *testing.T) {
		accepted := f.svc.seams.Waiter(checkpointSocketAccepted)
		f.svc.seams.Break(checkpointSocketAccepted)
		old := onlySocket(t, f.svc)
		old.drain()
		receiveSocketFixture(t, f.ctx, accepted)
		catalog := f.svc.sockets.Load()
		catalog.mu.Lock()
		for _, s := range catalog.entries {
			if s != old { // The page hears of the removal from the new connection only
				catalog.relabelLocked(s, map[string][]string{"room!": {"general"}}, changeRemove)
			}
		}
		catalog.mu.Unlock()
		old.terminate("dropped by the test")
		page.expect("Offline")
		f.svc.seams.Resume(checkpointSocketAccepted)
		page.expect("clear", "notice Pick a room", "Online", "notice Pick a room")
		quiet(t)
		f.waitLabeled("room!", "general", 0) // It joins none
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		page.expect(general...)
	})

	t.Run("moved_as_the_connection_drops", func(t *testing.T) {
		accepted := f.svc.seams.Waiter(checkpointSocketAccepted)
		f.svc.seams.Break(checkpointSocketAccepted)
		old := onlySocket(t, f.svc)
		old.drain()
		receiveSocketFixture(t, f.ctx, accepted)
		// The new connection has the labels already, and the page hears of a move from that one only
		for _, s := range f.svc.sockets.Load().all() {
			if s != old {
				_, err := f.svc.sockets.Load().label(s.id, "", map[string][]string{"room!": {"random"}})
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		old.terminate("dropped by the test")
		page.expect("Offline")
		f.svc.seams.Resume(checkpointSocketAccepted)
		page.expect("clear", noNotice, "Online")
		page.expect(random...)
		quiet(t)
		f.waitLabeled("room!", "random", 1) // It asked to join that one
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		page.expect(general...)
	})

	t.Run("rejoin_is_refused", func(t *testing.T) {
		release := hold("/join-room")
		reconnect(t)
		next(t, "general").answer <- http.StatusForbidden
		page.expect("clear", "notice Pick a room")
		release()
		f.waitLabeled("room!", "general", 0)
		quiet(t)
	})

	t.Run("rejoin_fails", func(t *testing.T) {
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		page.expect(general...)
		release := hold("/join-room")
		reconnect(t)
		next(t, "general").answer <- http.StatusServiceUnavailable
		page.expect("Offline")
		release()
		page.expectRetrying("Online", noNotice)
		quiet(t)
	})
}
