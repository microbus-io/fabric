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
	"net/http"

	"github.com/microbus-io/errors"
)

// socketCall is a request sent to the client that awaits its reply.
type socketCall struct {
	reply chan *http.Response
	sent  bool // The last chunk was written to the socket
}

// socketAckTimeout is the error of a call to a client that did not complete, shaped as a bus ack timeout.
func socketAckTimeout(conn string) error {
	return errors.New("ack timeout: WebSocket %s", conn, http.StatusNotFound)
}
