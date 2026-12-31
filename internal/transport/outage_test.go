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

package transport

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
	natsserver "github.com/nats-io/nats-server/v2/server"
)

// outageNATS is a NATS server that a test takes down and brings back on the same port.
type outageNATS struct {
	t    *testing.T
	srv  *natsserver.Server
	port int
}

func startOutageNATS(t *testing.T) *outageNATS {
	srv := startPoolTestNATS(t, nil) // Sets the environment too
	return &outageNATS{t: t, srv: srv, port: srv.Addr().(*net.TCPAddr).Port}
}

// down stops the server, and returns once the connection finds out.
func (o *outageNATS) down(conn *Conn) {
	o.t.Helper()
	o.srv.Shutdown()
	o.srv.WaitForShutdown()
	for deadline := time.Now().Add(5 * time.Second); conn.natsConn.Load().IsConnected(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			o.t.Fatal("still connected")
		}
	}
}

// up starts the server again, and has the connection reconnect without its usual wait of 2 seconds.
func (o *outageNATS) up(conn *Conn) {
	o.t.Helper()
	srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: o.port, NoLog: true, NoSigs: true})
	if err != nil {
		o.t.Error(err)
		return
	}
	go srv.Start()
	o.t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	if !srv.ReadyForConnections(5 * time.Second) {
		o.t.Error("NATS server did not become ready")
		return
	}
	o.srv = srv
	for deadline := time.Now().Add(5 * time.Second); !conn.natsConn.Load().IsConnected(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			o.t.Error("did not reconnect")
			return
		}
		_ = conn.natsConn.Load().ForceReconnect()
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTransport_NothingIsSentAfterOutage(t *testing.T) {
	server := startOutageNATS(t)
	conn := openPoolTestTransport(t)
	received := make(chan string, 100)
	_, err := conn.Subscribe("outage.>", func(msg *Msg) { received <- msg.Subject })
	if err != nil {
		t.Fatal(err)
	}
	server.down(conn)

	newRequest := func() *http.Request { return httptest.NewRequest("GET", "https://example.com/", nil) }
	for name, send := range map[string]func() error{
		"request":  func() error { return conn.Request("outage.during", newRequest()) },
		"publish":  func() error { return conn.Publish("outage.during", newRequest()) },
		"response": func() error { return conn.Response("outage.during", httpx.NewResponseRecorder().Result()) },
	} {
		err = send()
		if errors.StatusCode(err) != http.StatusServiceUnavailable || errors.FaultCode(err) != "undelivered" {
			t.Fatalf("%s: %v", name, err)
		}
	}

	server.up(conn)
	err = conn.WaitForSub(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Request("outage.after", newRequest())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case subject := <-received:
		if subject != "outage.after" {
			t.Fatalf("got %s, sent during the outage", subject)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("got nothing after the outage")
	}
}
