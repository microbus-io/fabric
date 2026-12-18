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
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// releaseDir returns the root of the copy of the framework that this program was compiled from.
func releaseDir() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok || !filepath.IsAbs(file) {
		return "", fmt.Errorf("cannot locate the source code of Microbus; remove -trimpath from GOFLAGS")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file))), nil
}

// install copies the rules and skills of the framework at src to the project at dst. It changes nothing if a skill of
// the project's own has the name of one of them.
func install(src, dst string) error {
	dstInfo, err := os.Stat(filepath.Join(dst, "go.mod"))
	if err != nil {
		return fmt.Errorf("no go.mod here; run from the root of the project")
	}
	srcInfo, err := os.Stat(filepath.Join(src, "go.mod"))
	if err != nil {
		return err
	}
	if os.SameFile(srcInfo, dstInfo) {
		return fmt.Errorf("this is the framework itself, not a project that uses it")
	}
	srcRules, dstRules := filepath.Join(src, ".claude", "rules"), filepath.Join(dst, ".claude", "rules")
	srcSkills, dstSkills := filepath.Join(src, ".claude", "skills"), filepath.Join(dst, ".claude", "skills")
	shipped, err := subdirs(srcSkills)
	if err != nil {
		return err
	}
	installed, err := subdirs(dstSkills)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	var clashes []string
	for _, name := range shipped {
		entries, err := os.ReadDir(filepath.Join(dstSkills, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if len(entries) > 0 && !isFrameworkSkill(filepath.Join(dstSkills, name)) {
			clashes = append(clashes, name)
		}
	}
	if len(clashes) > 0 {
		return fmt.Errorf("nothing was changed: the project has skills of its own with the names of Microbus skills: %s",
			strings.Join(clashes, ", "))
	}

	err = copyDir(srcRules, dstRules)
	if err != nil {
		return err
	}
	for _, name := range installed {
		dir := filepath.Join(dstSkills, name)
		if isFrameworkSkill(dir) {
			err = os.RemoveAll(dir)
			if err != nil {
				return err
			}
		}
	}
	for _, name := range shipped {
		err = copyDir(filepath.Join(srcSkills, name), filepath.Join(dstSkills, name))
		if err != nil {
			// Half a skill could pass for the project's own in the next run
			os.RemoveAll(filepath.Join(dstSkills, name))
			return err
		}
	}
	return nil
}

// isFrameworkSkill indicates if the front matter of the skill in the directory names the framework as its author.
func isFrameworkSkill(dir string) bool {
	content, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return false
	}
	for i, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if i > 0 && line == "---" {
			return false
		}
		if line == "author: microbus.io" {
			return true
		}
	}
	return false
}

// subdirs returns the names of the directories in the directory.
func subdirs(dir string) (names []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// copyDir copies the files of a directory tree over those at dst. The copies are writable, also when the originals are
// not, such as those in the module cache.
func copyDir(src, dst string) error {
	err := os.MkdirAll(dst, 0o755)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())
		if entry.IsDir() {
			err = copyDir(from, to)
			if err != nil {
				return err
			}
			continue
		}
		content, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		err = os.WriteFile(to, content, 0o644)
		if err != nil {
			return err
		}
	}
	return nil
}
