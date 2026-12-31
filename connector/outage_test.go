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

package connector

import (
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
	natsserver "github.com/nats-io/nats-server/v2/server"
)

func TestConnector_NATSOutage(t *testing.T) {
	// No parallel: sets the environment
	ctx := t.Context()
	assert := testarossa.For(t)

	port := -1
	start := func() *natsserver.Server {
		srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: port, NoLog: true, NoSigs: true})
		if err != nil {
			t.Fatal(err)
		}
		go srv.Start()
		t.Cleanup(func() {
			srv.Shutdown()
			srv.WaitForShutdown()
		})
		if !srv.ReadyForConnections(5 * time.Second) {
			t.Fatal("NATS server did not become ready")
		}
		port = srv.Addr().(*net.TCPAddr).Port
		return srv
	}
	srv := start()
	t.Setenv("MICROBUS_NATS", srv.ClientURL())
	t.Setenv("MICROBUS_SHORT_CIRCUIT", "0")

	var count atomic.Int32
	con := New("nats.outage.connector")
	con.Subscribe("Count", func(w http.ResponseWriter, r *http.Request) error {
		count.Add(1)
		return nil
	}, sub.At("GET", "count"), sub.Web())
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(ctx)

	srv.Shutdown()
	srv.WaitForShutdown()
	time.Sleep(100 * time.Millisecond) // For the connection to find out

	// A request fails, and so does a multicast, rather than find no responders
	_, err = con.Request(ctx, pub.GET("https://nats.outage.connector/count"))
	assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	assert.Equal("undelivered", errors.FaultCode(err))
	responses := 0
	for r := range con.Publish(ctx, pub.GET("https://nats.outage.connector/count")) {
		_, err = r.Get()
		assert.Equal("undelivered", errors.FaultCode(err))
		responses++
	}
	assert.Equal(1, responses)

	// They are not sent once NATS is back
	start()
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		_, err = con.Request(ctx, pub.GET("https://nats.outage.connector/ping-nothing"))
		if errors.StatusCode(err) == http.StatusNotFound {
			break // Reconnected
		}
	}
	_, err = con.Request(ctx, pub.GET("https://nats.outage.connector/count"))
	assert.NoError(err)
	assert.Equal(int32(1), count.Load())
}
