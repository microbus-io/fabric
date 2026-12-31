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
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestGeninit_FreshScaffold(t *testing.T) {
	assert := testarossa.For(t)
	root := t.TempDir()
	g := &generator{root: root}
	err := g.run()
	assert.NoError(err)

	for _, rel := range []string{
		"main/main.go", "main/env.yaml", "CLAUDE.md", "AGENTS.md", "config.yaml",
		"config.local.yaml", "env.yaml", "env.local.yaml", ".gitignore",
		".vscode/launch.json", ".claude/settings.json",
	} {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		assert.NoError(err, "expected %s", rel)
	}

	main := readFile(t, root, "main/main.go")
	assert.Contains(main, "foreman.NewService()")

	gitignore := readFile(t, root, ".gitignore")
	assert.Contains(gitignore, "*.local.*")
	assert.Contains(gitignore, "tmp-genworkflowmmd-*")

	agents := readFile(t, root, "AGENTS.md")
	assert.Contains(agents, codexMarker)
}

func TestGeninit_KeyIsValidEd25519(t *testing.T) {
	assert := testarossa.For(t)
	root := t.TempDir()
	g := &generator{root: root}
	err := g.run()
	assert.NoError(err)

	der := extractKey(t, readFile(t, root, "config.local.yaml"))
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	assert.NoError(err)
	_, ok := parsed.(ed25519.PrivateKey)
	assert.True(ok, "key is not Ed25519")
}

func TestGeninit_Idempotent(t *testing.T) {
	assert := testarossa.For(t)
	root := t.TempDir()
	custom := "## Project conventions\n\nKeep this guidance.\n"
	err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(custom), 0644)
	assert.NoError(err)

	g := &generator{root: root}
	err = g.run()
	assert.NoError(err)
	keyBefore := extractKey(t, readFile(t, root, "config.local.yaml"))
	agents := codexMarker + "\n" + custom
	assert.Equal(agents, readFile(t, root, "AGENTS.md"))

	// A second run must not overwrite files nor mint a new key.
	err = g.run()
	assert.NoError(err)
	keyAfter := extractKey(t, readFile(t, root, "config.local.yaml"))
	assert.Equal(keyBefore, keyAfter)
	assert.Equal(agents, readFile(t, root, "AGENTS.md"))
}

// TestGeninit_KeyDespiteComment pins that a comment that names bearer.token.core does not count as its configuration.
func TestGeninit_KeyDespiteComment(t *testing.T) {
	assert := testarossa.For(t)
	for _, tc := range []struct {
		config string
		added  bool
	}{
		{"# bearer.token.core takes a key\nall:\n  X: bearer.token.core\n", true},
		{"bearer.token.core:\n  PrivateKey: mine\n", false},
		{"all:\n  X: 1\n\n\"bearer.token.core\" :\n  Other: 1\n", false},
	} {
		root := t.TempDir()
		err := os.WriteFile(filepath.Join(root, "config.local.yaml"), []byte(tc.config), 0644)
		assert.NoError(err)
		g := &generator{root: root}
		err = g.signingKey()
		assert.NoError(err)
		assert.Equal(tc.added, readFile(t, root, "config.local.yaml") != tc.config, tc.config)
	}
}

// TestGeninit_MainCompiles builds the scaffolded main.go, placing it in this module with an overlay.
func TestGeninit_MainCompiles(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go command")
	}
	assert := testarossa.For(t)
	root := t.TempDir()
	g := &generator{root: root}
	err := g.mainPackage()
	assert.NoError(err)
	cwd, err := os.Getwd()
	assert.NoError(err)
	overlay, err := json.Marshal(map[string]any{
		"Replace": map[string]string{filepath.Join(cwd, "scaffolded", "main.go"): filepath.Join(root, "main", "main.go")},
	})
	assert.NoError(err)
	overlayPath := filepath.Join(root, "overlay.json")
	err = os.WriteFile(overlayPath, overlay, 0644)
	assert.NoError(err)
	out, err := exec.Command("go", "build", "-overlay", overlayPath, "-o", os.DevNull, "./scaffolded").CombinedOutput()
	assert.NoError(err, string(out))
}

func TestGeninit_PrependsMissingPointers(t *testing.T) {
	assert := testarossa.For(t)
	root := t.TempDir()
	claude := "# Billing\n\nThis project uses the Microbus framework for its backend.\n" +
		"Read all `.md` files in `.claude/rules/` when in doubt.\n"
	err := os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte(claude), 0644)
	assert.NoError(err)
	agents := claudeMarker + "\n\nAn earlier note about `.claude/rules/codex.txt`.\n"
	err = os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(agents), 0644)
	assert.NoError(err)

	g := &generator{root: root}
	err = g.run()
	assert.NoError(err)
	assert.Equal(claudeMarker+"\n"+claude, readFile(t, root, "CLAUDE.md"))
	assert.Equal(codexMarker+"\n"+agents, readFile(t, root, "AGENTS.md"))
}

func TestGeninit_MergesExistingSettings(t *testing.T) {
	assert := testarossa.For(t)
	existing := `{
  "permissions": { "allow": ["Bash(npm:*)", "Bash(go vet:*)"] },
  "env": { "FOO": "bar" }
}`
	merged, changed, err := mergeSettings(existing, template("settings.json.txt"))
	assert.NoError(err)
	assert.True(changed)
	assert.Contains(merged, `"FOO": "bar"`)                    // preserved
	assert.Contains(merged, `"Bash(npm:*)"`)                   // preserved
	assert.Contains(merged, `"Bash(go build:*)"`)              // added
	assert.Equal(1, strings.Count(merged, `"Bash(go vet:*)"`)) // not duplicated
}

func TestGeninit_PreservesUserMain(t *testing.T) {
	assert := testarossa.For(t)
	root := t.TempDir()
	custom := "package main\n\nfunc main() { /* mine */ }\n"
	err := os.MkdirAll(filepath.Join(root, "main"), 0755)
	assert.NoError(err)
	err = os.WriteFile(filepath.Join(root, "main/main.go"), []byte(custom), 0644)
	assert.NoError(err)

	g := &generator{root: root}
	err = g.run()
	assert.NoError(err)
	assert.Equal(custom, readFile(t, root, "main/main.go"))
}

func readFile(t *testing.T, root, rel string) string {
	t.Helper()
	assert := testarossa.For(t)
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	assert.NoError(err)
	return string(b)
}

func extractKey(t *testing.T, configLocal string) []byte {
	t.Helper()
	assert := testarossa.For(t)
	for line := range strings.SplitSeq(configLocal, "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, "PrivateKey:")
		if ok {
			der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
			assert.NoError(err)
			return der
		}
	}
	t.Fatal("no PrivateKey in config.local.yaml")
	return nil
}
