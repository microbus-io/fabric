# chatroom.example

**CRITICAL**: This directory is a Microbus microservice. Before performing any task, check for pertinent skills in `.claude/skills/`. Follow the workflow of the most relevant skill.

## Purpose

The `chatroom.example` microservice is the example of a microservice that calls browsers. Its page, `Demo`, keeps a WebSocket
open to the HTTP ingress, and serves three functions: `Message` shows a message in all the pages of a room, `Introduce` tells
the name of the user of the page, and `ShowUsers` shows who is in the room. It follows `.claude/rules/websockets.txt`, whose
example of a page has the same shape as `resources/demo.html`. Change the two together.

## Design notes

**The database is the truth, and an event is a hint.** `Send` stores a message before it sends it to the pages. A page that
misses one, such as while it is offline, loads it when it joins its room again, which it does for each new connection.
`JoinRoom` labels the connection before it reads the messages, so none falls between the two, and a message can then come
both ways. The page tells it by its ID.

**The microservice finds out who is in a room, and tells the pages.** It asks the pages of a room for the names of their users,
which shows that a call to a page can have a result, and shows the list in them if it changed. It does so when a page joins a
room, which it learns from `JoinRoom`, and every 10 seconds (`RefreshUsers`), since nothing tells it that a page is gone: the
ingress announces no connects or disconnects. Do not have the pages ask for the list instead, since a room would then get the
square of its number of pages in calls. A page that does not answer within 2 seconds, such as one whose window is frozen, is
left out.

**Each replica remembers the lists that it showed last** (`shown`), and refreshes on its own. The replica that showed a list
last is the one that notices when it is out of date, so the replicas need not agree on one. A page that joins gets the list
even if it is the same.

**The room is the only label.** Two microservices can both have a `room`, since an event is only for the clients that act as
its host.

**A message can become visible after one with a higher ID,** when two are sent at the same moment and the database commits them
in the other order. A page that loads the later one first does not load the earlier one again, and relies on its event.

**There is no login.** The visitor types a name, and all rooms are open, so that the tour can start with the page. The
comments in `Connect` and `JoinRoom` say where an application checks who the user is. A label is a means to find a page, and
not a security boundary, so an application that must hide a message from a user who lost access sends a signal instead, and
has the page fetch the message.

**The rooms are a constant,** since the example is about the pages rather than about managing rooms.

**The database** is opened as in `yellowpages.example`. Without `SQLDataSourceName`, a LOCAL deployment uses the file
`local.sqlite` in the working directory, and tests use a testing database for each app.

**The end-to-end test** uses ports from 23000, a range that this package alone uses. It plays the page over a plain WebSocket.
The JavaScript client has tests of its own in the package of the HTTP ingress, and the page is tried by hand.
