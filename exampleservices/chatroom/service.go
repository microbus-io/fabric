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
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync"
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

// rooms are the rooms of the chat.
var rooms = []string{"general", "random", "help"}

/*
Service implements the chatroom.example microservice.

The page of the chat gets the messages of its room over a WebSocket, and makes its own calls over HTTP.
*/
type Service struct {
	*Intermediate // IMPORTANT: Do not remove

	db *sequel.DB

	mux   sync.Mutex
	shown map[string][]string // By room, the users that this replica showed last in its pages
}

// OnStartup is called when the microservice is started up. It opens the database and applies its migrations.
func (svc *Service) OnStartup(ctx context.Context) (err error) {
	svc.shown = map[string][]string{}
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
Connect lets a page open a WebSocket to the HTTP ingress, and returns the key with which it does.
*/
func (svc *Service) Connect(ctx context.Context, clientKey string) (socketKey string, err error) { // MARKER: Connect
	// An application whose users sign in checks here whether this one may use the chat, and returns an error if not
	socketKey, err = httpingressapi.NewClient(svc).AllocateSocket(ctx, chatroomapi.Hostname, clientKey)
	return socketKey, errors.Trace(err)
}

/*
JoinRoom has a page get the messages of a room from now on, and no longer those of the room that it was in. It returns the
latest messages of the room, 100 at most, in the order in which they were sent.
*/
func (svc *Service) JoinRoom(ctx context.Context, clientKey string, room string, sinceID int) (messages []chatroomapi.ChatMessage, err error) { // MARKER: JoinRoom
	if !slices.Contains(rooms, room) {
		return nil, errors.New("no such room", http.StatusNotFound)
	}
	// An application whose rooms are not open to all checks here whether the user may enter this one

	// The page gets what is sent from now on. Label it before loading the messages, so that none falls between the two
	selector := httpingressapi.SocketSelector{"clientKey": clientKey}
	for r := range httpingressapi.NewMulticastClient(svc).SetSocketLabels(ctx, selector, httpingressapi.SocketLabels{"room": room}) {
		err = r.Get()
		if err != nil {
			return nil, errors.Trace(err)
		}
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
	err = svc.Go(ctx, func(ctx context.Context) (err error) {
		return svc.refreshUsers(ctx, room)
	})
	return messages, errors.Trace(err)
}

/*
Send sends a message to a room, and returns its ID.
*/
func (svc *Service) Send(ctx context.Context, room string, user string, text string) (id int, err error) { // MARKER: Send
	if !slices.Contains(rooms, room) {
		return 0, errors.New("no such room", http.StatusNotFound)
	}
	// Stored before it is sent, so that a page that misses it loads it when it connects again
	newID, err := svc.db.InsertReturnID(ctx, "id",
		"INSERT INTO chat_messages (room, user_name, message_text, sent_at) VALUES (?, ?, ?, NOW_UTC())",
		room, user, text,
	)
	if err != nil {
		return 0, errors.Trace(err)
	}
	id = int(newID)
	// The sender does not wait for the pages to show the message
	err = svc.Go(ctx, func(ctx context.Context) (err error) {
		chatroomapi.NewMulticastTrigger(svc).
			WithOptions(httpingressapi.Select("room", room), pub.Timeout(20*time.Second)).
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
RefreshUsers asks the pages who their users are, and shows it in those of a room if it changed. No one tells the microservice
that a page is gone.
*/
func (svc *Service) RefreshUsers(ctx context.Context) (err error) { // MARKER: RefreshUsers
	return errors.Trace(svc.refreshUsers(ctx, ""))
}

// refreshUsers asks the pages of each room who their users are, and shows it in them if it changed, or if a user joined the room.
func (svc *Service) refreshUsers(ctx context.Context, joinedRoom string) (err error) {
	jobs := make([]func(ctx context.Context) error, len(rooms))
	for i, room := range rooms {
		jobs[i] = func(ctx context.Context) error {
			pages := pub.Options(httpingressapi.Select("room", room), pub.Timeout(2*time.Second))
			var users []string
			for r := range chatroomapi.NewMulticastTrigger(svc).WithOptions(pages).Introduce(ctx) {
				user, err := r.Get() // A page that is frozen or gone is left out
				user = strings.TrimSpace(user)
				if err == nil && user != "" && utf8.RuneCountInString(user) <= maxUserLen { // A page can answer anything
					users = append(users, user)
				}
			}
			slices.Sort(users)
			svc.mux.Lock()
			isChanged := !slices.Equal(users, svc.shown[room])
			svc.shown[room] = users
			svc.mux.Unlock()
			if !isChanged && room != joinedRoom {
				return nil
			}
			for range chatroomapi.NewMulticastTrigger(svc).WithOptions(pages).ShowUsers(ctx, room, users) {
				// Wait for the pages, since the call ends with ctx
			}
			return nil
		}
	}
	return errors.Trace(svc.Parallel(ctx, jobs...))
}
