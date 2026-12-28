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
	"encoding/json/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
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
		Address string `json:"address"`
		Room    string `json:"room"`
		SinceID int    `json:"sinceID"`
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
		err := json.UnmarshalRead(r.Body, &in)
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
		err = httpingressapi.NewClient(f.gateway).LabelSocket(r.Context(), in.Address, httpingressapi.SocketLabels{"room": {in.Room}})
		if err != nil {
			return errors.Trace(err)
		}
		mu.Lock()
		defer mu.Unlock()
		found := slices.DeleteFunc(slices.Clone(messages), func(m message) bool { return m.Room != in.Room || m.ID <= in.SinceID })
		w.Header().Set("Content-Type", "application/json")
		return json.MarshalWrite(w, map[string]any{"messages": found})
	}, sub.At("POST", "//"+chatroomHost+"/join-room"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}

	var isLoadHeld atomic.Bool // For the next call to load a message, which tells that it is loading, and waits
	loading, load := make(chan bool, 1), make(chan bool, 1)
	err = f.gateway.Subscribe("RulesLoadMessage", func(w http.ResponseWriter, r *http.Request) error {
		var in message
		err := json.UnmarshalRead(r.Body, &in)
		if err != nil {
			return errors.Trace(err)
		}
		if isLoadHeld.CompareAndSwap(true, false) {
			loading <- true
			select {
			case <-load:
			case <-r.Context().Done():
				return errors.Trace(r.Context().Err())
			}
		}
		mu.Lock()
		defer mu.Unlock()
		i := slices.IndexFunc(messages, func(m message) bool { return m.Room == in.Room && m.ID == in.ID })
		if i < 0 {
			return errors.New("no such message", http.StatusNotFound)
		}
		w.Header().Set("Content-Type", "application/json")
		return json.MarshalWrite(w, map[string]any{"user": messages[i].User, "text": messages[i].Text})
	}, sub.At("POST", "//"+chatroomHost+"/load-message"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}

	loggedOut := make(chan bool, 9)
	err = f.gateway.Subscribe("RulesLogout", func(w http.ResponseWriter, r *http.Request) error {
		loggedOut <- true
		return nil
	}, sub.At("POST", "//auth.example/logout"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}

	page := newTestPage(t, f.ctx, f.base)
	var isUnreachable atomic.Bool // For the next call to join a room
	page.target = func(url string) string {
		if strings.HasSuffix(url, "/join-room") && isUnreachable.CompareAndSwap(true, false) {
			return "http://127.0.0.1:1"
		}
		if strings.HasPrefix(url, "/") {
			return f.base + url
		}
		return url
	}
	// push sends a message to the page
	push := func(t *testing.T, m message, labels ...string) {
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

	t.Run("joins", func(t *testing.T) {
		page.run(`
			const insertMessage = (id, user, text) => record(user + ": " + text)
			const clearMessages = () => record("clear")
			const showStatus = (status) => record(status)
			const showNotice = (notice) => record("notice " + notice)
			const userName = () => "ann"
			AbortSignal.timeout = () => new AbortSignal()
			AbortSignal.any = (signals) => signals[0]
		` + script)
		page.expect("Online")
		page.expect(general...)
		page.expect(noNotice)
	})

	t.Run("moves", func(t *testing.T) {
		release := hold()
		page.run(`pickRoom("random")`)
		page.expect("clear", noNotice)
		join := next(t, "random")
		push(t, message{4, "random", "ann", "four"}, "room", "general") // The call that waits is yet to label it
		page.expect("ann: four")                                        // Before the call ends
		push(t, message{5, "general", "ann", "late"}, "room", "general")
		release()
		join.answer <- 0
		page.expect(random...)
		page.expect(noNotice)
		quiet(t)
		push(t, message{4, "random", "ann", "four"}, "room", "random") // It is shown once
		push(t, message{6, "random", "ann", "six"}, "room", "random")
		page.expect("ann: six")
		quiet(t)
	})

	t.Run("moves_several_times", func(t *testing.T) {
		assert := testarossa.For(t)
		release := hold()
		page.run(`pickRoom("general")`)
		first := next(t, "general")
		page.run(`pickRoom("help"); pickRoom("random")`)
		page.expect("clear", noNotice, "clear", noNotice, "clear", noNotice)
		page.settleBut(1)
		assert.Len(calls, 0) // One at a time
		release()
		first.answer <- 0
		page.expect(random...) // For the last one alone, and again for each pick
		page.expect(noNotice, noNotice)
		quiet(t)
		f.waitLabeled("room", "random", 1)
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

	t.Run("loads_what_it_is_told_of", func(t *testing.T) {
		// Two messages become visible in the other order than that of their IDs
		for _, id := range []int{11, 10} {
			text := "secret " + strconv.Itoa(id)
			mu.Lock()
			messages = append(messages, message{id, "random", "cat", text})
			slices.SortFunc(messages, func(a, b message) int { return a.ID - b.ID })
			mu.Unlock()
			push(t, message{ID: id, Room: "random"}, "room", "random")
			page.expect("cat: " + text)
			quiet(t)
		}
		random = append(random, "cat: secret 10", "cat: secret 11")
		reconnect(t) // Its last message that it loaded is an older one
		page.expect(noNotice)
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
		for _, isReplaced := range []bool{false, true} { // The connection meanwhile
			release := hold()
			page.run(`pickRoom("random")`)
			page.expect("clear", noNotice)
			pick := next(t, "random")
			if isReplaced {
				replace(t)()
			}
			pick.answer <- http.StatusInternalServerError
			page.expect("notice Not in random. Pick it again")
			quiet(t)
			release()
			page.run(`pickRoom("random")`)
			page.expect("clear", noNotice)
			page.expect(random...)
			page.expect(noNotice)
		}
	})

	t.Run("pick_is_refused", func(t *testing.T) {
		page.run(`pickRoom("secret")`)
		page.expect("clear", noNotice, "clear", noNotice, "notice No access to secret. Pick another room")
		reconnect(t)
		page.expect("clear", noNotice, "notice No access to secret. Pick another room") // The page stays connected
		quiet(t)
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		page.expect(general...)
		page.expect(noNotice)
	})

	t.Run("loses_access_for_a_while", func(t *testing.T) {
		release := hold()
		reconnect(t)
		next(t, "general").answer <- http.StatusForbidden
		page.expect("clear", noNotice, "notice No access to general. Pick another room")
		release()
		reconnect(t)
		page.expect(general...) // All of them again
		page.expect(noNotice)
		quiet(t)
	})

	t.Run("loses_access_as_a_message_loads", func(t *testing.T) {
		mu.Lock()
		messages = append(messages, message{12, "general", "ann", "secret 12"})
		mu.Unlock()
		general = append(general, "ann: secret 12")
		isLoadHeld.Store(true)
		pushed := make(chan bool, 1)
		go func() {
			push(t, message{ID: 12, Room: "general"}, "room", "general")
			pushed <- true
		}()
		receiveSocketFixture(t, f.ctx, loading)
		release := hold()
		page.run(`joinRoom()`)
		next(t, "general").answer <- http.StatusForbidden
		page.expect("clear", noNotice, "notice No access to general. Pick another room")
		load <- true
		receiveSocketFixture(t, f.ctx, pushed)
		quiet(t) // The message is not shown
		release()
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
		for i, status := range []int{http.StatusInternalServerError, http.StatusForbidden, http.StatusInternalServerError} {
			release := hold()
			page.run(`pickRoom("general")`)
			page.expect("clear", noNotice)
			pick := next(t, "general")
			if i == 2 { // Another one waits
				page.run(`pickRoom("general")`)
				page.expect("clear", noNotice)
			}
			reconnect(t)
			rejoin := next(t, "general") // It does not wait for the call of the connection before
			rejoin.answer <- 0
			page.expect(general...)
			page.expect(noNotice)
			pick.answer <- status
			quiet(t)             // It does not matter any more
			assert.Len(calls, 0) // Nor is the one after it made
			release()
			f.waitLabeled("room", "general", 1)
		}
	})

	t.Run("pick_fails_before_a_later_one", func(t *testing.T) {
		isUnreachable.Store(true)
		page.run(`pickRoom("help"); pickRoom("general")`)
		page.expect("clear", noNotice, "clear", noNotice)
		page.expect(general...)
		page.expect(noNotice)
		quiet(t) // The first one is not wanted any more
	})

	t.Run("moved_by_the_backend_as_it_joins", func(t *testing.T) {
		for _, status := range []int{0, http.StatusForbidden, http.StatusInternalServerError} {
			release := hold()
			reconnect(t)
			rejoin := next(t, "general")
			// The page is labeled, and is yet to get the answer
			err := f.api.LabelSocket(f.ctx, onlySocket(t, f.svc).address, httpingressapi.SocketLabels{"room": {"general"}})
			if err != nil {
				t.Fatal(err)
			}
			for r := range f.gateway.Publish(f.ctx, pub.POST("https://"+chatroomHost+":435/switch-room"),
				pub.Body(map[string]string{"room": "random"}), httpingressapi.Select("room", "general")) {
				_, err := r.Get()
				if err != nil {
					t.Fatal(err)
				}
			}
			page.expect("clear", noNotice)
			release()
			rejoin.answer <- status
			page.expect(random...)
			page.expect(noNotice)
			quiet(t)
			f.waitLabeled("room", "random", 1) // As it shows
			page.run(`pickRoom("general")`)
			page.expect("clear", noNotice)
			page.expect(general...)
			page.expect(noNotice)
		}
		page.run(`pickRoom("random")`)
		page.expect("clear", noNotice)
		page.expect(random...)
		page.expect(noNotice)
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
	t.Run("signed_out_while_the_connection_is_replaced", func(t *testing.T) {
		assert := testarossa.For(t)
		hold()
		page.run(`pickRoom("general")`)
		page.expect("clear", noNotice)
		pick := next(t, "general")
		old := onlySocket(t, f.svc)
		reached, resume := holdAt(f.svc, checkpointSocketTakeOver)
		old.drain()
		receiveSocketFixture(t, f.ctx, reached) // The new one is being opened
		answers := 0
		for r := range f.gateway.Publish(f.ctx, pub.POST("https://"+chatroomHost+":435/sign-out"),
			httpingressapi.Select("room", "random")) {
			_, err := r.Get()
			assert.NoError(err)
			answers++
		}
		assert.Equal(1, answers)
		page.run("advance(0)")
		page.expect("Signed out")
		receiveSocketFixture(t, f.ctx, loggedOut)
		resume()
		receiveSocketFixture(t, f.ctx, old.done)
		f.waitUntil("the new one ended too", func() bool { return len(f.svc.sockets.all()) == 0 })
		pick.answer <- http.StatusForbidden // It does not matter any more
		page.settle()
		page.run("advance(60_000)")
		quiet(t) // It does not connect again
	})
}
