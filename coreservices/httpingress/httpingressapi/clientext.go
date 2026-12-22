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
	"context"
	"io"
	"iter"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
)

/*
WebSockets returns a publisher that sends requests to the remote clients that are connected to the HTTP ingress over a
WebSocket, such as browsers and workers, and whose labels match the selector. Give it to the generated client of the
microservice that defines what the remote clients serve, on port :435.

	lobby, err := httpingressapi.WebSockets(svc, httpingressapi.WSSelector{"room": "lobby"})
	if err != nil {
		return errors.Trace(err)
	}
	for r := range chatroomapi.NewMulticastClient(lobby).OnMessage(ctx, user, text) {
		err := r.Get()
		// ...
	}

It returns an error if the selector is not valid, such as one that names no label.

A client that reconnects has two connections for a moment, and gets a request on the newer one only, or on the older one
if the newer is gone. The connections of a client have the same clientKey, which the client gives at the upgrade, and the
same sub, that of the actor that upgraded them, if any.

A unicast goes to one matching client, picked at random. If it is gone, another is tried. When none is left, the error is a
410 with the fault code websocket_gone, which has the foreman send the step of a workflow again.

A multicast goes to all matching clients, and leaves out those that are gone. It is sent to none of them if a replica of
the ingress fails to look for its connections. It awaits the reply of each, so limit it with [pub.Timeout] if a client may
not answer.

An error that a remote client replies with is returned as an error. The publisher can also be used as is, with the options
of any request. The URL must be on port :435, where the remote clients serve, so that the arguments of an endpoint that the
microservice serves itself are not sent to them by mistake. Of the URL, only the path and the query reach the client, so any
hostname will do.

	res, err := lobby.Request(ctx, pub.POST("https://remote.client:435/on-message"), pub.Body(message))

To send to one connection that is already known, use the ForHost of the generated client instead, with the Host of its [WSConn].
*/
func WebSockets(svc service.Publisher, selector WSSelector) (service.Publisher, error) {
	err := selector.Validate()
	if err != nil {
		return nil, errors.Trace(err)
	}
	return webSocketPublisher{
		request: func(ctx context.Context, options []pub.Option) (*http.Response, error) {
			req, err := newWebSocketRequest(options)
			if err != nil {
				return nil, errors.Trace(err)
			}
			ctx, cancel := req.withTimeout(ctx)
			defer cancel()
			return requestWebSocket(ctx, svc, selector, req)
		},
		publish: func(ctx context.Context, options []pub.Option) iter.Seq[*pub.Response] {
			req, err := newWebSocketRequest(options)
			if err != nil {
				return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, errors.Trace(err)))
			}
			ctx, cancel := req.withTimeout(ctx)
			if !req.Multicast {
				defer cancel()
				return pub.NewSoloResponseQueue(newWebSocketResponse(requestWebSocket(ctx, svc, selector, req)))
			}
			return publishWebSockets(ctx, cancel, svc, selector, req)
		},
	}, nil
}

// webSocketPublisher holds functions rather than the microservice, so that gencreds can follow it from [WebSockets].
type webSocketPublisher struct {
	request func(ctx context.Context, options []pub.Option) (*http.Response, error)
	publish func(ctx context.Context, options []pub.Option) iter.Seq[*pub.Response]
}

// Request sends a request to one of the connections and returns its reply.
func (p webSocketPublisher) Request(ctx context.Context, options ...pub.Option) (*http.Response, error) {
	return p.request(ctx, options)
}

// Publish sends a request to all of the connections and returns an iterator over their replies.
func (p webSocketPublisher) Publish(ctx context.Context, options ...pub.Option) iter.Seq[*pub.Response] {
	return p.publish(ctx, options)
}

// webSocketRequest is a request that can be sent to several connections.
type webSocketRequest struct {
	*pub.Request
	path string // The path and query that the client gets
	body []byte
}

// newWebSocketRequest applies the options to a new request.
func newWebSocketRequest(options []pub.Option) (req *webSocketRequest, err error) {
	r, err := pub.NewRequest(options...)
	if err != nil {
		return nil, errors.Trace(err)
	}
	u, err := httpx.ParseURL(r.URL)
	if err != nil {
		return nil, errors.Trace(err)
	}
	if httpx.EffectivePort(u) != "435" {
		return nil, errors.New("remote clients serve only port 435", "url", r.URL)
	}
	req = &webSocketRequest{
		Request: r,
		path:    u.RequestURI(),
	}
	if r.Method == "ANY" {
		r.Method = "POST"
	}
	if r.Body != nil {
		req.body, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, errors.Trace(err)
		}
	}
	return req, nil
}

// withTimeout bounds the context by the timeout of the request, if it has one.
func (req *webSocketRequest) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if req.Timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, req.Timeout)
}

// newWebSocketResponse joins the reply of a connection and its error.
func newWebSocketResponse(res *http.Response, err error) *pub.Response {
	if err != nil {
		return pub.NewErrorResponse(res, err)
	}
	return pub.NewHTTPResponse(res)
}

// findWebSockets returns the matching connections of all replicas of the ingress. If a replica fails, it returns the error
// along with the connections that the others found.
func findWebSockets(ctx context.Context, svc service.Publisher, selector WSSelector) (connections []WSConn, err error) {
	for r := range NewMulticastClient(svc).WSFind(ctx, selector) {
		found, findErr := r.Get()
		if findErr != nil {
			err = errors.Trace(findErr)
			continue
		}
		connections = append(connections, found...)
	}
	return connections, err
}

// webSocketClients groups the connections by client, each client's newest connection first. A client is known by the
// clientKey and the sub of its connections, so that a page that gives the clientKey of another user's client is not taken
// for that client. A connection without a clientKey is a client of its own.
func webSocketClients(connections []WSConn) (clients [][]string) {
	slices.SortStableFunc(connections, func(a, b WSConn) int {
		return b.ConnectedAt.Compare(a.ConnectedAt)
	})
	index := map[[2]string]int{}
	for _, c := range connections {
		key := [2]string{c.Host, ""}
		clientKey := c.Labels.Values("clientKey")
		if len(clientKey) == 1 {
			key = [2]string{clientKey[0], strings.Join(c.Labels.Values("sub"), " ")}
		}
		i, ok := index[key]
		if !ok {
			i = len(clients)
			index[key] = i
			clients = append(clients, nil)
		}
		clients[i] = append(clients[i], c.Host)
	}
	return clients
}

// sendToWebSocket sends a request to one connection. It reports a connection that is gone, whether the ingress says so or the
// replica that held it is gone with it.
func sendToWebSocket(
	ctx context.Context, svc service.Publisher, host string, req *webSocketRequest,
) (res *http.Response, gone bool, err error) {
	res, err = svc.Request(ctx,
		pub.Method(req.Method),
		func(r *pub.Request) error {
			// Not with pub.URL nor pub.RelativeURL, which would fill the path arguments again, and resolve a .. in them
			r.URL = "https://" + host + ":435" + req.path
			return nil
		},
		pub.CopyHeaders(req.Header.Clone()),
		pub.Body(req.body),
		pub.GrantURL("ANY https://*:435/{path...}"), // Of the ingress, by the host of a connection
	)
	switch errors.FaultCode(err) {
	case "websocket_gone", "ack_timeout":
		return nil, true, errors.Trace(err)
	}
	return res, false, err // No trace
}

// requestWebSocket sends a request to the matching clients one by one, in random order, until one is not gone. It tries the
// connections of a client newest first.
func requestWebSocket(
	ctx context.Context, svc service.Publisher, selector WSSelector, req *webSocketRequest,
) (*http.Response, error) {
	connections, findErr := findWebSockets(ctx, svc, selector)
	clients := webSocketClients(connections)
	rand.Shuffle(len(clients), func(i, j int) {
		clients[i], clients[j] = clients[j], clients[i]
	})
	for _, hosts := range clients {
		for _, host := range hosts {
			res, gone, err := sendToWebSocket(ctx, svc, host, req)
			if !gone {
				return res, errors.Trace(err)
			}
		}
	}
	if findErr != nil {
		return nil, errors.Trace(findErr)
	}
	return nil, errors.New("no WebSocket client matches the selector", http.StatusGone, "[websocket_gone]")
}

// publishWebSockets sends a request to all matching clients in parallel, and cancels the context once all have replied. It
// tries the connections of a client newest first, until one is not gone. It returns when the requests are on their way,
// whether or not the replies are iterated.
func publishWebSockets(
	ctx context.Context, cancel context.CancelFunc, svc service.Publisher, selector WSSelector, req *webSocketRequest,
) iter.Seq[*pub.Response] {
	connections, err := findWebSockets(ctx, svc, selector)
	if err != nil {
		cancel()
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, errors.Trace(err)))
	}
	clients := webSocketClients(connections)
	queue := pub.NewResponseQueue(len(clients))
	var sending sync.WaitGroup
	for _, hosts := range clients {
		sending.Go(func() {
			for _, host := range hosts {
				res, gone, err := sendToWebSocket(ctx, svc, host, req)
				if !gone {
					queue.Push(newWebSocketResponse(res, err))
					return
				}
			}
		})
	}
	go func() {
		sending.Wait()
		cancel()
		queue.Close()
	}()
	return queue.Q()
}
