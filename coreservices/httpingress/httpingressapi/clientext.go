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
AllSockets returns a router that sends each request to all the remote clients that are connected to the HTTP ingress over a
WebSocket, such as browsers and workers, and whose labels match the selector. Give it to the generated multicast trigger of
the microservice that defines the events that the remote clients serve, on port :435.

	lobby, err := httpingressapi.AllSockets(svc, httpingressapi.SocketSelector{"room": "lobby"})
	if err != nil {
		return errors.Trace(err)
	}
	for r := range chatroomapi.NewMulticastTrigger(lobby).OnMessage(ctx, user, text) {
		err := r.Get()
		// ...
	}

It returns an error if the selector is not valid, such as one that names no label.

A request goes to every matching client, and leaves out those that are gone. It is sent to none of them if a replica of the
ingress fails to look for its connections. Publish returns the reply of each. It awaits the reply of each, so limit it with
[pub.Timeout] if a client may not answer. The requests end with the context, as any call does, so range over the replies
before a handler returns, or fire and forget in svc.Go. Request returns an error, since it would return one reply of many:
take [AnySocket] to send to one client.

A client that reconnects has two connections for a moment, and gets a request on the newer one only, or on the older one if
the newer is gone. The connections of a client have the same clientKey, which the client gives at the upgrade, and the same
sub, that of the actor that upgraded them, if any.

An error that a remote client replies with is returned as an error. The router can also be used as is, with the options of
any request. The URL must be on port :435, where the remote clients serve, so that the arguments of an endpoint that the
microservice serves itself are not sent to them by mistake. Of the URL, only the path and the query reach the client. Name the
host of the ingress in it, whose relay the router is granted already, so that the caller is granted nothing more, and declare
pub.Grant(httpingressapi.RelayToSocket) when the URL is known only at run time.

	for r := range lobby.Publish(ctx, pub.POST("https://http.ingress.core:435/on-message"), pub.Body(message)) {
		// ...
	}
*/
func AllSockets(svc service.Publisher, selector SocketSelector) (service.Publisher, error) {
	err := selector.Validate()
	if err != nil {
		return nil, errors.Trace(err)
	}
	publish := func(ctx context.Context, options []pub.Option) iter.Seq[*pub.Response] {
		req, err := newWebSocketRequest(options)
		if err != nil {
			return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, errors.Trace(err)))
		}
		ctx, cancel := req.withTimeout(ctx)
		return publishWebSockets(ctx, cancel, svc, selector, req)
	}
	return webSocketPublisher{
		request: func(ctx context.Context, options []pub.Option) (*http.Response, error) {
			return nil, errors.New("AllSockets sends to every matching client: use Publish, or AnySocket to send to one")
		},
		publish: publish,
	}, nil
}

/*
AnySocket returns a router that sends each request to one of the remote clients that are connected to the HTTP ingress over a
WebSocket, and whose labels match the selector, picked at random, such as a step of a workflow to one of many workers. Give it to
the generated multicast trigger of the microservice that defines the events that the remote clients serve, on port :435.

	worker, err := httpingressapi.AnySocket(svc, httpingressapi.SocketSelector{"kind": "gpu"})
	if err != nil {
		return errors.Trace(err)
	}
	for r := range gatewayapi.NewMulticastTrigger(worker).OnStep(ctx, step) {
		result, err := r.Get()
		// ...
	}

It returns an error if the selector is not valid, such as one that names no label.

If the client is gone, another is tried. When none is left, the error is a 410 with the fault code websocket_gone, which has the
foreman send the step of a workflow again. Request returns the reply of the client, and Publish yields it alone. The rest is as
[AllSockets] describes.
*/
func AnySocket(svc service.Publisher, selector SocketSelector) (service.Publisher, error) {
	err := selector.Validate()
	if err != nil {
		return nil, errors.Trace(err)
	}
	request := func(ctx context.Context, options []pub.Option) (*http.Response, error) {
		req, err := newWebSocketRequest(options)
		if err != nil {
			return nil, errors.Trace(err)
		}
		ctx, cancel := req.withTimeout(ctx)
		defer cancel()
		return requestWebSocket(ctx, svc, selector, req)
	}
	return webSocketPublisher{
		request: request,
		publish: func(ctx context.Context, options []pub.Option) iter.Seq[*pub.Response] {
			return pub.NewSoloResponseQueue(newWebSocketResponse(request(ctx, options)))
		},
	}, nil
}

// webSocketPublisher holds functions rather than the microservice, so that gencreds can follow it from [AllSockets] and
// [AnySocket].
type webSocketPublisher struct {
	request func(ctx context.Context, options []pub.Option) (*http.Response, error)
	publish func(ctx context.Context, options []pub.Option) iter.Seq[*pub.Response]
}

// Request sends a request to the connections and returns a reply.
func (p webSocketPublisher) Request(ctx context.Context, options ...pub.Option) (*http.Response, error) {
	return p.request(ctx, options)
}

// Publish sends a request to the connections and returns an iterator over their replies.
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
func findWebSockets(ctx context.Context, svc service.Publisher, selector SocketSelector) (connections []Socket, err error) {
	for r := range NewMulticastClient(svc).FindSockets(ctx, selector) {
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
func webSocketClients(connections []Socket) (clients [][]string) {
	slices.SortStableFunc(connections, func(a, b Socket) int {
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
		pub.Grant(RelayToSocket), // Whatever connection the extension segment of the host names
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
	ctx context.Context, svc service.Publisher, selector SocketSelector, req *webSocketRequest,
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
// tries the connections of a client newest first, until one is not gone. It returns once it has found the connections, and
// sends on goroutines of its own, on ctx, so a request that has not gone out when ctx ends is not sent, as with any call.
func publishWebSockets(
	ctx context.Context, cancel context.CancelFunc, svc service.Publisher, selector SocketSelector, req *webSocketRequest,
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
