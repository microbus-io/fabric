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
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/httpx"
)

// socketMessageKey identifies a message in reassembly by its ID and whether it is a reply.
type socketMessageKey struct {
	id       string
	response bool
}

// socketAssembly collects the chunks of a message from the client until it is complete.
type socketAssembly struct {
	request  *httpx.DefragRequest
	response *httpx.DefragResponse
	timer    *time.Timer
}

// add passes a chunk to its reassembler and returns the whole message once its last chunk arrived.
func (a *socketAssembly) add(m *socketMessage) (*socketMessage, error) {
	if a.response != nil {
		final, err := a.response.Add(m.response)
		if err != nil || !final {
			return nil, errors.Trace(err)
		}
		res, err := a.response.Integrated()
		if err != nil {
			return nil, errors.Trace(err)
		}
		return &socketMessage{
			id:       m.id,
			header:   res.Header,
			response: res,
			index:    1,
			count:    1,
		}, nil
	}
	final, err := a.request.Add(m.request)
	if err != nil || !final {
		return nil, errors.Trace(err)
	}
	req, err := a.request.Integrated()
	if err != nil {
		return nil, errors.Trace(err)
	}
	return &socketMessage{
		id:      m.id,
		header:  req.Header,
		request: req,
		index:   1,
		count:   1,
	}, nil
}
