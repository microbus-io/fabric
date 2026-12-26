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
	"github.com/microbus-io/testarossa"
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
	var isHeld atomic.Bool
	calls := make(chan heldCall, 99)
	err = f.gateway.Subscribe("RulesConnect", func(w http.ResponseWriter, r *http.Request) error {
		return acceptSocket(f.gateway, w, r)
	}, sub.At("POST", "//"+chatroomHost+"/connect"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	err = f.gateway.Subscribe("RulesJoinRoom", func(w http.ResponseWriter, r *http.Request) error {
		var in arguments
		err := json.NewDecoder(r.Body).Decode(&in)
		if err != nil {
			return errors.Trace(err)
		}
		if isHeld.Load() {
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
		if in.Room == "secret" {
			return errors.New("no access", http.StatusForbidden)
		}
		err = httpingressapi.NewClient(f.gateway).LabelSocket(r.Context(), in.Address, httpingressapi.SocketLabels{"room": in.Room})
		if err != nil {
			return errors.Trace(err)
		}
		mu.Lock()
		defer mu.Unlock()
		found := slices.DeleteFunc(slices.Clone(messages), func(m message) bool { return m.Room != in.Room || m.ID <= in.SinceID })
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{"messages": found})
	}, sub.At("POST", "//"+chatroomHost+"/join-room"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}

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
	// hold has the calls to join a room wait for the test, until the function that it returns is called
	hold := func() (release func()) {
		isHeld.Store(true)
		return func() { isHeld.Store(false) }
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
	canPick := func() bool { return page.run("canPick").(bool) }

	t.Run("joins", func(t *testing.T) {
		page.run(`
			let canPick = true
			const appendMessage = (user, text) => record(user + ": " + text)
			const clearMessages = () => record("clear")
			const showStatus = (status) => record(status)
			const showNotice = (notice) => record("notice " + notice)
			const allowPicks = (value) => { canPick = value }
			const userName = () => "ann"
			AbortSignal.timeout = () => new AbortSignal()
		` + script)
		page.expect("Online")
		page.expect(general...)
		page.expect(noNotice)
	})

	t.Run("moves", func(t *testing.T) {
		assert := testarossa.For(t)
		release := hold()
		page.run(`pickRoom("random")`)
		page.expect("clear", noNotice)
		join := next(t, "random")
		assert.False(canPick()) // One at a time
		push(t, message{4, "random", "ann", "four"}, "hostname", chatroomHost)
		page.expect("ann: four") // Before the call ends
		push(t, message{5, "general", "ann", "late"}, "room", "general")
		release()
		join.answer <- 0
		page.expect(random...)
		page.expect(noNotice)
		quiet(t)
		assert.True(canPick())
		push(t, message{4, "random", "ann", "four"}, "room", "random") // It is shown once
		push(t, message{6, "random", "ann", "six"}, "room", "random")
		page.expect("ann: six")
		quiet(t)
	})

	t.Run("replaces_its_connection", func(t *testing.T) {
		closed := replace(t)
		push(t, message{7, "random", "cat", "seven"}, "room", "random") // On both
		page.expect("cat: seven")
		closed()
		push(t, message{8, "random", "cat", "eight"}, "room", "random")
		page.expect("cat: eight")
		quiet(t)
	})

	t.Run("loads_what_it_missed", func(t *testing.T) {
		mu.Lock()
		messages = append(messages, message{9, "random", "cat", "missed"})
		mu.Unlock()
		random = append(random, "cat: missed")
		reconnect(t)
		page.expect("cat: missed", noNotice)
		quiet(t)
	})

	t.Run("pick_while_the_connection_is_replaced", func(t *testing.T) {
		release := hold()
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		join := next(t, "general")
		closed := replace(t)
		join.answer <- 0 // It is for the old connection, which passes it on
		page.expect(general...)
		page.expect(noNotice)
		release()
		closed()
		f.waitLabeled("room", "general", 1)
		quiet(t)
	})

	t.Run("pick_fails", func(t *testing.T) {
		assert := testarossa.For(t)
		release := hold()
		page.run(`pickRoom("random")`)
		page.expect("clear", noNotice)
		next(t, "random").answer <- http.StatusInternalServerError
		page.expect("notice Not in random. Pick it again")
		quiet(t)
		assert.True(canPick())
		release()
		page.run(`pickRoom("random")`)
		page.expect("clear", noNotice)
		page.expect(random...)
		page.expect(noNotice)
	})

	t.Run("pick_is_refused", func(t *testing.T) {
		page.run(`pickRoom("secret")`)
		page.expect("clear", noNotice, "notice No access to secret. Pick another room")
		reconnect(t)
		page.expect("notice No access to secret. Pick another room") // The page stays connected
		quiet(t)
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		page.expect(general...)
		page.expect(noNotice)
	})

	t.Run("pick_while_offline", func(t *testing.T) {
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("Offline")
		page.run(`pickRoom("random")`)
		page.expect("clear", noNotice)
		page.expectRetrying("Online")
		page.expect(random...)
		page.expect(noNotice)
		f.waitLabeled("room", "random", 1)
	})

	t.Run("connection_drops_during_a_pick", func(t *testing.T) {
		assert := testarossa.For(t)
		release := hold()
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		pick := next(t, "general")
		reconnect(t)
		rejoin := next(t, "general")
		rejoin.answer <- 0
		page.expect(general...)
		page.expect(noNotice)
		assert.False(canPick()) // The first call is not over
		pick.answer <- http.StatusInternalServerError
		quiet(t) // It does not matter any more
		assert.True(canPick())
		release()
		f.waitLabeled("room", "general", 1)
	})

	t.Run("moved_by_the_backend_meanwhile", func(t *testing.T) {
		release := hold()
		reconnect(t)
		rejoin := next(t, "general")
		release()
		page.run(`pickRoom("random")`) // As a function would that the page serves
		page.expect("clear", noNotice)
		page.expect(random...)
		page.expect(noNotice)
		rejoin.answer <- http.StatusForbidden
		quiet(t)
	})

	t.Run("rejoin_fails", func(t *testing.T) {
		release := hold()
		reconnect(t)
		next(t, "random").answer <- http.StatusServiceUnavailable
		page.expect("Offline")
		release()
		page.expectRetrying("Online")
		page.expect(noNotice)
		quiet(t)
		f.waitLabeled("room", "random", 1)
	})
}
