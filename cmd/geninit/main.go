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

/*
Geninit scaffolds a new Microbus project: the main package, the config and env files, the settings of Claude Code, Codex
and VS Code, and a new Ed25519 key for signing bearer tokens, which goes in the git-ignored config.local.yaml.

Usage:

	geninit [-dir <project root>]

The project root is the current directory by default. You can run geninit again on an established project. It creates the
files that are missing, and never replaces the signing key. It keeps the content of the files that exist, but adds what
Microbus needs to CLAUDE.md, AGENTS.md, .gitignore, main/env.yaml, config.local.yaml and .claude/settings.json if it is
missing from them. A warning on stderr tells you what to add by hand to a .vscode/launch.json or .claude/settings.json that
geninit cannot complete.
*/
package main

import (
	"embed"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed templates/*.txt
var templatesFS embed.FS

func main() {
	dir := flag.String("dir", ".", "project root directory to scaffold")
	flag.Parse()

	root, err := filepath.Abs(*dir)
	if err != nil {
		fail(err)
	}
	g := &generator{root: root}
	err = g.run()
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "geninit: %v\n", err)
	os.Exit(1)
}

// template returns the named embedded template as a string.
func template(name string) string {
	b, err := templatesFS.ReadFile("templates/" + name)
	if err != nil {
		panic(err)
	}
	return string(b)
}
