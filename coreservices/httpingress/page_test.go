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
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/dop251/goja"
	"github.com/microbus-io/errors"
)

// testPage is a page that runs resources/client.js in a JavaScript engine, over real connections. The engine has the
// language alone, so the parts of a browser that the client uses are written here.
type testPage struct {
	t        *testing.T
	ctx      context.Context
	vm       *goja.Runtime
	jobs     chan func()             // All JavaScript runs on one goroutine, as in a browser
	events   chan string             // What the page passed to its function record
	target   func(url string) string // Where a WebSocket or a fetch goes to
	stall    atomic.Bool             // Whether a handshake gets no answer
	sent     atomic.Int32            // How many messages the page sent
	received atomic.Int32            // How many it got
}

const pageCookie = "page=1" // The browser's, of the ingress

// The clock stands still until a test moves it, so that no test depends on how long anything takes.
const pageShims = `
let now = 0, lastTimer = 0, fetching = 0
const sockets = []
const isBusy = () => fetching > 0 || sockets.some((ws) => ws.readyState === 0)
const timers = new Map()
const performance = { now: () => now }
const setTimeout = (run, ms) => { timers.set(++lastTimer, { run, at: now + (Math.max(ms, 0) || 0) }); return lastTimer }
const clearTimeout = (id) => { timers.delete(id) }
const advance = (ms) => {
	const end = now + ms
	for (;;) {
		const [next] = [...timers].filter(([, timer]) => timer.at <= end).sort(([, a], [, b]) => a.at - b.at)
		if (!next) break
		timers.delete(next[0])
		now = Math.max(now, next[1].at)
		next[1].run()
	}
	now = end
}
var advanceBy = advance // Which Go can get
const holdUp = (ms) => { now += ms } // No timer fires while a script holds up the page
const advanceToFetch = () => {
	while (!isBusy() && timers.size) {
		advance(Math.min(...[...timers.values()].map(({ at }) => at)) - now)
	}
}
const fetch = async (url, options) => {
	fetching++
	try {
		return await doFetch(url, options)
	} finally {
		fetching--
	}
}
class AbortSignal {
	aborted = false
	#listeners = []
	addEventListener(_, listener) { this.#listeners.push(listener) }
	removeEventListener(_, listener) { this.#listeners = this.#listeners.filter((other) => other !== listener) }
	abort() { this.aborted = true; this.#listeners.splice(0).forEach((listener) => listener()) }
}
class AbortController {
	signal = new AbortSignal()
	abort() { this.signal.abort() }
}
class TextEncoder { encode(text) { return new Uint8Array(utf8Encode(text)) } }
class TextDecoder { decode(bytes) { return utf8Decode(bytes.slice().buffer) } }
class WebSocket {
	readyState = 0
	#conn
	constructor(url, protocol) {
		sockets.push(this)
		if (url.includes("#")) throw new SyntaxError("a WebSocket URL has no fragment")
		this.#conn = dialWebSocket(this, url, protocol)
	}
	send(bytes) { this.#conn.send(bytes.slice().buffer) }
	close(code) { if (this.readyState < 2) { this.readyState = 2; this.#conn.close(code) } }
}
const crypto = { getRandomValues: (bytes) => bytes.map(randomByte) }
const console = { error: (err) => log("" + err), warn: (text) => log(text) }
globalThis.joinTab = async (tab, address = client.address) => { // As an application has a page ask for its labels
	const res = await fetch(ingress + "socket.fixture/join", {
		method: "POST",
		headers: { "Content-Type": "application/json" },
		body: JSON.stringify({ address, tab }),
		credentials: "include",
		redirect: "manual",
		signal: new AbortController().signal,
	})
	if (!res.ok) throw new Error("join: " + res.status)
}
globalThis.document = { visibilityState: "visible" }
globalThis.navigator = { onLine: true }
const listeners = {}
globalThis.addEventListener = (type, listener) => { (listeners[type] ??= new Set()).add(listener) }
globalThis.removeEventListener = (type, listener) => { listeners[type]?.delete(listener) }
const dispatch = (type) => [...listeners[type] ?? []].forEach((listener) => listener({ type }))
`

// newTestPage opens a page that imported the client from the ingress at the base URL.
func newTestPage(t *testing.T, ctx context.Context, base string) *testPage {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	page := &testPage{
		t:      t,
		ctx:    ctx,
		vm:     goja.New(),
		jobs:   make(chan func(), 1024),
		events: make(chan string, 1024),
		target: func(url string) string { return url },
	}
	for name, value := range map[string]any{
		"randomByte":    func() int { return rand.IntN(256) },
		"log":           func(text string) { t.Log("console:", text) },
		"utf8Encode":    func(text string) goja.ArrayBuffer { return page.vm.NewArrayBuffer([]byte(text)) },
		"utf8Decode":    func(b goja.ArrayBuffer) string { return string(b.Bytes()) },
		"dialWebSocket": page.dialWebSocket,
		"doFetch":       page.fetch,
		"record":        func(event string) { page.events <- event },
	} {
		err := page.vm.Set(name, value)
		if err != nil {
			t.Fatal(err)
		}
	}
	source, err := os.ReadFile("resources/client.js")
	if err != nil {
		t.Fatal(err)
	}
	// The engine runs scripts and not modules
	client := strings.ReplaceAll(string(source), "\nexport ", "\n")
	client = strings.ReplaceAll(client, "import.meta.url", `"`+base+`/sockets/client.js"`)
	closed := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-closed
	})
	go func() {
		defer close(closed)
		for {
			select {
			case job := <-page.jobs:
				job()
			case <-ctx.Done():
				return
			}
		}
	}()
	page.run(pageShims)
	page.run(client)
	return page
}

// call calls a function of the page, on the goroutine that runs its JavaScript.
func (page *testPage) call(f goja.Callable, args ...goja.Value) {
	_, err := f(goja.Undefined(), args...)
	if err != nil {
		page.t.Errorf("error in the page: %v", err)
	}
}

// run runs a script in the page, and returns its value.
func (page *testPage) run(script string) (value any) {
	page.t.Helper()
	done := make(chan error, 1)
	page.jobs <- func() {
		v, err := page.vm.RunString(script)
		if err == nil {
			value = v.Export()
		}
		done <- err
	}
	select {
	case err := <-done:
		if err != nil {
			page.t.Fatal(err)
		}
	case <-page.ctx.Done():
		page.t.Fatal(page.ctx.Err())
	}
	return value
}

// expect waits for the next events that the page records, in order.
func (page *testPage) expect(events ...string) {
	page.t.Helper()
	for _, want := range events {
		got := receiveSocketFixture(page.t, page.ctx, page.events)
		if got != want {
			page.t.Fatalf("the page recorded %q, want %q", got, want)
		}
	}
}

// expectRetrying waits for the next events that the page records, and moves its clock past each wait before it tries again.
func (page *testPage) expectRetrying(events ...string) {
	page.t.Helper()
	for _, want := range events {
		for got := ""; got == ""; {
			select {
			case got = <-page.events:
				if got != want {
					page.t.Fatalf("the page recorded %q, want %q", got, want)
				}
			case <-page.ctx.Done():
				page.t.Fatal(page.ctx.Err())
			case <-time.After(5 * time.Millisecond):
				page.run("advanceToFetch()")
			}
		}
	}
}

// settle waits until the page awaits no response, and is done with those it got.
func (page *testPage) settle() {
	page.t.Helper()
	page.settleBut(0)
}

// settleBut waits until the page awaits the given number of responses, and is done with those it got.
func (page *testPage) settleBut(count int64) {
	page.t.Helper()
	for page.run("fetching") != count {
		time.Sleep(5 * time.Millisecond)
	}
	page.run("0")
}

// expectNothing checks that the page recorded no more events.
func (page *testPage) expectNothing() {
	page.t.Helper()
	select {
	case got := <-page.events:
		page.t.Fatalf("the page recorded %q", got)
	default:
	}
}

// dialWebSocket connects a WebSocket of the page, and returns the functions that send on it and close it.
func (page *testPage) dialWebSocket(ws *goja.Object, url string, protocol string) map[string]any {
	ctx, cancel := context.WithCancel(page.ctx)
	var conn *websocket.Conn // Set on the goroutine of the page
	fire := func(handler string, readyState int, event map[string]any) {
		page.jobs <- func() {
			_ = ws.Set("readyState", readyState)
			data, ok := event["data"].([]byte)
			if ok {
				page.received.Add(1)
				event["data"] = page.vm.NewArrayBuffer(data)
			}
			f, ok := goja.AssertFunction(ws.Get(handler))
			if ok {
				page.call(f, page.vm.ToValue(event))
			}
			advance, _ := goja.AssertFunction(page.vm.Get("advanceBy")) // A timer that is due fires before the next message
			page.call(advance, page.vm.ToValue(0))
		}
	}
	go func() {
		if page.stall.Load() {
			return
		}
		c, _, err := websocket.Dial(ctx, page.target(url), &websocket.DialOptions{Subprotocols: []string{protocol}})
		if err != nil {
			fire("onclose", 3, map[string]any{"code": 1006})
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(socketChunkBytes + socketHeaderLimit)
		page.jobs <- func() { conn = c }
		fire("onopen", 1, nil)
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				code := int(websocket.CloseStatus(err))
				if code < 0 {
					code = 1006
				}
				fire("onclose", 3, map[string]any{"code": code})
				return
			}
			fire("onmessage", 1, map[string]any{"data": data})
		}
	}()
	return map[string]any{
		"send": func(data goja.ArrayBuffer) {
			page.sent.Add(1)
			_ = conn.Write(ctx, websocket.MessageBinary, data.Bytes())
		},
		"close": func(code int) {
			if conn == nil {
				cancel()
				return
			}
			go conn.Close(websocket.StatusCode(code), "")
		},
	}
}

// fetch makes a request of the page.
func (page *testPage) fetch(url string, options *goja.Object) *goja.Promise {
	promise, resolve, reject := page.vm.NewPromise()
	ctx, cancel := context.WithCancel(page.ctx)
	option := func(name string) string {
		value := options.Get(name)
		if value == nil || goja.IsUndefined(value) {
			return ""
		}
		return value.String()
	}
	signal, ok := options.Get("signal").(*goja.Object)
	if ok {
		onAbort, _ := goja.AssertFunction(signal.Get("addEventListener"))
		_, err := onAbort(signal, page.vm.ToValue("abort"), page.vm.ToValue(func() {
			cancel()
			_ = reject(page.vm.NewGoError(context.Canceled)) // At once, as in a browser, and not when the request returns
		}))
		if err != nil {
			page.t.Error(err)
		}
	}
	method, reqBody := option("method"), option("body")
	header := http.Header{}
	headers, ok := options.Get("headers").(*goja.Object)
	if ok {
		for _, name := range headers.Keys() {
			header.Set(name, headers.Get(name).String())
		}
	}
	withCookie := option("credentials") == "include"
	isManual := option("redirect") == "manual"
	client := http.Client{}
	if isManual {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	go func() {
		defer cancel()
		var body []byte
		req, err := http.NewRequestWithContext(ctx, method, page.target(url), strings.NewReader(reqBody))
		var res *http.Response
		if err == nil {
			req.Header = header
			if withCookie {
				req.Header.Set("Cookie", pageCookie)
			}
			res, err = client.Do(req)
		}
		if err == nil {
			body, err = io.ReadAll(res.Body)
			res.Body.Close()
		}
		page.jobs <- func() {
			if err != nil {
				_ = reject(page.vm.NewGoError(errors.Trace(err)))
				return
			}
			if isManual && res.StatusCode >= 300 && res.StatusCode <= 399 {
				_ = resolve(map[string]any{"type": "opaqueredirect", "status": 0})
				return
			}
			_ = resolve(map[string]any{
				"ok":         res.StatusCode >= 200 && res.StatusCode <= 299,
				"status":     res.StatusCode,
				"statusText": http.StatusText(res.StatusCode),
				"json": func() *goja.Promise {
					beforeBody, ok := goja.AssertFunction(page.vm.Get("beforeBody")) // Set by a test
					if ok {
						page.call(beforeBody)
					}
					parsed, resolve, reject := page.vm.NewPromise()
					// Parsed as a browser parses it, which takes what Go refuses, such as a lone surrogate
					parse, _ := goja.AssertFunction(page.vm.Get("JSON").ToObject(page.vm).Get("parse"))
					value, err := parse(goja.Undefined(), page.vm.ToValue(string(body)))
					if err != nil {
						_ = reject(page.vm.NewGoError(err))
					} else {
						_ = resolve(value)
					}
					return parsed
				},
			})
		}
	}()
	return promise
}
