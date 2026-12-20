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

package main

import (
	"strings"
	"testing"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/grant"
	"github.com/microbus-io/testarossa"
)

// TestGrant_AgreesWithRule checks that a request that pub.GrantURL admits at run time is one that the rule gencreds
// derives from the grant permits on the broker, and the reverse.
func TestGrant_AgreesWithRule(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	grants := []string{
		"GET orders.example/items/{id}",
		"GET orders.example/files/{path...}",
		"POST orders.example:444/save",
		"ANY *:0/{path...}",
		"ANY orders.example:666/mint",
		"GET orders.example",
		"PUT *:417/{a}/{b}",
	}
	requests := []string{
		"GET https://orders.example/items/5",
		"GET https://orders.example/items/5/6",
		"GET https://orders.example/items",
		"GET https://orders.example/files/a/b",
		"GET https://orders.example/files",
		"POST https://orders.example:444/save",
		"GET https://orders.example:444/save",
		"POST https://id-abc.orders.example:444/save",
		"POST https://loc-us.Orders.Example:444/save",
		"PATCH https://other.example:417/x/y",
		"PUT https://other.example:417/x/y",
		"PUT https://other.example:417/x",
		"POST https://orders.example:666/mint",
		"GET https://orders.example",
		"GET https://orders.example/",
	}
	for _, g := range grants {
		e, err := grant.Parse(g)
		if !assert.NoError(err, g) {
			continue
		}
		subject, warning := buildDownstreamSubject("caller.example", aclDownstream{Hostname: e.Host}, aclEndpoint{Route: ":" + e.Port + e.Path, Method: e.Method})
		if !assert.Equal("", warning, g) {
			continue
		}
		rule := strings.ReplaceAll(subject, "{{plane}}", "p")
		for _, r := range requests {
			method, rawURL, _ := strings.Cut(r, " ")
			u, err := httpx.ParseURL(rawURL)
			if !assert.NoError(err, r) {
				continue
			}
			// The host and the slot as the connector routes them
			host, slot := strings.ToLower(u.Hostname()), ""
			for {
				segment, rest, ok := strings.Cut(host, ".")
				if !ok || !strings.HasPrefix(segment, "id-") && !strings.HasPrefix(segment, "loc-") {
					break
				}
				if slot == "" || strings.HasPrefix(segment, "id-") {
					slot = segment
				}
				host = rest
			}
			sent := connector.SubjectOfRequest("p", httpx.EffectivePort(u), "caller.example", host, slot, method, u.Path)
			assert.Equal(e.Admits(method, u), subjectMatches(rule, sent), "grant %s, request %s, rule %s, subject %s", g, r, rule, sent)
		}
	}
}

// subjectMatches reports whether a subject matches the pattern of a NATS permission.
func subjectMatches(pattern string, subject string) bool {
	p, s := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i := range p {
		if p[i] == ">" {
			return len(s) > i
		}
		if i >= len(s) || p[i] != "*" && p[i] != s[i] {
			return false
		}
	}
	return len(p) == len(s)
}
