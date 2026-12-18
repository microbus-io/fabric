---
name: init-project
description: Sets up a Go project to use Microbus, with its main app, config files, agent files and token-signing key. Use when the user asks to initialize, set up or bootstrap a Microbus project.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Do NOT explore or analyze the project unless explicitly instructed to do so. The instructions in this skill are self-contained.

## Workflow

Copy this checklist and track your progress:

```
Initialize a project to use Microbus:
- [ ] Step 1: Check if a Microbus project
- [ ] Step 2: Install agent rules and skills
- [ ] Step 3: Scaffold the project
- [ ] Step 4: Verify the build
- [ ] Step 5: Offer the tour
```

#### Step 1: Check if a Microbus Project

If `go.mod` does not exist in the project directory, this is not a Go project. Exit this workflow.

If `go.mod` does not include a reference to `github.com/microbus-io/fabric`, this is not a Microbus project. Exit this workflow.

Note whether `main/main.go` already exists. If it does not, this is a **new install** - remember this for Step 5.

#### Step 2: Install Agent Rules and Skills

Install the agent rules and skills of the Microbus version in `go.mod`:

```shell
go run github.com/microbus-io/fabric/cmd/installskills
```

It replaces the framework's rules and skills in the project, if any, and keeps the project's own. If it reports that the project has skills of its own with the names of Microbus skills, ask the user for another name for each, rename the skill's folder and the `name` in its `SKILL.md`, and run it again.

#### Step 3: Scaffold the Project

Run `geninit` to scaffold the project. It creates `main/main.go`, `main/env.yaml`, `CLAUDE.md`, `AGENTS.md`,
`config.yaml`, `config.local.yaml`, `env.yaml`, `env.local.yaml`, `.gitignore`, `.vscode/launch.json`, and
`.claude/settings.json`. When `config.local.yaml` has no `bearer.token.core` entry, it adds a freshly generated
Ed25519 token-signing key for `bearer.token.core` there. `AGENTS.md` points Codex to `.claude/rules/codex.txt`,
installed in Step 2.

`geninit` is safe to re-run. It keeps the content of existing files and adds only what one is missing, such as the
pointer line at the top of `CLAUDE.md` or `AGENTS.md`, the Microbus block of `.gitignore`, or a permission in
`.claude/settings.json`.

```shell
go run github.com/microbus-io/fabric/cmd/geninit
```

`.claude/settings.json` auto-approves the Bash commands invoked by the `housekeeping` and `regenerate-boilerplate` skills, so an agent following them is not prompted for each invocation. The file is project-shared and should be checked into git.

#### Step 4: Verify the Build

Confirm the scaffolded project compiles.

```shell
go vet ./main/...
```

#### Step 5: Offer the Tour

If this is a **new install** (from Step 1), tell the user the project is ready and offer to take the agent-guided tour, which runs the bundled example microservices. If they accept, follow the `take-tour` skill. If this is not a new install, skip this step.
