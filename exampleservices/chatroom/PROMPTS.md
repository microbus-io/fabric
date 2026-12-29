## Chatroom

Create `chatroom.example`, an example microservice of a chat with four fixed rooms, `general`, `random`, `help` and `confidential`,
that shows how a microservice calls the pages of browsers over the WebSockets of the HTTP ingress.

- Keep the messages in a SQL database, as `.claude/rules/sequel.txt` describes, with an index by room and ID.
- `Connect() (allocation)` lets a page open a WebSocket, with `AllocateSocket` of the HTTP ingress.
- `JoinRoom(address, room, sinceID) (messages)` labels the connection of the page at the address with the room, by the
  label `chatroom.example.room`, with `LabelSocket` of the HTTP ingress, and then returns the messages of the room after
  `sinceID`, the latest 100 at most, in order. An unknown room is a 404. An error of `LabelSocket` is returned, for the
  page to try again.
- `Send(room, user, text) (id)` stores a message, then fires `Message` at the pages of the room, without waiting for
  them. For `confidential`, it leaves out the user and the text, and the page calls `LoadMessage(room, id) (user, text)`
  for them. A message that is not in the room is a 404.
- `Message(id, room, user, text)` is served by the page on port `:435`.
- `Introduce(room) (user)` and `ShowUsers(room, users)` are served by the page on port `:435`. The first returns the name
  of its user, or no name if the page is not in the room, and the second shows who is in the room.
- `RefreshUsers` is a ticker of 10 seconds. For each room, it fires `Introduce` at the pages, waits up to 2 seconds for
  their replies, checks the names, since a page can answer anything, sorts them, and fires `ShowUsers`, also if
  nothing changed. `JoinRoom` runs it too, in the background.
- `Demo` serves the page at `/demo`: a name, by default a common first name and an initial, such as "Bob W", a button
  for each room, such as "#general", who is in the room, the messages, and a form to send one. It uses
  `/sockets/client.js`. It joins the room that it shows when it is connected, at first the first one. When the user
  picks another room, it shows that one, and then joins it. It makes one call to join at a time, in a queue. If one
  fails, it asks the user to pick the room again. On a `403`, which only an application that checks access returns, it
  clears the room and stays connected. It shows whether it is connected apart from errors of calls. It
  ignores a message of another room, and shows the latest 100 messages at most.
- Do not require a login. Say in comments where an application checks who the user is.
