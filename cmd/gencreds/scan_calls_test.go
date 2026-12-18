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
	"slices"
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
	calls, looseForHost, err := scanProxyCalls(dir)
	assert.NoError(err)
	assert.False(looseForHost)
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

// scanSnippet returns the rules and the broad-grant warnings of a microservice whose service.go has the given
// functions. The first line of the functions is line 12.
func scanSnippet(t *testing.T, functions string) (rules []string, warnings []string) {
	t.Helper()
	assert := testarossa.For(t)
	dir := t.TempDir()
	for name, content := range map[string]string{
		"svcapi/definition.go": "package svcapi\n\nconst Hostname = \"svc.example\"\n",
		"intermediate.go":      "package svc\n",
		"service.go": "package svc\n\nimport (\n\t\"context\"\n\n\t\"github.com/microbus-io/fabric/pub\"\n" +
			"\t\"github.com/microbus-io/fabric/service\"\n\n\t\"github.com/microbus-io/fabric/cmd/gencreds/testdata/weird/weirdapi\"\n)\n\n" +
			functions + "\n",
	} {
		path := filepath.Join(dir, name)
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		assert.NoError(err)
		err = os.WriteFile(path, []byte(content), 0o644)
		assert.NoError(err)
	}
	repo := repoPath(t, "cmd/gencreds")
	in, err := scanService(dir, repo, pkgresolver.New(repo))
	if !assert.NoError(err, functions) {
		return nil, nil
	}
	all, refused, err := buildACLRules(in)
	assert.NoError(err)
	assert.Len(refused, 0)
	for _, r := range subsumptionDedup(all) {
		if strings.Contains(r.Subject, ".safe.888.") || strings.Contains(r.Subject, ".reply.") || strings.HasSuffix(r.Subject, ".safe.*.*.svc_example.>") {
			continue // Every microservice has these
		}
		rules = append(rules, r.Verb+" "+strings.TrimPrefix(r.Subject, "{{plane}}."))
	}
	slices.Sort(rules)
	return rules, in.Warnings
}

// TestScanService_KeptProxies pins that a client or a hook that is not called in the expression that creates it is
// granted all that its package declares, apart from the trust root port, with a warning.
func TestScanService_KeptProxies(t *testing.T) {
	assert := testarossa.For(t)
	everyEndpoint := func(host string) (rules []string) {
		rules, _ = scanSnippet(t, "func (svc *Service) do(ctx context.Context, h string) {\n"+
			strings.Join([]string{
				"weirdapi.NewClient(svc)" + host + ".Plain(ctx)", "weirdapi.NewClient(svc)" + host + ".PathArg(ctx, h)",
				"weirdapi.NewClient(svc)" + host + ".GreedyArg(ctx, h)", "weirdapi.NewClient(svc)" + host + ".PeriodInPath(ctx)",
				"weirdapi.NewClient(svc)" + host + ".AnyMethod(ctx)", "weirdapi.NewClient(svc)" + host + ".InternalPort(ctx)",
				"weirdapi.NewClient(svc)" + host + ".SlashHostRoot(ctx)", "weirdapi.NewClient(svc)" + host + ".SlashHostPort(ctx)",
				"weirdapi.NewClient(svc)" + host + ".SlashHostPathArg(ctx, h)", "weirdapi.NewClient(svc)" + host + ".SpecialHostRoute(ctx)",
				"weirdapi.NewClient(svc)" + host + ".UpperCasePath(ctx)",
			}, "\n")+"\n}")
		return rules
	}
	own := everyEndpoint("")
	assert.Len(own, 10)
	for _, tc := range []struct {
		code  string
		rules []string
		host  string
	}{
		{"func (svc *Service) do(ctx context.Context) { c := weirdapi.NewClient(svc); c.Plain(ctx) }", own, "weird.fixture"},
		{"func (svc *Service) do(ctx context.Context) { svc.weird = weirdapi.NewMulticastClient(svc) }", own, "weird.fixture"},
		{"func (svc *Service) do(ctx context.Context) { svc.call(ctx, weirdapi.NewClient(svc)) }", own, "weird.fixture"},
		{"func (svc *Service) do(ctx context.Context) { f := weirdapi.NewClient(svc).Plain; f(ctx) }", own, "weird.fixture"},
		{"func (svc *Service) do(ctx context.Context) { c := weirdapi.NewClient(svc).ForHost(\"x.host\"); c.Plain(ctx) }", everyEndpoint(".ForHost(\"x.host\")"), "x.host"},
		{"func (svc *Service) do(ctx context.Context, h string) { c := weirdapi.NewClient(svc).ForHost(h); c.Plain(ctx) }", everyEndpoint(".ForHost(h)"), "any hostname"},
		{"func (svc *Service) do(ctx context.Context) { c := weirdapi.NewClient(svc); c.ForHost(\"x.host\").Plain(ctx) }", everyEndpoint(".ForHost(h)"), "any hostname"},
	} {
		rules, warnings := scanSnippet(t, tc.code)
		assert.Equal(tc.rules, rules, tc.code)
		if assert.Len(warnings, 1, tc.code) {
			assert.Contains(warnings[0], "service.go:12: granting every endpoint of github.com/microbus-io/fabric/cmd/gencreds/testdata/weird/weirdapi on "+tc.host+",", tc.code)
			assert.Contains(warnings[0], "except on the trust root port: TrustRoot", tc.code)
		}
	}

	// A hook is granted every event, and a trigger needs no grant of its own
	rules, warnings := scanSnippet(t, "func (svc *Service) do(ctx context.Context) { hook := weirdapi.NewHook(svc); hook.OnSomething(nil) }")
	assert.Equal([]string{"SUB safe.417.*.weird_fixture.*.POST.on-something"}, rules)
	assert.Len(warnings, 1)
	rules, warnings = scanSnippet(t, "func (svc *Service) do(ctx context.Context) { trigger := weirdapi.NewMulticastTrigger(svc); trigger.OnSomething(ctx) }")
	assert.Len(rules, 0)
	assert.Len(warnings, 0)
}

// TestScanService_RawRequests pins what is granted for each way to build the options of a request.
func TestScanService_RawRequests(t *testing.T) {
	assert := testarossa.For(t)
	const a, b = "PUB safe.443.svc_example.a_host.*.GET.x", "PUB safe.444.svc_example.b_host.*.POST.y"
	const anything = "PUB safe.*.svc_example.*.*.*.>"
	const fn = "func (svc *Service) do(ctx context.Context, u string, extra ...pub.Option) "
	for _, tc := range []struct {
		code     string
		rules    []string
		warnings int
	}{
		{fn + "{ svc.Request(ctx, pub.GET(\"https://a.host/x\"), pub.Body(u)) }", []string{a}, 0},
		{fn + "{ svc.GET(ctx, \"https://a.host/x\"); svc.Connector.POST(ctx, \"https://b.host:444/y\", u) }", []string{a, b}, 0},
		{fn + "{ svc.Request(ctx, pub.Method(\"any\"), pub.URL(\"https://a.host/x\")) }", []string{"PUB safe.443.svc_example.a_host.*.*.x"}, 0},
		{fn + "{ svc.GET(ctx, u) }", []string{"PUB safe.*.svc_example.*.*.GET.>"}, 0},
		{fn + "{ other.GET(ctx, \"https://a.host/x\") }", nil, 0},
		{fn + "{ svc.Request(ctx, pub.GET(\"https://\" + u)) }", []string{"PUB safe.*.svc_example.*.*.GET.>"}, 0},
		{fn + "{ svc.Request(ctx, pub.Options(pub.Method(\"GET\"), pub.URL(\"https://a.host/x\"))) }", []string{a}, 0},
		{fn + "{ var opts []pub.Option; opts = append(opts, pub.GET(\"https://a.host/x\")); svc.Publish(ctx, opts...) }", []string{a}, 0},
		{fn + "{ opt := pub.GET(\"https://a.host/x\"); svc.Connector.Request(ctx, opt) }", []string{a}, 0},
		// Each branch can set the URL and the method
		{fn + "{ opts := []pub.Option{}; if u == \"\" { opts = append(opts, pub.GET(\"https://a.host/x\")) } else { opts = append(opts, pub.POST(\"https://b.host:444/y\")) }; svc.Request(ctx, opts...) }",
			[]string{a, "PUB safe.443.svc_example.a_host.*.POST.x", "PUB safe.444.svc_example.b_host.*.GET.y", b}, 0},
		{fn + "{ svc.Request(ctx, pub.GET(\"https://a.host/x\"), pub.RelativeURL(u)) }", []string{"PUB safe.*.svc_example.*.*.GET.>"}, 0},
		// Options that the function does not show can set anything
		{fn + "{ svc.Request(ctx, extra...) }", []string{anything}, 1},
		{fn + "{ svc.Request(ctx, pub.GET(\"https://a.host/x\"), pub.Options(extra...)) }", []string{anything}, 1},
		{fn + "{ extra = append(extra, pub.GET(\"https://a.host/x\")); svc.Request(ctx, extra...) }", []string{anything}, 1},
		{fn + "{ svc.Request(ctx, buildOptions(u)...) }", []string{anything}, 1},
		{fn + "{ opts, err := buildOptions(u); svc.Request(ctx, opts...) }", []string{anything}, 1},
		{fn + "{ opts := []pub.Option{pub.GET(\"https://a.host/x\")}; opts[0] = other; svc.Request(ctx, opts...) }", []string{anything}, 1},
		{"func send(ctx context.Context, svc service.Publisher, opts ...pub.Option) { svc.Request(ctx, opts...) }", []string{anything}, 1},
		// A method of another type is not a request of the microservice
		{fn + "{ data := []byte(u); svc.nats.Publish(u, data); http.Request(u) }", nil, 0},
	} {
		rules, warnings := scanSnippet(t, tc.code)
		assert.Equal(tc.rules, rules, tc.code)
		assert.Len(warnings, tc.warnings, tc.code)
	}
}

// TestScanService_OwnRoutes pins what is granted for a subscription written by hand.
func TestScanService_OwnRoutes(t *testing.T) {
	assert := testarossa.For(t)
	const fn = "func (svc *Service) OnStartup(ctx context.Context, name string, opts ...sub.Option) "
	for _, tc := range []struct {
		code     string
		rules    []string
		warnings int
	}{
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.At(\"GET\", \"//other.host/x\"), sub.Web()) }", []string{"SUB safe.443.*.other_host.*.GET.x"}, 0},
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.Web(), sub.Route(\"https://other.host:444/x/{id}\"), sub.Method(\"post\")) }", []string{"SUB safe.444.*.other_host.*.POST.x.*"}, 0},
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.At(name, \"//other.host/x\"), sub.Web()) }", []string{"SUB safe.443.*.other_host.*.*.x"}, 0},
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.At(\"GET\", \":666/x\"), sub.Web()) }", []string{"SUB danger.666.*.svc_example.>"}, 0},
		{"func NewService() *Service { svc := &Service{}; svc.Subscribe(\"X\", svc.x, sub.At(\"GET\", \"//other.host/x\"), sub.Web()); return svc }", []string{"SUB safe.443.*.other_host.*.GET.x"}, 0},
		// The microservice's own hostname takes no rule of its own
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.Web()) }", nil, 0},
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.At(\"GET\", \"/x/\" + name), sub.Web()) }", nil, 0},
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.At(\"GET\", \":444/x/\" + name), sub.Web()) }", nil, 0},
		// A route out of sight may be elsewhere
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.At(\"GET\", name), sub.Web()) }", nil, 1},
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.At(\"GET\", \"//\" + name + \"/x\"), sub.Web()) }", nil, 1},
		{fn + "{ svc.Subscribe(\"X\", svc.x, sub.At(\"GET\", \":\" + name), sub.Web()) }", nil, 1},
		{fn + "{ svc.Subscribe(\"X\", svc.x, opts...) }", nil, 1},
		// A method of another type
		{fn + "{ svc.nats.Subscribe(name, svc.x) }", nil, 0},
	} {
		rules, warnings := scanSnippet(t, tc.code)
		assert.Equal(tc.rules, rules, tc.code)
		assert.Len(warnings, tc.warnings, tc.code)
	}
}

// TestScanService_Subdirectories pins that the code of a microservice's subdirectories is granted what it calls, and
// that its tests and its *api package are not scanned.
func TestScanService_Subdirectories(t *testing.T) {
	assert := testarossa.For(t)
	dir := t.TempDir()
	request := func(pkg string, host string) string {
		return "package " + pkg + "\n\nimport \"github.com/microbus-io/fabric/pub\"\n\nfunc call(svc service.Publisher, opt pub.Option) {\n\t" +
			"svc.Request(ctx, pub.GET(\"https://" + host + "/x\"))\n}\n"
	}
	for name, content := range map[string]string{
		"service.go":                request("svc", "root.host"),
		"svcapi/definition.go":      "package svcapi\n\nconst Hostname = \"svc.example\"\n",
		"svcapi/clientext.go":       request("svcapi", "api.host"),
		"inner/deep/call.go":        request("deep", "deep.host"),
		"inner/mock.go":             request("inner", "inner.host"),
		"inner/call_test.go":        request("inner", "test.host"),
		"inner/testdata/fixture.go": request("fixture", "testdata.host"),
		"mock.go":                   request("svc", "mock.host"),
		"inner/sub.go":              "package inner\n\nfunc call(svc service.Publisher, opts []pub.Option) {\n\tsvc.Request(ctx, opts...)\n}\n",
	} {
		path := filepath.Join(dir, name)
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		assert.NoError(err)
		err = os.WriteFile(path, []byte(content), 0o644)
		assert.NoError(err)
	}
	reqs, warnings, err := scanRawRequests(dir)
	assert.NoError(err)
	if assert.Len(warnings, 1) {
		assert.Contains(warnings[0], "inner/sub.go:4:")
	}
	hosts := []string{}
	for _, r := range reqs {
		hosts = append(hosts, r.hostname)
	}
	slices.Sort(hosts)
	assert.Equal([]string{"deep.host", "inner.host", "root.host"}, slices.DeleteFunc(hosts, func(h string) bool { return h == "*" }))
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
