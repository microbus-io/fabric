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

package middleware

import (
	"net/http"
	"testing"

	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestXForwarded_DeletesForwardingHeaders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r, _ := http.NewRequest("GET", "http://app.example/svc/path", nil)
	forwarding := []string{
		"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Prefix", "X-Forwarded-Port",
		"X-Forwarded-Path", "X-Forwarded", "Forwarded", "Forwarded-For", "X-Real-IP", "Client-IP", "X-Client-IP",
		"X-Cluster-Client-IP", "CF-Connecting-IP", "CF-Connecting-IPv6", "True-Client-IP", "Fastly-Client-IP",
		"Fly-Client-IP", "X-AppEngine-User-IP", "X-Envoy-External-Address", "X-Original-Forwarded-For",
		"X-Original-Host", "X-Host",
	}
	for _, h := range forwarding {
		r.Header.Set(h, "203.0.113.9")
	}
	// Spellings a canonical name does not cover
	r.Header["X_Forwarded_For"] = []string{"203.0.113.9"}
	r.Header["x-real-ip"] = []string{"203.0.113.9"}
	forwarding = append(forwarding, "X_Forwarded_For", "x-real-ip")
	r.Header.Set("Accept-Language", "en")

	var seen http.Header
	err := XForwarded()(func(w http.ResponseWriter, r *http.Request) error {
		seen = r.Header.Clone()
		return nil
	})(httpx.NewResponseRecorder(), r)
	assert.NoError(err)
	for _, h := range forwarding {
		assert.Len(seen.Values(h), 0, h)
		assert.Len(seen[h], 0, h)
	}
	assert.Equal("en", seen.Get("Accept-Language"))
}
