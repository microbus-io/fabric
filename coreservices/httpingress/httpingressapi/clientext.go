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
	"fmt"
	"io"
	"iter"
	"math/rand/v2"
	"net/http"
	"sync"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/service"
)

/*
WebSockets returns a publisher that sends requests to the remote clients that are connected to the HTTP ingress over a
WebSocket, such as browsers and workers, and whose labels match. Give it to the generated client of the microservice that
defines what the remote clients serve, on port :435.

	lobby := httpingressapi.WebSockets(svc, "room", "lobby")
	for r := range chatroomapi.NewMulticastClient(lobby).OnMessage(ctx, user, text) {
		err := r.Get()
		// ...
	}

The labels are pairs of a name and a value. A connection matches if it has all the names, with one of the values that are given
for each.

	httpingressapi.WebSockets(svc, "room", "lobby", "role", "admin") // In the lobby, and an admin
	httpingressapi.WebSockets(svc, "room", "lobby", "room", "annex") // In the lobby, or in the annex

A unicast goes to one matching connection, picked at random. If it is gone, another is tried. When none is left, the error is a 410
with the fault code websocket_gone, which has the foreman send the step of a workflow again.

A multicast goes to all matching connections, and leaves out those that are gone. It is sent to none of them if a replica of the
ingress fails to look for its connections. It awaits the reply of each, so limit it with [pub.Timeout] if a client may not answer.

An error that a remote client replies with is returned as an error. The publisher can also be used as is, with the options of any
request. The URL must be on port :435, where the remote clients serve, so that the arguments of an endpoint that the microservice
serves itself are not sent to them by mistake. Of the URL, only the path and the query reach the client, so any hostname will do.

	res, err := lobby.Request(ctx, pub.POST("https://remote.client:435/on-message"), pub.Body(message))

To send to one connection that is already known, use the ForHost of the generated client instead, with the Host of its [WSConn].
*/
func WebSockets(svc service.Publisher, labels ...any) service.Publisher {
	selector, labelsErr := webSocketSelector(labels)
	return webSocketPublisher{
		request: func(ctx context.Context, options []pub.Option) (*http.Response, error) {
			if labelsErr != nil {
				return nil, errors.Trace(labelsErr)
			}
			req, err := newWebSocketRequest(options)
			if err != nil {
				return nil, errors.Trace(err)
			}
			ctx, cancel := req.withTimeout(ctx)
			defer cancel()
			return requestWebSocket(ctx, svc, selector, req)
		},
		publish: func(ctx context.Context, options []pub.Option) iter.Seq[*pub.Response] {
			if labelsErr != nil {
				return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, errors.Trace(labelsErr)))
			}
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
	}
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

// webSocketSelector makes a selector out of pairs of a label's name and value.
func webSocketSelector(labels []any) (selector map[string][]string, err error) {
	if len(labels) == 0 || len(labels)%2 != 0 {
		return nil, errors.New("labels must be pairs of a name and a value")
	}
	selector = make(map[string][]string, len(labels)/2)
	for i := 0; i < len(labels); i += 2 {
		name, ok := labels[i].(string)
		if !ok {
			return nil, errors.New("name of label must be a string, not %T", labels[i])
		}
		selector[name] = append(selector[name], fmt.Sprint(labels[i+1]))
	}
	return selector, nil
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

// findWebSockets returns the hosts of the matching connections of all replicas of the ingress. If a replica fails, it returns
// the error along with the hosts that the others found.
func findWebSockets(ctx context.Context, svc service.Publisher, selector map[string][]string) (hosts []string, err error) {
	for r := range NewMulticastClient(svc).WSFind(ctx, selector) {
		connections, findErr := r.Get()
		if findErr != nil {
			err = errors.Trace(findErr)
			continue
		}
		for _, connection := range connections {
			hosts = append(hosts, connection.Host)
		}
	}
	return hosts, err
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

// requestWebSocket sends a request to the matching connections one by one, in random order, until one is not gone.
func requestWebSocket(
	ctx context.Context, svc service.Publisher, selector map[string][]string, req *webSocketRequest,
) (*http.Response, error) {
	hosts, findErr := findWebSockets(ctx, svc, selector)
	rand.Shuffle(len(hosts), func(i, j int) {
		hosts[i], hosts[j] = hosts[j], hosts[i]
	})
	for _, host := range hosts {
		res, gone, err := sendToWebSocket(ctx, svc, host, req)
		if !gone {
			return res, errors.Trace(err)
		}
	}
	if findErr != nil {
		return nil, errors.Trace(findErr)
	}
	return nil, errors.New("no WebSocket client matches the labels", http.StatusGone, "[websocket_gone]")
}

// publishWebSockets sends a request to all matching connections in parallel, and cancels the context once all have replied. It
// returns when the requests are on their way, whether or not the replies are iterated.
func publishWebSockets(
	ctx context.Context, cancel context.CancelFunc, svc service.Publisher, selector map[string][]string, req *webSocketRequest,
) iter.Seq[*pub.Response] {
	hosts, err := findWebSockets(ctx, svc, selector)
	if err != nil {
		cancel()
		return pub.NewSoloResponseQueue(pub.NewErrorResponse(nil, errors.Trace(err)))
	}
	queue := pub.NewResponseQueue(len(hosts))
	var sending sync.WaitGroup
	for _, host := range hosts {
		sending.Go(func() {
			res, gone, err := sendToWebSocket(ctx, svc, host, req)
			if !gone {
				queue.Push(newWebSocketResponse(res, err))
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
