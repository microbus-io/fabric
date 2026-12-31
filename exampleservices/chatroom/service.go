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
	"context"
	"database/sql"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/httpingress/httpingressapi"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/sequel"

	"github.com/microbus-io/fabric/exampleservices/chatroom/chatroomapi"
)

var (
	_ context.Context
	_ http.Request
	_ errors.TracedError
	_ = chatroomapi.Hostname
)

const (
	sequenceName = "chatroom.messages" // Do not change: it names the migrations already applied to a database
	maxMessages  = 100
	maxUserLen   = 32 // As Send takes
)

// labelRoom is the label of a page that tells its room. Other microservices can have labels for rooms of their own.
const labelRoom = chatroomapi.Hostname + ".room"

// rooms are the rooms of the chat.
var rooms = []string{"general", "random", "help", "confidential"}

/*
Service implements the chatroom.example microservice.

The page of the chat gets the messages of its room over a WebSocket, and makes its own calls over HTTP.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	db *sequel.DB
}

// OnStartup is called when the microservice is started up. It opens the database and applies its migrations.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	if svc.Deployment() != connector.LOCAL && svc.Deployment() != connector.TESTING {
		return errors.New("this example runs only in LOCAL deployment", "deployment", svc.Deployment())
	}
	dataSourceName := svc.SQLDataSourceName()
	if dataSourceName == "" && svc.Deployment() == connector.LOCAL {
		dataSourceName = "file:local.sqlite"
	}
	if svc.Deployment() == connector.TESTING {
		// An isolated database per test, shared by the replicas of one test app
		dataSourceName, err = sequel.CreateTestingDatabase("", dataSourceName, svc.Plane())
		if err != nil {
			return errors.Trace(err)
		}
	}
	svc.db, err = sequel.OpenSingleton("", dataSourceName) // The driver is inferred from the data source name
	if err != nil {
		return errors.Trace(err)
	}
	// Route sequel's spans, metrics and migration logs through the connector
	svc.db.SetTracerProvider(svc.TracerProvider())
	svc.db.SetMeterProvider(svc.MeterProvider())
	svc.db.SetLogger(svc.Logger())
	migrations, err := fs.Sub(svc.ResFS(), "sql")
	if err != nil {
		return errors.Trace(err)
	}
	err = svc.db.Migrate(ctx, sequenceName, migrations)
	return errors.Trace(err)
}

// OnShutdown is called when the microservice is shut down. It closes the database.
func (svc *Service) OnShutdown(ctx context.Context) (err error) {
	if svc.db != nil {
		err = svc.db.Close()
	}
	return errors.Trace(err)
}

/*
Connect lets a page open a WebSocket to the HTTP ingress, over which it gets the messages. It returns an allocation, with
which the page opens the WebSocket.
*/
func (svc *Service) Connect(ctx context.Context) (allocation string, err error) { // MARKER: Connect
	// An application whose users sign in checks here whether the user may use the chat, and returns an error if not
	allocation, err = httpingressapi.NewClient(svc).AllocateSocket(ctx, chatroomapi.Hostname)
	return allocation, errors.Trace(err)
}

/*
JoinRoom moves a page to a room. From then on, the page gets the messages of that room, and not those of the room that it
was in before. JoinRoom returns the latest messages of the room, 100 at most, in the order in which they were sent.
*/
func (svc *Service) JoinRoom(ctx context.Context, address string, room string, sinceID int) (messages []chatroomapi.ChatMessage, err error) { // MARKER: JoinRoom
	if !slices.Contains(rooms, room) {
		return nil, errors.New("no such room", http.StatusNotFound)
	}
	// An application whose rooms are not open to all checks here whether the user may enter this one

	// Label the page before loading the messages, so that it does not miss one that is sent in between
	err = httpingressapi.NewClient(svc).LabelSocket(ctx, address, httpingressapi.SocketLabels{labelRoom: {room}})
	if err != nil {
		return nil, errors.Trace(err) // The page is not in the room, and tries again
	}
	rows, err := svc.db.QueryContext(ctx,
		"SELECT id, user_name, message_text FROM chat_messages WHERE room=? AND id>? ORDER BY id DESC LIMIT_OFFSET(?, 0)",
		room, sinceID, maxMessages,
	)
	if err != nil {
		return nil, errors.Trace(err)
	}
	defer rows.Close()
	for rows.Next() {
		var m chatroomapi.ChatMessage
		err = rows.Scan(&m.ID, &m.User, &m.Text)
		if err != nil {
			return nil, errors.Trace(err)
		}
		messages = append(messages, m)
	}
	err = rows.Err()
	if err != nil {
		return nil, errors.Trace(err)
	}
	slices.Reverse(messages)

	// Show who is there now, in this room and in the one that the page may have left
	err = svc.Go(ctx, svc.RefreshUsers)
	return messages, errors.Trace(err)
}

/*
LoadMessage returns a message of a room. The page calls it when it gets a Message event without a text.
*/
func (svc *Service) LoadMessage(ctx context.Context, room string, id int) (user string, text string, err error) { // MARKER: LoadMessage
	// An application whose rooms are not open to all checks here whether the user may enter this one
	err = svc.db.QueryRowContext(ctx,
		"SELECT user_name, message_text FROM chat_messages WHERE room=? AND id=?",
		room, id,
	).Scan(&user, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", errors.New("no such message", http.StatusNotFound)
	}
	return user, text, errors.Trace(err)
}

/*
Send stores a message, and sends it to the pages in the room. It returns the ID of the message, without waiting for the
pages to show it.
*/
func (svc *Service) Send(ctx context.Context, room string, user string, text string) (id int, err error) { // MARKER: Send
	if !slices.Contains(rooms, room) {
		return 0, errors.New("no such room", http.StatusNotFound)
	}
	// An application whose users sign in checks here whether the user may send to the room. It takes the name from the claims of the
	// actor, since the page can give any name

	// Store the message before sending it, so that a page that misses it loads it when it connects again
	newID, err := svc.db.InsertReturnID(ctx, "id",
		"INSERT INTO chat_messages (room, user_name, message_text, sent_at) VALUES (?, ?, ?, NOW_UTC())",
		room, user, text,
	)
	if err != nil {
		return 0, errors.Trace(err)
	}
	id = int(newID)
	if room == "confidential" {
		// Send a signal only, on which the page loads the message. A page can keep the label of a room after its user lost access to it
		user, text = "", ""
	}
	// The sender does not wait for the pages to show the message
	err = svc.Go(ctx, func(ctx context.Context) (err error) {
		chatroomapi.NewMulticastTrigger(svc).
			WithOptions(httpingressapi.Select(labelRoom, room), pub.Timeout(20*time.Second)).
			Message(ctx, id, room, user, text)
		return nil
	})
	return id, errors.Trace(err)
}

/*
Demo serves the page of the chat.
*/
func (svc *Service) Demo(w http.ResponseWriter, r *http.Request) (err error) { // MARKER: Demo
	err = svc.WriteResTemplate(w, "demo.html", rooms)
	return errors.Trace(err)
}

/*
RefreshUsers asks the pages in each room for the names of their users, and shows the list in those pages. It runs
periodically, since nothing tells the microservice that a page was closed.
*/
func (svc *Service) RefreshUsers(ctx context.Context) (err error) { // MARKER: RefreshUsers
	jobs := make([]func(ctx context.Context) error, len(rooms))
	for i, room := range rooms {
		jobs[i] = func(ctx context.Context) error {
			svc.refreshRoom(ctx, room)
			return nil
		}
	}
	return errors.Trace(svc.Parallel(ctx, jobs...))
}

// refreshRoom asks the pages in a room who their users are, and shows the list in them.
func (svc *Service) refreshRoom(ctx context.Context, room string) {
	pages := pub.Options(httpingressapi.Select(labelRoom, room), pub.Timeout(2*time.Second))
	var users []string
	for r := range chatroomapi.NewMulticastTrigger(svc).WithOptions(pages).Introduce(ctx, room) {
		user, err := r.Get()
		user = strings.TrimSpace(user)
		if err != nil || user == "" || utf8.RuneCountInString(user) > maxUserLen {
			continue // The page is frozen, gone or in another room by now, or did not answer with a name
		}
		users = append(users, user)
	}
	slices.Sort(users)
	for range chatroomapi.NewMulticastTrigger(svc).WithOptions(pages).ShowUsers(ctx, room, users) {
		// Wait for the pages, since the call ends with ctx
	}
}
