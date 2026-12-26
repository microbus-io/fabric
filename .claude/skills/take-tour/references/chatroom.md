# Chatroom

The `chatroom.example` microservice demonstrates how a microservice calls the pages of browsers. Its page keeps a WebSocket open to the HTTP ingress, and serves three functions, much as a microservice would. Sending a message stores it in a SQL database, then calls `Message` in all the pages that are in the room. To find out who is in a room, the microservice calls `Introduce` in the same pages, and each answers with the name of its user. It then calls `ShowUsers` in them with the list, when a page joins a room and every 10 seconds. The page makes its own calls over plain HTTP.

Explain the microservice to the user and present the following link for them to experiment with in their browser:

- http://localhost:8080/chatroom.example/demo - the chat page

Suggest that the user:

- Open the page in two windows, side by side, and send messages from one to the other.
- Move one window to another room, and see the list of who is there change at once in the other.
- Send a message in `#confidential`. The pages get only a signal there, and load the message over HTTP, which is where an application checks access. The network panel of the browser shows the difference.
- Change the name in one window, or close it, and see the list in the other follow within 10 seconds.
- Stop the example app and start it again, with the pages open. They connect again on their own, and load what they missed.

If the page stays at "Connecting...", check that `config.yaml` does not turn off `WebSocketsEnabled` of `http.ingress.core`, and restart the app.

**Explore more** (offer, optional): prepare and show an overview of the microservice's features; the user may ask to see the full implementation code of any feature (show the full code, not just signatures).

Return to the Example Menu.
