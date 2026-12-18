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
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/microbus-io/testarossa"
)

const (
	frameworkSkill = "---\nname: x\nmetadata:\n  author: microbus.io\n---\n\nTheirs\n"
	projectSkill   = "---\nname: x\n---\n\nauthor: microbus.io\n"
)

func TestInstall_ReplacesOnlyFrameworkSkills(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	src := writeTree(t, map[string]string{
		"go.mod":                              "module framework",
		".claude/rules/microbus.md":           "new rules",
		".claude/skills/kept/SKILL.md":        frameworkSkill + "new",
		".claude/skills/kept/assets/new.go":   "new",
		".claude/skills/added/SKILL.md":       frameworkSkill,
		".claude/skills/unfinished/SKILL.md":  frameworkSkill,
		".claude/skills/windows/SKILL.md":     frameworkSkill,
		".claude/skills/kept/references/a.md": "new",
	})
	dst := writeTree(t, map[string]string{
		"go.mod":                             "module project",
		".claude/settings.json":              "{}",
		".claude/rules/microbus.md":          "old rules",
		".claude/rules/own.md":               "own rules",
		".claude/skills/kept/SKILL.md":       frameworkSkill + "old",
		".claude/skills/kept/assets/old.go":  "old",
		".claude/skills/dropped/SKILL.md":    frameworkSkill,
		".claude/skills/windows/SKILL.md":    "---\r\nmetadata:\r\n  author: microbus.io\r\n---\r\n",
		".claude/skills/windows/stale.md":    "old",
		".claude/skills/own/SKILL.md":        projectSkill,
		".claude/skills/group/kept/SKILL.md": frameworkSkill,
	})
	err := os.Mkdir(filepath.Join(dst, ".claude", "skills", "unfinished"), 0o755)
	assert.NoError(err)

	err = install(src, dst)
	assert.NoError(err)
	expected := map[string]string{
		"go.mod":                              "module project",
		".claude/settings.json":               "{}",
		".claude/rules/microbus.md":           "new rules",
		".claude/rules/own.md":                "own rules",
		".claude/skills/kept/SKILL.md":        frameworkSkill + "new",
		".claude/skills/kept/assets/new.go":   "new",
		".claude/skills/kept/references/a.md": "new",
		".claude/skills/added/SKILL.md":       frameworkSkill,
		".claude/skills/unfinished/SKILL.md":  frameworkSkill,
		".claude/skills/windows/SKILL.md":     frameworkSkill,
		".claude/skills/own/SKILL.md":         projectSkill,
		".claude/skills/group/kept/SKILL.md":  frameworkSkill,
	}
	assert.Equal(expected, readTree(t, dst))

	// Installing again changes nothing
	err = install(src, dst)
	assert.NoError(err)
	assert.Equal(expected, readTree(t, dst))
}

func TestInstall_NameClashChangesNothing(t *testing.T) {
	t.Parallel()

	src := writeTree(t, map[string]string{
		"go.mod":                       "module framework",
		".claude/rules/microbus.md":    "new rules",
		".claude/skills/kept/SKILL.md": frameworkSkill + "new",
		".claude/skills/mine/SKILL.md": frameworkSkill,
	})
	for name, file := range map[string]string{
		"untagged":   ".claude/skills/mine/SKILL.md",
		"no skill":   ".claude/skills/mine/notes.md",
		"subfolders": ".claude/skills/mine/nested/SKILL.md",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)
			files := map[string]string{
				"go.mod":                          "module project",
				".claude/rules/microbus.md":       "old rules",
				".claude/skills/kept/SKILL.md":    frameworkSkill + "old",
				".claude/skills/dropped/SKILL.md": frameworkSkill,
				file:                              projectSkill,
			}
			dst := writeTree(t, files)
			err := install(src, dst)
			assert.Contains(err, "mine")
			assert.Equal(files, readTree(t, dst))
		})
	}
}

func TestInstall_FailedCopyCanRunAgain(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	src := writeTree(t, map[string]string{
		"go.mod":                       "module framework",
		".claude/rules/microbus.md":    "rules",
		".claude/skills/kept/notes.md": "notes",
	})
	dst := writeTree(t, map[string]string{"go.mod": "module project"})

	// The copy fails at the dangling link, before it reaches notes.md
	skill := filepath.Join(src, ".claude", "skills", "kept", "SKILL.md")
	err := os.Symlink("missing", skill)
	assert.NoError(err)
	err = install(src, dst)
	assert.Error(err)
	_, err = os.Stat(filepath.Join(dst, ".claude", "skills", "kept"))
	assert.True(os.IsNotExist(err))

	err = os.Remove(skill)
	assert.NoError(err)
	err = os.WriteFile(skill, []byte(frameworkSkill), 0o644)
	assert.NoError(err)
	err = install(src, dst)
	assert.NoError(err)
	assert.Equal(frameworkSkill, readTree(t, dst)[".claude/skills/kept/SKILL.md"])
}

func TestInstall_RefusesWrongDirectory(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	files := map[string]string{
		"go.mod":                       "module framework",
		".claude/rules/microbus.md":    "rules",
		".claude/skills/kept/SKILL.md": frameworkSkill,
	}
	src := writeTree(t, files)
	err := install(src, src)
	assert.Error(err)
	assert.Equal(files, readTree(t, src))

	dst := t.TempDir()
	err = install(src, dst)
	assert.Error(err)
	assert.Equal(map[string]string{}, readTree(t, dst))
}

func TestInstall_ThisRelease(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	src, err := releaseDir()
	assert.NoError(err)
	dst := writeTree(t, map[string]string{"go.mod": "module project"})
	err = install(src, dst)
	assert.NoError(err)
	for _, dir := range []string{"rules", "skills"} {
		assert.Equal(readTree(t, filepath.Join(src, ".claude", dir)), readTree(t, filepath.Join(dst, ".claude", dir)))
	}
}

// writeTree writes files to a temporary directory, by their slash-separated paths.
func writeTree(t *testing.T, files map[string]string) (root string) {
	t.Helper()
	assert := testarossa.For(t)
	root = t.TempDir()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		assert.NoError(err)
		err = os.WriteFile(path, []byte(content), 0o644)
		assert.NoError(err)
	}
	return root
}

// readTree reads the files under a directory, by their slash-separated paths.
func readTree(t *testing.T, root string) (files map[string]string) {
	t.Helper()
	files = map[string]string{}
	err := fs.WalkDir(os.DirFS(root), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() == ".DS_Store" {
			return err
		}
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		files[path] = string(content)
		return err
	})
	testarossa.For(t).NoError(err)
	return files
}
