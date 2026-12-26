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
	for {
		found, err := f.findWebSockets(httpingressapi.SocketSelector{name: value})
		if err != nil {
			f.t.Fatal(err)
		}
		if len(found) == count {
			return
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-f.ctx.Done():
			f.t.Fatalf("%s %s has %d connections, want %d", name, value, len(found), count)
		}
	}
}

// onlySocket returns the one connection that a replica of the ingress has.
func onlySocket(t *testing.T, svc *Service) *socket {
	t.Helper()
	all := svc.sockets.Load().all()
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
			"/odd": () => { throw Object.assign(new Error("odd"), { statusCode: 409 }) },
			"/list": () => [1, 2],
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
	} {
		t.Run(tc.path[1:], func(t *testing.T) {
			assert := testarossa.For(t)
			assert.Equal([]string{tc.want}, f.callPage(f.ctx, "a", tc.path, nil))
		})
	}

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
		assert.Equal(old.host, page.run("client.address"))
		old.terminate("dropped by the test")
		page.expect("disconnected")
		assert.Equal("", page.run("client.address"))
		page.expectRetrying("connected")
		assert.Equal(onlySocket(t, f.svc).host, page.run("client.address"))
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

	t.Run("closed_by_the_server", func(t *testing.T) {
		assert := testarossa.For(t)
		err := f.api.CloseSockets(f.ctx, httpingressapi.SocketSelector{"hostname": chatroomHost})
		assert.NoError(err)
		page.expect("closed undefined closed by the server")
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
		for _, s = range f.svc.sockets.Load().all() {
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
	// ends waits until the old connection closed, and checks that the page goes on with the other
	ends := func(t *testing.T, old *socket) {
		t.Helper()
		assert := testarossa.For(t)
		f.endOverlap(old)
		receiveSocketFixture(t, f.ctx, old.done)
		assert.Equal(onlySocket(t, f.svc).host, page.run("client.address"))
		assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil))
		page.expectNothing()
	}

	t.Run("misses_nothing", func(t *testing.T) {
		assert := testarossa.For(t)
		held := f.startCallPage(f.ctx, "a", "/hold")
		page.expect("held")
		old := replace(t)
		assert.Equal(newest(old).host, page.run("client.address"))
		assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil)) // It gets the call on both, and answers once
		f.endOverlap(old)
		assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil))
		_, err := f.svc.socketPeer(old.id)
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
		id, _ := socketOfHost(page.run("client.address").(string))
		old, err := f.svc.socketPeer(id)
		if err != nil {
			t.Fatal(err)
		}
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

	t.Run("closes_as_it_hears_of_its_labels", func(t *testing.T) {
		page := newTestPage(t, f.ctx, f.base)
		page.run(`
			const client = connect("https://socket.fixture/connect", {
				onConnected: ({ address }) => { record("connected"); return joinTab("other", address) },
				onDisconnected: () => record("disconnected"),
				onLabelsChanged: (old, now) => { record("labels"); if (globalThis.isClosing) client.close() },
			})`)
		page.expect("connected", "labels")
		page.settle()
		id, _ := socketOfHost(page.run("client.address").(string))
		old, err := f.svc.socketPeer(id)
		if err != nil {
			t.Fatal(err)
		}
		accepted := f.svc.seams.Waiter(checkpointSocketAccepted)
		f.svc.seams.Break(checkpointSocketAccepted)
		old.drain()
		receiveSocketFixture(t, f.ctx, accepted)
		old.terminate("dropped by the test")
		page.expect("disconnected")
		page.run("isClosing = true")
		f.svc.seams.Resume(checkpointSocketAccepted)
		page.expect("labels") // The new connection has them
		f.waitListed("other", 0)
		page.settle()
		page.expectNothing()
	})

	t.Run("told_to_leave_while_the_old_one_is_open", func(t *testing.T) {
		assert := testarossa.For(t)
		old := replace(t)
		second := newest(old)
		received := page.received.Load()
		second.drain()
		for page.received.Load() == received {
			time.Sleep(time.Millisecond)
		}
		page.settle()
		assert.Equal(int64(2), page.run("sockets.filter((ws) => ws.readyState < 2).length")) // It has no third one
		f.endOverlap(old)
		f.waitReplaced(second)
		ends(t, second)
	})

	t.Run("the_old_one_drops_before", func(t *testing.T) {
		assert := testarossa.For(t)
		accepted := f.svc.seams.Waiter(checkpointSocketAccepted)
		f.svc.seams.Break(checkpointSocketAccepted)
		old := onlySocket(t, f.svc)
		old.drain()
		receiveSocketFixture(t, f.ctx, accepted)
		assert.Equal(old.host, page.run("client.address")) // The new one is not open yet
		old.terminate("dropped by the test")
		page.expect("disconnected")
		assert.Equal("", page.run("client.address"))
		f.svc.seams.Resume(checkpointSocketAccepted)
		page.expect("connected")
		f.waitListed("a", 1)
	})

	t.Run("the_old_one_drops_after", func(t *testing.T) {
		old := replace(t)
		old.terminate("dropped by the test")
		ends(t, old)
	})

	t.Run("the_server_closes_the_old_one", func(t *testing.T) {
		assert := testarossa.For(t)
		old := replace(t)
		page.run(`joinTab("b").then(() => record("moved"))`)
		page.expect("moved")
		err := f.api.CloseSockets(f.ctx, httpingressapi.SocketSelector{"tab": "a"}) // Which the page has left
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
		assert.Equal(old.host, page.run("client.address"))
		assert.Equal(pong, f.callPage(f.ctx, "a", "/ping", nil))
		page.run("advanceToFetch()")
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
		assert.Equal(onlySocket(t, f.svc).host, page.run("client.address"))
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
		{[]int{404, 404}, []string{"disconnected", "closed 404 not now"}},
		{[]int{404, 503, 404}, []string{"disconnected", "connected"}},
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
		page.expect("closed undefined no socketKey from " + f.base + "/socket.fixture/echo")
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
		for _, socketKey := range []string{`"a#b"`, `""`, `null`, `5`, `{"toString":null}`, `"\ud800"`} {
			answer.Store(`{"socketKey":` + socketKey + `}`)
			page := newTestPage(t, f.ctx, f.base)
			page.run(connectScript("/malformed", ""))
			page.expect("closed undefined no socketKey from " + f.base + "/socket.fixture/malformed")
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
		accepted := f.svc.seams.Waiter(checkpointSocketAccepted)
		f.svc.seams.Break(checkpointSocketAccepted)
		defer f.svc.seams.Resume(checkpointSocketAccepted)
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
		f.svc.seams.Resume(checkpointSocketAccepted)
		page.expectRetrying("connected")
	})
	t.Run("closed_by_the_server_during_the_handshake", func(t *testing.T) {
		assert := testarossa.For(t)
		accepted := f.svc.seams.Waiter(checkpointSocketAccepted)
		f.svc.seams.Break(checkpointSocketAccepted)
		page := newTestPage(t, f.ctx, f.base)
		page.run(connectScript("/connect", ""))
		receiveSocketFixture(t, f.ctx, accepted)
		err := f.api.CloseSockets(f.ctx, httpingressapi.SocketSelector{"clientKey": page.run("client.key").(string)})
		assert.NoError(err)
		f.svc.seams.Resume(checkpointSocketAccepted)
		page.expect("closed undefined closed by the server")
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
	assert.True(validClientKey(key))
}

// The ingress tells a page of its public labels, and the page of its code those of the connection in use.
func TestHTTPIngress_PageLabels(t *testing.T) {
	f := newSocketFixture(t, true)
	page := newTestPage(t, f.ctx, f.base)
	page.run(connectScript("/connect", `
		functions: { "/ping": () => record("ping") },
		onLabelsChanged: (old, now) => record(JSON.stringify(old) + " to " + JSON.stringify(now)),`))
	page.expectAll(`{} to {"tab":"a"}`, "connected")
	client := httpingressapi.SocketSelector{"clientKey": page.run("client.key").(string)}
	// ping calls the page, which got what was sent to it before by the time that it replies
	ping := func(t *testing.T) {
		t.Helper()
		for r := range f.gateway.Publish(f.ctx, pub.POST("https://"+chatroomHost+":435/ping"),
			httpingressapi.Select("clientKey", client.Values("clientKey"))) {
			_, err := r.Get()
			testarossa.For(t).NoError(err)
		}
		page.expect("ping")
		page.expectNothing()
	}
	join := func(tab string) { page.run(`joinTab("` + tab + `").then(() => record("joined"))`) }
	// hold has the page hold its next connection, once it is labeled, until the page calls open
	hold := func() {
		page.run(`
			var doJoinTab = joinTab
			joinTab = async (tab, address) => {
				joinTab = doJoinTab
				await joinTab(tab, address)
				record("asked")
				await new Promise((resolve) => { globalThis.open = resolve })
			}`)
	}

	t.Run("changed_by_the_page", func(t *testing.T) {
		join("b")
		page.expectAll("joined", `{"tab":"a"} to {"tab":"b"}`)
		join("b") // Nothing changes
		page.expect("joined")
		ping(t)
	})

	t.Run("changed_by_the_backend", func(t *testing.T) {
		assert := testarossa.For(t)
		err := f.api.SetSocketLabels(f.ctx, client, httpingressapi.SocketLabels{"tab!": []string{"c", "d"}, "seat!": 5, "plan": "free"})
		assert.NoError(err)
		page.expect(`{"tab":"b"} to {"seat":"5","tab":["c","d"]}`) // At once
		err = f.api.AddSocketLabels(f.ctx, client, httpingressapi.SocketLabels{"tab!": "c", "plan": "pro"})
		assert.NoError(err)
		ping(t) // No public label changed
		err = f.api.RemoveSocketLabels(f.ctx, client, httpingressapi.SocketLabels{"tab!": []string{"c", "d"}, "plan": "free"})
		assert.NoError(err)
		page.expect(`{"seat":"5","tab":["c","d"]} to {"seat":"5"}`)
		err = f.api.RemoveSocketLabels(f.ctx, client, httpingressapi.SocketLabels{"seat!": 5})
		assert.NoError(err)
		page.expect(`{"seat":"5"} to {}`)
		ping(t)
	})

	t.Run("in_chunks", func(t *testing.T) {
		assert := testarossa.For(t)
		long := strings.Repeat("x", 3*socketChunkBytes)
		s := onlySocket(t, f.svc)
		reached := f.svc.seams.Waiter(checkpointSocketChunk)
		f.svc.seams.Break(checkpointSocketChunk)
		err := f.api.SetSocketLabels(f.ctx, client, httpingressapi.SocketLabels{"tab!": long})
		assert.NoError(err)
		receiveSocketFixture(t, f.ctx, reached)
		err = f.api.SetSocketLabels(f.ctx, client, httpingressapi.SocketLabels{"tab!": "short"}) // While the first is being written
		assert.NoError(err)
		f.svc.seams.Resume(checkpointSocketChunk)
		page.expect(`{} to {"tab":"`+long+`"}`, `{"tab":"`+long+`"} to {"tab":"short"}`)
		assert.True(s == onlySocket(t, f.svc))
	})

	label := func(t *testing.T, s *socket, tab string) {
		t.Helper()
		_, err := f.svc.sockets.Load().label(s.id, "", map[string][]string{"tab!": {tab}})
		testarossa.For(t).NoError(err)
	}

	t.Run("of_the_new_connection", func(t *testing.T) {
		assert := testarossa.For(t)
		join("b")
		page.expectAll(`{"tab":"short"} to {"tab":"b"}`, "joined")
		old := onlySocket(t, f.svc)
		old.drain()
		f.waitReplaced(old)
		ping(t) // The page does not hear of the same labels again
		label(t, old, "d")
		ping(t) // Nor of the old one
		for _, s := range f.svc.sockets.Load().all() {
			if s != old {
				label(t, s, "e")
			}
		}
		for r := range f.gateway.Publish(f.ctx, pub.POST("https://"+chatroomHost+":435/ping"), httpingressapi.Select("tab!", "e")) {
			_, err := r.Get()
			assert.NoError(err)
		}
		page.expect(`{"tab":"b"} to {"tab":"e"}`, "ping") // Ahead of the events that the label brings
		f.endOverlap(old)
		receiveSocketFixture(t, f.ctx, old.done)
		ping(t)
	})

	t.Run("changed_before_the_new_one_opens", func(t *testing.T) {
		accepted := f.svc.seams.Waiter(checkpointSocketAccepted)
		f.svc.seams.Break(checkpointSocketAccepted)
		old := onlySocket(t, f.svc)
		old.drain()
		receiveSocketFixture(t, f.ctx, accepted)
		join("b") // The new one gets it too
		page.expectAll(`{"tab":"e"} to {"tab":"b"}`, "joined")
		f.svc.seams.Resume(checkpointSocketAccepted)
		f.endOverlap(old)
		receiveSocketFixture(t, f.ctx, old.done)
		ping(t)
	})

	t.Run("changed_after_the_new_one_opened", func(t *testing.T) {
		old := onlySocket(t, f.svc)
		old.drain()
		f.waitReplaced(old)
		page.run(`joinTab("c", "` + old.host + `").then(() => record("joined"))`) // A call from just before
		page.expectAll(`{"tab":"b"} to {"tab":"c"}`, "joined")
		f.endOverlap(old)
		receiveSocketFixture(t, f.ctx, old.done)
		join("b")
		page.expectAll(`{"tab":"c"} to {"tab":"b"}`, "joined")
	})

	t.Run("labeled_before_the_page_hears_of_the_connection", func(t *testing.T) {
		accepted := f.svc.seams.Waiter(checkpointSocketAccepted)
		f.svc.seams.Break(checkpointSocketAccepted)
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("disconnected")
		page.run("advanceToFetch()")
		receiveSocketFixture(t, f.ctx, accepted)
		page.run(`tab = "z"`)
		label(t, onlySocket(t, f.svc), "z")
		f.svc.seams.Resume(checkpointSocketAccepted)
		page.expect(`{} to {"tab":"z"}`, "connected") // It asks for the same
		ping(t)
	})

	t.Run("after_a_drop", func(t *testing.T) {
		page.run(`tab = "b"`)
		hold()
		onlySocket(t, f.svc).terminate("dropped by the test")
		page.expect("disconnected")
		page.run("advanceToFetch()")
		page.expectAll(`{} to {"tab":"b"}`, "asked") // Before it is connected, since events come already
		page.run("open()")
		page.expect("connected")
		ping(t)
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
	// hold has a replica hold an event before it looks for the clients of the event
	hold := func(t *testing.T, replica *Service) (reached <-chan struct{}, resume func()) {
		t.Helper()
		reached = replica.seams.Waiter(checkpointSocketEvent)
		replica.seams.Break(checkpointSocketEvent)
		return reached, func() { replica.seams.Resume(checkpointSocketEvent) }
	}
	pong := []string{`200 {"pong":true}`}

	t.Run("the_new_one_is_late", func(t *testing.T) {
		assert := testarossa.For(t)
		reached, resume := hold(t, replicas[1-at.Load()])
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
		reached, resume := hold(t, replicas[at.Load()])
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
