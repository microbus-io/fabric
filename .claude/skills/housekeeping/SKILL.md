---
name: housekeeping
description: Brings the generated files, documentation, version and topology diagram of a Microbus microservice up to date. Use after completing any change to a microservice, unless the skill just followed already ran housekeeping as its final step.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Read and analyze this microservice before starting. Do NOT explore or analyze other microservices - the instructions in this skill are self-contained to this microservice. NATS ACLs are derived from source at deploy time by `cmd/gencreds` (not at housekeeping time), so a code change here doesn't require regenerating anything in other services.

## Workflow

Copy this checklist and track your progress:

```
Post-change housekeeping:
- [ ] Step 1: Bump the version
- [ ] Step 2: Regenerate the boilerplate
- [ ] Step 3: Vet compilation
- [ ] Step 4: Document the microservice
- [ ] Step 5: Resolve open findings
- [ ] Step 6: Log the prompts
- [ ] Step 7: Visualize workflows
- [ ] Step 8: Chart the topology
- [ ] Step 9: Check the NATS permissions
```

#### Step 1: Bump the Version

Increment the `Version` const in `myserviceapi/definition.go`. The generated `intermediate.go` references it, so the bump takes effect when the boilerplate is regenerated in the next step.

#### Step 2: Regenerate the Boilerplate

Run `go run github.com/microbus-io/fabric/cmd/genservice .` from the microservice's directory. From `myserviceapi/definition.go` it regenerates all five derived artifacts: `myserviceapi/client.go`, `intermediate.go`, `mock.go`, `mock_test.go`, and `manifest.yaml`.

The `manifest.yaml` `general` block (`name`, `hostname`, `description`, `package`) is derived from the `definition.go` consts and the module path; `modifiedAt` is bumped to the current UTC time only when other content actually changed. Review the diff.

NATS ACL files are NOT generated at housekeeping time - they're derived from source by `cmd/gencreds` at deploy. Do not sign them from this skill, which only checks them in Step 8; it consumes operator-sensitive material (the account NKey) and runs in the CD pipeline.

#### Step 3: Vet Compilation

Run `go vet ./...` from the project root and fix any compilation errors before proceeding.

#### Step 4: Document the Microservice

Skip this step if instructed to be "quick" or to skip documentation, or if the change introduces no new design rationale or tradeoffs worth capturing.

Update the microservice's local `CLAUDE.md` file to reflect the changes. If the file does not exist, create it with the hostname as an H1 heading (from `manifest.yaml`). Capture purpose, design rationale, tradeoffs, and the context needed for someone to safely evolve this microservice in the future. Focus on the reasons behind decisions rather than describing what the code does.

#### Step 5: Resolve Open Findings

Skip this step if the skill just followed already updated the open findings.

Look for the open findings of the microservice in `TODO.md` and `TODO.local.md`, in its directory and in those above it. `TODO.local.md` is not committed, and its only copy is in the main checkout, the first directory that `git worktree list` shows. If the change fixed a finding, verify it against the code, and resolve its entry as `.claude/rules/todo.txt` describes. If the change fixed only part of it, as can happen with a shared entry, record that as the rules describe, and leave the entry open. Do not work on the other entries.

#### Step 6: Log the Prompts

Skip this step if the change is too minor to affect how you'd describe the microservice to a new agent.

Update `PROMPTS.md` to reflect the current capabilities of the microservice - what you would need to prompt to reproduce it from scratch today. Rewrite or extend the existing content as needed. The goal is a concise, up-to-date description a future agent could use to recreate the microservice, not a history of every change.

#### Step 7: Visualize Workflows

Run `go run github.com/microbus-io/fabric/cmd/genworkflowmmd --path .` from the microservice's directory to generate a Mermaid flowchart for each workflow endpoint.

#### Step 8: Chart the Topology

Run `go run github.com/microbus-io/fabric/cmd/gentopology --bundle main/main.go` from the project root to regenerate `main/topology.mmd`.

#### Step 9: Check the NATS Permissions

Run `go run github.com/microbus-io/fabric/cmd/gencreds --bundle main/main.go --check` from the project root. It needs no key and signs nothing. If it gives a warning of this microservice, or of code that this change touched, resolve it as `.claude/rules/acl.txt` describes: the call may otherwise be refused in production, where a test does not show it.
