# chatroom.example

**CRITICAL**: This directory is a Microbus microservice. Before performing any task, check for pertinent skills in `.claude/skills/`. Follow the workflow of the most relevant skill.

## Purpose

The `chatroom.example` microservice is the example of a microservice that calls browsers. Its page, `Demo`, keeps a WebSocket
open to the HTTP ingress, and serves three functions: `Message` shows a message in all the pages of a room, `Introduce` tells
the name of the user of the page, and `ShowUsers` shows who is in the room. It follows `.claude/rules/websockets.txt`, whose
example of a page has the same shape as `resources/demo.html`. Change the two together.

## Design notes

**The database is the truth, and an event is a hint.** `Send` stores a message before it sends it to the pages. A page that
misses one, such as while it is offline, loads it when it is in its room again, which it joins for each new connection. The page
loads the messages once its connection is labeled, so none falls between the two, and a message can then come both ways. The page
tells it by its ID.

**The page moves when it hears of its label.** `JoinRoom` only labels the page, with `room!`, whose bang has the ingress tell the
page. `onLabelsChanged` then shows the room and calls `GetMessages`. This takes a call more than if `JoinRoom` returned the
messages. In return, the page changes in order with the messages that it gets, and shows the room that it is in whoever moved it
there, also if two calls to join took effect in the other order. A user whose click was overtaken so sees it, and clicks again.

**Each call to the pages names its room, and the page checks it.** A call can be on its way while the page moves. Without the
check in `Introduce`, the page would be listed in the room that it left, until the next refresh.

**The microservice finds out who is in a room, and tells the pages.** `RefreshUsers` asks the pages of each room for the names of
their users, which shows that a call to a page can have a result, and shows the list in them. It runs every 10 seconds, since
nothing tells the microservice that a page is gone: the ingress announces no connects or disconnects. It also runs when a page
joins a room, for all the rooms, since it is not known which one the page left. Do not have the pages ask for the list instead,
since a room would then get the square of its number of pages in calls. A page that does not answer within 2 seconds, such as
one whose window is frozen, is left out.

**The list is sent at every refresh, also if it did not change.** Do not send only the changes. Two refreshes can overlap, and a
page can miss a list or get the older of two last. It would then show the wrong users until the next change, since the
microservice, comparing with what it sent, finds nothing to correct.

**The page has one room, and only its label changes it.** Do not keep the room that the user picked apart from it, to
join that one when a new connection opens. A pick can fail, or succeed after a later one, and each such reply would have
to tell whether it may still change either. A pick that fails, or that is made while the page is offline or changes its
connection, has the user pick again. A page whose label is removed is in no room, and joins none when it connects again.
Nothing in this microservice removes the label, but the page is an example.

**The room is a new object each time that the page hears of its label,** also if it is the same room, so that the reply
to an earlier load, or its error, is dropped. The name does not tell them apart: a user can leave a room and come back
while a call is on its way, and its reply would then move the new cursor past messages that the page no longer shows.

**The status and the notice are apart.** The status says whether the page is connected, and only the callbacks of the client set it. A
call that ends after the connection dropped would otherwise show "Online". Errors of calls go to the notice.

**The IDs of the messages are small numbers,** since the page reads them as JavaScript numbers, which are exact up to 2^53. The
`BIGSERIAL` of CockroachDB makes larger ones, so the column is an `IDENTITY`, which counts.

**The room is the only label.** Two microservices can both have a `room!`, since an event is only for the clients that act as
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
The JavaScript client has tests of its own in the package of the HTTP ingress, as does the example of a page in the rules, which has
the shape of this one. This page itself is tried by hand.
