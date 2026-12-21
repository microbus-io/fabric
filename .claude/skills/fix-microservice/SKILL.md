---
name: fix-microservice
description: Fixes the open findings of one or more Microbus microservices, those listed in TODO.md and TODO.local.md or reported by a review, with tests that prove each fix. Use when the user asks to fix the findings of a review, to work through the open findings of a microservice, of another directory or of the whole project, or one of them by its ID, to fix the changes of a branch after a review, or to improve or clean up a microservice. For a single bug that the user describes, fix it directly instead.
license: Apache-2.0
metadata:
  author: microbus.io
---

**CRITICAL**: Read `.claude/rules/todo.txt` before starting. It describes `TODO.md` and `TODO.local.md`, where open
findings are kept, and which copy of them to use in a git worktree.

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
- [ ] Step 6: Update the records
- [ ] Step 7: Housekeeping
- [ ] Step 8: Report
```

**Several microservices**, such as "all core microservices": list the directories that have a `manifest.yaml`, and complete
Steps 1 to 7 for one before starting the next. Leave the shared entries to the end, and take each as a single fix across
the directories that it names. If the list is long, suggest to the user to split it over several sessions, since the
findings are kept in files.

**All open findings of the project**: list the files as the rules describe rather than the microservices, so that those of
other directories are not missed, and take one directory at a time.

**A directory that is not a microservice**, such as `main` or a shared package: the same steps apply. In Step 2 read the
code involved and its callers, and in Step 7 follow the `housekeeping` skill only for the microservices that the fix
changed. The contract of a shared package is its exported API. If it has no findings, say so and stop, since
`review-microservice` does not apply to it.

#### Step 1: Collect the Findings

Take the findings that the user named, by ID, priority or description. Otherwise take the findings of the microservice's
directory, as the rules define them, shared entries included, and those that a review in this conversation reported but
could not record. Leave out a P4, and an entry whose "Open because" still stands, unless the user named it. If an entry is
marked as fixed, check the mark as the rules describe, and take the entry only if it is open again.

Run the `review-microservice` skill first if there are no findings to take, or if the user asked to improve the
microservice rather than to fix what is known.

To fix the changes of a branch, find the microservices that it changes as in Steps 1 and 2 of the `review-changes` skill.
Take only the findings about code that the branch changed, or that it broke elsewhere.

Run `git status` and note what is already uncommitted, so that you can tell your changes from those.

#### Step 2: Read the Microservice

Read the microservice's `CLAUDE.md`, its `definition.go`, and its hand-written code and tests, unless they are already in
context. Treat the rationale in `CLAUDE.md` as binding: a finding that contradicts it is rejected, unless you can show
that the rationale does not hold.

#### Step 3: Triage

Check each finding against the current code, since it may be mistaken or out of date. Then decide:

- **Fix** what is wrong inside the microservice, security included.
- **Leave for the user** what changes the contract or a policy, unless the user already approved that change:
  - a signature, route, method, port, JSON tag, exported type or event
  - `requiredClaims`, which can lock out callers that are allowed today
  - the default, validation or meaning of a config, or a time budget
  - the database schema, or data that is already stored
  - the fields or the graph of a workflow, which flows in progress depend on
  - behavior that callers may rely on, even if it is not documented
- **Reject** what is not worth its cost. "Won't fix" is a legitimate outcome, and so is a run that changes nothing. Ask
  the user before rejecting a P0 or a P1, or an entry that a person wrote.

A change must meet the bar of its kind:

| Kind | Bar |
| --- | --- |
| Bug | It can happen, and a test can show it |
| Simplification | It removes code or a concept, and behavior stays the same. Another style is not an improvement |
| Test | It pins behavior that matters and that no other test covers. Coverage alone is not a reason |
| Godoc or comment | The current one is wrong, missing or misleading |

#### Step 4: Fix With Proof

Fix the findings one by one, the highest priority first, and the nits together at the end.

- **Bug** - write the test first, and see it fail for the reason that the finding gives. If it passes, the finding is
  wrong or not understood: go back to Step 3. Then fix the code, and see the test pass. Where a test is not practical,
  say in the report how you verified the fix instead.
- **Simplification** - if the tests do not cover the behavior that must stay the same, pin it first, and see the pins pass
  before and after the change. Do not pin behavior that looks wrong, but treat it as a finding.

Fix the cause rather than the symptom, and look for the same mistake elsewhere in the microservice. Keep to the finding:
record something else that you notice as a new entry rather than widen the change. For a change to a feature in
`definition.go` that the user approved, follow the `modify-feature` skill, without its housekeeping step.

#### Step 5: Review Your Own Diff Once

Run `go vet` and the tests of the microservice, with `-race` if the changes touch concurrency or lifecycle. Then read the
whole diff as if someone else wrote it, and look for:

- behavior that changed and that no finding called for
- callers, errors, cancellation and shutdown that a fix did not consider
- changes that are not worth making, and code or comments that can go

Correct what you find, and run the tests again. Do not repeat this step. If a fix still does not hold up, undo it and
leave its finding open. Undo it by hand where the file had uncommitted changes of the user, which `git restore` would
discard too.

#### Step 6: Update the Records

- **Fixed** - remove the entry from `TODO.md`, or mark it as fixed in `TODO.local.md`.
- **Left for the user**, or not fixed - keep the entry, or add one if it has none, and write its "Open because".
- **Fixed in part** - keep the entry open, and record what was fixed as the rules describe.
- **Rejected** - remove the entry. If the next review is likely to raise it again, add the constraint and its reason to
  the microservice's `CLAUDE.md`, except for nits. If the finding is private, keep it out of `CLAUDE.md`, and keep its
  entry in `TODO.local.md` as a P4 instead.

#### Step 7: Housekeeping

If anything other than the open findings changed, follow the `housekeeping` skill, once for all the fixes of the
microservice. After the fix of a shared entry, follow it for each microservice that the fix changed.

#### Step 8: Report

Keep it short, and refer to entries by ID:

- **Fixed** - each bug, and the test that proves its fix. List the cleanups apart from the bugs.
- **Needs your decision** - each finding left for the user, with the options and your recommendation.
- **Rejected** - each finding, and why.
- **Private** - which of the open findings are only in `TODO.local.md`, which nobody else sees, unless the project keeps all
  of them there.
- **Tests** - what ran, and anything that failed or could not run.

Recommend an independent review only if the changes are risky: if they touch concurrency, transactions or authorization,
or rewrite a large part of the code. If the user asks for one, launch a single subagent for the whole run rather than one
for each microservice. Give it the diff but not your reasons for it, and ask what the changes broke and which of them were
not worth making. Verify each of its findings before acting on it, and do not launch another to review the corrections.
