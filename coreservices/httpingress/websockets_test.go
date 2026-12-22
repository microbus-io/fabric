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
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

// onMessage returns the options of a request that a generated client makes to an endpoint that remote clients serve.
func onMessage(text string, more ...pub.Option) []pub.Option {
	const host, route = "chatroom.example", ":435/rooms/{room}/on-message"
	return []pub.Option{
		pub.Method("ANY"),
		pub.URL(httpx.JoinHostAndPath(host, route)),
		pub.QueryArg("room", "a b"),
		pub.Body(map[string]string{"text": text}),
		pub.Options(more...),
		pub.Confine("ANY", host, route),
	}
}

// replyText returns the body of a reply, or the message of its error.
func replyText(res *http.Response, err error) string {
	if err != nil {
		return err.Error()
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err.Error()
	}
	return string(body)
}

// publishAll publishes to the WebSocket clients and returns their replies in alphabetical order.
func publishAll(ctx context.Context, ws service.Publisher, options []pub.Option) []string {
	replies := []string{}
	for r := range ws.Publish(ctx, options...) {
		replies = append(replies, replyText(r.Get()))
	}
	slices.Sort(replies)
	return replies
}

func TestHTTPIngress_WebSockets(t *testing.T) {
	f := newSocketFixture(t, true)
	names := []string{"one", "two", "three"}
	conns := map[string]*websocket.Conn{}
	for _, name := range names {
		conn, host, id := f.dial()
		conns[name] = conn
		err := f.api.ForHost(host).WSUpdateLabels(f.ctx, id, map[string][]string{"name": {name}, "team": {"red"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	// reply reads the request that a client got, checks it, and replies to it
	reply := func(t *testing.T, name string) {
		t.Helper()
		m := f.read(conns[name])
		if m.method != "POST" || m.path != "/rooms/a%20b/on-message" || string(m.body) != `{"text":"hi"}` ||
			m.h.Get("Content-Type") != "application/json" {
			t.Fatalf("request to %s: %+v", name, m)
		}
		f.write(conns[name], "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte(name))
	}

	t.Run("multicast", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, tc := range []struct {
			labels   []any
			expected []string
		}{
			{[]any{"team", "red"}, []string{"one", "three", "two"}},
			{[]any{"name", "one", "name", "two"}, []string{"one", "two"}},
			{[]any{"name", "one", "name", "two", "team", "red"}, []string{"one", "two"}},
			{[]any{"name", "one", "team", "blue"}, []string{}},
		} {
			// The requests are sent before the replies are iterated
			responses := httpingressapi.WebSockets(f.gateway, tc.labels...).Publish(f.ctx, onMessage("hi")...)
			for _, name := range tc.expected {
				reply(t, name)
			}
			replies := []string{}
			for r := range responses {
				replies = append(replies, replyText(r.Get()))
			}
			slices.Sort(replies)
			assert.Equal(tc.expected, replies)
		}
	})

	t.Run("error_and_silence", func(t *testing.T) {
		assert := testarossa.For(t)
		ws := httpingressapi.WebSockets(f.gateway, "team", "red")
		responses := ws.Publish(f.ctx, onMessage("hi", pub.Timeout(time.Second))...)
		reply(t, "one")
		m := f.read(conns["two"])
		f.write(conns["two"], "HTTP/1.1 500 Internal Server Error", m.h.Get(frame.HeaderMsgId),
			http.Header{frame.HeaderOpCode: []string{frame.OpCodeError}}, []byte(`{"err":{"error":"muted","statusCode":403}}`))
		f.read(conns["three"]) // Does not answer
		codes := map[int]int{}
		for r := range responses {
			res, err := r.Get()
			if err == nil {
				codes[res.StatusCode]++
			} else {
				codes[errors.StatusCode(err)]++
			}
		}
		assert.Equal(map[int]int{200: 1, 403: 1, 408: 1}, codes)
	})

	t.Run("path_arguments_are_filled_once", func(t *testing.T) {
		assert := testarossa.For(t)
		ws := httpingressapi.WebSockets(f.gateway, "name", "one")
		for room, path := range map[string]string{
			"a/b":     "/rooms/a%2Fb/enter?x=1",
			"..":      "/rooms/../enter?x=1", // Would be another endpoint of the client if it were resolved
			"{x}":     "/rooms/%7Bx%7D/enter?x=1",
			"%7Bx%7D": "/rooms/%257Bx%257D/enter?x=1",
		} {
			responses := ws.Publish(f.ctx, pub.GET("https://any.host:435/rooms/{room}/enter?x=1"), pub.QueryArg("room", room))
			m := f.read(conns["one"])
			assert.Equal(path, m.path)
			assert.Equal("GET", m.method)
			f.write(conns["one"], "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, nil)
			for r := range responses {
				_, err := r.Get()
				assert.NoError(err)
			}
		}
	})

	t.Run("only_port_435", func(t *testing.T) {
		assert := testarossa.For(t)
		ws := httpingressapi.WebSockets(f.gateway, "name", "one")
		// An endpoint that the microservice serves itself, such as on :443, is refused before anything is sent
		ctx, cancel := context.WithTimeout(f.ctx, time.Second)
		defer cancel()
		for _, u := range []string{"https://any.host/x", "https://any.host:443/x", "https://any.host:444/x"} {
			_, err := ws.Request(ctx, pub.POST(u))
			if assert.Error(err, u) {
				assert.Contains(err.Error(), "port 435", u)
			}
			for r := range ws.Publish(ctx, pub.POST(u)) {
				_, err := r.Get()
				if assert.Error(err, u) {
					assert.Contains(err.Error(), "port 435", u)
				}
			}
		}
	})

	t.Run("unicast", func(t *testing.T) {
		assert := testarossa.For(t)
		served := map[string]*atomic.Int32{}
		for _, name := range []string{"one", "two"} {
			count := &atomic.Int32{}
			served[name] = count
			go func() {
				for {
					_, wire, err := conns[name].Read(f.ctx)
					if err != nil {
						return
					}
					m, err := parseFixtureFrame(wire)
					if err != nil {
						return
					}
					count.Add(1)
					f.write(conns[name], "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte(name))
				}
			}()
		}
		ws := httpingressapi.WebSockets(f.gateway, "name", "one", "name", "two")
		for range 40 {
			res, err := ws.Request(f.ctx, onMessage("hi")...)
			assert.NoError(err)
			assert.Contains([]string{"one", "two"}, replyText(res, err))
		}
		// Each request goes to one of them, and both get some
		one, two := int(served["one"].Load()), int(served["two"].Load())
		assert.Equal(40, one+two)
		assert.True(one > 0 && two > 0, "one got %d, two got %d", one, two)
		// A unicast through Publish yields one reply
		assert.Len(publishAll(f.ctx, ws, onMessage("hi", pub.Unicast())), 1)
	})
}

// TestHTTPIngress_WebSocketsGone checks what becomes of a request to connections that are found and then gone, with stand-ins for
// the remote clients.
func TestHTTPIngress_WebSocketsGone(t *testing.T) {
	t.Parallel()

	var hosts []string
	var severed atomic.Int32
	ingress := NewMock()
	ingress.MockWSFind(func(ctx context.Context, selector map[string][]string) (connections []httpingressapi.WSConn, err error) {
		for _, host := range hosts {
			connections = append(connections, httpingressapi.WSConn{Host: "ext-a." + host})
		}
		return connections, nil
	})
	failing := NewMock() // Another replica of the ingress
	isFailing := false
	failing.MockWSFind(func(ctx context.Context, selector map[string][]string) (connections []httpingressapi.WSConn, err error) {
		if isFailing {
			return nil, errors.New("cannot look", http.StatusInternalServerError)
		}
		return nil, nil
	})
	remote := func(host string, handler func(w http.ResponseWriter, r *http.Request) error) *connector.Connector {
		return connector.New(host).Init(func(c *connector.Connector) (err error) {
			return c.Subscribe("OnMessage", handler, sub.At("POST", ":435/rooms/{room}/on-message"), sub.Web())
		})
	}
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(
		ingress, failing, tester,
		remote("live.client", func(w http.ResponseWriter, r *http.Request) error {
			fmt.Fprint(w, "live")
			return nil
		}),
		remote("gone.client", func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("gone", http.StatusGone, "[websocket_gone]")
		}),
		remote("severed.client", func(w http.ResponseWriter, r *http.Request) error {
			severed.Add(1)
			return errors.New("cut off", http.StatusGone, "[severed]")
		}),
	)
	app.RunInTest(t)
	ws := httpingressapi.WebSockets(tester, "room", "lobby")

	t.Run("another_is_tried", func(t *testing.T) {
		assert := testarossa.For(t)
		hosts = []string{"gone.client", "nobody.client", "live.client", "gone.client", "nobody.client"}
		for range 10 { // In a random order each time
			assert.Equal("live", replyText(ws.Request(t.Context(), onMessage("hi")...)))
		}
		assert.Equal([]string{"live"}, publishAll(t.Context(), ws, onMessage("hi")))
	})

	t.Run("none_is_left", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, hosts = range [][]string{{}, {"gone.client", "nobody.client"}} {
			_, err := ws.Request(t.Context(), onMessage("hi")...)
			assert.Equal(http.StatusGone, errors.StatusCode(err))
			assert.Equal("websocket_gone", errors.FaultCode(err))
			assert.Equal([]string{}, publishAll(t.Context(), ws, onMessage("hi")))
		}
	})

	t.Run("severed_is_not_sent_again", func(t *testing.T) {
		assert := testarossa.For(t)
		hosts = []string{"severed.client", "severed.client"}
		_, err := ws.Request(t.Context(), onMessage("hi")...)
		assert.Equal("severed", errors.FaultCode(err))
		assert.Equal(1, int(severed.Load()))
	})

	t.Run("replica_that_cannot_look", func(t *testing.T) {
		assert := testarossa.For(t)
		isFailing = true
		defer func() { isFailing = false }()
		// Any connection will do for a unicast, while a multicast would miss some
		hosts = []string{"live.client"}
		assert.Equal("live", replyText(ws.Request(t.Context(), onMessage("hi")...)))
		assert.Equal([]string{"cannot look"}, publishAll(t.Context(), ws, onMessage("hi")))
		hosts = nil
		assert.Equal("cannot look", replyText(ws.Request(t.Context(), onMessage("hi")...)))
	})

	t.Run("invalid_labels", func(t *testing.T) {
		assert := testarossa.For(t)
		hosts = []string{"live.client"}
		for _, labels := range [][]any{{}, {"room"}, {"room", "lobby", "role"}, {7, "lobby"}} {
			ws := httpingressapi.WebSockets(tester, labels...)
			_, err := ws.Request(t.Context(), onMessage("hi")...)
			assert.Error(err)
			assert.NotContains(publishAll(t.Context(), ws, onMessage("hi")), "live")
		}
	})
}
