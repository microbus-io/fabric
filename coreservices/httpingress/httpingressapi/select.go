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

package httpingressapi

import (
	"net/http"
	"net/url"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/pub"
)

// headerSocketSelect is the header that carries the selector of an event to the HTTP ingress, encoded as a query.
const headerSocketSelect = frame.HeaderPrefix + "Socket-Select"

/*
Select is the option of an event on port :435 that sends it to remote clients, such as browsers and workers, that are
connected to the HTTP ingress over a WebSocket and whose labels match. Fire the event with its generated multicast
trigger. The event goes only to clients that act as the host of the microservice that defines it.

	for r := range chatroomapi.NewMulticastTrigger(svc).
		WithOptions(httpingressapi.Select("room", room)).
		Message(ctx, id, room, user, text) {
		err := r.Get()
		client := frame.Of(r.HTTPResponse).OnBehalfOf()
		// ...
	}

The arguments are the names and the values of labels, in pairs. A client matches if it has every one of the labels. A
name that is given more than once takes any of its values. The ingress refuses an event without any labels with a 400.

	httpingressapi.Select("room", "lobby", "role", "admin") // In the lobby, and an admin
	httpingressapi.Select("room", "lobby", "room", "annex") // In the lobby, or in the annex

Each client that matches gets the event, and its reply is a response of its own. The OnBehalfOf of the response's frame
is the address of the client's connection, which you can give to [Client.ForHost] to call that client alone with
[Client.RelayToSocket]. If no client matches, there are no responses.

The iteration awaits the replies of all clients, so set a [pub.Timeout] in case a client does not reply, which then
yields a 504. An error that a client replies with is yielded with its status. A client whose connection closed before it
got the event is left out. One whose connection closed after, and before it replied, yields a 410 with the fault code
severed, and may have done the work.

To send work to one of many clients, such as a step to a worker, find them with [MulticastClient.FindSockets], pick one,
and call its address.

An odd number of arguments, a name or a value that is not valid, such as an empty value, and a second Select on the same
event are errors. The event is then not sent, and the iteration yields the error, which goes unnoticed if no one iterates.
*/
func Select(labels ...string) pub.Option {
	return func(req *pub.Request) error {
		if req.Header.Get(headerSocketSelect) != "" {
			return errors.New("Select is given twice: name all labels in one", http.StatusBadRequest)
		}
		if len(labels)%2 != 0 {
			return errors.New("Select takes the names and the values of labels in pairs", http.StatusBadRequest)
		}
		selector := url.Values{}
		for i := 0; i < len(labels); i += 2 {
			selector.Add(labels[i], labels[i+1])
		}
		err := validateLabels(selector)
		if err != nil {
			return errors.Trace(err)
		}
		req.Header.Set(headerSocketSelect, selector.Encode())
		return nil
	}
}

// SelectorOf returns the selector that [Select] set on an event, such as for a test to verify it in a mock of
// [Client.RelayToSocket]. It is an error with a 400 status if there is none, or if it names no labels.
func SelectorOf(r *http.Request) (SocketSelector, error) {
	encoded := r.Header.Get(headerSocketSelect)
	if encoded == "" {
		return nil, errors.New("an event for remote clients needs the option httpingressapi.Select, with a label", http.StatusBadRequest)
	}
	parsed, err := url.ParseQuery(encoded)
	if err != nil {
		return nil, errors.New("invalid WebSocket selector: %w", err, http.StatusBadRequest)
	}
	selector := SocketSelector(parsed)
	err = selector.Validate()
	if err != nil {
		return nil, errors.New("invalid WebSocket selector: %w", err, http.StatusBadRequest)
	}
	return selector, nil
}
