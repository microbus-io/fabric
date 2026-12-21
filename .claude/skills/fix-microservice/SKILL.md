---
name: fix-microservice
description: Fixes the open findings of one or more Microbus microservices, those listed in TODO.md and TODO.local.md or reported by a review, with tests that prove each fix. Use when the user asks to fix the findings of a review, to work through the open findings of a microservice, of another directory or of the whole project, or one of them by its ID, to fix the changes of a branch after a review, or to improve or clean up a microservice. For a single bug that the user describes, fix it directly instead.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Read `.claude/rules/todo.txt` before starting. It describes `TODO.md` and `TODO.local.md`, where open
findings are kept, and which copy of them to use in a git worktree. This skill refers to it as the rules.

**CRITICAL**: Work sequentially in the current context. Do NOT launch subagents, neither to fix nor to review, unless the
user explicitly asks for them. Each one loads the project's instructions again, which is expensive.

**CRITICAL**: Do not commit. Leave the changes in the working tree for the user to review.

## Workflow

Copy this checklist and track your progress:

```
Fixing a microservice:
- [ ] Step 1: Collect the findings
- [ ] Step 2: Read the microservice
- [ ] Step 3: Triage
- [ ] Step 4: Fix with proof
- [ ] Step 5: Review your own diff once
- [ ] Step 6: Update the entries
- [ ] Step 7: Housekeeping
- [ ] Step 8: Report
```

The steps are written for one microservice. For another scope:

- **Several microservices** - list the directories that have a `manifest.yaml`, and complete Steps 1 to 7 for one before
  starting the next. Leave the shared entries to the end, and take each as a single fix.
- **The whole project** - list the files with open findings instead, as the rules describe, so that those of other
  directories are not missed.
- **A directory that is not a microservice**, such as `main` or a shared package - read the code involved and its callers in
  Step 2, and follow `housekeeping` only for the microservices that the fix changed. If it has no findings, say so and stop.

If the scope is large, suggest to the user to split it over several sessions, which the files allow.

#### Step 1: Collect the Findings

Take the findings that the user named, whatever their status. Otherwise take the findings of the microservice's directory,
as the rules define them, by their status:

- **`Open`** - take it, unless it is a P4 or its "Found" line names another branch, whose code is not here.
- **`Needs a decision` or `Blocked`** - take it only if the reason no longer stands. A request to fix all findings is not the
  decision that one waits for.
- **`Fixed on <branch>`** - check it as the rules describe, and take it only if it is open again.
- **`Won't fix`** - leave it out.

Add the findings that a review in this conversation reported but could not record. If the microservice has no entries and no
such findings, or if the user asked to improve it rather than to fix what is known, run the `review-microservice` skill
first.

To fix the changes of a branch, find its microservices as in Steps 1 and 2 of the `review-changes` skill, and take only the
findings about code that the branch changed, or that it broke elsewhere.

Run `git status` and note what is already uncommitted, so that you can tell your changes from those.

#### Step 2: Read the Microservice

Read the microservice's `CLAUDE.md`, its `definition.go`, and its hand-written code and tests, unless they are already in
context. Reject a finding that contradicts the rationale in `CLAUDE.md`, unless you can show that the rationale does not
hold.

#### Step 3: Triage

Check each finding against the current code. Its next step is a suggestion, and not a decision of the user. If the cause or
the right fix is not known, find that out before changing anything. If you cannot, write in the entry what you learned and
ruled out, and leave it open.

Then decide:

- **Fix** what is wrong inside the microservice, security included.
- **Leave for the user** what needs a decision by the rules, even if its entry is `Open`, unless the user already approved
  the change. If the rest can be told apart, fix the rest.
- **Reject** what is mistaken, and what is not worth its cost. A run that changes nothing is a legitimate outcome. Ask the
  user before rejecting a P0 or a P1, or an entry that a person wrote.

A change must meet the bar of its kind:

| Kind | Bar |
| --- | --- |
| Bug | It can happen, and a test can show it |
| Simplification | It removes code or a concept, and behavior stays the same for any caller. Another style is not an improvement |
| Test | It pins behavior that matters and that no other test covers. Coverage alone is not a reason |
| Godoc or comment | The current one is wrong, missing or misleading |

#### Step 4: Fix With Proof

Fix the findings one by one, the highest priority first.

- **Bug** - write the test first, and see it fail for the reason that the finding gives. If it passes, go back to Step 3.
  Then fix the code, and see the test pass. Where a test is not practical, say in the report how you verified the fix.
- **Simplification** - if the tests do not cover the behavior that must stay the same, pin it first, and see the pins pass
  before and after the change. Do not pin behavior that looks wrong, but treat it as a finding. A nil check of an exported
  function that the framework never reaches still spares another caller a panic.
- **Test** - see it fail at its own check, and not at the build or the setup, when the behavior that it pins is broken. To
  break the code without touching its file, run `go test -overlay` with a changed copy.

A test that depends on timing, such as one that waits for a goroutine, a log or a timeout, can pass once and fail later. Run
it many times with `-race`, with several runs at the same time, before relying on it. Before writing that something cannot be
tested, try it.

Fix the cause rather than the symptom, and look for the same mistake elsewhere in the microservice, other than where an
entry that you leave alone covers it. Record something else that you notice as a new entry rather than widen the change.

If a fix changes `definition.go`, regenerate with `go run github.com/microbus-io/fabric/cmd/genservice <microservice dir>`,
and leave the version to Step 7. For a change to a feature that the user approved, follow the `modify-feature` skill,
without its housekeeping step.

#### Step 5: Review Your Own Diff Once

Run `go vet` and the tests of the microservice in each of the ways that the project's CI runs them, with `-race` if the
changes touch concurrency or lifecycle. Then read the whole diff as if someone else wrote it, and look for:

- behavior that changed and that no finding called for
- callers, errors, cancellation and shutdown that a fix did not consider
- changes that are not worth making, and code or comments that can go
- comments, notes or test names that tell of a private finding. `CLAUDE.md` may say what must be redacted, but not that it
  once was not

Correct what you find, and run the tests again. Do not repeat this step. If a fix still does not hold up, undo it by hand,
since `git restore` would also discard what the user had not committed, and leave its finding open.

#### Step 6: Update the Entries

Bring the entry of each finding up to date as the rules describe, whether it was fixed, fixed in part, rejected or left for
the user. If it was not fixed for another reason, write what you learned. Add an entry for each open finding that has none.

#### Step 7: Housekeeping

If anything other than the entries changed, follow the `housekeeping` skill for each microservice that changed, once for all
its fixes.

#### Step 8: Report

Keep it short, refer to findings by ID and title, and leave out what does not apply:

- **Fixed** - each bug, and the test that proves its fix. List the cleanups apart from the bugs.
- **Needs your decision** - each finding that waits for the user, those not taken in Step 1 included, with the options and
  your recommendation. Put the highest priority first.
- **Not on this branch** - each finding whose fix is only on another branch, which means that the current one still has the
  problem, or that is about the code of another branch.
- **Blocked, rejected or new** - each finding, and why.
- **Tests** - what ran, and anything that failed or could not run.

Recommend an independent review only if the changes touch concurrency, transactions or authorization, or rewrite a large
part of the code. If the user asks for one, launch a single subagent for the whole run. Give it the diff but not your reasons
for it, and ask what the changes broke and which of them were not worth making. Verify each of its findings before acting on
it, and do not launch another to review the corrections.
