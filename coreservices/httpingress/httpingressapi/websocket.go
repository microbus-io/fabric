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
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/pub"
)

// WebSocketProtocol is the versioned subprotocol for HTTP messages over WebSocket.
const WebSocketProtocol = "microbus.v1"

var socketIDPattern = regexp.MustCompile(`^(id-[a-z0-9]+)-[a-f0-9]{32}$`)

func (c Client) forSocket(conn string) (Client, error) {
	match := socketIDPattern.FindStringSubmatch(conn)
	if match == nil {
		return Client{}, errors.New("invalid WebSocket connection ID", http.StatusBadRequest)
	}
	return c.ForHost(match[1] + "." + c.host), nil
}

// Do sends an HTTP request to a WebSocket connection and returns the client's reply.
// The URL is treated as in a call to a microservice.
func (c Client) Do(ctx context.Context, conn string, req *http.Request) (*http.Response, error) {
	c, err := c.forSocket(conn)
	if err != nil {
		return nil, err
	}
	if req == nil || req.URL == nil || req.URL.Opaque != "" {
		return nil, errors.New("invalid WebSocket request URL", http.StatusBadRequest)
	}
	// Resolve dot segments within the connection
	path := (&url.URL{Path: "/"}).ResolveReference(req.URL).RequestURI()
	relayPort, _, _ := strings.Cut(WebSocketRequest.Route, "/")
	target := httpx.JoinHostAndPath(c.host, relayPort+"/"+conn+path)
	c.opts = slices.Concat(c.opts, []pub.Option{pub.CopyHeaders(req.Header.Clone()), pub.URL(target)})
	return c.WebSocketRequest(ctx, req.Method, "", req.Body)
}

// GetConnection looks up a WebSocket on its owning ingress replica.
func (c Client) GetConnection(ctx context.Context, conn string) (SocketConnection, error) {
	c, err := c.forSocket(conn)
	if err != nil {
		return SocketConnection{}, err
	}
	return c.GetWebSocket(ctx, conn)
}

// ChangeConnectionLabels changes labels on the replica that owns the WebSocket.
func (c Client) ChangeConnectionLabels(ctx context.Context, conn string, add, remove map[string][]string) error {
	c, err := c.forSocket(conn)
	if err != nil {
		return err
	}
	return c.UpdateWebSocketLabels(ctx, conn, add, remove)
}

// ListConnections lists the connections on every ingress replica that match the label selector.
// It fails rather than return a partial list when any replica fails to answer.
func (c Client) ListConnections(ctx context.Context, selector map[string][]string) ([]SocketConnection, error) {
	multicast := MulticastClient{
		svc:  c.svc,
		host: c.host,
		opts: c.opts,
	}
	var connections []SocketConnection
	for res := range multicast.ListWebSockets(ctx, selector) {
		listed, err := res.Get()
		if err != nil {
			return nil, err // No trace
		}
		connections = append(connections, listed...)
	}
	slices.SortFunc(connections, func(a, b SocketConnection) int { return strings.Compare(a.ID, b.ID) })
	return connections, nil
}

// CloseConnection closes a WebSocket on its owning ingress replica.
func (c Client) CloseConnection(ctx context.Context, conn string) error {
	c, err := c.forSocket(conn)
	if err != nil {
		return err
	}
	return c.CloseWebSocket(ctx, conn)
}
