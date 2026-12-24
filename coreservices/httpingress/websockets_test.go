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
	"strings"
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
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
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
		conn, _, id := f.dial()
		conns[name] = conn
		one := httpingressapi.SocketSelector{"clientKey": f.labelsOf(id)["clientKey"]}
		err := f.api.AddSocketLabels(f.ctx, one, httpingressapi.SocketLabels{"name": name, "team": "red"})
		if err != nil {
			t.Fatal(err)
		}
	}
	// multicast and unicast return the routers of a selector that is valid
	router := func(t *testing.T, newRouter func(service.Publisher, httpingressapi.SocketSelector) (service.Publisher, error),
		selector httpingressapi.SocketSelector) service.Publisher {
		t.Helper()
		ws, err := newRouter(f.gateway, selector)
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	multicast := func(t *testing.T, selector httpingressapi.SocketSelector) service.Publisher {
		return router(t, httpingressapi.AllSockets, selector)
	}
	unicast := func(t *testing.T, selector httpingressapi.SocketSelector) service.Publisher {
		return router(t, httpingressapi.AnySocket, selector)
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
			selector httpingressapi.SocketSelector
			expected []string
		}{
			{httpingressapi.SocketSelector{"team": "red"}, []string{"one", "three", "two"}},
			{httpingressapi.SocketSelector{"name": []string{"one", "two"}}, []string{"one", "two"}},
			{httpingressapi.SocketSelector{"name": []string{"one", "two"}, "team": "red"}, []string{"one", "two"}},
			{httpingressapi.SocketSelector{"name": "one", "team": "blue"}, []string{}},
		} {
			// The requests are sent before the replies are iterated
			responses := multicast(t, tc.selector).Publish(f.ctx, onMessage("hi")...)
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
		ws := multicast(t, httpingressapi.SocketSelector{"team": "red"})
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
		assert.Equal(map[int]int{200: 1, 403: 1, 504: 1}, codes)
	})

	t.Run("path_arguments_are_filled_once", func(t *testing.T) {
		assert := testarossa.For(t)
		ws := multicast(t, httpingressapi.SocketSelector{"name": "one"})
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
		// An endpoint that the microservice serves itself, such as on :443, is refused before anything is sent
		ctx, cancel := context.WithTimeout(f.ctx, time.Second)
		defer cancel()
		for _, ws := range []service.Publisher{
			multicast(t, httpingressapi.SocketSelector{"name": "one"}), unicast(t, httpingressapi.SocketSelector{"name": "one"}),
		} {
			for _, u := range []string{"https://any.host/x", "https://any.host:443/x", "https://any.host:444/x"} {
				for r := range ws.Publish(ctx, pub.POST(u)) {
					_, err := r.Get()
					if assert.Error(err, u) {
						assert.Contains(err.Error(), "port 435", u)
					}
				}
			}
		}
		_, err := unicast(t, httpingressapi.SocketSelector{"name": "one"}).Request(ctx, pub.POST("https://any.host:443/x"))
		if assert.Error(err) {
			assert.Contains(err.Error(), "port 435")
		}
	})

	t.Run("one_request_per_client", func(t *testing.T) {
		assert := testarossa.For(t)
		key := strings.ToLower(utils.RandomIdentifier(16))
		older, olderHost, _, _ := f.dialClient(key)
		newer, _, _, _ := f.dialClient(key)
		ws := multicast(t, httpingressapi.SocketSelector{"clientKey": key})
		responses := ws.Publish(f.ctx, onMessage("hi")...)
		m := f.read(newer)
		f.write(newer, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("newer"))
		replies := []string{}
		for r := range responses {
			replies = append(replies, replyText(r.Get()))
		}
		assert.Equal([]string{"newer"}, replies)
		// The older connection got nothing before a request sent to it directly
		probe := f.send(f.ctx, olderHost, "/probe", nil)
		m = f.read(older)
		assert.Equal("/probe", m.path)
		f.write(older, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, nil)
		f.requireResult(probe, http.StatusOK, "")
		older.CloseNow()
		newer.CloseNow()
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
		ws := unicast(t, httpingressapi.SocketSelector{"name": []string{"one", "two"}})
		for range 40 {
			res, err := ws.Request(f.ctx, onMessage("hi")...)
			assert.NoError(err)
			assert.Contains([]string{"one", "two"}, replyText(res, err))
		}
		// Each request goes to one of them, and both get some
		one, two := int(served["one"].Load()), int(served["two"].Load())
		assert.Equal(40, one+two)
		assert.True(one > 0 && two > 0, "one got %d, two got %d", one, two)
		// The unicast router yields one reply through Publish too
		assert.Len(publishAll(f.ctx, ws, onMessage("hi")), 1)
	})
}

// TestHTTPIngress_WebSocketsGone checks what becomes of a request to connections that are found and then gone, with the relay of
// mocks of the ingress standing in for the remote clients.
func TestHTTPIngress_WebSocketsGone(t *testing.T) {
	t.Parallel()

	var connections []httpingressapi.Socket
	var severed atomic.Int32
	ingress := NewMock()
	// hostOf returns the host of a connection whose client is named by its extension segment. The one named nobody is held by
	// a replica that is gone.
	hostOf := func(name string) string {
		if name == "nobody" {
			return "ext-nobody.id-nobody." + httpingressapi.Hostname
		}
		return "ext-" + name + "." + ingress.ID() + "." + httpingressapi.Hostname
	}
	// clientsAt sets the connections that the ingress finds, each of a client of its own
	clientsAt := func(names ...string) {
		connections = nil
		for _, name := range names {
			connections = append(connections, httpingressapi.Socket{Host: hostOf(name)})
		}
	}
	// relay answers as the client that the extension segment of the host names
	relay := func(w http.ResponseWriter, r *http.Request) error {
		name, _, _ := strings.Cut(strings.TrimPrefix(r.Host, "ext-"), ".")
		switch name {
		case "gone":
			return errors.New("gone", http.StatusGone, "[socket_gone]")
		case "severed":
			severed.Add(1)
			return errors.New("cut off", http.StatusGone, "[severed]")
		}
		fmt.Fprint(w, name)
		return nil
	}
	ingress.MockFindSockets(func(ctx context.Context, selector httpingressapi.SocketSelector) ([]httpingressapi.Socket, error) {
		return slices.Clone(connections), nil
	})
	ingress.MockRelayToSocket(relay)
	failing := NewMock() // Another replica of the ingress
	isFailing := false
	failing.MockFindSockets(func(ctx context.Context, selector httpingressapi.SocketSelector) ([]httpingressapi.Socket, error) {
		if isFailing {
			return nil, errors.New("cannot look", http.StatusInternalServerError)
		}
		return nil, nil
	})
	failing.MockRelayToSocket(relay)
	tester := connector.New("tester.client")
	app := application.New()
	app.Add(ingress, failing, tester)
	app.RunInTest(t)
	multi, err := httpingressapi.AllSockets(tester, httpingressapi.SocketSelector{"room": "lobby"})
	if err != nil {
		t.Fatal(err)
	}
	uni, err := httpingressapi.AnySocket(tester, httpingressapi.SocketSelector{"room": "lobby"})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("another_is_tried", func(t *testing.T) {
		assert := testarossa.For(t)
		clientsAt("gone", "nobody", "live", "gone", "nobody")
		for range 10 { // In a random order each time
			assert.Equal("live", replyText(uni.Request(t.Context(), onMessage("hi")...)))
		}
		assert.Equal([]string{"live"}, publishAll(t.Context(), multi, onMessage("hi")))
		// The multicast router's Request would return one reply of many, and sends nothing
		_, err := multi.Request(t.Context(), onMessage("hi")...)
		if assert.Error(err) {
			assert.Contains(err.Error(), "use Publish")
		}
	})

	t.Run("none_is_left", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, names := range [][]string{{}, {"gone", "nobody"}} {
			clientsAt(names...)
			_, err := uni.Request(t.Context(), onMessage("hi")...)
			assert.Equal(http.StatusNotFound, errors.StatusCode(err))
			assert.Equal("undelivered", errors.FaultCode(err))
			assert.Equal([]string{}, publishAll(t.Context(), multi, onMessage("hi")))
		}
	})

	t.Run("severed_is_not_sent_again", func(t *testing.T) {
		assert := testarossa.For(t)
		clientsAt("severed", "severed")
		_, err := uni.Request(t.Context(), onMessage("hi")...)
		assert.Equal("severed", errors.FaultCode(err))
		assert.Equal(1, int(severed.Load()))
	})

	t.Run("replica_that_cannot_look", func(t *testing.T) {
		assert := testarossa.For(t)
		isFailing = true
		defer func() { isFailing = false }()
		// Any connection will do for a unicast, while a multicast would miss some
		clientsAt("live")
		assert.Equal("live", replyText(uni.Request(t.Context(), onMessage("hi")...)))
		assert.Equal([]string{"cannot look"}, publishAll(t.Context(), multi, onMessage("hi")))
		clientsAt()
		assert.Equal("cannot look", replyText(uni.Request(t.Context(), onMessage("hi")...)))
	})

	t.Run("only_the_relay_of_the_ingress", func(t *testing.T) {
		assert := testarossa.For(t)
		// The routers are granted the relay of the ingress alone, whatever host a lookup returns
		connections = []httpingressapi.Socket{{Host: "ext-a.remote.client"}}
		_, err := uni.Request(t.Context(), onMessage("hi")...)
		if assert.Error(err) {
			assert.Contains(err.Error(), "is not granted")
		}
	})

	t.Run("one_request_per_client", func(t *testing.T) {
		assert := testarossa.For(t)
		start := time.Now()
		conn := func(host string, age time.Duration, labels httpingressapi.SocketLabels) httpingressapi.Socket {
			return httpingressapi.Socket{Host: hostOf(host), ConnectedAt: start.Add(-age), Labels: labels}
		}
		alice := httpingressapi.SocketLabels{"clientKey": "k", "sub": "alice"}
		for _, tc := range []struct {
			name     string
			conns    []httpingressapi.Socket
			expected []string
		}{
			{"newer_of_a_client", []httpingressapi.Socket{
				conn("older", 2*time.Second, alice), conn("newer", time.Second, alice),
			}, []string{"newer"}},
			{"older_when_newer_is_gone", []httpingressapi.Socket{
				conn("older", 2*time.Second, alice), conn("gone", time.Second, alice),
			}, []string{"older"}},
			{"same_key_of_another_user", []httpingressapi.Socket{
				conn("older", 2*time.Second, alice),
				conn("newer", time.Second, httpingressapi.SocketLabels{"clientKey": "k", "sub": "mallory"}),
			}, []string{"newer", "older"}},
			{"same_key_without_a_user", []httpingressapi.Socket{
				conn("older", 2*time.Second, httpingressapi.SocketLabels{"clientKey": "k"}),
				conn("newer", time.Second, httpingressapi.SocketLabels{"clientKey": "k"}),
			}, []string{"newer"}},
			{"no_key", []httpingressapi.Socket{
				conn("older", 2*time.Second, nil), conn("newer", time.Second, nil),
			}, []string{"newer", "older"}},
		} {
			connections = tc.conns
			assert.Equal(tc.expected, publishAll(t.Context(), multi, onMessage("hi")), tc.name)
			if len(tc.expected) == 1 {
				assert.Equal(tc.expected[0], replyText(uni.Request(t.Context(), onMessage("hi")...)), tc.name)
			}
		}
	})

	t.Run("invalid_selectors", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, selector := range []httpingressapi.SocketSelector{
			nil,
			{},
			{"room": nil},
			{"room": ""},
			{"room": []string{}},
			{"room": []string{"lobby", ""}},
			{"room": "a\nb"},
			{"room": "a\u0085b"}, // A control character outside ASCII
			{"room": "\xff"},     // Not UTF-8
			{"room": struct{}{}},
			{"bad name": "lobby"},
		} {
			for _, newRouter := range []func(service.Publisher, httpingressapi.SocketSelector) (service.Publisher, error){
				httpingressapi.AllSockets, httpingressapi.AnySocket,
			} {
				ws, err := newRouter(tester, selector)
				assert.Error(err, selector)
				assert.Nil(ws, selector)
			}
		}
		// Values of other types are written as text, and a slice holds several
		for _, selector := range []httpingressapi.SocketSelector{
			{"room": "caf\u00e9"},
			{"room": "\u623f\u95f4"},
			{"room": " lobby "},
			{"room": 7},
			{"room": []int{7, 8}},
			{"room": []any{"lobby", 7, true}},
		} {
			_, err := httpingressapi.AllSockets(tester, selector)
			assert.NoError(err, selector)
		}
	})
}
