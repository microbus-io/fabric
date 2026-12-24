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

// --- Fault injection ---
// Every fault here targets one entity, so its name is assembled by a builder the consult and the arming
// both call. Each builder allocates, and the caller pays for it before the seams' enabled gate is read, so
// every consult site is wrapped in c.seams.Enabled().

// faultDropAck names the fault that makes ackRequest skip sending the ack for one subscription, yielding a
// unicast 404 undelivered or a multicast zero-responder.
func faultDropAck(subName string) string {
	return "dropAck:" + subName
}

// faultDropResponse names the fault that makes handleRequest skip sending the response for one
// subscription, leaving the caller to wait out its full time budget (504), or to fail with a 503 once the heartbeats
// stop, if it asked for them.
func faultDropResponse(subName string) string {
	return "dropResponse:" + subName
}

// faultDropAnswer names the fault that makes one of the several answers of the handler of one subscription get lost on
// its way, without the handler being told.
func faultDropAnswer(subName string) string {
	return "dropAnswer:" + subName
}

// faultDropHeartbeats names the fault that makes the responder of one subscription skip sending the heartbeats of the
// requests it handles, while its acks still name their interval, as if its replica had gone away.
func faultDropHeartbeats(subName string) string {
	return "dropHeartbeats:" + subName
}

// faultDuplicateResponse names the fault that makes handleResponse re-inject a response from one responder
// hostname (the verified From-Host).
func faultDuplicateResponse(responderHost string) string {
	return "duplicateResponse:" + responderHost
}

// faultJWKSFetchErr names the fault that fails fetchActorKeys for one issuer host (access.token.core /
// bearer.token.core) before the network fetch.
func faultJWKSFetchErr(issuerHost string) string {
	return "jwksFetchErr:" + issuerHost
}

// --- Execution checkpoints ---
const (
	checkpointReqRegistered         = "reqRegistered"         // makeRequest, after the inbox is registered, before the request is published
	checkpointAfterAck              = "afterAck"              // the request dispatcher, after the ack is sent, before the handler goroutine is spawned
	checkpointBeforeResponseSend    = "beforeResponseSend"    // handleRequest, after the handler ran, just before the response is published
	checkpointAfterResponseDelivery = "afterResponseDelivery" // handleResponse, just after the response is handed to its awaiting request
	checkpointAwaitingResponses     = "awaitingResponses"     // makeRequest, after the ack window opens, before the request first waits for messages
	checkpointAckTimerFired         = "ackTimerFired"         // makeRequest, when the ack window ends, after the messages already delivered are handled
	checkpointBeforeRelease         = "beforeRelease"         // makeRequest, after the request stops awaiting messages, before its registration is released
	checkpointBeforeStartedUp       = "beforeStartedUp"       // Startup, before the connector is marked started
	checkpointSubsOff               = "subsOff"               // DeactivateSubscription, after the subscriptions are off, before the requests still arriving are rejected
	checkpointGoCounted             = "goCounted"             // Go, after it counts the goroutine, before it checks the runtime context
	checkpointCallerDone            = "callerDone"            // makeRequest, after it decides whether the end of the caller's context cancels the request
	checkpointFragmentsDone         = "fragmentsDone"         // makeRequest, once it sent the rest of the fragments to a responder that acked, or decided not to
)

// checkpointBeforeResponseDelivery names the checkpoint handleResponse reaches after it finds the request that a
// message from one responder hostname (the verified From-Host) answers, before it hands the message to the request.
func checkpointBeforeResponseDelivery(responderHost string) string {
	return "beforeResponseDelivery:" + responderHost
}

// checkpointBeforeRequestCounted names the checkpoint onRequest reaches for a delivery on one subscription before it
// counts the request.
func checkpointBeforeRequestCounted(subName string) string {
	return "beforeRequestCounted:" + subName
}

// checkpointAfterTick names the checkpoint a ticker reaches after one invocation of its handler has returned and
// released its pending op, before the ticker waits for its next tick.
func checkpointAfterTick(tickerName string) string {
	return "afterTick:" + tickerName
}
