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

package chatroomapi

import "github.com/microbus-io/fabric/define"

var _ = define.None

// HINT: This file is the single source of truth for the microservice's API. After editing it, run
// cmd/genservice on the microservice's directory (the parent of this api package) to regenerate client.go,
// intermediate.go, mock.go, mock_test.go, and manifest.yaml. Do not hand-edit those generated files.

// Hostname is the default hostname of the microservice.
const Hostname = "chatroom.example"

// Name is the decorative PascalCase name of the microservice.
const Name = "Chatroom"

// Version is a generation counter bumped on each regeneration, not a semantic version.
const Version = 16

// Description is the human-readable summary of the microservice, surfaced in OpenAPI and discovery.
const Description = `Chatroom is a chat with rooms, whose page gets the messages of its room over a WebSocket.`

// SQLDataSourceName is the connection string of the SQL database. If it is empty, a LOCAL deployment keeps the messages in
// the file local.sqlite in the working directory.
var SQLDataSourceName = define.Config{ // MARKER: SQLDataSourceName
	Name:   "SQLDataSourceName",
	Value:  string(""),
	Secret: true,
}

// Message shows a message in the page, if the page is in the room of the message. If the text is empty, the page gets the
// message with LoadMessage.
var Message = define.OutboundEvent{ // MARKER: Message
	Name: "Message",
	Host: Hostname, Method: "POST", Route: ":435/message",
	In: MessageIn{}, Out: MessageOut{},
}

// MessageIn are the input arguments of Message.
type MessageIn struct { // MARKER: Message
	ID   int    `json:"id,omitzero" jsonschema_description:"ID tells the message apart, and grows with each message"`
	Room string `json:"room,omitzero" jsonschema_description:"Room is the room that the message is for"`
	User string `json:"user,omitzero" jsonschema_description:"User is the name of whoever sent the message, or empty if there is no text"`
	Text string `json:"text,omitzero" jsonschema_description:"Text is what the message says, or empty if the page is to load it"`
}

// MessageOut are the output arguments of Message.
type MessageOut struct { // MARKER: Message
}

// Introduce asks the page for the name of its user. The page returns no name if it is not in the room.
var Introduce = define.OutboundEvent{ // MARKER: Introduce
	Name: "Introduce",
	Host: Hostname, Method: "POST", Route: ":435/introduce",
	In: IntroduceIn{}, Out: IntroduceOut{},
}

// IntroduceIn are the input arguments of Introduce.
type IntroduceIn struct { // MARKER: Introduce
	Room string `json:"room,omitzero" jsonschema_description:"Room is the room whose users are asked for"`
}

// IntroduceOut are the output arguments of Introduce.
type IntroduceOut struct { // MARKER: Introduce
	User string `json:"user" jsonschema_description:"User is the name of the user, or empty if the page is not in the room"`
}

// ShowUsers shows the names of the users in a room in the page, if the page is in that room.
var ShowUsers = define.OutboundEvent{ // MARKER: ShowUsers
	Name: "ShowUsers",
	Host: Hostname, Method: "POST", Route: ":435/show-users",
	In: ShowUsersIn{}, Out: ShowUsersOut{},
}

// ShowUsersIn are the input arguments of ShowUsers.
type ShowUsersIn struct { // MARKER: ShowUsers
	Room  string   `json:"room,omitzero" jsonschema_description:"Room is the room that the users are in"`
	Users []string `json:"users,omitzero" jsonschema_description:"Users are the names of the users, in alphabetical order"`
}

// ShowUsersOut are the output arguments of ShowUsers.
type ShowUsersOut struct { // MARKER: ShowUsers
}

// Connect lets a page open a WebSocket to the HTTP ingress, over which it gets the messages. It returns an allocation, with
// which the page opens the WebSocket.
var Connect = define.Function{ // MARKER: Connect
	Name: "Connect",
	Host: Hostname, Method: "POST", Route: "/connect",
	In: ConnectIn{}, Out: ConnectOut{},
}

// ConnectIn are the input arguments of Connect.
type ConnectIn struct { // MARKER: Connect
}

// ConnectOut are the output arguments of Connect.
type ConnectOut struct { // MARKER: Connect
	Allocation string `json:"allocation" jsonschema_description:"Allocation is the secret that opens the WebSocket, once and within 30 seconds"`
}

// JoinRoom moves a page to a room. From then on, the page gets the messages of that room, and not those of the room that it
// was in before. JoinRoom returns the latest messages of the room, 100 at most, in the order in which they were sent.
var JoinRoom = define.Function{ // MARKER: JoinRoom
	Name: "JoinRoom",
	Host: Hostname, Method: "POST", Route: "/join-room",
	In: JoinRoomIn{}, Out: JoinRoomOut{},
}

// JoinRoomIn are the input arguments of JoinRoom.
type JoinRoomIn struct { // MARKER: JoinRoom
	Address string `json:"address,omitzero" jsonschema_description:"Address is the address of the WebSocket of the page, which the ingress tells the page when the WebSocket opens" dv8:"notzero"`
	Room    string `json:"room,omitzero" jsonschema_description:"Room is the name of the room: general, random, help or confidential" dv8:"notzero"`
	SinceID int    `json:"sinceID,omitzero" jsonschema_description:"SinceID is the ID of the last message that the page loaded, to get only those after it"`
}

// JoinRoomOut are the output arguments of JoinRoom.
type JoinRoomOut struct { // MARKER: JoinRoom
	Messages []ChatMessage `json:"messages" jsonschema_description:"Messages are the messages of the room"`
}

// LoadMessage returns a message of a room. The page calls it when it gets a Message event without a text.
var LoadMessage = define.Function{ // MARKER: LoadMessage
	Name: "LoadMessage",
	Host: Hostname, Method: "POST", Route: "/load-message",
	In: LoadMessageIn{}, Out: LoadMessageOut{},
}

// LoadMessageIn are the input arguments of LoadMessage.
type LoadMessageIn struct { // MARKER: LoadMessage
	Room string `json:"room,omitzero" jsonschema_description:"Room is the name of the room: general, random, help or confidential" dv8:"notzero"`
	ID   int    `json:"id,omitzero" jsonschema_description:"ID tells the message apart" dv8:"notzero"`
}

// LoadMessageOut are the output arguments of LoadMessage.
type LoadMessageOut struct { // MARKER: LoadMessage
	User string `json:"user" jsonschema_description:"User is the name of whoever sent the message"`
	Text string `json:"text" jsonschema_description:"Text is what the message says"`
}

// Send stores a message, and sends it to the pages in the room. It returns the ID of the message, without waiting for the
// pages to show it.
var Send = define.Function{ // MARKER: Send
	Name: "Send",
	Host: Hostname, Method: "POST", Route: "/send",
	In: SendIn{}, Out: SendOut{},
}

// SendIn are the input arguments of Send.
type SendIn struct { // MARKER: Send
	Room string `json:"room,omitzero" jsonschema_description:"Room is the name of the room: general, random, help or confidential" dv8:"notzero"`
	User string `json:"user,omitzero" jsonschema_description:"User is the name of whoever sends the message" dv8:"trim,notzero,len<=32"`
	Text string `json:"text,omitzero" jsonschema_description:"Text is what the message says" dv8:"trim,notzero,len<=1000"`
}

// SendOut are the output arguments of Send.
type SendOut struct { // MARKER: Send
	ID int `json:"id" jsonschema_description:"ID tells the message apart"`
}

// RefreshUsers asks the pages in each room for the names of their users, and shows the list in those pages. It runs
// periodically, since nothing tells the microservice that a page was closed.
var RefreshUsers = define.Ticker{ // MARKER: RefreshUsers
	Name:     "RefreshUsers",
	Interval: "10s",
}

/*
Demo serves the page of the chat.
*/
var Demo = define.Web{ // MARKER: Demo
	Name: "Demo",
	Host: Hostname, Method: "GET", Route: "/demo",
}
