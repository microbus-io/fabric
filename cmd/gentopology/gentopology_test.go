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
	"runtime"
	"strings"
	"testing"

	"github.com/microbus-io/fabric/cmd/internal/schema"
	"github.com/microbus-io/testarossa"
)

// repoPath returns an absolute path under the repository root, robust
// against the test runner's CWD.
func repoPath(t *testing.T, rel string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatalf("runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			abs := filepath.Join(dir, rel)
			if _, err := os.Stat(abs); err != nil {
				t.Fatalf("path does not exist: %s", abs)
			}
			return abs
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not find go.mod walking up from %s", file)
		}
		dir = parent
	}
}

// TestRun_RealBundle exercises the full pipeline against the framework's
// own main.go bundle, asserting key properties of the resulting mermaid.
// Doesn't pin byte equality - operators tweaking service names or the
// bundle composition would otherwise have to update a brittle golden.
func TestRun_RealBundle(t *testing.T) {
	// No parallel - scans the full main bundle.
	assert := testarossa.For(t)
	mainGo := repoPath(t, "main/main.go")
	out := filepath.Join(t.TempDir(), "topology.mmd")
	if err := run(config{bundle: mainGo, out: out}); err != nil {
		t.Fatalf("run: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	got := string(data)

	// Structural shape: header, classDefs, class statements at the end.
	wantSubstr := []string{
		"graph LR",
		"classDef core",
		"classDef svc",
		"classDef danger fill:#f15922",
		"classDef ext",
		"class ",
	}
	for _, want := range wantSubstr {
		assert.Contains(got, want, "output missing %q", want)
	}

	// Spot-check known relationships in the bundle. bearer.token.core
	// and access.token.core expose :666/mint, so edges into them carry
	// the danger label and they're classified as danger nodes.
	checks := map[string]string{
		"foreman has SQL":             "foreman.core --- foreman.core.db[(SQL)]",
		"yellowpages has SQL":         "yellowpages.example.db[(SQL)]",
		"events flow source → sink":   " -..-> eventsink.example",
		"hello calls calculator":      "hello.example[Hello<br>hello.example] ---> calculator.example",
		"login calls bearer.token":    "login.example[Login<br>login.example] --->|danger| bearer.token.core",
		"creditflow calls foreman":    "creditflow.example[CreditFlow<br>creditflow.example] ---> foreman.core",
		"some service has cloud":      ".cloud@{shape: cloud, label:",
		"bearer.token.core is danger": "bearer.token.core danger",
		"embedder has Py":             "embedder.example.py[[Py]]",
		"banksupport runs a subgraph": "banksupport.example ---> llm.core",
		"egress reaches any host":     "http.egress.core[HTTPEgress<br>http.egress.core] --> http.egress.core.cloud@{shape: cloud, label: \"HTTP\"}",
		"requests enter the ingress":  "http.ingress.core.clients@{shape: cloud, label: \"HTTP\"} <--> http.ingress.core", // Chatroom calls clients back
		"chatroom calls browsers":     "chatroom.example --> chatroom.example.ws@{shape: cloud, label: \"WS\"}",
		"cloud from a config default": "claude.llm.core --> claude.llm.core.cloud@{shape: cloud, label: \"api.anthropic.com\"}",
	}
	for desc, substr := range checks {
		assert.Contains(got, substr, "%s: missing %q", desc, substr)
	}
}

// TestRun_KitchenFixture checks the manifest and the topology of the kitchen fixture.
func TestRun_KitchenFixture(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	kitchen, err := schema.ReadManifest(repoPath(t, "cmd/gencreds/testdata/kitchen/manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	weird, err := schema.ReadManifest(repoPath(t, "cmd/gencreds/testdata/weird/manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	assert.Equal("kitchen.fixture", kitchen.General.Hostname)
	assert.Equal("weird.fixture", weird.General.Hostname)
	assert.Equal(weird.General.Package+"/weirdapi", kitchen.InboundEvents["OnSomething"].Package)
	_, published := weird.OutboundEvents["OnSomething"]
	assert.True(published)

	mainGo := repoPath(t, "cmd/gencreds/testdata/bundlemain/main.go")
	out := filepath.Join(t.TempDir(), "topology.mmd")
	err = run(config{bundle: mainGo, out: out})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	diagram := string(data)
	assert.Contains(diagram, "kitchen.fixture[Kitchen<br>kitchen.fixture] --->|danger| weird.fixture")
	assert.Contains(diagram, "weird.fixture -..-> kitchen.fixture")
	assert.Contains(diagram, "kitchen.fixture --> kitchen.fixture.ws@{shape: cloud, label: \"WS\"}") // It has an event on :435
	assert.NotContains(diagram, "weird.fixture.ws")
	assert.NotContains(diagram, ".clients@") // No ingress in the application
}

// TestRun_CallsOutsideMicroservice checks that the diagram has the calls that a microservice makes from code outside its
// directory: in a function that takes it by its type, and in a shared function that it calls.
func TestRun_CallsOutsideMicroservice(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	err := os.MkdirAll("testdata", 0o755)
	if !assert.NoError(err) {
		return
	}
	dir, err := os.MkdirTemp("testdata", "case-")
	if !assert.NoError(err) {
		return
	}
	defer os.RemoveAll(dir)
	fixtures := "github.com/microbus-io/fabric/cmd/internal/bundle/testdata"
	casePath := "github.com/microbus-io/fabric/cmd/gentopology/" + filepath.ToSlash(dir)
	files := map[string]string{
		"main.go": `package main

import (
	"context"

	"FIX/alpha"
	"FIX/alpha/alphaapi"
	"FIX/beta"
	"FIX/beta/betaapi"
	"CASE/shared"
	"github.com/microbus-io/fabric/application"
)

func main() {
	a := alpha.NewService()
	a.SetOnStartup(func(ctx context.Context) error { return betaapi.NewClient(a).Save(ctx, "x") })
	b := beta.NewService()
	b.SetOnStartup(func(ctx context.Context) error { return shared.Warm(ctx, b) })
	_ = alphaapi.Hostname
	application.New().Add(a, b)
}
`,
		"shared/shared.go": `package shared

import (
	"context"

	"FIX/alpha/alphaapi"
	"github.com/microbus-io/fabric/service"
)

// Warm loads with whichever microservice it is given.
func Warm(ctx context.Context, svc service.Publisher) error {
	_, err := alphaapi.NewClient(svc).Load(ctx, "x")
	return err
}
`,
	}
	for name, content := range files {
		content = strings.ReplaceAll(content, `"FIX/`, `"`+fixtures+"/")
		content = strings.ReplaceAll(content, `"CASE/`, `"`+casePath+"/")
		path := filepath.Join(dir, name)
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		assert.NoError(err)
		err = os.WriteFile(path, []byte(content), 0o644)
		assert.NoError(err)
	}
	out := filepath.Join(dir, "topology.mmd")
	err = run(config{bundle: filepath.Join(dir, "main.go"), out: out})
	if !assert.NoError(err) {
		return
	}
	diagram, err := os.ReadFile(out)
	assert.NoError(err)
	assert.Contains(string(diagram), "alpha.fixture] ---> beta.fixture")
	assert.Contains(string(diagram), "beta.fixture --->|danger| alpha.fixture")
}

// TestRun_CheckMode_Clean asserts --check returns nil when the existing
// file matches what the scan would produce.
func TestRun_CheckMode_Clean(t *testing.T) {
	// No parallel - scans the full main bundle twice.
	assert := testarossa.For(t)
	mainGo := repoPath(t, "main/main.go")
	out := filepath.Join(t.TempDir(), "topology.mmd")
	// First run: write the file.
	if err := run(config{bundle: mainGo, out: out}); err != nil {
		t.Fatalf("first run: %v", err)
	}
	// Second run with --check: should be a no-op.
	assert.NoError(run(config{bundle: mainGo, out: out, check: true}), "--check on fresh output flagged a diff")
}

// TestTopologyIsCurrent asserts that the committed diagram of the framework's own bundle is what the scan produces.
func TestTopologyIsCurrent(t *testing.T) {
	// No parallel - scans the full main bundle.
	assert := testarossa.For(t)
	err := run(config{bundle: repoPath(t, "main/main.go"), out: repoPath(t, "main/topology.mmd"), check: true})
	assert.NoError(err, "run `go run ./cmd/gentopology --bundle main/main.go`")
}

// TestDetectCloud_IgnoresCommentURLs verifies that URLs appearing only
// in comments (the Apache license URL in the copyright header is the
// canonical case) do not get reported as outbound dependencies. This
// regression is what made httpegress and exampleservices/browser show
// "www.apache.org" as their cloud target despite never calling Apache.
func TestDetectCloud_IgnoresCommentURLs(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	src := `/*
Copyright (c) 2026 Example.

Licensed under the Apache License, Version 2.0 (the "License");
http://www.apache.org/licenses/LICENSE-2.0
*/

// See also https://docs.example.org/v2 for usage notes.
package svc

func A() {}
`
	if err := os.WriteFile(filepath.Join(dir, "service.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got := detectCloud(dir, nil, nil)
	assert.False(got == "www.apache.org" || got == "docs.example.org", "comment URL leaked into cloud detection: %q", got)
	assert.Equal("various", got, "got cloud %q, want %q (no statically-extractable URL outside comments)", got, "various")
}

// TestDetectCloud_DetectsRealURLDespiteCommentURL verifies that a URL
// in a string literal is still picked up when the same file also
// contains an Apache license URL in its copyright header. This is the
// pairing case for TestDetectCloud_IgnoresCommentURLs - the fix must
// strip comments without disturbing real URL literals.
func TestDetectCloud_DetectsRealURLDespiteCommentURL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	dir := t.TempDir()
	src := `/*
Copyright (c) 2026 Example.
http://www.apache.org/licenses/LICENSE-2.0
*/

package svc

const Endpoint = "https://api.example.com/v1/widgets"
`
	if err := os.WriteFile(filepath.Join(dir, "service.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got := detectCloud(dir, nil, nil)
	assert.Equal("api.example.com", got, "cloud detection")
}

// TestRun_CheckMode_Dirty asserts --check returns errCheckDiff when the
// existing file is out of date.
func TestRun_CheckMode_Dirty(t *testing.T) {
	// No parallel - scans the full main bundle.
	mainGo := repoPath(t, "main/main.go")
	out := filepath.Join(t.TempDir(), "topology.mmd")
	if err := os.WriteFile(out, []byte("stale content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := run(config{bundle: mainGo, out: out, check: true})
	if err == nil {
		t.Fatal("expected --check to flag drift, got nil")
	}
}

// TestRenderMermaid_Ingress checks that the arrow at the HTTP ingress goes both ways only if a microservice calls clients over a WebSocket.
func TestRenderMermaid_Ingress(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	http := scanned{service: service{Hostname: "http.ingress.core", Name: "HTTPIngress"}}
	smtp := scanned{service: service{Hostname: "smtp.ingress.core", Name: "SMTPIngress"}}
	chat := scanned{service: service{Hostname: "chat.example", Name: "Chat", Sockets: true}}

	diagram := string(renderMermaid([]scanned{http, smtp}))
	assert.Contains(diagram, "label: \"HTTP\"} --> http.ingress.core[")
	assert.Contains(diagram, "label: \"SMTP\"} --> smtp.ingress.core[")
	diagram = string(renderMermaid([]scanned{http, smtp, chat}))
	assert.Contains(diagram, "label: \"HTTP\"} <--> http.ingress.core[")
	assert.Contains(diagram, "label: \"SMTP\"} --> smtp.ingress.core[")
}

// TestIsPort pins that the port of a route is recognized in every form that a route takes.
func TestIsPort(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	for route, want := range map[string]bool{
		":666":                        true,
		":666/mint":                   true,
		"//other.host:666/mint":       true,
		"https://other.host:666/mint": true,
		"":                            false,
		"/666":                        false,
		":6660/x":                     false,
		":0/x":                        false,
		"//other.host/x:666":          false,
	} {
		assert.Equal(want, isPort(route, "666"), route)
	}
}
