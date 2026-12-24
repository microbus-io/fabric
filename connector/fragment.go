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
	"net/http"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/transport"
	"github.com/microbus-io/fabric/sub"
)

// headerReserve is the part of each message that is set aside for its headers, in bytes. The rest is for the body.
const headerReserve = 64 << 10

// maxHeaderSize is the most that the headers of a request or a response may take, in bytes. It leaves room in the
// headerReserve for the control headers that are added after the others are measured.
const maxHeaderSize = headerReserve - 4<<10

// headerSize returns the length of the headers as HTTP writes them, in bytes.
func headerSize(h http.Header) int {
	size := 0
	for name, values := range h {
		for _, value := range values {
			size += len(name) + len(": ") + len(value) + len("\r\n")
		}
	}
	return size
}

// transferKey identifies the transfer that a fragment belongs to. It includes the hostname of the sender, which is
// verified, so that a fragment cannot join the transfer of another sender, and for a request the activation of the
// subscription, so that it cannot join a transfer on another subscription. For a response, it includes the index of the
// response among the answers of its sender.
type transferKey struct {
	activation uint64
	fromHost   string
	fromID     string
	msgID      string
	answer     int
}

// requestTransferKey identifies the transfer that a fragment of a request belongs to.
func requestTransferKey(r *http.Request, activation uint64) transferKey {
	frm := frame.Of(r)
	return transferKey{
		activation: activation,
		fromHost:   frm.FromHost(),
		fromID:     frm.FromID(),
		msgID:      frm.MessageID(),
	}
}

// admitFirstFragment creates the reassembly entry for a multi-fragment request that arrives on an activation of a
// subscription, carrying the lifetime deadline. It returns false if an entry for the key already exists (a duplicate
// first fragment).
func (c *Connector) admitFirstFragment(r *http.Request, s *sub.Subscription, activation uint64) (admitted bool) {
	key := requestTransferKey(r, activation)
	d := httpx.NewDefragRequest()
	deadline := time.Now().Add(c.inboundTimeBudget(r))
	origin := r.Header.Clone() // Handling the fragment changes its headers
	return c.requestDefrags.admit(key, d, deadline, activation, func(err error) {
		err = c.rejectRequest(&transport.Msg{Request: &http.Request{Header: origin}}, s, err)
		if err != nil {
			c.LogError(c.Lifetime(), "Rejecting request", "error", errors.Trace(err))
		}
	})
}

// rejectPartialRequests answers the requests that are still arriving in fragments on activations that were taken off
// the bus, since their other fragments cannot arrive. Their senders, which were acked, would otherwise wait out their
// time budget.
func (c *Connector) rejectPartialRequests(activations ...uint64) {
	for _, activation := range activations {
		err := errors.New("endpoint went off before the request arrived in full", http.StatusServiceUnavailable, "[undelivered]")
		c.requestDefrags.rejectActivation(activation, err)
	}
}

// defragRequest assembles the fragments of a request that arrives on an activation of a subscription. It returns the
// integrated request once the last fragment arrives, or a nil request for a non-final fragment.
func (c *Connector) defragRequest(r *http.Request, activation uint64) (integrated *http.Request, err error) {
	_, fragmentMax := frame.Of(r).Fragment()
	if fragmentMax <= 1 {
		return r, nil
	}
	key := requestTransferKey(r, activation)

	// Every fragment - including the first - joins the entry created synchronously at fragment 1.
	d, ok := c.requestDefrags.defragger(key)
	if !ok {
		// Reject if no live entry (never admitted, or already swept)
		return nil, errors.New("unknown transfer", http.StatusServiceUnavailable, "[undelivered]")
	}
	integrated, err = c.addRequestFragment(key, d, r)
	return integrated, errors.Trace(err)
}

// addRequestFragment adds one fragment to an admitted request transfer, returning the integrated request on the
// final fragment, or a nil request while fragments are still outstanding. A framing violation drops the transfer.
func (c *Connector) addRequestFragment(key transferKey, d *httpx.DefragRequest, r *http.Request) (integrated *http.Request, err error) {
	final, err := d.Add(r)
	if err != nil {
		c.requestDefrags.remove(key)
		return nil, errors.Trace(err)
	}
	if !final {
		return nil, nil
	}
	entry := c.requestDefrags.remove(key)
	if entry == nil {
		// The sender was already told that the request failed
		return nil, errors.New("unknown transfer", http.StatusServiceUnavailable, "[undelivered]")
	}
	integrated, err = d.Integrated()
	if err != nil {
		return nil, errors.Trace(err)
	}
	// The budget is what remains of the transfer's, which counts from the arrival of the first fragment
	remaining := time.Until(entry.deadline)
	if remaining <= 0 {
		return nil, errors.New("transfer outlived its time budget", http.StatusGatewayTimeout)
	}
	frame.Of(integrated).SetTimeBudget(remaining)
	return integrated, nil
}

// responseTransferKey identifies the transfer that a fragment of a response belongs to.
func responseTransferKey(r *http.Response) transferKey {
	frm := frame.Of(r)
	answer, _ := frm.Answer()
	return transferKey{
		fromHost: frm.FromHost(),
		fromID:   frm.FromID(),
		msgID:    frm.MessageID(),
		answer:   answer,
	}
}

// defragResponse assembles the fragments of an incoming response, mirroring defragRequest.
func (c *Connector) defragResponse(r *http.Response) (integrated *http.Response, err error) {
	index, fragmentMax := frame.Of(r).Fragment()
	if fragmentMax <= 1 {
		return r, nil
	}
	key := responseTransferKey(r)

	if index == 1 {
		d := httpx.NewDefragResponse()
		deadline := time.Now().Add(c.maxTimeBudget)
		origin := r.Header.Clone()
		admitted := c.responseDefrags.admit(key, d, deadline, 0, func(err error) {
			c.deliverResponseError(origin, err)
		})
		if !admitted {
			return nil, nil
		}
		return c.addResponseFragment(key, d, r)
	}

	d, ok := c.responseDefrags.defragger(key)
	if !ok {
		return nil, errors.New("unknown transfer", http.StatusServiceUnavailable, "[severed]")
	}
	integrated, err = c.addResponseFragment(key, d, r)
	return integrated, errors.Trace(err)
}

// addResponseFragment adds one fragment to an admitted response transfer, mirroring addRequestFragment.
func (c *Connector) addResponseFragment(key transferKey, d *httpx.DefragResponse, r *http.Response) (integrated *http.Response, err error) {
	final, err := d.Add(r)
	if err != nil {
		err = errors.Trace(err)
		c.responseDefrags.fail(key, err)
		return nil, err // No trace
	}
	if !final {
		return nil, nil
	}
	if c.responseDefrags.remove(key) == nil {
		// The caller was already told that the response failed
		return nil, errors.New("unknown transfer", http.StatusServiceUnavailable, "[severed]")
	}
	integrated, err = d.Integrated()
	return integrated, errors.Trace(err)
}
