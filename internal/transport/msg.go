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

import "net/http"

/*
MsgHandler processes a message that arrives on a subscription.

The handler must be safe for concurrent use. Over the short-circuit transport it runs on the goroutine of the sender,
which waits for it to return and gets its panic, and several senders can call it at once. Over NATS, the messages of one
subscription are handled one at a time. In both cases, hand long work off to another goroutine. The handler can be called
before the call that subscribes it returns, and after the subscription is removed.
*/
type MsgHandler = func(msg *Msg)

// Msg is a message as a [MsgHandler] receives it. It arrives with exactly one of Data, Request and Response set.
type Msg struct {
	// Subject is the subject that the message was sent to, without wildcards even if that of the subscription has them.
	Subject string
	// Data is the message in HTTP/1.1 wire format, which httpx.ReadRequest and httpx.ReadResponse parse. It is set for a
	// message that arrived over NATS, or that has several handlers in the process. These share it, so do not modify it.
	Data []byte
	// Request is the sender's own object, not a copy, set when a request has a single handler in the process.
	Request *http.Request
	// Response is the sender's own object, not a copy, set when a response has a single handler in the process.
	Response *http.Response
}
