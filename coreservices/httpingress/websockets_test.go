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
	"io"
	"iter"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/testarossa"
)

// fireOnMessage fires an event as a generated multicast trigger does, at the clients that the option selects.
func (f *socketFixture) fireOnMessage(selection pub.Option, more ...pub.Option) iter.Seq[*pub.Response] {
	const host, route = chatroomHost, ":435/rooms/{room}/on-message"
	return f.gateway.Publish(f.ctx,
		pub.Method("POST"),
		pub.URL(httpx.JoinHostAndPath(host, route)),
		pub.QueryArg("room", "a b"),
		pub.Body(map[string]string{"text": "hi"}),
		selection,
		pub.Options(more...),
		pub.Confine("POST", host, route),
	)
}

// repliesOf returns the replies of clients by the host that each is from. An error is its message.
func repliesOf(t *testing.T, responses iter.Seq[*pub.Response]) map[string]string {
	t.Helper()
	replies := map[string]string{}
	for r := range responses {
		res, err := r.Get()
		host := frame.Of(res).OnBehalfOf()
		if _, ok := replies[host]; ok {
			t.Fatalf("two replies of %s", host)
		}
		if err != nil {
			replies[host] = err.Error()
			continue
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		replies[host] = string(body)
	}
	return replies
}

func TestHTTPIngress_SocketEvents(t *testing.T) {
	f := newSocketFixture(t, true)
	conns := map[string]*websocket.Conn{}
	hosts := map[string]string{}
	for _, name := range []string{"one", "two", "three"} {
		conn, host, id := f.dial()
		conns[name], hosts[name] = conn, host
		one := httpingressapi.SocketSelector{"clientKey": f.labelsOf(id)["clientKey"]}
		err := f.api.AddSocketLabels(f.ctx, one, httpingressapi.SocketLabels{"name": name, "team": "red"})
		if err != nil {
			t.Fatal(err)
		}
	}
	// reply reads the event that a client got, checks it, and replies to it with the name of the client
	reply := func(t *testing.T, name string) {
		t.Helper()
		m := f.read(conns[name])
		if m.method != "POST" || m.path != "/rooms/a%20b/on-message" || string(m.body) != `{"text":"hi"}` ||
			m.h.Get("Content-Type") != "application/json" || m.h.Get("Microbus-Socket-Select") != "" {
			t.Fatalf("event at %s: %+v", name, m)
		}
		f.write(conns[name], "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte(name))
	}

	t.Run("selected_clients", func(t *testing.T) {
		assert := testarossa.For(t)
		for _, tc := range []struct {
			selector []any
			expected []string
		}{
			{[]any{"team", "red"}, []string{"one", "two", "three"}},
			{[]any{"name", []string{"one", "two"}}, []string{"one", "two"}},
			{[]any{"name", []string{"one", "two"}, "team", "red"}, []string{"one", "two"}},
			{[]any{"name", "one", "team", "blue"}, nil},
		} {
			responses := f.fireOnMessage(httpingressapi.Select(tc.selector...))
			want := map[string]string{}
			for _, name := range tc.expected {
				reply(t, name)
				want[hosts[name]] = name
			}
			assert.Equal(want, repliesOf(t, responses))
		}
	})

	t.Run("a_reply_comes_as_soon_as_it_is_in", func(t *testing.T) {
		assert := testarossa.For(t)
		responses := f.fireOnMessage(httpingressapi.Select("name", []string{"one", "two"}))
		reply(t, "two")
		for r := range responses {
			res, err := r.Get()
			if assert.NoError(err) {
				assert.Equal(hosts["two"], frame.Of(res).OnBehalfOf()) // While one is yet to reply
			}
			break
		}
		reply(t, "one")
	})

	t.Run("error_and_silence", func(t *testing.T) {
		assert := testarossa.For(t)
		responses := f.fireOnMessage(httpingressapi.Select("team", "red"), pub.Timeout(time.Second))
		reply(t, "one")
		m := f.read(conns["two"])
		f.write(conns["two"], "HTTP/1.1 500 Internal Server Error", m.h.Get(frame.HeaderMsgId),
			http.Header{frame.HeaderOpCode: []string{frame.OpCodeError}}, []byte(`{"err":{"error":"muted","statusCode":403}}`))
		f.read(conns["three"]) // Does not answer
		codes := map[string]int{}
		for r := range responses {
			res, err := r.Get()
			code := errors.StatusCode(err)
			if err == nil {
				code = res.StatusCode
			}
			codes[frame.Of(res).OnBehalfOf()] = code
		}
		assert.Equal(map[string]int{
			hosts["one"]:   http.StatusOK,
			hosts["two"]:   http.StatusForbidden,
			hosts["three"]: http.StatusGatewayTimeout,
		}, codes)
	})

	t.Run("path_arguments_are_filled_once", func(t *testing.T) {
		assert := testarossa.For(t)
		for room, path := range map[string]string{
			"a/b":     "/rooms/a%2Fb/enter?x=1",
			"{x}":     "/rooms/%7Bx%7D/enter?x=1",
			"%7Bx%7D": "/rooms/%257Bx%257D/enter?x=1",
		} {
			responses := f.gateway.Publish(f.ctx,
				pub.GET("https://chatroom.example:435/rooms/{room}/enter?x=1"), pub.QueryArg("room", room),
				httpingressapi.Select("name", "one"),
			)
			m := f.read(conns["one"])
			assert.Equal(path, m.path)
			assert.Equal("GET", m.method)
			f.write(conns["one"], "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, nil)
			assert.Equal(map[string]string{hosts["one"]: ""}, repliesOf(t, responses))
		}
	})

	t.Run("one_event_per_client", func(t *testing.T) {
		assert := testarossa.For(t)
		key := strings.ToLower(utils.RandomIdentifier(16))
		older := f.connect(key, httpingressapi.SocketLabels{"tab": "older"})
		found, err := f.findWebSockets(httpingressapi.SocketSelector{"clientKey": key})
		assert.NoError(err)
		assert.Len(found, 1)
		olderHost := found[0].Host
		newer := f.connect(key, httpingressapi.SocketLabels{"tab": "newer"})
		found, err = f.findWebSockets(httpingressapi.SocketSelector{"clientKey": key})
		assert.NoError(err)
		assert.Len(found, 2)
		found = slices.DeleteFunc(found, func(s httpingressapi.Socket) bool { return s.Host == olderHost })
		newerHost, newerID := found[0].Host, found[0].ID
		responses := f.fireOnMessage(httpingressapi.Select("clientKey", key))
		first, second := f.read(older), f.read(newer) // Until the client gives up one of them
		id := first.h.Get(frame.HeaderMsgId)
		assert.Equal(id, second.h.Get(frame.HeaderMsgId))
		f.write(newer, "HTTP/1.1 200 OK", id, nil, []byte("newer"))
		f.write(older, "HTTP/1.1 200 OK", id, http.Header{frame.HeaderOpCode: []string{frame.OpCodeNop}}, nil)
		assert.Equal(map[string]string{newerHost: "newer"}, repliesOf(t, responses))

		// One that is gone is left out
		s, err := f.svc.sockets.Load().find(newerID)
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.reason = "test"
		s.mu.Unlock()
		responses = f.fireOnMessage(httpingressapi.Select("clientKey", key))
		f.write(older, "HTTP/1.1 200 OK", f.read(older).h.Get(frame.HeaderMsgId), nil, []byte("older"))
		assert.Equal(map[string]string{olderHost: "older"}, repliesOf(t, responses))
		older.CloseNow()
		newer.CloseNow()
	})

	t.Run("another_host", func(t *testing.T) {
		assert := testarossa.For(t)
		// An event is for the clients that act as its host only, whatever their labels
		_, err := f.gateway.Request(f.ctx, pub.POST("https://another.example:435/x"), httpingressapi.Select("team", "red"))
		assert.Equal("undelivered", errors.FaultCode(err))
		_, err = f.gateway.Request(f.ctx, pub.POST("https://another.example:435/x"),
			httpingressapi.Select("team", "red", "hostname", chatroomHost))
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err)) // Rather than reach the clients of that one
	})

	t.Run("no_match", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := f.gateway.Request(f.ctx, pub.POST("https://chatroom.example:435/x"), httpingressapi.Select("team", "blue"))
		assert.Equal("undelivered", errors.FaultCode(err))
	})

	t.Run("no_selector", func(t *testing.T) {
		assert := testarossa.For(t)
		_, err := f.gateway.Request(f.ctx, pub.POST("https://chatroom.example:435/x"))
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		assert.Contains(err, "httpingressapi.Select")
	})

	t.Run("a_reply_names_a_host_to_call", func(t *testing.T) {
		assert := testarossa.For(t)
		responses := f.fireOnMessage(httpingressapi.Select("name", "one"))
		reply(t, "one")
		for host := range repliesOf(t, responses) {
			call := f.send(f.ctx, host, "/again", nil)
			m := f.read(conns["one"])
			assert.Equal("/again", m.path)
			f.write(conns["one"], "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("again"))
			f.requireResult(call, http.StatusOK, "again")
		}
	})
}

// TestHTTPIngress_SocketEventsDisabled checks that an ingress that has no WebSockets has no clients to answer for.
func TestHTTPIngress_SocketEventsDisabled(t *testing.T) {
	f := newSocketFixture(t, false)
	replies := slices.Collect(f.fireOnMessage(httpingressapi.Select("team", "red")))
	if len(replies) != 0 {
		t.Fatalf("replies with WebSockets off: %d", len(replies))
	}
}

// TestHTTPIngress_WebSocketInvalidSelector checks that a label that is not valid, and an event for the clients of another hostname
// than its own, are errors of the caller.
func TestHTTPIngress_WebSocketInvalidSelector(t *testing.T) {
	assert := testarossa.For(t)
	f := newSocketFixture(t, true)
	conn, address, _ := f.dial()
	f.readAddress(conn)
	invalid := httpingressapi.SocketLabels{"room": "a\nb"} // As a user may type
	err := f.api.LabelSocket(f.ctx, chatroomHost, address, invalid)
	assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	err = f.api.SetSocketLabels(f.ctx, httpingressapi.SocketSelector{"room": "lobby"}, invalid)
	assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	_, err = f.api.FindSockets(f.ctx, httpingressapi.SocketSelector(invalid))
	assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	for _, labels := range [][]any{
		{"room", "a\nb"},
		{"room", ""},
		{"room", []string{}},
		{"room"},
		{"hostname", "other.example"},
	} {
		errs := 0
		for r := range f.gateway.Publish(f.ctx, pub.POST("https://"+chatroomHost+":435/x"), httpingressapi.Select(labels...)) {
			_, err := r.Get()
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err), labels)
			errs++
		}
		assert.Equal(1, errs, labels)
	}

	// Its own hostname may be given, also among others
	call := make(chan error, 1)
	go func() {
		for r := range f.gateway.Publish(f.ctx, pub.POST("https://"+chatroomHost+":435/x"),
			httpingressapi.Select("hostname", []string{"other.example", chatroomHost})) {
			_, err := r.Get()
			call <- err
		}
	}()
	m := f.read(conn)
	f.write(conn, "HTTP/1.1 200 OK", m.h.Get(frame.HeaderMsgId), nil, []byte("ok"))
	assert.NoError(receiveSocketFixture(t, f.ctx, call))
}
