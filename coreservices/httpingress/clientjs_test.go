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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// connectScript connects a page that joins the tab that its variable tab names, records what happens to it, and has more options.
func connectScript(path string, options string) string {
	return `
		var client = connect("https://socket.fixture` + path + `", {
			onConnected: async ({ address }) => {
				await globalThis.gate?.()
				await joinTab(globalThis.tab ?? "a", address)
				record("connected")
			},
			onDisconnected: () => record("disconnected"),
			onClosed: ({ status, message }) => record("closed " + status + " " + message),
			` + options + `
		})`
}

// steerConnect adds a function that accepts a page, unless decide returns the status of a refusal.
func (f *socketFixture) steerConnect(decide func() int) {
	f.t.Helper()
	err := f.gateway.Subscribe("Steered", func(w http.ResponseWriter, r *http.Request) error {
		if r.Header.Get("Cookie") != pageCookie {
			return errors.New("no cookie", http.StatusUnauthorized)
		}
		code := decide()
		if code == http.StatusTemporaryRedirect {
			http.Redirect(w, r, "/socket.fixture/empty", code)
			return nil
		}
		if code != 0 {
			return errors.New("not now", code)
		}
		return acceptSocket(f.gateway, w, r)
	}, sub.At("POST", "/steered"), sub.Web())
	if err != nil {
		f.t.Fatal(err)
	}
}

// callPage fires an event at the pages of a tab, and returns the status and the body of each reply, or its error.
func (f *socketFixture) callPage(ctx context.Context, tab string, path string, in any) (replies []string) {
	f.t.Helper()
	responses := f.gateway.Publish(ctx,
		pub.POST("https://"+chatroomHost+":435"+path),
		pub.Body(in),
		httpingressapi.Select("tab", tab),
	)
	for r := range responses {
		res, err := r.Get()
		if err != nil {
			replies = append(replies, strconv.Itoa(errors.StatusCode(err))+" "+err.Error())
			continue
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			f.t.Fatal(err)
		}
		replies = append(replies, strconv.Itoa(res.StatusCode)+" "+string(body))
	}
	return replies
}

// startCallPage calls the pages of a tab in the background.
func (f *socketFixture) startCallPage(ctx context.Context, tab string, path string) <-chan []string {
	replies := make(chan []string, 1)
	go func() { replies <- f.callPage(ctx, tab, path, map[string]string{"user": "ann"}) }()
	return replies
}

// waitListed waits until the tab has the given number of connections.
func (f *socketFixture) waitListed(tab string, count int) {
	f.t.Helper()
	f.waitLabeled("tab", tab, count)
}

// waitLabeled waits until the label has the given number of connections.
func (f *socketFixture) waitLabeled(name string, value string, count int) {
	f.t.Helper()
	f.waitUntil(fmt.Sprintf("%s %s had %d connections", name, value, count), func() bool {
		found, err := f.findWebSockets(httpingressapi.SocketSelector{name: value})
		if err != nil {
			f.t.Fatal(err)
		}
		return len(found) == count
	})
}

// onlySocket returns the one connection that a replica of the ingress has.
func onlySocket(t *testing.T, svc *Service) *socket {
	t.Helper()
	all := svc.sockets.all()
	if len(all) != 1 {
		t.Fatalf("%d connections", len(all))
	}
	return all[0]
}

func TestHTTPIngress_PageServes(t *testing.T) {
	f := newSocketFixture(t, true)
	page := newTestPage(t, f.ctx, f.base)
	page.run(connectScript("/connect", `
		functions: {
			"/message": async ({ user, text }, { signal }) => {
				await new Promise((resolve) => { globalThis.answer = resolve; record("called") })
				return { httpStatusCode: 202, seen: user + ": " + text, aborted: signal.aborted }
			},
			"/nothing": () => {},
			"/muted": () => { throw new HTTPError("muted", 403) },
			"/broken": () => { throw new Error("oops") },
			"/muted-for": () => { throw new HTTPError("muted", 403, { reason: "spam", "minutes!": 5, error: "mine", statusCode: 200 }) },
			"/not-ours": () => { throw Object.assign(new Error("oops"), { properties: { secret: 1 } }) },
			"/cyclic-error": () => { const a = {}; a.a = a; throw new HTTPError("muted", 403, a) },
			"/odd": () => { throw Object.assign(new Error("odd"), { statusCode: 409 }) },
			"/list": () => [1, 2],
			"/body": () => ({ httpResponseBody: [1, 2], httpStatusCode: 201 }),
			"/no-body": () => ({ httpResponseBody: undefined }),
			"/cyclic": () => { const a = {}; a.a = a; return a },
			"/echo": ({ text }) => ({ text }),
			"/called": () => record("called"),
			"/busy": () => { holdUp(60_000); record("called") },
			"/slow": (_, { signal }) => {
				signal.addEventListener("abort", () => { record("aborted " + signal.aborted); globalThis.answer({}) })
				record("called")
				return new Promise((resolve) => { globalThis.answer = resolve })
			},
		},`))
	page.expect("connected")

	t.Run("message", func(t *testing.T) {
		assert := testarossa.For(t)
		replies := make(chan []string, 1)
		go func() { replies <- f.callPage(f.ctx, "a", "/message", map[string]string{"user": "ann", "text": "hi"}) }()
		page.expect("called")
		page.run("answer()")
		assert.Equal([]string{`202 {"seen":"ann: hi","aborted":false}`}, receiveSocketFixture(t, f.ctx, replies))
	})

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/nothing", `200 {}`},
		{"/muted", `403 muted`},
		{"/broken", `500 oops`},
		{"/odd", `500 odd`},
		{"/missing", `404 the page serves nothing at /missing`},
		{"/list", `500 the function at /list must return an object of results`},
		{"/body", `201 [1,2]`},
		{"/no-body", `200 null`},
		{"/echo?text=hi", `400 a page takes its arguments in the body only: define the event with POST`},
	} {
		t.Run(tc.path[1:], func(t *testing.T) {
			assert := testarossa.For(t)
			assert.Equal([]string{tc.want}, f.callPage(f.ctx, "a", tc.path, nil))
		})
	}

	t.Run("properties_of_an_error", func(t *testing.T) {
		assert := testarossa.For(t)
		fail := func(path string) *errors.TracedError {
			_, err := f.api.ForHost(page.run("client.address").(string)).RelayToSocket(f.ctx, "POST", path, nil)
			assert.Error(err)
			return errors.Convert(err)
		}
		err := fail("/muted-for")
		assert.Equal("muted", err.Error())
		assert.Equal(http.StatusForbidden, err.StatusCode)
		assert.Equal(map[string]any{"reason": "spam", "minutes!": 5.0}, err.Properties)
		err = fail("/not-ours")
		assert.Equal("oops", err.Error())
		assert.Len(err.Properties, 0)
		err = fail("/cyclic-error") // It fails as it is made
		assert.Equal(http.StatusInternalServerError, err.StatusCode)
	})

	t.Run("result_that_is_not_json", func(t *testing.T) {
		assert := testarossa.For(t)
		replies := f.callPage(f.ctx, "a", "/cyclic", nil)
		if assert.Len(replies, 1) {
			assert.True(strings.HasPrefix(replies[0], "500 "))
		}
	})

	t.Run("chunks_both_ways", func(t *testing.T) {
		assert := testarossa.For(t)
		text := strings.Repeat("caf\u00e9 \U0001F600 ", 20000) // Characters of several bytes, some split between chunks
		in := map[string]string{"text": text}
		want, err := json.Marshal(in)
		assert.NoError(err)
		assert.True(len(want) > 3*socketChunkBytes)
		timers := page.run("timers.size")
		assert.Equal([]string{"200 " + string(want)}, f.callPage(f.ctx, "a", "/echo", in))
		page.run("0")
		assert.Equal(timers, page.run("timers.size")) // None is left of the chunks
	})

	// The clock of the page passes the time budget of a call, while its caller still waits
	t.Run("time_budget", func(t *testing.T) {
		for _, path := range []string{
			"/slow", // Its signal fires
			"/busy", // It holds up the page, so its signal cannot fire
		} {
			ctx, cancel := context.WithCancel(f.ctx)
			sent := page.sent.Load()
			replies := f.startCallPage(ctx, "a", path)
			page.expect("called")
			if path == "/slow" {
				page.run("advance(60_000)")
				page.expect("aborted true")
			}
			page.run("0") // The page is done with the call
			if page.sent.Load() != sent {
				t.Errorf("%s: the page replied after the time budget", path)
			}
			cancel()
			receiveSocketFixture(t, f.ctx, replies)
		}
	})

	t.Run("time_budget_ends_before_the_function", func(t *testing.T) {
		ctx, cancel := context.WithCancel(f.ctx)
		page.run(`
			var parse = JSON.parse
			JSON.parse = (text) => { holdUp(60_000); record("parsed"); return parse(text) }`)
		replies := f.startCallPage(ctx, "a", "/called")
		page.expect("parsed")
		page.run("JSON.parse = parse")
		page.expectNothing()
		cancel()
		receiveSocketFixture(t, f.ctx, replies)
	})

	t.Run("key", func(t *testing.T) {
		assert := testarossa.For(t)
		found, err := f.findWebSockets(httpingressapi.SocketSelector{"clientKey": page.run("client.key").(string)})
		assert.NoError(err)
		assert.Len(found, 1)
	})

	t.Run("close", func(t *testing.T) {
		page.run("client.close()")
		f.waitListed("a", 0)
		page.expectNothing()
	})
}

func TestHTTPIngress_PageReconnects(t *testing.T) {
	f := newSocketFixture(t, true)
	page := newTestPage(t, f.ctx, f.base)
	page.run(connectScript("/connect", `functions: { "/ping": () => ({ pong: true }) },`))
	page.expect("connected")

	t.Run("stays_connected", func(t *testing.T) {
		assert := testarossa.For(t)
		page.run("advance(600_000)") // Past every time limit of the attempt to connect
		page.expectNothing()
		assert.Equal([]string{`200 {"pong":true}`}, f.callPage(f.ctx, "a", "/ping", nil))
	})

	t.Run("dropped", func(t *testing.T) {
		assert := testarossa.For(t)
		old := onlySocket(t, f.svc)
		assert.Equal(old.address, page.run("client.address"))
		old.terminate("dropped by the test")
		page.expect("disconnected")
		assert.Equal("", page.run("client.address"))
		page.expectRetrying("connected")
		assert.Equal(onlySocket(t, f.svc).address, page.run("client.address"))
		assert.Equal([]string{`200 {"pong":true}`}, f.callPage(f.ctx, "a", "/ping", nil))
	})

	t.Run("offline", func(t *testing.T) {
		assert := testarossa.For(t)
		page.run(`navigator.onLine = false`)
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("disconnected")
		page.run("advance(600_000)")
		assert.Equal(int64(0), page.run("fetching"))
		page.run(`navigator.onLine = true; dispatch("online")`)
		page.expect("connected")
	})

	t.Run("back_forward_cache", func(t *testing.T) {
		page.run(`dispatch("pagehide")`)
		f.waitLabeled("hostname", chatroomHost, 0)
		page.expectNothing()
		page.run(`dispatch("pageshow")`)
		page.expect("disconnected", "connected")
		f.waitLabeled("hostname", chatroomHost, 1)
	})

	t.Run("killed", func(t *testing.T) {
		assert := testarossa.For(t)
		err := f.api.KillSockets(f.ctx, httpingressapi.SocketSelector{"hostname": chatroomHost})
		assert.NoError(err)
		page.expect("disconnected")
		page.expectRetrying("connected") // It was accepted anew
		f.waitLabeled("tab", "a", 1)
	})
}

// The server has a page replace its connection, and gives the new one the labels of the old one, so the page is not told.
func TestHTTPIngress_PageReplacesConnection(t *testing.T) {
	f := newSocketFixture(t, true)
	page := newTestPage(t, f.ctx, f.base)
	page.run(connectScript("/connect", `
		connArgs: () => globalThis.onArgs?.(),
		functions: {
			"/ping": () => ({ pong: true }),
			"/hold": () => new Promise((resolve) => { globalThis.release = () => resolve({ held: true }); record("held") }),
		},`))
	page.expect("connected")
	pong := []string{`200 {"pong":true}`}
	// newest returns the connection other than the old one
	newest := func(old *socket) (s *socket) {
		for _, s = range f.svc.sockets.all() {
			if s != old {
				return s
			}
		}
		t.Fatal("no other connection")
		return nil
	}
	// replace has the page replace its connection, and returns the old one, which still takes calls
	replace := func(t *testing.T) (old *socket) {
		t.Helper()
		old = onlySocket(t, f.svc)
		old.drain()
		f.waitReplaced(old)
		return old
	}
	// ends waits until the old connection, which was replaced, closed, and checks that the page goes on with the other
	ends := func(t *testing.T, old *socket) {
		t.Helper()
		assert := testarossa.For(t)
		if old.phase.Load() != phaseClosing {
			f.endOverlap(old)
		}
		receiveSocketFixture(t, f.ctx, old.done)
		assert.Equal(onlySocket(t, f.svc).address, page.run("client.address"))
		assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil))
		page.expectNothing()
	}

	t.Run("misses_nothing", func(t *testing.T) {
		assert := testarossa.For(t)
		held := f.startCallPage(f.ctx, "a", "/hold")
		page.expect("held")
		old := replace(t)
		assert.Equal(newest(old).address, page.run("client.address"))
		assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil)) // It gets the call on both, and answers once
		f.endOverlap(old)
		assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil))
		_, err := f.svc.sockets.find(old.id)
		assert.NoError(err) // Open for the reply to the held call
		page.run("release()")
		assert.Equal([]string{`200 {"held":true}`}, receiveSocketFixture(t, f.ctx, held))
		ends(t, old)
	})

	t.Run("cannot_have_the_labels", func(t *testing.T) {
		held := f.startCallPage(f.ctx, "a", "/hold")
		page.expect("held")
		old := onlySocket(t, f.svc)
		old.drain()
		old.retire() // It gives no labels any more, and is open for the call only
		page.expect("disconnected", "connected")
		receiveSocketFixture(t, f.ctx, old.done)
		receiveSocketFixture(t, f.ctx, held)
		f.waitListed("a", 1)
		page.expectNothing()
	})

	t.Run("closes_as_it_cannot_have_the_labels", func(t *testing.T) {
		page := newTestPage(t, f.ctx, f.base)
		page.run(`
			const client = connect("https://socket.fixture/connect", {
				functions: { "/hold": () => { record("held"); return new Promise(() => {}) } },
				onConnected: async ({ address }) => { await joinTab("other", address); record("connected") },
				onDisconnected: () => { record("disconnected from [" + client.address + "]"); client.close() },
				onClosed: () => record("closed"),
			})`)
		page.expect("connected")
		id, _, _ := strings.Cut(strings.TrimPrefix(page.run("client.address").(string), "ext-"), ".")
		old := f.socket(id)
		f.startCallPage(f.ctx, "other", "/hold")
		page.expect("held")
		old.drain()
		old.retire()
		page.expect("disconnected from []")
		f.waitListed("other", 0)
		page.settle()
		page.expectNothing() // Not even that it is connected
		testarossa.For(t).Equal("", page.run("client.address"))
		f.waitLabeled("hostname", chatroomHost, 1)
	})

	t.Run("moves_meanwhile", func(t *testing.T) {
		assert := testarossa.For(t)
		// The new connection opens at the ingress, and the page did not hear of it
		accepted, resume := holdAt(f.svc, checkpointSocketAccepted)
		old := onlySocket(t, f.svc)
		old.drain()
		receiveSocketFixture(t, f.ctx, accepted)
		page.run(`joinTab("b").then(() => record("moved"))`)
		page.expect("moved")
		f.waitListed("b", 2) // It passes for both
		resume()
		f.waitReplaced(old)
		// A call from just before the page heard of it
		page.run(`joinTab("a", "` + old.address + `").then(() => record("moved"))`)
		page.expect("moved")
		assert.Equal([]string{"a"}, f.labelsOf(newest(old).id)["tab"])
		ends(t, old)
	})

	// The page is replying to a call on the first connection, as the one that replaced it is replaced too, or drops
	t.Run("replies_on_a_connection_from_before", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, drops := range []bool{false, true} {
			held := f.startCallPage(f.ctx, "a", "/hold")
			page.expect("held")
			first := replace(t)
			f.endOverlap(first)
			second := newest(first)
			if drops {
				second.terminate("dropped by the test")
				page.expect("disconnected")
				page.run("advance(1_000)") // Past the first wait, and not past the time budget of the held call
				page.expect("connected")
			} else {
				second.drain()
				f.waitReplaced(second)
				f.endOverlap(second)
			}
			receiveSocketFixture(t, f.ctx, second.done)
			assert.Equal(newest(first).address, page.run("client.address"))
			assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil))
			page.run("release()")
			assert.Equal([]string{`200 {"held":true}`}, receiveSocketFixture(t, f.ctx, held))
			ends(t, first)
		}
	})

	// The one that the page left still takes calls, and the page has no other
	t.Run("disconnected_gets_no_events", func(t *testing.T) {
		assert := testarossa.For(t)
		held := f.startCallPage(f.ctx, "a", "/hold")
		page.expect("held")
		first := replace(t)
		newest(first).terminate("dropped by the test")
		page.expect("disconnected")
		assert.Len(f.callPage(f.ctx, "a", "/ping", nil), 0)
		page.run("release()")
		assert.Equal([]string{`200 {"held":true}`}, receiveSocketFixture(t, f.ctx, held))
		page.expectRetrying("connected")
		ends(t, first)
	})

	t.Run("the_old_one_drops_before", func(t *testing.T) {
		assert := testarossa.For(t)
		accepted, resume := holdAt(f.svc, checkpointSocketAccepted)
		old := onlySocket(t, f.svc)
		old.drain()
		receiveSocketFixture(t, f.ctx, accepted)
		assert.Equal(old.address, page.run("client.address")) // The new one is not open yet
		old.terminate("dropped by the test")
		page.expect("disconnected")
		assert.Equal("", page.run("client.address"))
		resume()
		page.expect("connected")
		f.waitListed("a", 1)
	})

	t.Run("the_old_one_drops_after", func(t *testing.T) {
		old := replace(t)
		old.terminate("dropped by the test")
		ends(t, old)
	})

	t.Run("the_old_one_is_killed", func(t *testing.T) {
		assert := testarossa.For(t)
		old := replace(t)
		page.run(`joinTab("b").then(() => record("moved"))`)
		page.expect("moved")
		err := f.api.KillSockets(f.ctx, httpingressapi.SocketSelector{"tab": "a"}) // Which the page has left
		assert.NoError(err)
		receiveSocketFixture(t, f.ctx, old.done)
		page.run(`joinTab("a").then(() => record("moved"))`)
		page.expect("moved")
		ends(t, old)
	})

	t.Run("the_new_one_drops_after", func(t *testing.T) {
		old := replace(t)
		newest(old).terminate("dropped by the test")
		page.expect("disconnected")
		receiveSocketFixture(t, f.ctx, old.done) // A page that is disconnected gets no events
		page.expectRetrying("connected")
		f.waitListed("a", 1)
	})

	t.Run("the_new_one_does_not_open", func(t *testing.T) {
		assert := testarossa.For(t)
		page.stall.Store(true)
		old := onlySocket(t, f.svc)
		old.drain()
		for page.run("sockets.at(-1).readyState") != int64(0) {
			time.Sleep(time.Millisecond)
		}
		page.stall.Store(false)
		page.run("advance(10_000)") // It gives it up
		assert.Equal(old.address, page.run("client.address"))
		assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil))
		page.run("advanceToFetch()")
		f.waitReplaced(old)
		ends(t, old)
	})

	t.Run("comes_online_as_it_waits", func(t *testing.T) {
		assert := testarossa.For(t)
		assert.Equal(int64(0), page.run(`dispatch("online"); fetching`)) // It needs no other connection
		page.stall.Store(true)
		old := onlySocket(t, f.svc)
		old.drain()
		for page.run("sockets.at(-1).readyState") != int64(0) {
			time.Sleep(time.Millisecond)
		}
		assert.Equal(int64(0), page.run(`dispatch("online"); fetching`)) // It is opening one
		page.stall.Store(false)
		page.run("advance(10_000)") // It gives it up, and waits to try again
		assert.Equal(int64(1), page.run(`dispatch("online"); fetching`))
		f.waitReplaced(old)
		ends(t, old)
	})

	t.Run("closes_meanwhile", func(t *testing.T) {
		page.run(`onArgs = () => client.close()`)
		onlySocket(t, f.svc).drain()
		f.waitLabeled("hostname", chatroomHost, 0)
		page.settle()
		page.expectNothing()
	})
}

// A page has its connection labeled when it is connected, at first and after a drop.
func TestHTTPIngress_PageAsksForLabels(t *testing.T) {
	f := newSocketFixture(t, true)
	page := newTestPage(t, f.ctx, f.base)
	page.run(`
		var gates = []
		gate = () => {
			record("asking")
			return new Promise((resolve) => gates.push(resolve))
		}`)
	page.run(connectScript("/connect", ""))
	page.expect("asking")
	open := func(i int) { page.run(fmt.Sprintf("gates[%d]()", i)) }

	t.Run("told_to_leave_meanwhile", func(t *testing.T) {
		assert := testarossa.For(t)
		s := onlySocket(t, f.svc)
		received := page.received.Load()
		s.drain()
		for page.received.Load() == received {
			time.Sleep(time.Millisecond)
		}
		page.settle()
		page.expectNothing()
		assert.Equal(int64(1), page.run("sockets.length")) // The next one is to have the labels of this one
		open(0)
		page.expect("connected")
		f.endOverlap(s)
		receiveSocketFixture(t, f.ctx, s.done)
		f.waitListed("a", 1)
		page.expectNothing()
	})

	t.Run("dropped_meanwhile", func(t *testing.T) {
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("disconnected")
		page.run("advanceToFetch()")
		page.expect("asking")
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("disconnected")
		page.run("advanceToFetch()")
		page.expect("asking")
		open(1)
		page.settle() // It asks for the labels of the one that is gone, and that does not count
		page.expectNothing()
		f.waitListed("a", 0)
		open(2)
		page.expect("connected")
		f.waitListed("a", 1)
	})

	t.Run("does_not_finish", func(t *testing.T) {
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("disconnected")
		page.run("advanceToFetch()")
		page.expect("asking")
		page.run("advance(600_000)") // The client has no limit for it
		page.expectNothing()
		s := onlySocket(t, f.svc)
		s.drain()
		s.giveUp()
		page.expect("disconnected")
		page.run("gate = null")
		page.expectRetrying("connected")
	})

	t.Run("fails", func(t *testing.T) {
		assert := testarossa.For(t)
		page.run(`
			var asked = joinTab, random = Math.random
			joinTab = () => { record("refused"); throw new Error("odd") }
			Math.random = () => 1`)
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("disconnected")
		for _, wait := range []int64{1_000, 2_000, 4_000} { // It doubles, although each connection opens
			assert.Equal("", page.run("client.address"))
			f.waitLabeled("hostname", chatroomHost, 0)
			page.run("var since = now")
			if wait == 4_000 {
				page.run("joinTab = asked; Math.random = random")
			}
			page.run("advanceToFetch()")
			assert.Equal(wait, page.run("now - since"))
			if wait < 4_000 {
				page.expect("refused", "disconnected")
			}
		}
		page.expect("connected")
		assert.Equal(onlySocket(t, f.svc).address, page.run("client.address"))
		assert.Equal(int64(0), page.run("timers.size"))
	})
}

func TestHTTPIngress_PageRefused(t *testing.T) {
	f := newSocketFixture(t, true)
	var answer atomic.Pointer[func() int]
	f.steerConnect(func() int { return (*answer.Load())() })
	// open opens a page whose attempts to connect get their answers from decide
	open := func(t *testing.T, decide func() int) *testPage {
		t.Helper()
		answer.Store(&decide)
		page := newTestPage(t, f.ctx, f.base)
		page.run(connectScript("/steered", ""))
		return page
	}

	for _, tc := range []struct {
		codes  []int // The answers in turn, before it accepts
		events []string
	}{
		{[]int{503}, []string{"disconnected", "connected"}},
		{[]int{429}, []string{"disconnected", "connected"}},
		{[]int{404}, []string{"disconnected", "connected"}},
		{[]int{404, 404, 503, 404}, []string{"disconnected", "connected"}}, // Its microservice is down for a while
		{[]int{401}, []string{"closed 401 not now"}},
		{[]int{307}, []string{"closed undefined the server redirected"}},
	} {
		t.Run(strings.Trim(strings.ReplaceAll(fmt.Sprint(tc.codes), " ", "_"), "[]"), func(t *testing.T) {
			codes := slices.Clone(tc.codes)
			page := open(t, func() (code int) {
				if len(codes) > 0 {
					code, codes = codes[0], codes[1:]
				}
				return code
			})
			page.expectRetrying(tc.events...)
			page.expectNothing()
		})
	}

	t.Run("no_key", func(t *testing.T) {
		page := newTestPage(t, f.ctx, f.base)
		page.run(connectScript("/echo", ""))
		page.expect("closed undefined no allocation from " + f.base + "/socket.fixture/echo")
	})
	t.Run("key_that_is_malformed", func(t *testing.T) {
		var answer atomic.Value
		err := f.gateway.Subscribe("Malformed", func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			_, err := w.Write([]byte(answer.Load().(string)))
			return errors.Trace(err)
		}, sub.At("POST", "/malformed"), sub.Web())
		if err != nil {
			t.Fatal(err)
		}
		for _, allocation := range []string{`"a#b"`, `""`, `null`, `5`, `{"toString":null}`, `"\ud800"`} {
			answer.Store(`{"allocation":` + allocation + `}`)
			page := newTestPage(t, f.ctx, f.base)
			page.run(connectScript("/malformed", ""))
			page.expect("closed undefined no allocation from " + f.base + "/socket.fixture/malformed")
		}
	})
	t.Run("key_that_opens_nothing", func(t *testing.T) {
		// The WebSocket fails after the page is accepted, such as behind a proxy that blocks it
		page := newTestPage(t, f.ctx, f.base)
		blocked := atomic.Bool{}
		blocked.Store(true)
		page.target = func(url string) string {
			if strings.HasPrefix(url, "ws:") && blocked.Load() {
				return f.base + "/socket.fixture/echo"
			}
			return url
		}
		page.run(connectScript("/connect", ""))
		page.expect("disconnected")
		blocked.Store(false)
		page.expectRetrying("connected")
	})
	t.Run("handshake_without_an_answer", func(t *testing.T) {
		page := newTestPage(t, f.ctx, f.base)
		page.stall.Store(true)
		page.run(connectScript("/connect", ""))
		for page.run("sockets.length") != int64(1) { // It has a key, and is at the second step
			time.Sleep(time.Millisecond)
		}
		assert := testarossa.For(t)
		assert.Equal(int64(1), page.run("timers.size")) // That of the second step alone
		page.run("advance(9_999)")
		page.expectNothing()
		page.stall.Store(false)
		page.run("advance(1)")
		page.expect("disconnected")
		page.expectRetrying("connected")
		assert.Equal(int64(0), page.run("timers.size"))
	})
	t.Run("connection_without_an_address", func(t *testing.T) {
		assert := testarossa.For(t)
		accepted, resume := holdAt(f.svc, checkpointSocketAccepted)
		defer resume()
		page := newTestPage(t, f.ctx, f.base)
		page.run(connectScript("/connect", ""))
		receiveSocketFixture(t, f.ctx, accepted)
		for page.run("sockets[0].readyState") != int64(1) {
			time.Sleep(time.Millisecond)
		}
		page.run("advance(9_999)")
		page.expectNothing()
		assert.Equal("", page.run("client.address"))
		page.run("advance(1)")
		page.expect("disconnected")
		resume()
		page.expectRetrying("connected")
	})
	t.Run("killed_during_the_handshake", func(t *testing.T) {
		assert := testarossa.For(t)
		accepted, resume := holdAt(f.svc, checkpointSocketAccepted)
		page := newTestPage(t, f.ctx, f.base)
		page.run(connectScript("/connect", ""))
		receiveSocketFixture(t, f.ctx, accepted)
		err := f.api.KillSockets(f.ctx, httpingressapi.SocketSelector{"clientKey": page.run("client.key").(string)})
		assert.NoError(err)
		resume()
		page.expect("disconnected")
		page.expectRetrying("connected")
	})
	t.Run("closed_during_the_handshake", func(t *testing.T) {
		assert := testarossa.For(t)
		page := newTestPage(t, f.ctx, f.base)
		page.stall.Store(true)
		page.run(connectScript("/connect", ""))
		for page.run("sockets.length") != int64(1) {
			time.Sleep(time.Millisecond)
		}
		page.run("client.close()")
		assert.Equal(int64(0), page.run("timers.size"))
		page.expectNothing()
	})
	t.Run("conn_args_fail", func(t *testing.T) {
		for thrown, message := range map[string]string{`new Error("oops")`: "oops", `null`: "null", `"odd"`: "odd"} {
			page := newTestPage(t, f.ctx, f.base)
			page.run(connectScript("/connect", "connArgs: () => { throw "+thrown+" },"))
			page.expect("closed undefined connArgs failed: " + message)
			page.run(`dispatch("online")`)
			page.expectNothing()
		}
	})

	// hold has the pages refused until they are allowed, each once the test proceeds
	asked, proceed := make(chan struct{}, 16), make(chan struct{})
	hold := func(code int, isAllowed *atomic.Bool) func() int {
		return func() int {
			if isAllowed.Load() {
				return 0
			}
			asked <- struct{}{}
			<-proceed
			return code
		}
	}
	t.Run("before_the_page_left", func(t *testing.T) {
		var isAllowed atomic.Bool
		page := open(t, hold(403, &isAllowed))
		receiveSocketFixture(t, f.ctx, asked)
		page.run(`dispatch("pagehide")`)
		isAllowed.Store(true)
		page.run(`dispatch("pageshow")`)
		page.expect("disconnected", "connected")
		proceed <- struct{}{} // The answer to the attempt that the page left does not count
		page.settle()
		page.expectNothing()
	})
	t.Run("before_the_page_left_and_after", func(t *testing.T) {
		var isAllowed atomic.Bool
		page := open(t, hold(404, &isAllowed))
		receiveSocketFixture(t, f.ctx, asked)
		page.run(`dispatch("pagehide")`)
		page.run(`dispatch("pageshow")`)
		receiveSocketFixture(t, f.ctx, asked)
		page.expect("disconnected")
		isAllowed.Store(true)
		proceed <- struct{}{}
		proceed <- struct{}{} // Only one of the two counts, so the page tries again
		page.expectRetrying("connected")
	})
}

// The function that accepts a page gets its arguments as any function does.
func TestHTTPIngress_PageArguments(t *testing.T) {
	assert := testarossa.For(t)
	f := newSocketFixture(t, true)
	got := make(chan string, 1)
	err := f.gateway.Subscribe("ConnectArgs", func(w http.ResponseWriter, r *http.Request) error {
		body, err := io.ReadAll(r.Body)
		got <- string(body)
		return errors.New("", http.StatusUnauthorized, err)
	}, sub.At("POST", "/connect-args"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}
	page := newTestPage(t, f.ctx, f.base)
	page.run(`var client = connect("https://socket.fixture/connect-args", { connArgs: {
		text: "a&b=c d", count: 3, tags: ["x", "y"], at: new Date(0), nested: { ok: true }, missing: undefined,
	} })`)
	key := page.run("client.key").(string)
	assert.Equal(`{"text":"a&b=c d","count":3,"tags":["x","y"],"at":"1970-01-01T00:00:00.000Z","nested":{"ok":true},"clientKey":"`+key+`"}`,
		receiveSocketFixture(t, f.ctx, got))
	assert.True(clientKeyPattern.MatchString(key))
}

// The microservice that accepts a page is down as the page is to replace its connection, which goes on working meanwhile.
func TestHTTPIngress_PageOutlastsItsMicroservice(t *testing.T) {
	assert := testarossa.For(t)
	f := newSocketFixture(t, true)
	var missing atomic.Int32 // How many times more there is no microservice
	f.steerConnect(func() int {
		if missing.Add(-1) >= 0 {
			return http.StatusNotFound
		}
		return 0
	})
	page := newTestPage(t, f.ctx, f.base)
	page.run(connectScript("/steered", `functions: { "/ping": () => ({ pong: true }) },`))
	page.expect("connected")
	missing.Store(3)
	old := onlySocket(t, f.svc)
	old.drain()
	for missing.Load() > 0 {
		page.run("advanceToFetch()")
		time.Sleep(time.Millisecond)
	}
	assert.Equal([]string{`200 {"pong":true}`}, f.callPage(f.ctx, "a", "/ping", nil))
	for f.svc.sockets.countByHostname()[chatroomHost] < 2 {
		page.run("advanceToFetch()")
		time.Sleep(time.Millisecond)
	}
	f.endOverlap(old)
	receiveSocketFixture(t, f.ctx, old.done)
	page.expectNothing() // It was not told
}

// A page gives headers for the call that asks for its connection, such as a token that it holds in script.
func TestHTTPIngress_PageHeaders(t *testing.T) {
	f := newSocketFixture(t, true)
	var token atomic.Value
	token.Store("Bearer t1")
	err := f.gateway.Subscribe("ConnectWithToken", func(w http.ResponseWriter, r *http.Request) error {
		if r.Header.Get("Authorization") != token.Load() || r.Header.Get("Content-Type") != "application/json" {
			return errors.New("not signed in", http.StatusUnauthorized)
		}
		return acceptSocket(f.gateway, w, r)
	}, sub.At("POST", "/connect-with-token"), sub.Web())
	if err != nil {
		t.Fatal(err)
	}

	t.Run("object", func(t *testing.T) {
		page := newTestPage(t, f.ctx, f.base)
		page.run(connectScript("/connect-with-token", `connHeaders: { Authorization: "Bearer t1" },`))
		page.expect("connected")
	})

	t.Run("function", func(t *testing.T) {
		page := newTestPage(t, f.ctx, f.base)
		page.run(`let asked = 0`)
		page.run(connectScript("/connect-with-token", `connHeaders: async () => {
			record("asked " + ++asked)
			if (asked === 2) { throw new Error("no token now") }
			return { authorization: "Bearer t" + asked }
		},`))
		page.expect("asked 1", "connected")
		token.Store("Bearer t3")
		for r := range httpingressapi.NewMulticastClient(f.gateway).KillSockets(f.ctx, httpingressapi.SocketSelector{"clientKey": page.run("client.key")}) {
			err := r.Get()
			if err != nil {
				t.Error(err)
			}
		}
		page.expect("disconnected")
		page.run("advance(1_000)")
		page.expect("asked 2") // It fails, and the client tries again
		page.run("advance(2_000)")
		page.expect("asked 3", "connected")
	})

	t.Run("refused", func(t *testing.T) {
		page := newTestPage(t, f.ctx, f.base)
		page.run(connectScript("/connect-with-token", `connHeaders: () => ({ Authorization: "Bearer old" }),`))
		page.expect("closed 401 not signed in")
	})
}

// Two replicas of the ingress handle one event at different moments, while a page moves from one to the other. The page gets the
// event, and once.
func TestHTTPIngress_PageMovesBetweenReplicas(t *testing.T) {
	f, replicas, _ := newReplicasFixture(t)
	// The page is behind a proxy that adds a prefix, and sends it to a replica
	page := newTestPage(t, f.ctx, "https://proxy.example/app")
	var at atomic.Int32
	page.target = func(url string) string {
		scheme, path, ok := strings.Cut(url, "://proxy.example/app/")
		if !ok {
			t.Errorf("the page connected to %s", url)
		}
		return fmt.Sprintf("%s://127.0.0.1:%d/%s", strings.TrimSuffix(scheme, "s"), 22051+at.Load(), path)
	}
	page.run(connectScript("/connect", `functions: { "/ping": () => { record("ping"); return { pong: true } } },`))
	page.expect("connected")
	// move has the page replace its connection to one replica with a connection to the other
	move := func(t *testing.T) (old *socket) {
		t.Helper()
		from := at.Load()
		old = onlySocket(t, replicas[from])
		at.Store(1 - from)
		old.drain()
		f.waitReplaced(old)
		return old
	}
	pong := []string{`200 {"pong":true}`}

	t.Run("the_new_one_is_late", func(t *testing.T) {
		assert := testarossa.For(t)
		reached, resume := holdAt(replicas[1-at.Load()], checkpointSocketEvent) // Before it looks for the clients of the event
		replies := f.startCallPage(f.ctx, "a", "/ping")
		receiveSocketFixture(t, f.ctx, reached)
		page.expect("ping") // On the old connection, before the page moves
		old := move(t)
		resume()
		assert.Equal(pong, receiveSocketFixture(t, f.ctx, replies))
		f.endOverlap(old)
		receiveSocketFixture(t, f.ctx, old.done)
		page.expectNothing()
	})

	t.Run("the_old_one_is_late", func(t *testing.T) {
		assert := testarossa.For(t)
		reached, resume := holdAt(replicas[at.Load()], checkpointSocketEvent)
		replies := f.startCallPage(f.ctx, "a", "/ping")
		receiveSocketFixture(t, f.ctx, reached)
		old := move(t)
		page.expectNothing()
		resume()
		page.expect("ping")
		assert.Equal(pong, receiveSocketFixture(t, f.ctx, replies))
		f.endOverlap(old)
		receiveSocketFixture(t, f.ctx, old.done)
		page.expectNothing()
	})

	t.Run("a_repeat_after_the_next_go_away", func(t *testing.T) {
		assert := testarossa.For(t)
		call := func(s *socket) (opCode string) {
			t.Helper()
			res, err := s.request(f.ctx, "repeated", "POST", "/ping", http.Header{}, []byte("{}"))
			if !assert.NoError(err) {
				t.FailNow()
			}
			return frame.Of(res).OpCode()
		}
		old := onlySocket(t, replicas[at.Load()])
		assert.NotEqual(frame.OpCodeNop, call(old))
		page.expect("ping")
		move(t)
		f.endOverlap(old)
		receiveSocketFixture(t, f.ctx, old.done)
		current := onlySocket(t, replicas[at.Load()])
		move(t)
		assert.Equal(frame.OpCodeNop, call(current))
		page.expectNothing()
	})
}
