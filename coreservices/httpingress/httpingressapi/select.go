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
Select is the option of an event on port :435 that sends it to the remote clients that are connected to the HTTP ingress over
a WebSocket, such as browsers and workers, and whose labels match. Fire the event with its generated multicast trigger.

	for r := range chatroomapi.NewMulticastTrigger(svc).
		WithOptions(httpingressapi.Select("room", room)).
		Message(ctx, id, room, user, text) {
		err := r.Get()
		client := frame.Of(r.HTTPResponse).OnBehalfOf()
		// ...
	}

The arguments are the names and the values of labels, in pairs. A client matches if it has every one of the labels. A value may
be a slice, of which the client has any.

	httpingressapi.Select("room", "lobby", "role", "admin")    // In the lobby, and an admin
	httpingressapi.Select("room", []string{"lobby", "annex"}) // In the lobby, or in the annex
	httpingressapi.Select("sub", actor.Sub, "clientKey", key)  // One client of the user

The event is for the clients that act as the host that it is sent to only, which is that of the microservice that defines it. It
fails with a 400 if another hostname is given.
See [SocketSelector] for the labels that the ingress sets itself.

Each client that matches gets the event, and its reply is a response of its own, whose frame tells which client it is
from. Its OnBehalfOf is the address of the client's connection, which can be given to [Client.ForHost] to call
[Client.RelayToSocket]. An error that the client replies with is an error with its status. A client that is gone is left out. The
replies of all are awaited, so limit the time with [pub.Timeout] if a client may not reply: it then yields a 504. If no client
matches, there are no responses.

To send work to one of many clients, such as a step to a worker, find them with [MulticastClient.FindSockets], pick one, and
call its address.

The event fails before it is sent if a name or a value is not valid, or if there is none.
*/
func Select(labels ...any) pub.Option {
	return func(req *pub.Request) error {
		if req.Header.Get(headerSocketSelect) != "" {
			return errors.New("Select is given twice: name all labels in one", http.StatusBadRequest)
		}
		if len(labels) == 0 || len(labels)%2 != 0 {
			return errors.New("Select takes the names and the values of labels in pairs", http.StatusBadRequest)
		}
		selector := url.Values{}
		for i := 0; i < len(labels); i += 2 {
			name, ok := labels[i].(string)
			if !ok || !validLabelName(name) {
				return errors.New("invalid name of WebSocket label '%v'", labels[i], http.StatusBadRequest)
			}
			if selector.Has(name) {
				return errors.New("WebSocket label '%s' is given twice: give its values as a slice", name, http.StatusBadRequest)
			}
			values, err := labelValues(labels[i+1])
			if err != nil {
				return errors.New("invalid value of WebSocket label '%s'", name, http.StatusBadRequest, err)
			}
			if len(values) == 0 {
				return errors.New("no values of WebSocket label '%s'", name, http.StatusBadRequest)
			}
			selector[name] = values
		}
		req.Header.Set(headerSocketSelect, selector.Encode())
		return nil
	}
}

// SelectorOf returns the selector that [Select] set on an event, such as for a test to verify it in a mock of
// [Client.RelayToSocket]. It is an error with a 400 status if there is none.
func SelectorOf(r *http.Request) (SocketSelector, error) {
	encoded := r.Header.Get(headerSocketSelect)
	if encoded == "" {
		return nil, errors.New("an event for remote clients needs the option httpingressapi.Select", http.StatusBadRequest)
	}
	parsed, err := url.ParseQuery(encoded)
	if err != nil {
		return nil, errors.New("invalid WebSocket selector", http.StatusBadRequest, err)
	}
	selector := make(SocketSelector, len(parsed))
	for name, values := range parsed {
		selector[name] = values
	}
	err = selector.Validate()
	if err != nil {
		return nil, errors.New("invalid WebSocket selector", http.StatusBadRequest, err)
	}
	return selector, nil
}
