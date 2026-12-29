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
	"slices"
	"strings"
	"testing"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/testarossa"
)

func TestBuildACLRules_ForHostRefusedByClient(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	in := aclInput{
		Self: "caller.example",
		Downstream: []aclDownstream{
			{
				Hostname: "callee.example",
				Endpoints: []aclEndpoint{
					{Route: "/obj", Method: "GET", HostnameOverride: "alt.example:666"},
					{Route: "/obj", Method: "GET", HostnameOverride: "alt.example/admin"},
					{Route: "/obj", Method: "GET", HostnameOverride: "alt.example"},
					{Route: "/obj", Method: "GET", HostnameOverride: "*"},
					{Route: ":444/obj", Method: "GET"},
				},
			},
			{
				// A raw request's host is not a ForHost argument, and is not checked as one
				Hostname: "user@raw.example",
				Endpoints: []aclEndpoint{
					{Route: ":443/x", Method: "GET"},
				},
			},
		},
	}
	rules, warnings, err := buildACLRules(in)
	assert.NoError(err)
	assert.Equal(2, len(warnings))
	var pubs []string
	for _, r := range rules {
		if r.Verb == "PUB" {
			pubs = append(pubs, r.Subject)
		}
	}
	assert.True(slices.Contains(pubs, "{{plane}}.safe.443.caller_example.alt_example.*.GET.obj"))
	assert.True(slices.Contains(pubs, "{{plane}}.safe.443.caller_example.*.*.GET.obj"))
	assert.True(slices.Contains(pubs, "{{plane}}.safe.444.caller_example.callee_example.*.GET.obj"))
	assert.True(slices.Contains(pubs, "{{plane}}.safe.443.caller_example.raw_example.*.GET.x"))
	for _, p := range pubs {
		assert.NotContains(p, "danger", p)
		assert.NotContains(p, "admin", p)
	}
}

func TestBuildACLRules_HostAsRouted(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// The destination is the host the connector routes on: lowercased, without id-, loc- and ext- segments
	in := aclInput{
		Self: "caller.example",
		Downstream: []aclDownstream{
			{
				Hostname: "callee.example",
				Endpoints: []aclEndpoint{
					{Route: "/upper", Method: "GET", HostnameOverride: "X.Example"},
					{Route: "/prefixed", Method: "GET", HostnameOverride: "Ext-1.ID-Abc.loc-us.x.example"},
				},
			},
			{
				Hostname: "id-abc.raw.example",
				Endpoints: []aclEndpoint{
					{Route: ":443/raw", Method: "GET"},
				},
			},
		},
		OwnRoutes: []aclOwnRoute{
			{Route: "//Y.Example/alt", Method: "GET"},
		},
	}
	rules, warnings, err := buildACLRules(in)
	assert.NoError(err)
	assert.Equal(0, len(warnings))
	var subjects []string
	for _, r := range rules {
		subjects = append(subjects, r.Verb+" "+r.Subject)
	}
	assert.True(slices.Contains(subjects, "PUB {{plane}}.safe.443.caller_example.x_example.*.GET.upper"))
	assert.True(slices.Contains(subjects, "PUB {{plane}}.safe.443.caller_example.x_example.*.GET.prefixed"))
	assert.True(slices.Contains(subjects, "PUB {{plane}}.safe.443.caller_example.raw_example.*.GET.raw"))
	assert.True(slices.Contains(subjects, "SUB {{plane}}.safe.443.*.y_example.*.GET.alt"))
}

func TestBuildACLRules_EveryHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	subjectsOf := func(in aclInput) (subjects []string, warnings []string) {
		rules, warnings, err := buildACLRules(in)
		assert.NoError(err)
		for _, r := range rules {
			subjects = append(subjects, r.Verb+" "+r.Subject)
		}
		return subjects, warnings
	}

	// A route on every host is granted the SUB of every host on its port, and a call of it the PUB of the host it goes to
	subjects, warnings := subjectsOf(aclInput{
		Self:      "proxy.example",
		OwnRoutes: []aclOwnRoute{{Route: "//*:435/{path...}", Method: "ANY"}},
		Downstream: []aclDownstream{
			{
				Hostname:  "proxy.example",
				Endpoints: []aclEndpoint{{Route: "//*:435/{path...}", Method: "ANY", HostnameOverride: "conn.example"}},
			},
		},
	})
	assert.Len(warnings, 0)
	assert.True(slices.Contains(subjects, "SUB {{plane}}.safe.435.*.*.*.*.>"), "%v", subjects)
	assert.True(slices.Contains(subjects, "PUB {{plane}}.safe.435.proxy_example.conn_example.*.*.>"), "%v", subjects)

	// A route is granted whatever its host and port
	for route, want := range map[string]string{
		"//*:666/x":             "SUB {{plane}}.danger.666.*.*.*.GET.x",
		"//*:0/x":               "SUB {{plane}}.safe.*.*.*.*.GET.x",
		"//rogue.example:666/x": "SUB {{plane}}.danger.666.*.rogue_example.>",
		"//all:888/x":           "SUB {{plane}}.safe.888.*.all.>",
		"//other.example:0/x":   "SUB {{plane}}.safe.*.*.other_example.*.GET.x",
		"//other.example:666/x": "SUB {{plane}}.danger.666.*.other_example.*.GET.x",
	} {
		subjects, warnings := subjectsOf(aclInput{
			Self:      "rogue.example",
			OwnRoutes: []aclOwnRoute{{Route: route, Method: "GET"}},
		})
		assert.Len(warnings, 0, route)
		assert.True(slices.Contains(subjects, want), route, subjects)
	}
}

// TestEncodePath_MatchesConnector pins that the path of a rule is the one the connector subscribes to.
func TestEncodePath_MatchesConnector(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	prefix := connector.SubjectOfRequestSub("plane", "443", "host.example", "", "GET", "/")
	prefix = strings.TrimSuffix(prefix, "_")
	for _, path := range []string{
		"", "/", "/dir", "/dir/", "//", "/a//b", "/dir/{id}", "/dir/{id}/", "/dir/{path...}",
		"/{path...}", "/*/x", "/Upper.Case_Under", "/caf\u00e9/100%",
	} {
		subject := connector.SubjectOfRequestSub("plane", "443", "host.example", "", "GET", path)
		assert.Equal(strings.TrimPrefix(subject, prefix), encodePath(path), "path %q", path)
	}
}

// TestBuildACLRules_PrivatePort checks that a microservice is granted the private port of its own replicas alone.
func TestBuildACLRules_PrivatePort(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	rules, warnings, err := buildACLRules(aclInput{
		Self: "own.example",
		Downstream: []aclDownstream{
			{
				Hostname: "own.example",
				Endpoints: []aclEndpoint{
					{Route: ":127/sync", Method: "POST"},
					{Route: ":127/sync", Method: "POST", HostnameOverride: "*"}, // A replica named at run time
				},
			},
			{
				Hostname: "other.example",
				Endpoints: []aclEndpoint{
					{Route: ":127/sync", Method: "POST"},
					{Route: ":127/sync", Method: "POST", HostnameOverride: "*"},
				},
			},
			{
				Hostname:  "*",
				Endpoints: []aclEndpoint{{Route: ":0/{path...}", Method: "ANY"}}, // Any port does not include it
			},
		},
		InboundEvents: []aclInboundEvent{
			{Hostname: "own.example", Route: ":127/on-sync", Method: "POST"},
			{Hostname: "other.example", Route: ":127/on-sync", Method: "POST"},
			{Hostname: "*", Route: ":127/on-sync", Method: "POST"}, // A source named at run time
		},
		OwnRoutes: []aclOwnRoute{
			{Route: ":127/sync", Method: "POST"},
			{Route: "//own.example:127/sync", Method: "POST"},
			{Route: "//other.example:127/sync", Method: "POST"},
			{Route: "//*:127/sync", Method: "POST"},
			{Route: "//other.example:0/any", Method: "POST"}, // Any port does not include it
		},
	})
	assert.NoError(err)
	if assert.Len(warnings, 6) {
		assert.Contains(warnings[0], "other.example")
		assert.Contains(warnings[0], "private")
		assert.Contains(warnings[2], "inboundEvent 1: other.example")
		assert.Contains(warnings[3], "inboundEvent 2: *")
		assert.Contains(warnings[4], "//other.example:127/sync")
		assert.Contains(warnings[5], "//*:127/sync")
	}
	var private []string
	for _, r := range rules {
		if strings.Contains(r.Subject, "127") || strings.Contains(r.Subject, "private") {
			private = append(private, r.Verb+" "+r.Subject)
		}
	}
	assert.Equal([]string{
		"PUB {{plane}}.private.127.own_example.own_example.>",
		"SUB {{plane}}.private.127.*.own_example.>",
	}, private)
}
