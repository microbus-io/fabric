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
	"os"
	"path/filepath"
	"testing"

	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/testarossa"
)

func TestParseInternalURL_PortMatchesConnector(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// The host and port granted for a literal URL are those the connector publishes the request to
	for _, u := range []string{
		"https://beta.example/path",
		"http://beta.example/path",
		"https://beta.example:443/path",
		"http://beta.example:80/path",
		"https://beta.example:444/path",
		"http://beta.example:443/path",
		"https://beta.example:/path",
		"http://beta.example:/path",
		"https://beta.example",
		"http://beta.example:?q=1",
		"https://beta.example?q=1",
		"http://beta.example:#frag",
		"https://beta.example:444?q=1",
		"https://beta.example:444/path?q=1#frag",
	} {
		host, port, path, ok := parseInternalURL(u)
		if !assert.True(ok, u) {
			continue
		}
		_, grantedPort, _, ok := resolveACLRoute(host, ":"+port+path)
		if !assert.True(ok, u) {
			continue
		}
		parsed, err := httpx.ParseURL(u)
		if assert.NoError(err, u) {
			assert.Equal(parsed.Hostname(), host, u)
			assert.Equal(httpx.EffectivePort(parsed), grantedPort, u)
		}
	}
}

// TestScanProxyCalls_HookHost pins the host of each form of hook: its source's, a literal ForHost, or any host for a
// ForHost whose argument is not a literal.
func TestScanProxyCalls_HookHost(t *testing.T) {
	assert := testarossa.For(t)
	dir := t.TempDir()
	src := `package svc

import "example.com/app/src/srcapi"

func (svc *Service) OnStartup(ctx context.Context) (err error) {
	srcapi.NewHook(svc).OnA(svc.onA)
	srcapi.NewHook(svc).WithOptions(sub.NoQueue()).ForHost("relay.host").OnB(svc.onB)
	srcapi.NewHook(svc).ForHost(svc.Relay()).OnC(svc.onC)
	srcapi.NewClient(svc).Call(ctx)
	return nil
}
`
	err := os.WriteFile(filepath.Join(dir, "service.go"), []byte(src), 0o644)
	assert.NoError(err)
	hooks, err := scanProxyCalls(dir, hookProxies)
	assert.NoError(err)
	assert.Equal([]proxyCall{
		{importPath: "example.com/app/src/srcapi", method: "OnA"},
		{importPath: "example.com/app/src/srcapi", method: "OnB", hostnameOverride: "relay.host"},
		{importPath: "example.com/app/src/srcapi", method: "OnC", hostnameOverride: "*"},
	}, hooks)
	clients, err := scanProxyCalls(dir, clientProxies)
	assert.NoError(err)
	assert.Equal([]proxyCall{{importPath: "example.com/app/src/srcapi", method: "Call"}}, clients)

	subject, warning := buildInboundEventSubject(aclInboundEvent{Hostname: "*", Route: ":417/on-c", Method: "POST"})
	assert.Equal("", warning)
	assert.Equal("{{plane}}.safe.417.*.*.*.POST.on-c", subject)
}
