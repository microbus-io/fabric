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
	"strings"
	"testing"

	"github.com/microbus-io/fabric/cmd/internal/pkgresolver"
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

// TestScanProxyCalls pins the host of each call: the microservice's own, a literal ForHost, or any host for a ForHost
// whose argument is not a literal.
func TestScanProxyCalls(t *testing.T) {
	assert := testarossa.For(t)
	dir := t.TempDir()
	src := `package svc

import "example.com/app/src/srcapi"

func (svc *Service) OnStartup(ctx context.Context) (err error) {
	srcapi.NewHook(svc).OnA(svc.onA)
	srcapi.NewHook(svc).WithOptions(sub.NoQueue()).ForHost("relay.host").OnB(svc.onB)
	srcapi.NewClient(svc).ForHost("first.host").ForHost(svc.Relay()).C(ctx)
	for r := range srcapi.NewMulticastClient(svc).D(ctx) {
		r.Get()
	}
	return nil
}
`
	err := os.WriteFile(filepath.Join(dir, "service.go"), []byte(src), 0o644)
	assert.NoError(err)
	calls, err := scanProxyCalls(dir)
	assert.NoError(err)
	path := "example.com/app/src/srcapi"
	assert.Equal([]proxyCall{
		{importPath: path, constructor: "NewHook", method: "OnA", pos: "service.go:6"},
		{importPath: path, constructor: "NewHook", method: "OnB", hostnameOverride: "relay.host", pos: "service.go:7"},
		{importPath: path, constructor: "NewClient", method: "C", hostnameOverride: "*", pos: "service.go:8"},
		{importPath: path, constructor: "NewMulticastClient", method: "D", pos: "service.go:9"},
	}, calls)

	subject, warning := buildInboundEventSubject(aclInboundEvent{Hostname: "*", Route: ":417/on-c", Method: "POST"})
	assert.Equal("", warning)
	assert.Equal("{{plane}}.safe.417.*.*.*.POST.on-c", subject)
}

// TestScanProxyCalls_KeptProxy pins that a client, hook or trigger that is not called in the expression that creates it
// is refused, with its position.
func TestScanProxyCalls_KeptProxy(t *testing.T) {
	assert := testarossa.For(t)
	for _, stmt := range []string{
		"c := weirdapi.NewClient(svc); c.Plain(ctx)",
		"c := weirdapi.NewClient(svc).ForHost(host); c.Plain(ctx)",
		"svc.weird = weirdapi.NewMulticastClient(svc)",
		"svc.call(weirdapi.NewClient(svc))",
		"return weirdapi.NewClient(svc)",
		"plain := weirdapi.NewClient(svc).Plain; plain(ctx)",
		"hook := weirdapi.NewHook(svc); hook.OnSomething(nil)",
		"trigger := weirdapi.NewMulticastTrigger(svc); trigger.OnSomething(ctx)",
	} {
		dir := t.TempDir()
		src := "package svc\n\nimport \"github.com/microbus-io/fabric/cmd/gencreds/testdata/weird/weirdapi\"\n\n" +
			"func (svc *Service) do() {\n\tweirdapi.NewClient(svc).Plain(ctx)\n\t" + stmt + "\n}\n"
		err := os.WriteFile(filepath.Join(dir, "service.go"), []byte(src), 0o644)
		assert.NoError(err)
		calls, err := scanProxyCalls(dir)
		assert.NoError(err)
		err = checkProxyCalls(calls, repoPath(t, "cmd/gencreds"), pkgresolver.New(repoPath(t, "cmd/gencreds")))
		if assert.Error(err, stmt) {
			assert.True(strings.HasSuffix(err.Error(), ": service.go:7"), err.Error())
		}
	}

	// The constructor of a package that is not a microservice's api is not a proxy
	dir := t.TempDir()
	src := "package svc\n\nimport stripeapi \"net/http\"\n\nvar c = stripeapi.NewClient(key)\n"
	err := os.WriteFile(filepath.Join(dir, "service.go"), []byte(src), 0o644)
	assert.NoError(err)
	calls, err := scanProxyCalls(dir)
	assert.NoError(err)
	assert.Len(calls, 1)
	err = checkProxyCalls(calls, repoPath(t, "cmd/gencreds"), pkgresolver.New(repoPath(t, "cmd/gencreds")))
	assert.NoError(err)
}

// TestScanService_LookupErrors pins that a call or a hook that cannot be resolved fails the scan, rather than leave its
// rule out.
func TestScanService_LookupErrors(t *testing.T) {
	assert := testarossa.For(t)
	ownDefinition := "package svcapi\n\nimport \"github.com/microbus-io/fabric/define\"\n\nconst Hostname = \"svc.example\"\n"
	definition := func(hostname string) string {
		return "package otherapi\n\nimport \"github.com/microbus-io/fabric/define\"\n\nconst Hostname = " + hostname + "\n\n" +
			"var Plain = define.Function{Name: \"Plain\", Host: Hostname, Method: \"GET\", Route: \"/plain\"}\n\n" +
			"var OnThing = define.OutboundEvent{Name: \"OnThing\", Host: Hostname, Method: \"POST\", Route: \":417/on-thing\"}\n"
	}
	good := definition("\"other.example\"")
	for _, tc := range []struct {
		name       string
		call       string
		definition string // of otherapi, or "" for a package without one
		client     string // the hand-written clientext.go of otherapi
		expected   string // the error, or "" for none
	}{
		{"call", "otherapi.NewClient(svc).Plain(ctx)", good, "", ""},
		{"hook", "otherapi.NewHook(svc).OnThing(nil)", good, "", ""},
		{"not a microservice", "otherapi.NewClient(svc).Plain(ctx)", "", "", ""},
		{"undeclared endpoint", "otherapi.NewClient(svc).Gone(ctx)", good, "", "service.go:5: the client of example.com/app/other/otherapi has no method Gone"},
		{"undeclared event", "otherapi.NewHook(svc).OnGone(nil)", good, "", "service.go:5: example.com/app/other/otherapi declares no event OnGone"},
		{"broken definition", "otherapi.NewClient(svc).Plain(ctx)", "package otherapi\n\nconst Hostname =", "", "read example.com/app/other/otherapi"},
		{"broken definition of a hook", "otherapi.NewHook(svc).OnThing(nil)", "package otherapi\n\nconst Hostname =", "", "read example.com/app/other/otherapi"},
		{"computed hostname", "otherapi.NewClient(svc).Plain(ctx)", definition("\"other.\" + \"example\""), "", "write the Hostname constant as a single string literal"},
		{"broken client", "otherapi.NewClient(svc).Plain(ctx)", good, "package otherapi\n\nfunc (", "clientext.go"},
		{"missing package", "missingapi.NewClient(svc).Plain(ctx)", good, "", "package example.com/app/missing/missingapi is not found"},
	} {
		dir := t.TempDir()
		files := map[string]string{
			"go.mod":                   "module example.com/app\n\ngo 1.27\n",
			"svc/svcapi/definition.go": ownDefinition,
			"svc/intermediate.go":      "package svc\n",
			"other/otherapi/doc.go":    "package otherapi\n",
			"svc/service.go":           "package svc\n\nimport (\n\t\"example.com/app/other/otherapi\"; \"example.com/app/missing/missingapi\")\nfunc (svc *Service) do() { " + tc.call + " }\n",
		}
		if tc.definition != "" {
			files["other/otherapi/definition.go"] = tc.definition
		}
		if tc.client != "" {
			files["other/otherapi/clientext.go"] = tc.client
		}
		for name, content := range files {
			path := filepath.Join(dir, name)
			err := os.MkdirAll(filepath.Dir(path), 0o755)
			assert.NoError(err)
			err = os.WriteFile(path, []byte(content), 0o644)
			assert.NoError(err)
		}
		svcDir := filepath.Join(dir, "svc")
		in, err := scanService(svcDir, svcDir, pkgresolver.New(svcDir))
		if tc.expected == "" {
			assert.NoError(err, tc.name)
			if tc.definition != "" {
				assert.Equal(1, len(in.Downstream)+len(in.InboundEvents), tc.name)
			}
		} else if assert.Error(err, tc.name) {
			assert.Contains(err.Error(), tc.expected, tc.name)
		}
	}
}
