# chatroom.example

**CRITICAL**: This directory is a Microbus microservice. Before performing any task, check for pertinent skills in `.claude/skills/`. Follow the workflow of the most relevant skill.

## Purpose

The `chatroom.example` microservice is the example of a microservice that calls browsers. Its page, `Demo`, keeps a WebSocket
open to the HTTP ingress, and serves three functions: `Message` shows a message in all the pages of a room, `Introduce` tells
the name of the user of the page, and `ShowUsers` shows who is in the room. It follows `.claude/rules/websockets.txt`, whose
example of a page has the same shape as `resources/demo.html`. Change the two together.

## Design notes

**The database is the truth, and an event is a hint.** `Send` stores a message before it sends it to the pages. A page
that misses one, such as while it is offline, loads it when it joins its room again, which it does once it is connected.
`JoinRoom` labels the connection before it reads the messages, so none falls between the two, and a message can then
come both ways. The page tells it by its ID. It fails if the connection was not labeled, so that a page never takes
itself for being in a room whose messages it does not get.

**A message of `#confidential` is only a signal.** A label can stay on a connection after its user lost access, so the
event of that room has no text, and the page calls `LoadMessage`, which is where access is checked. The other rooms are
open, and get the text with the event, which saves each page a call. The page loads the message by its ID. Do not have
it load what is new since the last one instead, which skips a message that becomes visible after one with a higher ID.

**The page shows a room first, and then joins it.** It takes the messages of the new room as soon as they come, and
ignores those of the old one. The room that it shows is the only one that it keeps, and is the one that it joins when it
is connected again. If the call fails, it asks the user to pick the room again.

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

**The page makes one call to join at a time,** each for the room that the page shows by then. Calls that overlap can
take effect in any order, and the page would then be labeled with another room than it shows, ignore all that it gets,
and not know. When the connection drops, the page aborts the call that is under way. It can only label the connection
that is gone, and would hold up the call for the next one, for as long as the network is stuck.

**The status and the notice are apart.** The status says whether the page is connected, and only the callbacks of the client set it. A
call that ends after the connection dropped would otherwise show "Online". Errors of calls go to the notice.

**The IDs of the messages are small numbers,** since the page reads them as JavaScript numbers, which are exact up to 2^53. The
`BIGSERIAL` of CockroachDB makes larger ones, so the column is an `IDENTITY`, which counts.

**The room is the only label,** `chatroom.example.room`. It is named after the hostname, since every microservice can change
the labels of all connections, and another one may have rooms too.

**A message can become visible after one with a higher ID,** when two are sent at the same moment and the database commits them
in the other order. A page that loads the later one first does not load the earlier one again, and relies on its event.

**There is no login.** The visitor types a name, and all rooms are open, so that the tour can start with the page. The
comments in `Connect`, `JoinRoom`, `LoadMessage` and `Send` say where an application checks who the user is. So anyone can
enter `#confidential` here, and send under any name. The page handles a `403` of `JoinRoom`, which the example never returns,
since without it the page of an application that adds the check would connect again and again.

**The rooms are a constant,** since the example is about the pages rather than about managing rooms.

**The database** is opened as in `yellowpages.example`. Without `SQLDataSourceName`, a LOCAL deployment uses the file
`local.sqlite` in the working directory, and tests use a testing database for each app.

**The end-to-end test** uses ports from 23000, a range that this package alone uses. It plays the page over a plain WebSocket.
The JavaScript client has tests of its own in the package of the HTTP ingress, as does the example of a page in the rules, which has
the shape of this one. This page itself is tried by hand.
