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

package chatroom

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/golang-jwt/jwt/v5"

	"github.com/microbus-io/dwarf/workflow"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/application"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/coreservices/httpingress"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/exampleservices/chatroom/chatroomapi"
)

var (
	_ context.Context
	_ io.Reader
	_ *http.Request
	_ *regexp.Regexp
	_ *testing.T
	_ jwt.MapClaims
	_ application.Application
	_ connector.Connector
	_ frame.Frame
	_ httpx.BodyReader
	_ pub.Option
	_ sub.Option
	_ *errors.TracedError
	_ *workflow.Flow
	_ testarossa.Asserter
	_ = chatroomapi.Hostname
)

func TestChatroom_Message(t *testing.T) { // MARKER: Message
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// A mock of the HTTP ingress stands in for the remote clients that get the event
	ingress := httpingress.NewMock()

	// Initialize the tester
	tester := connector.New("tester.client")
	client := chatroomapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		ingress,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
				selector, err := httpingressapi.SelectorOf(r)
				// Verify the labels of the remote clients that the event is for, such as selector.Values("room")
				var in chatroomapi.MessageIn
				err = httpx.ReadInputPayload(r, chatroomapi.Message.Route, &in)
				// Verify what the remote clients get, and reply as one of them would
				return httpx.WriteOutputPayload(w, chatroomapi.MessageOut{})
			})
			// Have the microservice fire Message, such as by calling the function or the inbound event that fires it, and verify
			// what it does with the replies
		})
	*/

	t.Run("to_the_pages_in_the_room", func(t *testing.T) {
		assert := testarossa.For(t)

		sent := make(chan int, 1)
		ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
			selector, err := httpingressapi.SelectorOf(r)
			assert.NoError(err)
			assert.Equal([]string{"random"}, selector.Values("room"))
			var in chatroomapi.MessageIn
			err = httpx.ReadInputPayload(r, chatroomapi.Message.Route, &in)
			assert.NoError(err)
			assert.Equal(chatroomapi.MessageIn{ID: in.ID, Room: "random", User: "ann", Text: "hi"}, in)
			sent <- in.ID
			return httpx.WriteOutputPayload(w, chatroomapi.MessageOut{})
		})
		id, err := client.Send(ctx, "random", "ann", "hi")
		assert.Expect(id > 0, true, err, nil)
		assert.Equal(id, <-sent) // Send does not wait for it
	})

	t.Run("only_a_signal", func(t *testing.T) {
		assert := testarossa.For(t)

		sent := make(chan chatroomapi.MessageIn, 1)
		ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
			selector, err := httpingressapi.SelectorOf(r)
			assert.NoError(err)
			assert.Equal([]string{"confidential"}, selector.Values("room"))
			var in chatroomapi.MessageIn
			err = httpx.ReadInputPayload(r, chatroomapi.Message.Route, &in)
			assert.NoError(err)
			sent <- in
			return httpx.WriteOutputPayload(w, chatroomapi.MessageOut{})
		})
		id, err := client.Send(ctx, "confidential", "ann", "secret")
		assert.NoError(err)
		assert.Equal(chatroomapi.MessageIn{ID: id, Room: "confidential"}, <-sent)
	})
}

func TestChatroom_Connect(t *testing.T) { // MARKER: Connect
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// A mock of the HTTP ingress stands in for the pages
	ingress := httpingress.NewMock()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := chatroomapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		ingress,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			allocation, err := client.Connect(ctx, clientKey)
			assert.Expect(
				allocation, expectedAllocation,
				err, nil,
			)
		})
	*/

	t.Run("allocates_a_connection", func(t *testing.T) {
		assert := testarossa.For(t)

		ingress.MockAllocateSocket(func(ctx context.Context, hostname string, clientKey string) (allocation string, err error) {
			assert.Equal(chatroomapi.Hostname, hostname)
			assert.Equal("Client0123456789", clientKey)
			return "allocation", nil
		})
		allocation, err := client.Connect(ctx, "Client0123456789")
		assert.Expect(allocation, "allocation", err, nil)
	})

	t.Run("without_a_client_key", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.Connect(ctx, "")
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
	})
}

func TestChatroom_JoinRoom(t *testing.T) { // MARKER: JoinRoom
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// A mock of the HTTP ingress stands in for the pages
	ingress := httpingress.NewMock()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := chatroomapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		ingress,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			messages, err := client.JoinRoom(ctx, address, room, sinceID)
			assert.Expect(
				messages, expectedMessages,
				err, nil,
			)
		})
	*/

	send := func(t *testing.T, room, text string) (id int) {
		t.Helper()
		id, err := client.Send(ctx, room, "ann", text)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
		return httpx.WriteOutputPayload(w, chatroomapi.MessageOut{})
	})
	var room string // Of the last page that was labeled
	ingress.MockLabelSocket(func(ctx context.Context, hostname string, address string, labels httpingressapi.SocketLabels) (err error) {
		if address != "here" {
			return errors.New("not at '%s'", address, http.StatusGone)
		}
		room = labels.Values("room")[0]
		return nil
	})

	t.Run("messages_of_the_room", func(t *testing.T) {
		assert := testarossa.For(t)

		first := send(t, "general", "one")
		send(t, "random", "elsewhere")
		second := send(t, "general", "two")
		messages, err := client.JoinRoom(ctx, "here", "general", 0)
		assert.Expect(
			messages, []chatroomapi.ChatMessage{{ID: first, User: "ann", Text: "one"}, {ID: second, User: "ann", Text: "two"}},
			err, nil,
			room, "general",
		)

		// Only those after the last one that the page has
		messages, err = client.JoinRoom(ctx, "here", "general", first)
		assert.Expect(messages, []chatroomapi.ChatMessage{{ID: second, User: "ann", Text: "two"}}, err, nil)
		messages, err = client.JoinRoom(ctx, "here", "general", second)
		assert.Expect(len(messages), 0, err, nil)
	})

	t.Run("latest_messages", func(t *testing.T) {
		assert := testarossa.For(t)

		var last int
		for i := range maxMessages + 5 {
			last = send(t, "help", strconv.Itoa(i))
		}
		messages, err := client.JoinRoom(ctx, "here", "help", 0)
		if assert.NoError(err) && assert.Len(messages, maxMessages) {
			assert.Equal("5", messages[0].Text)
			assert.Equal(last, messages[maxMessages-1].ID)
		}
	})

	t.Run("no_such_room", func(t *testing.T) {
		assert := testarossa.For(t)

		room = ""
		_, err := client.JoinRoom(ctx, "here", "attic", 0)
		assert.Equal(http.StatusNotFound, errors.StatusCode(err))
		assert.Equal("", room)
	})

	t.Run("not_labeled", func(t *testing.T) {
		assert := testarossa.For(t)

		// The page is not told that it is in the room when its connection is gone
		_, err := client.JoinRoom(ctx, "elsewhere", "general", 0)
		assert.Equal(http.StatusGone, errors.StatusCode(err))
	})
}

func TestChatroom_Send(t *testing.T) { // MARKER: Send
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// A mock of the HTTP ingress stands in for the pages
	ingress := httpingress.NewMock()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := chatroomapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		ingress,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			id, err := client.Send(ctx, room, user, text)
			assert.Expect(
				id, expectedId,
				err, nil,
			)
		})
	*/

	t.Run("trims", func(t *testing.T) {
		assert := testarossa.For(t)

		ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
			return httpx.WriteOutputPayload(w, chatroomapi.MessageOut{})
		})
		_, err := client.Send(ctx, "general", " ann ", " hi ")
		assert.NoError(err)
		messages, err := svc.JoinRoom(ctx, "here", "general", 0)
		if assert.NoError(err) && assert.Len(messages, 1) {
			assert.Equal("ann", messages[0].User)
			assert.Equal("hi", messages[0].Text)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		assert := testarossa.For(t)

		_, err := client.Send(ctx, "attic", "ann", "hi")
		assert.Equal(http.StatusNotFound, errors.StatusCode(err))
		for _, tc := range [][2]string{
			{"ann", " "}, {" ", "hi"}, {strings.Repeat("a", 33), "hi"}, {"ann", strings.Repeat("a", 1001)},
		} {
			_, err = client.Send(ctx, "general", tc[0], tc[1])
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
		}
	})
}

func TestChatroom_Demo(t *testing.T) { // MARKER: Demo
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := chatroomapi.NewClient(tester)

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			res, err := client.Demo(ctx, "")
			if assert.NoError(err) {
				assert.Expect(res.StatusCode, http.StatusOK)
			}
		})
	*/

	t.Run("has_the_rooms", func(t *testing.T) {
		assert := testarossa.For(t)

		res, err := client.Demo(ctx, "")
		if assert.NoError(err) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			for _, room := range rooms {
				assert.Contains(string(body), ">#"+room+"</button>")
			}
		}
	})
}

// TestChatroom_EndToEnd connects a page to a real ingress, with two replicas of each microservice. The page is played by a
// WebSocket that speaks the protocol of the ingress.
func TestChatroom_EndToEnd(t *testing.T) {
	assert := testarossa.For(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	ingress := []*httpingress.Service{httpingress.NewService(), httpingress.NewService()}
	for i, svc := range ingress {
		err := svc.SetPorts(httpingressapi.PortsStr(strconv.Itoa(23000 + i)))
		assert.NoError(err)
		err = svc.SetWebSocketsEnabled(true)
		assert.NoError(err)
	}
	tester := connector.New("tester.client")
	client := chatroomapi.NewClient(tester)
	app := application.New()
	chatrooms := []*Service{NewService(), NewService()}
	app.Add(chatrooms[0], chatrooms[1], ingress[0], ingress[1], tester)
	app.RunInTest(t)

	// A page serves the calls that it gets, and passes on what it is to show
	type page struct {
		user     string
		conn     *websocket.Conn
		address  string
		messages chan string
		users    chan []string
	}
	open := func(replica int, clientKey, room, user string) *page {
		allocation, err := client.Connect(ctx, clientKey)
		assert.NoError(err)
		url := fmt.Sprintf("ws://127.0.0.1:%d/sockets/connect?alloc=%s", 23000+replica, allocation)
		conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{Subprotocols: []string{"microbus.v1"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.CloseNow() })
		p := &page{
			user:     user,
			conn:     conn,
			messages: make(chan string, 99),
			users:    make(chan []string, 99),
		}
		connected := make(chan string, 1)
		go func() {
			for {
				_, wire, err := conn.Read(ctx)
				if err != nil {
					return
				}
				r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(wire)))
				if err != nil {
					t.Error(err)
					return
				}
				var in struct {
					Address string
					Text    string
					Users   []string
				}
				err = json.NewDecoder(r.Body).Decode(&in)
				assert.NoError(err)
				body := "{}"
				switch r.URL.Path {
				case "/connected":
					connected <- in.Address
					continue
				case "/message":
					p.messages <- in.Text
				case "/show-users":
					p.users <- in.Users
				case "/introduce":
					body = `{"user":"` + user + `"}`
				}
				reply := "HTTP/1.1 200 OK\r\nMicrobus-Op-Code: Res\r\nMicrobus-Msg-Id: " + frame.Of(r).MessageID() + "\r\n\r\n" + body
				_ = conn.Write(ctx, websocket.MessageBinary, []byte(reply))
			}
		}()
		select {
		case p.address = <-connected:
		case <-ctx.Done():
			t.Fatalf("%s does not connect", user)
		}
		_, err = client.JoinRoom(ctx, p.address, room, 0)
		assert.NoError(err)
		return p
	}
	// untilShown waits until a page shows these users
	untilShown := func(p *page, users ...string) {
		t.Helper()
		for {
			select {
			case got := <-p.users:
				if slices.Equal(got, users) {
					return
				}
			case <-ctx.Done():
				t.Fatalf("%s does not show %v", p.user, users)
			}
		}
	}
	// send sends a message, which is the next one that each of the pages gets
	send := func(room, text string, pages ...*page) {
		t.Helper()
		_, err := client.Send(ctx, room, "Ann B", text)
		assert.NoError(err)
		for _, p := range pages {
			select {
			case got := <-p.messages:
				assert.Equal(text, got)
			case <-ctx.Done():
				t.Fatalf("%s does not get %s", p.user, text)
			}
		}
	}

	ann := open(0, "Ann0123456789012", "general", "Ann B")
	untilShown(ann, "Ann B")
	bob := open(1, "Bob0123456789012", "general", "Bob W")
	untilShown(ann, "Ann B", "Bob W")
	untilShown(bob, "Ann B", "Bob W")
	cat := open(1, "Cat0123456789012", "random", "Cat K")
	untilShown(cat, "Cat K")
	send("general", "one", ann, bob)
	send("random", "two", cat)

	// A page that moves gets the messages of its new room only, and both rooms see it move
	messages, err := client.JoinRoom(ctx, bob.address, "random", 0)
	if assert.NoError(err) && assert.Len(messages, 1) {
		assert.Equal("two", messages[0].Text)
	}
	untilShown(cat, "Bob W", "Cat K")
	untilShown(ann, "Ann B")
	send("general", "three", ann)
	send("random", "four", bob, cat)

	// One that is gone is noticed at the next refresh
	bob.conn.CloseNow()
	for bobIsListed := true; bobIsListed; {
		err = chatrooms[0].RefreshUsers(ctx) // Again if the ingress did not notice yet, or if a call was lost
		if !assert.NoError(err) {
			return
		}
		select {
		case users := <-cat.users:
			bobIsListed = !slices.Equal(users, []string{"Cat K"})
		case <-time.After(time.Second):
		case <-ctx.Done():
			t.Fatal("bob is still listed")
		}
	}
}

func TestChatroom_Introduce(t *testing.T) { // MARKER: Introduce
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// A mock of the HTTP ingress stands in for the remote clients that get the event
	ingress := httpingress.NewMock()

	// Initialize the tester
	tester := connector.New("tester.client")

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		ingress,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
				selector, err := httpingressapi.SelectorOf(r)
				// Verify the labels of the remote clients that the event is for, such as selector.Values("room")
				var in chatroomapi.IntroduceIn
				err = httpx.ReadInputPayload(r, chatroomapi.Introduce.Route, &in)
				// Verify what the remote clients get, and reply as one of them would
				return httpx.WriteOutputPayload(w, chatroomapi.IntroduceOut{})
			})
			// Have the microservice fire Introduce, such as by calling the function or the inbound event that fires it, and verify
			// what it does with the replies
		})
	*/

	t.Run("asks_the_pages_in_each_room", func(t *testing.T) {
		assert := testarossa.For(t)

		asked := make(chan string, 9)
		ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
			if r.URL.Path == "/introduce" {
				selector, err := httpingressapi.SelectorOf(r)
				assert.NoError(err)
				var in chatroomapi.IntroduceIn
				err = httpx.ReadInputPayload(r, chatroomapi.Introduce.Route, &in)
				assert.NoError(err)
				assert.Equal([]string{in.Room}, selector.Values("room"))
				asked <- in.Room
			}
			return httpx.WriteOutputPayload(w, chatroomapi.IntroduceOut{})
		})
		err := svc.RefreshUsers(ctx)
		assert.NoError(err)
		got := []string{<-asked, <-asked, <-asked, <-asked}
		slices.Sort(got)
		assert.Equal([]string{"confidential", "general", "help", "random"}, got)
	})
}

func TestChatroom_ShowUsers(t *testing.T) { // MARKER: ShowUsers
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// A mock of the HTTP ingress stands in for the remote clients that get the event
	ingress := httpingress.NewMock()

	// Initialize the tester
	tester := connector.New("tester.client")

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		ingress,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
				selector, err := httpingressapi.SelectorOf(r)
				// Verify the labels of the remote clients that the event is for, such as selector.Values("room")
				var in chatroomapi.ShowUsersIn
				err = httpx.ReadInputPayload(r, chatroomapi.ShowUsers.Route, &in)
				// Verify what the remote clients get, and reply as one of them would
				return httpx.WriteOutputPayload(w, chatroomapi.ShowUsersOut{})
			})
			// Have the microservice fire ShowUsers, such as by calling the function or the inbound event that fires it, and verify
			// what it does with the replies
		})
	*/

	names := []string{"Larry M", " Bob W ", "", strings.Repeat("x", 33)}
	shown := make(chan chatroomapi.ShowUsersIn, 9)
	ingress.MockLabelSocket(func(ctx context.Context, hostname string, address string, labels httpingressapi.SocketLabels) (err error) {
		return nil
	})
	ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
		selector, err := httpingressapi.SelectorOf(r)
		if err != nil {
			return errors.Trace(err)
		}
		if r.URL.Path == "/show-users" {
			var in chatroomapi.ShowUsersIn
			err = httpx.ReadInputPayload(r, chatroomapi.ShowUsers.Route, &in)
			if err != nil || in.Room != selector.Values("room")[0] {
				return errors.New("%v at %v", in, selector, err)
			}
			if in.Room == "random" {
				shown <- in
			}
			return httpx.WriteOutputPayload(w, chatroomapi.ShowUsersOut{})
		}
		answerer := w.(httpx.Answerer)
		answerer.AnswerNothing()
		if selector.Values("room")[0] != "random" {
			return nil // No page is there
		}
		for _, user := range names {
			err = httpx.WriteOutputPayload(w, chatroomapi.IntroduceOut{User: user})
			if err != nil {
				return errors.Trace(err)
			}
			err = answerer.Answer()
			if err != nil {
				return errors.Trace(err)
			}
		}
		return errors.New("frozen", http.StatusGatewayTimeout) // Of a page that does not answer
	})
	both := chatroomapi.ShowUsersIn{Room: "random", Users: []string{"Bob W", "Larry M"}}

	t.Run("sorted_and_checked", func(t *testing.T) {
		assert := testarossa.For(t)

		err := svc.RefreshUsers(ctx)
		assert.NoError(err)
		assert.Equal(both, <-shown)
	})

	t.Run("again_if_not_changed", func(t *testing.T) {
		assert := testarossa.For(t)

		// A page can have missed the last list, or got an older one after it
		err := svc.RefreshUsers(ctx)
		assert.NoError(err)
		assert.Equal(both, <-shown)
	})

	t.Run("when_a_page_joins", func(t *testing.T) {
		assert := testarossa.For(t)

		// In all rooms, since the page may have left any of the others
		_, err := svc.JoinRoom(ctx, "here", "general", 0)
		assert.NoError(err)
		assert.Equal(both, <-shown)
	})
}

func TestChatroom_RefreshUsers(t *testing.T) { // MARKER: RefreshUsers
	t.Parallel()
	ctx := t.Context()

	// Initialize the microservice under test
	svc := NewService()

	// A mock of the HTTP ingress stands in for the pages
	ingress := httpingress.NewMock()

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		ingress,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			err := svc.RefreshUsers(ctx)
			assert.NoError(err)
		})
	*/

	t.Run("no_page_is_open", func(t *testing.T) {
		assert := testarossa.For(t)

		ingress.MockRelayToSocket(func(w http.ResponseWriter, r *http.Request) (err error) {
			w.(httpx.Answerer).AnswerNothing()
			return nil
		})
		err := svc.RefreshUsers(ctx)
		assert.NoError(err)
	})
}

func TestChatroom_LoadMessage(t *testing.T) { // MARKER: LoadMessage
	t.Parallel()
	ctx := t.Context()
	_ = ctx

	// Initialize the microservice under test
	svc := NewService()

	// Initialize the tester client
	tester := connector.New("tester.client")
	client := chatroomapi.NewClient(tester)
	_ = client

	// Run the testing app
	app := application.New()
	app.Add(
		// HINT: Add microservices or mocks required for this test
		svc,
		tester,
	)
	app.RunInTest(t)

	/*
		HINT: Fill in test cases using the following pattern

		t.Run("test_case_name", func(t *testing.T) {
			assert := testarossa.For(t)

			user, text, err := client.LoadMessage(ctx, room, id)
			assert.Expect(
				user, expectedUser,
				text, expectedText,
				err, nil,
			)
		})
	*/

	t.Run("of_the_room", func(t *testing.T) {
		assert := testarossa.For(t)

		id, err := client.Send(ctx, "confidential", "ann", "secret")
		assert.NoError(err)
		user, text, err := client.LoadMessage(ctx, "confidential", id)
		assert.Expect(
			user, "ann",
			text, "secret",
			err, nil,
		)
		_, _, err = client.LoadMessage(ctx, "general", id) // Access to another room gives no access to it
		assert.Equal(http.StatusNotFound, errors.StatusCode(err))
	})
}
