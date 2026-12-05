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

package httpingress

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
)

func TestHTTPIngress_WebSocketPartialMessagesReleased(t *testing.T) {
	f := newSocketFixture(t, true)
	err := f.svc.SetTimeBudget(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn, host := f.dial()
	id := socketIDOf(host)
	waitForBudget := func(present bool) {
		t.Helper()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			s, err := f.svc.socketPeer(id)
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			partial := len(s.assemblies)
			s.mu.Unlock()
			if (partial > 0) == present {
				return
			}
			select {
			case <-ticker.C:
			case <-f.ctx.Done():
				t.Fatalf("partial messages = %d, want active assembly = %v", partial, present)
			}
		}
	}
	first := func() http.Header {
		return http.Header{frame.HeaderFragment: []string{"1/2"}}
	}
	last := func() http.Header {
		return http.Header{frame.HeaderFragment: []string{"2/2"}}
	}

	const echo = "POST /socket.fixture/echo HTTP/1.1"
	f.write(conn, echo, "expired", first(), []byte("partial"))
	waitForBudget(true)
	waitForBudget(false)
	f.write(conn, echo, "expired", last(), []byte("late"))

	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	defer cancel()
	call := f.send(ctx, host, "/wait", nil)
	request := f.read(conn)
	outgoingID := request.h.Get(frame.HeaderMsgId)
	f.write(conn, "HTTP/1.1 200 OK", outgoingID, first(), []byte("partial"))
	waitForBudget(true)
	result := receiveSocketFixture(t, f.ctx, call)
	if errors.StatusCode(result.err) != http.StatusRequestTimeout {
		t.Fatalf("expired call: %v", result.err)
	}
	waitForBudget(false)
	f.write(conn, "HTTP/1.1 200 OK", outgoingID, last(), []byte("late"))
	f.write(conn, echo, "echo", nil, []byte("still live"))
	if message := f.read(conn); message.status != 200 || string(message.body) != "still live" {
		t.Fatalf("reply after expired fragments: %+v", message)
	}
}
