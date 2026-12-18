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
	"regexp"
	"strings"
	"testing"

	"github.com/microbus-io/testarossa"
	"go.yaml.in/yaml/v3"
)

// TestSkills checks the framework's skills against the Agent Skills specification, agentskills.io/specification.
func TestSkills(t *testing.T) {
	t.Parallel()

	nameRegexp := regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	resourceRegexp := regexp.MustCompile("`((?:assets|references|scripts)/[^`<>*]+)`")
	specFields := map[string]bool{
		"name":          true,
		"description":   true,
		"license":       true,
		"compatibility": true,
		"metadata":      true,
		"allowed-tools": true,
	}

	root := filepath.Join("..", "..", ".claude", "skills")
	entries, err := os.ReadDir(root)
	testarossa.For(t).NoError(err)
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		count++
		dir := entry.Name()
		t.Run(dir, func(t *testing.T) {
			assert := testarossa.For(t)

			raw, err := os.ReadFile(filepath.Join(root, dir, "SKILL.md"))
			assert.NoError(err)
			content := strings.ReplaceAll(string(raw), "\r\n", "\n")
			rest, ok := strings.CutPrefix(content, "---\n")
			assert.True(ok, "no frontmatter")
			frontmatter, body, ok := strings.Cut(rest, "\n---\n")
			assert.True(ok, "unterminated frontmatter")

			var fields map[string]any
			err = yaml.Unmarshal([]byte(frontmatter), &fields)
			assert.NoError(err)
			for field := range fields {
				assert.True(specFields[field], "field %s is not in the specification", field)
			}

			assert.True(isFrameworkSkill(filepath.Join(root, dir)), "no author: microbus.io in the metadata")
			metadata, _ := fields["metadata"].(map[string]any)
			assert.Equal("microbus.io", metadata["author"])

			name, _ := fields["name"].(string)
			assert.Equal(dir, name)
			assert.True(len(name) <= 64 && nameRegexp.MatchString(name), "invalid name")
			description, _ := fields["description"].(string)
			assert.True(len(description) > 0 && len(description) <= 1024, "description of %d characters", len(description))
			assert.Contains(description, "Use ", "description does not say when to use the skill")

			assert.True(strings.TrimSpace(body) != "", "empty body")
			assert.True(strings.Count(content, "\n") < 500, "SKILL.md of 500 lines or more")
			for _, match := range resourceRegexp.FindAllStringSubmatch(body, -1) {
				_, err := os.Stat(filepath.Join(root, dir, filepath.FromSlash(match[1])))
				assert.NoError(err, "missing resource %s", match[1])
			}
		})
	}
	testarossa.For(t).True(count > 0, "no skills found")
}

// TestGoMod checks that go run accepts a package of the framework at a version, which the handoff of an upgrade needs.
func TestGoMod(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	content, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	assert.NoError(err)
	directive := regexp.MustCompile(`(?m)^\s*(replace|exclude)\b`)
	assert.False(directive.Match(content), "go.mod has a replace or exclude directive")
}
